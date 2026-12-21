package push

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc/codes"

	"github.com/Chillobass/fork_template/internal/config"
)

const (
	closed   = "closed"
	open     = "open"
	halfOpen = "half-open"
)

type breaker struct {
	mu          sync.Mutex
	cfg         config.BreakerConfig
	state       string
	changed     chan struct{}
	probeAt     time.Time
	failures    int
	successes   int
	pending     int
	transitions metric.Int64Counter
	rejected    metric.Int64Counter
}

func newBreaker(cfg config.BreakerConfig, meter metric.Meter) (*breaker, error) {
	transitions, err := meter.Int64Counter("tripgo.push.breaker.transitions")
	if err != nil {
		return nil, err
	}
	rejected, err := meter.Int64Counter("tripgo.push.breaker.rejected")
	if err != nil {
		return nil, err
	}
	return &breaker{cfg: cfg, state: closed, changed: make(chan struct{}), transitions: transitions, rejected: rejected}, nil
}

func (b *breaker) transition(ctx context.Context, next string) {
	b.transitions.Add(ctx, 1, metric.WithAttributes(attribute.String("from", b.state), attribute.String("to", next)))
	close(b.changed)
	b.changed = make(chan struct{})
	b.state = next
	b.failures, b.successes, b.pending = 0, 0, 0
	if next == open {
		b.probeAt = time.Now().Add(b.cfg.OpenFor)
	}
}

func (b *breaker) acquire(ctx context.Context) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == open && !time.Now().Before(b.probeAt) {
		b.transition(ctx, halfOpen)
	}
	if b.state == open || (b.state == halfOpen && b.successes+b.pending >= b.cfg.Successes) {
		b.rejected.Add(ctx, 1, metric.WithAttributes(attribute.String("state", b.state)))
		return nil
	}
	if b.state == halfOpen {
		b.pending++
	}
	return b.changed
}

func (b *breaker) complete(ctx context.Context, generation <-chan struct{}, code codes.Code) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if generation != b.changed {
		return
	}
	if b.state == halfOpen {
		b.pending--
	}
	switch {
	case code == codes.OK:
		b.failures = 0
		if b.state == halfOpen {
			b.successes++
			if b.successes >= b.cfg.Successes {
				b.transition(ctx, closed)
			}
		}
	case retryable(code):
		b.failures++
		if b.state == halfOpen || b.failures >= b.cfg.Failures {
			b.transition(ctx, open)
		}
	}
}

func retryable(code codes.Code) bool {
	return code == codes.Unavailable || code == codes.DeadlineExceeded || code == codes.Internal || code == codes.ResourceExhausted
}
