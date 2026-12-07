package kafka

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const publishTimeout = 2 * time.Second

type Producer struct {
	client *kgo.Client
	tracer trace.Tracer
}

func NewProducer(brokers []string, tracer trace.Tracer) (*Producer, error) {
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.RecordDeliveryTimeout(publishTimeout),
		kgo.RecordRetries(0), kgo.ProduceRequestTimeout(publishTimeout))
	if err != nil {
		return nil, err
	}
	return &Producer{client: client, tracer: tracer}, nil
}

func (p *Producer) Publish(ctx context.Context, record *kgo.Record) error {
	ctx, span := p.tracer.Start(ctx, "publish", trace.WithSpanKind(trace.SpanKindProducer), trace.WithAttributes(
		attribute.String("messaging.system", "kafka"), attribute.String("messaging.destination.name", record.Topic),
	))
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	propagation.TraceContext{}.Inject(ctx, headers{record})
	err := p.client.ProduceSync(ctx, record).FirstErr()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "")
	}
	return err
}

func (p *Producer) Close() { p.client.Close() }
