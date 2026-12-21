package kafka

import (
	"context"
	"errors"
	"syscall"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/Chillobass/fork_template/internal/infra/retry"
)

const publishTimeout = 2 * time.Second

type Producer struct {
	client *kgo.Client
	tracer trace.Tracer
	policy retry.Policy
}

func NewProducer(brokers []string, tracer trace.Tracer, policy retry.Policy) (*Producer, error) {
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.RecordDeliveryTimeout(publishTimeout),
		kgo.RecordRetries(0), kgo.AllowIdempotentProduceCancellation(), kgo.ProduceRequestTimeout(publishTimeout))
	if err != nil {
		return nil, err
	}
	return &Producer{client: client, tracer: tracer, policy: policy}, nil
}

func (p *Producer) Publish(ctx context.Context, record *kgo.Record) error {
	ctx, span := p.tracer.Start(ctx, "publish", trace.WithSpanKind(trace.SpanKindProducer), trace.WithAttributes(
		attribute.String("messaging.system", "kafka"), attribute.String("messaging.destination.name", record.Topic),
	))
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	propagation.TraceContext{}.Inject(ctx, headers{record})
	err := p.policy.Do(ctx, func() error {
		attempt := *record
		err := p.client.ProduceSync(ctx, &attempt).FirstErr()
		if retryable(err) {
			return retry.Again(err, "")
		}
		return err
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "")
	}
	return err
}

func (p *Producer) Close() { p.client.Close() }

func retryable(err error) bool {
	return err != nil && (kerr.IsRetriable(err) || kgo.IsRetryableBrokerErr(err) ||
		errors.Is(err, kgo.ErrRecordRetries) || errors.Is(err, kgo.ErrRecordTimeout) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.ECONNREFUSED))
}
