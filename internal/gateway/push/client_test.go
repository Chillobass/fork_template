package push_test

import (
	"context"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Chillobass/fork_template/internal/config"
	"github.com/Chillobass/fork_template/internal/gateway/push"
	api "github.com/Chillobass/fork_template/internal/generated/push/v1"
	"github.com/Chillobass/fork_template/internal/infra/retry"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type stub struct {
	api.UnimplementedPushServiceServer
	requests chan *api.SendPushRequest
	spans    chan trace.SpanContext
}

func (s *stub) SendPush(ctx context.Context, req *api.SendPushRequest) (*api.SendPushResponse, error) {
	s.requests <- req
	s.spans <- trace.SpanContextFromContext(ctx)
	switch req.GetData()["trip_id"] {
	case unavailableID:
		return nil, status.Error(codes.Unavailable, "push offline")
	case exhaustedID:
		return nil, status.Error(codes.ResourceExhausted, "push rate limited")
	case slowID:
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	return &api.SendPushResponse{MessageId: "accepted"}, nil
}

const (
	unavailableID = "00000000-0000-4000-8000-000000000001"
	exhaustedID   = "00000000-0000-4000-8000-000000000002"
	slowID        = "00000000-0000-4000-8000-000000000003"
)

func TestRequestPosition(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSpanProcessor(spans))
	server := grpc.NewServer(grpc.StatsHandler(otelgrpc.NewServerHandler(
		otelgrpc.WithTracerProvider(tracer), otelgrpc.WithMeterProvider(noop.NewMeterProvider()),
		otelgrpc.WithPropagators(propagation.TraceContext{}),
	)))
	service := &stub{requests: make(chan *api.SendPushRequest, 4), spans: make(chan trace.SpanContext, 4)}
	api.RegisterPushServiceServer(server, service)
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); <-done })

	client, err := push.New(config.PushConfig{
		Breaker:  config.BreakerConfig{Failures: 5, OpenFor: 15 * time.Second, Successes: 2},
		GRPCAddr: listener.Addr().String(), RequestTimeout: 500 * time.Millisecond, RPS: 10, Burst: 4,
	},
		retry.Policy{MaxAttempts: 1}, tracer, noop.NewMeterProvider().Meter("test"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, span := tracer.Tracer("test").Start(t.Context(), "root")
	defer span.End()

	for _, tc := range []struct {
		id   uuid.UUID
		code codes.Code
	}{
		{uuid.New(), codes.OK},
		{uuid.MustParse(unavailableID), codes.Unavailable},
		{uuid.MustParse(exhaustedID), codes.ResourceExhausted},
		{uuid.MustParse(slowID), codes.DeadlineExceeded},
	} {
		driver := uuid.New()
		err := client.RequestPosition(ctx, tc.id, driver)
		if got := status.Code(err); got != tc.code {
			t.Fatalf("status = %v, want %v: %v", got, tc.code, err)
		}
		select {
		case request := <-service.requests:
			if request.GetRecipientId() != driver.String() || request.GetKind() != api.PushKind_PUSH_KIND_REQUEST_POSITION ||
				request.GetData()["trip_id"] != tc.id.String() {
				t.Fatalf("unexpected push: %v", request)
			}
			if _, err := uuid.Parse(request.GetRequestId()); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("push server did not receive request")
		}
		if child := <-service.spans; child.TraceID() != span.SpanContext().TraceID() {
			t.Fatalf("traceID = %s, want %s", child.TraceID(), span.SpanContext().TraceID())
		}
	}
}
