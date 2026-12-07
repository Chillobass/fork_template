package kafka

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/Chillobass/fork_template/internal/domain/trip"
)

type Publisher interface {
	Publish(context.Context, *kgo.Record) error
}

type CompletedPublisher struct {
	publisher Publisher
	topic     string
	logger    *slog.Logger
	published metric.Int64Counter
	now       func() time.Time
}

func NewCompleted(publisher Publisher, topic string, logger *slog.Logger, meter metric.Meter, now func() time.Time) (*CompletedPublisher, error) {
	published, err := meter.Int64Counter("tripgo.events.published", metric.WithUnit("{event}"))
	if err != nil {
		return nil, err
	}
	return &CompletedPublisher{publisher: publisher, topic: topic, logger: logger, published: published, now: now}, nil
}

type completedEvent struct {
	EventID    uuid.UUID `json:"event_id"`
	EventType  string    `json:"event_type"`
	TripID     uuid.UUID `json:"trip_id"`
	UserID     uuid.UUID `json:"user_id"`
	DriverID   uuid.UUID `json:"driver_id"`
	Price      int64     `json:"price"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	OccurredAt time.Time `json:"occurred_at"`
}

func (p *CompletedPublisher) Publish(ctx context.Context, value trip.Trip) {
	err := p.publish(context.WithoutCancel(ctx), value)
	result := "success"
	if err != nil {
		result = "error"
		p.logger.ErrorContext(ctx, "could not publish trip.completed", "trip_id", value.ID, "error", err)
	}
	p.published.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

func (p *CompletedPublisher) publish(ctx context.Context, value trip.Trip) error {
	const eventType = "trip.completed"
	eventID := uuid.New()
	body, err := json.Marshal(completedEvent{
		EventID: eventID, EventType: eventType, TripID: value.ID, UserID: value.UserID, DriverID: value.DriverID,
		Price: value.Price, StartedAt: value.StartedAt.UTC(), FinishedAt: value.FinishedAt.UTC(), OccurredAt: p.now().UTC(),
	})
	if err != nil {
		return err
	}
	return p.publisher.Publish(ctx, &kgo.Record{Topic: p.topic, Key: []byte(value.ID.String()), Value: body, Headers: []kgo.RecordHeader{
		{Key: "event_type", Value: []byte(eventType)},
		{Key: "event_id", Value: []byte(eventID.String())},
		{Key: "content-type", Value: []byte("application/json")},
	}})
}
