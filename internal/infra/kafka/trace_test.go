package kafka

import (
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestConsumeContinuesPublishTrace(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(recorder)).Tracer("test")
	ctx, producer := tracer.Start(t.Context(), "publish")
	record := &kgo.Record{Topic: "trip.commands.v1"}
	propagation.TraceContext{}.Inject(ctx, headers{record})
	producer.End()

	_, consumer := StartConsume(t.Context(), tracer, record)
	if consumer.SpanContext().TraceID() != producer.SpanContext().TraceID() {
		t.Fatalf("consume new trace: %s", consumer.SpanContext().TraceID())
	}
	consumer.End()
	spans := recorder.Ended()
	if len(spans) != 2 || !spans[1].Parent().IsRemote() || spans[1].Parent().SpanID() != producer.SpanContext().SpanID() {
		t.Fatalf("expected publish as remote parent: %v", spans)
	}
}
