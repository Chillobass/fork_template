package kafka_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/Chillobass/fork_template/internal/domain/trip"
	"github.com/Chillobass/fork_template/internal/infra/kafka"
)

type fakePublisher struct {
	record *kgo.Record
	err    error
}

func (f *fakePublisher) Publish(_ context.Context, record *kgo.Record) error {
	f.record = record
	return f.err
}

func TestPublishCompleted(t *testing.T) {
	createdAt := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	finishedAt := createdAt.Add(time.Minute)
	occurredAt := finishedAt.Add(time.Second)
	value := trip.Trip{
		ID: uuid.New(), Status: trip.StatusCompleted, StartedAt: createdAt, FinishedAt: &finishedAt,
		Data: trip.Data{UserID: uuid.New(), DriverID: uuid.New(), Price: 12345},
	}
	producer := &fakePublisher{}
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	completion, err := kafka.NewCompleted(producer, "events", slog.New(slog.DiscardHandler), meter.Meter("test"),
		func() time.Time { return occurredAt })
	if err != nil {
		t.Fatal(err)
	}
	completion.Publish(t.Context(), value)
	record := producer.record
	headers := map[string]string{}
	for _, header := range record.Headers {
		headers[header.Key] = string(header.Value)
	}
	var body struct {
		EventID  uuid.UUID `json:"event_id"`
		Type     string    `json:"event_type"`
		TripID   uuid.UUID `json:"trip_id"`
		UserID   uuid.UUID `json:"user_id"`
		DriverID uuid.UUID `json:"driver_id"`
		Price    int64     `json:"price"`
		Started  time.Time `json:"started_at"`
		Finished time.Time `json:"finished_at"`
		Occurred time.Time `json:"occurred_at"`
	}
	if err := json.Unmarshal(record.Value, &body); err != nil {
		t.Fatal(err)
	}
	if record.Topic != "events" || string(record.Key) != value.ID.String() || body.EventID == uuid.Nil ||
		body.Type != "trip.completed" || headers["event_type"] != body.Type || headers["event_id"] != body.EventID.String() ||
		headers["content-type"] != "application/json" || body.TripID != value.ID || body.UserID != value.UserID ||
		body.DriverID != value.DriverID || body.Price != value.Price || !body.Started.Equal(createdAt) ||
		!body.Finished.Equal(finishedAt) || !body.Occurred.Equal(occurredAt) {
		t.Fatalf("unexpected event: %s (%v)", record.Value, headers)
	}
	producer.err = errors.New("broker unavailable")
	completion.Publish(t.Context(), value)
	var data metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &data); err != nil {
		t.Fatal(err)
	}
	counters := data.ScopeMetrics[0].Metrics
	if len(counters) != 1 || counters[0].Name != "tripgo.events.published" {
		t.Fatalf("metrics: %v", counters)
	}
	points := counters[0].Data.(metricdata.Sum[int64]).DataPoints
	counts := map[string]int64{}
	for _, point := range points {
		result, _ := point.Attributes.Value("result")
		counts[result.AsString()] = point.Value
	}
	if counts["success"] != 1 || counts["error"] != 1 {
		t.Fatalf("counts: %v", counts)
	}
}
