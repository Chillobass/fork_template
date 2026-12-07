package tripcommands_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/Chillobass/fork_template/internal/consumer/tripcommands"
	"github.com/Chillobass/fork_template/internal/domain/trip"
)

type commands struct {
	seen map[uuid.UUID]trip.Data
	err  error
}

func (c *commands) Create(_ context.Context, id uuid.UUID, input trip.Data) (bool, error) {
	if c.err != nil {
		return false, c.err
	}
	if _, exists := c.seen[id]; exists {
		return true, nil
	}
	c.seen[id] = input
	return false, nil
}

type publisher struct {
	records []*kgo.Record
	err     error
}

func (p *publisher) Publish(_ context.Context, record *kgo.Record) error {
	p.records = append(p.records, record)
	return p.err
}

func commandBody(id, user, driver uuid.UUID) []byte {
	return fmt.Appendf(nil, `{"command_id":%q,"user_id":%q,"driver_id":%q,"start_point":{"latitude":0,"longitude":1},"end_point":{"latitude":2,"longitude":3},"price":0,"issued_at":"2026-09-01T10:00:00Z","future_field":true}`, id, user, driver)
}

func TestHandlerValidDuplicateAndDLQ(t *testing.T) {
	const topic = "commands"
	usecase := &commands{seen: make(map[uuid.UUID]trip.Data)}
	destination := &publisher{}
	meter := noop.NewMeterProvider().Meter("test")
	logger := slog.New(slog.DiscardHandler)
	created := 0
	handler, err := tripcommands.New(usecase, destination, "dlq", logger, tracenoop.NewTracerProvider().Tracer("test"),
		meter, func(context.Context) { created++ })
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	id, user, driver := uuid.New(), uuid.New(), uuid.New()
	valid := &kgo.Record{Topic: topic, Key: []byte(driver.String()), Value: commandBody(id, user, driver)}
	invalid := &kgo.Record{Topic: topic, Partition: 2, Offset: 9, Key: []byte("key"), Value: []byte("{"), Headers: []kgo.RecordHeader{
		{Key: "content-type", Value: []byte("application/json")},
	}}
	if err := handler.Handle(ctx, invalid); err != nil {
		t.Fatal(err)
	}
	if err := handler.Handle(ctx, valid); err != nil {
		t.Fatal(err)
	}
	if err := handler.Handle(ctx, valid); err != nil {
		t.Fatal(err)
	}
	if created != 1 || len(usecase.seen) != 1 || usecase.seen[id].DriverID != driver || usecase.seen[id].UserID != user {
		t.Fatalf("created=%d records=%v", created, usecase.seen)
	}
	if len(destination.records) != 1 {
		t.Fatalf("DLQ records: %v", destination.records)
	}
	dead := destination.records[0]
	if dead.Topic != "dlq" || string(dead.Key) != string(invalid.Key) || string(dead.Value) != string(invalid.Value) {
		t.Fatalf("unexpected dead letter: %+v", dead)
	}
	headers := headerMap(dead)
	for key, want := range map[string]string{
		"dlq.reason": "invalid_message", "dlq.original_topic": topic, "dlq.original_partition": "2",
		"dlq.original_offset": "9", "content-type": "application/json",
	} {
		if headers[key] != want {
			t.Errorf("%s = %q, want %q", key, headers[key], want)
		}
	}
	if _, err := time.Parse(time.RFC3339Nano, headers["dlq.occurred_at"]); err != nil || headers["dlq.error"] == "" {
		t.Fatalf("DLQ error or date missing: %v", headers)
	}

	destination.err = errors.New("broker unavailable")
	if err := handler.Handle(ctx, invalid); !errors.Is(err, destination.err) {
		t.Fatalf("DLQ failure = %v", err)
	}
}

func headerMap(record *kgo.Record) map[string]string {
	headers := make(map[string]string, len(record.Headers))
	for _, h := range record.Headers {
		headers[h.Key] = string(h.Value)
	}
	return headers
}
