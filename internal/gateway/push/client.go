package push

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	api "github.com/Chillobass/fork_template/internal/generated/push/v1"
)

type Client struct {
	conn     *grpc.ClientConn
	client   api.PushServiceClient
	timeout  time.Duration
	logger   *slog.Logger
	requests metric.Int64Counter
}

func New(addr string, timeout time.Duration, tracer trace.TracerProvider, meter metric.Meter, logger *slog.Logger) (*Client, error) {
	requests, err := meter.Int64Counter("tripgo.push.requests")
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDisableRetry(), grpc.WithStatsHandler(otelgrpc.NewClientHandler(
			otelgrpc.WithTracerProvider(tracer), otelgrpc.WithMeterProvider(noop.NewMeterProvider()), otelgrpc.WithPropagators(propagation.TraceContext{}),
		)))
	if err != nil {
		return nil, fmt.Errorf("create push gRPC client: %w", err)
	}
	return &Client{conn: conn, client: api.NewPushServiceClient(conn), timeout: timeout, logger: logger, requests: requests}, nil
}

func (c *Client) RequestPosition(ctx context.Context, tripID, driverID uuid.UUID) error {
	callCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	_, err := c.client.SendPush(callCtx, &api.SendPushRequest{
		RequestId: uuid.NewString(), RecipientId: driverID.String(),
		Kind: api.PushKind_PUSH_KIND_REQUEST_POSITION, Data: map[string]string{"trip_id": tripID.String()},
	})
	code := status.Code(err).String()
	c.requests.Add(ctx, 1, metric.WithAttributes(attribute.String("code", code)))
	if err != nil {
		c.logger.WarnContext(ctx, "gRPC push request failed", "code", code, "trip_id", tripID)
		return fmt.Errorf("send position push: %w", err)
	}
	return nil
}

func (c *Client) Close() error { return c.conn.Close() }
