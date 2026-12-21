package tripcommands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/Chillobass/fork_template/internal/domain/trip"
	"github.com/Chillobass/fork_template/internal/infra/kafka"
)

const commandTimeout = 5 * time.Second

type creator interface {
	Create(context.Context, uuid.UUID, trip.Data) (duplicate bool, err error)
}

type Handler struct {
	creator     creator
	publisher   kafka.Publisher
	dlq         string
	logger      *slog.Logger
	tracer      trace.Tracer
	consumed    metric.Int64Counter
	deadLetters metric.Int64Counter
	created     func(context.Context)
}

func New(uc creator, publisher kafka.Publisher, dlq string, logger *slog.Logger, tracer trace.Tracer,
	meter metric.Meter, created func(context.Context),
) (*Handler, error) {
	counter, err := meter.Int64Counter("tripgo.commands.consumed", metric.WithUnit("{command}"))
	if err != nil {
		return nil, err
	}
	deadLetters, err := meter.Int64Counter("tripgo.commands.dlq", metric.WithUnit("{command}"))
	if err != nil {
		return nil, err
	}
	return &Handler{
		creator: uc, publisher: publisher, dlq: dlq, logger: logger,
		tracer: tracer, consumed: counter, deadLetters: deadLetters, created: created,
	}, nil
}

func (h *Handler) Handle(ctx context.Context, record *kgo.Record) error {
	ctx, span := kafka.StartConsume(ctx, h.tracer, record)
	defer span.End()
	commandID, input, err := decode(record.Value)
	if err != nil {
		return h.reject(ctx, span, record, "invalid_message", err)
	}

	workCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	duplicate, err := h.creator.Create(workCtx, commandID, input)
	cancel()
	if err != nil {
		return h.reject(ctx, span, record, reason(err), err)
	}
	if duplicate {
		h.count(ctx, "duplicate")
	} else {
		h.count(ctx, "success")
		h.created(ctx)
	}
	return nil
}

func reason(err error) string {
	switch {
	case errors.Is(err, trip.ErrDriverBusy):
		return "driver_busy"
	default:
		return "processing_error"
	}
}

func (h *Handler) count(ctx context.Context, result string) {
	h.consumed.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

func (h *Handler) reject(ctx context.Context, span trace.Span, source *kgo.Record, reason string, cause error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	span.RecordError(cause)
	span.SetStatus(codes.Error, "")
	result := "success"
	err := h.publisher.Publish(ctx, deadLetter(h.dlq, source, reason, cause, time.Now()))
	if err != nil {
		result = "error"
		h.count(ctx, "error")
	} else {
		h.count(ctx, "dlq")
	}
	h.deadLetters.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
	h.logger.ErrorContext(ctx, "trip command DLQ", "topic", source.Topic, "partition", source.Partition,
		"offset", source.Offset, "reason", reason, "error", cause, "publish_error", err, "result", result)
	if err != nil {
		return fmt.Errorf("publish command to DLQ: %w", err)
	}
	return nil
}

func deadLetter(topic string, source *kgo.Record, reason string, cause error, at time.Time) *kgo.Record {
	headers := make([]kgo.RecordHeader, 0, len(source.Headers)+6)
	headers = append(headers, source.Headers...)
	headers = append(headers,
		kgo.RecordHeader{Key: "dlq.reason", Value: []byte(reason)},
		kgo.RecordHeader{Key: "dlq.error", Value: []byte(cause.Error())},
		kgo.RecordHeader{Key: "dlq.original_topic", Value: []byte(source.Topic)},
		kgo.RecordHeader{Key: "dlq.original_partition", Value: []byte(strconv.FormatInt(int64(source.Partition), 10))},
		kgo.RecordHeader{Key: "dlq.original_offset", Value: []byte(strconv.FormatInt(source.Offset, 10))},
		kgo.RecordHeader{Key: "dlq.occurred_at", Value: []byte(at.UTC().Format(time.RFC3339Nano))},
	)
	return &kgo.Record{Topic: topic, Key: source.Key, Value: source.Value, Headers: headers}
}
