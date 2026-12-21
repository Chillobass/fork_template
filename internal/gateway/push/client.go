package push

import (
	"context"
	"errors"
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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/Chillobass/fork_template/internal/config"
	api "github.com/Chillobass/fork_template/internal/generated/push/v1"
	"github.com/Chillobass/fork_template/internal/infra/retry"
)

type Client struct {
	conn      *grpc.ClientConn
	client    api.PushServiceClient
	timeout   time.Duration
	logger    *slog.Logger
	requests  metric.Int64Counter
	decisions metric.Int64Counter
	breaker   *breaker
	limit     *bucket
	policy    retry.Policy
}

func New(cfg config.PushConfig, policy retry.Policy, tracer trace.TracerProvider, meter metric.Meter, logger *slog.Logger) (*Client, error) {
	requests, err := meter.Int64Counter("tripgo.push.requests")
	if err != nil {
		return nil, err
	}
	decisions, err := meter.Int64Counter("tripgo.ratelimit.decisions")
	if err != nil {
		return nil, err
	}
	breaker, err := newBreaker(cfg.Breaker, meter)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(cfg.GRPCAddr, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDisableRetry(), grpc.WithStatsHandler(otelgrpc.NewClientHandler(
			otelgrpc.WithTracerProvider(tracer), otelgrpc.WithMeterProvider(noop.NewMeterProvider()), otelgrpc.WithPropagators(propagation.TraceContext{}),
		)))
	if err != nil {
		return nil, fmt.Errorf("create push gRPC client: %w", err)
	}
	return &Client{
		breaker: breaker, conn: conn, client: api.NewPushServiceClient(conn), timeout: cfg.RequestTimeout,
		logger: logger, requests: requests, decisions: decisions, limit: newBucket(cfg.RPS, cfg.Burst), policy: policy,
	}, nil
}

func (c *Client) RequestPosition(ctx context.Context, tripID, driverID uuid.UUID) error {
	callCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req := &api.SendPushRequest{
		RequestId: uuid.NewString(), RecipientId: driverID.String(),
		Kind: api.PushKind_PUSH_KIND_REQUEST_POSITION, Data: map[string]string{"trip_id": tripID.String()},
	}
	err := c.policy.Do(callCtx, func() error {
		return c.send(callCtx, req)
	})
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return status.FromContextError(err).Err()
	}
	if err != nil {
		return fmt.Errorf("send position push: %w", err)
	}
	return nil
}

func (c *Client) send(ctx context.Context, req *api.SendPushRequest) error {
	generation := c.breaker.acquire(ctx)
	if generation == nil {
		return status.Error(codes.Unavailable, "push circuit breaker rejected request")
	}
	code := codes.Canceled
	defer func() { c.breaker.complete(ctx, generation, code) }()
	if !c.limit.allow() {
		c.decisions.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "rejected")))
		return status.Error(codes.ResourceExhausted, "local push rate limit")
	}
	c.decisions.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "allowed")))
	var header, trailer metadata.MD
	_, err := c.client.SendPush(ctx, req, grpc.Header(&header), grpc.Trailer(&trailer))
	code = status.Code(err)
	c.requests.Add(ctx, 1, metric.WithAttributes(attribute.String("code", code.String())))
	if err != nil {
		c.logger.WarnContext(ctx, "gRPC push request failed", "code", code.String(), "trip_id", req.GetData()["trip_id"])
	}
	if !retryable(code) {
		return err
	}
	var after string
	if code == codes.ResourceExhausted {
		for _, md := range []metadata.MD{header, trailer} {
			if values := md.Get("retry-after"); len(values) > 0 {
				after = values[0]
				break
			}
		}
	}
	return retry.AgainUntil(err, after, generation)
}

func (c *Client) Close() error { return c.conn.Close() }
