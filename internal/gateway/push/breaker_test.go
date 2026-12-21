package push

import (
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Chillobass/fork_template/internal/config"
	"github.com/Chillobass/fork_template/internal/infra/retry"
)

func testBreaker(t *testing.T, failures int) *breaker {
	t.Helper()
	b, err := newBreaker(config.BreakerConfig{Failures: failures, OpenFor: time.Second, Successes: 2}, noop.Meter{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBreakerRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		b := testBreaker(t, 2)
		call := func(code codes.Code, want string) {
			t.Helper()
			token := b.acquire(ctx)
			if token == nil {
				t.Fatal("unexpected rejection")
			}
			b.complete(ctx, token, code)
			if b.state != want {
				t.Fatalf("after %v: got %s, want %s", code, b.state, want)
			}
		}
		call(codes.InvalidArgument, closed)
		call(codes.Unavailable, closed)
		call(codes.OK, closed)
		call(codes.Internal, closed)
		call(codes.DeadlineExceeded, open)
		time.Sleep(time.Second - time.Nanosecond)
		if b.acquire(ctx) != nil {
			t.Fatal("accepted before cooldown")
		}
		time.Sleep(time.Nanosecond)
		call(codes.OK, halfOpen)
		call(codes.OK, closed)
		call(codes.Unavailable, closed)
	})
}

func TestBreakerFailedProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		b := testBreaker(t, 1)
		old := b.acquire(ctx)
		b.complete(ctx, b.acquire(ctx), codes.Unavailable)
		time.Sleep(time.Second)
		probes := make(chan (<-chan struct{}), 100)
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				if token := b.acquire(ctx); token != nil {
					probes <- token
				}
			})
		}
		wg.Wait()
		if len(probes) != 2 || b.state != halfOpen {
			t.Fatalf("state %s, probes %d", b.state, len(probes))
		}
		b.complete(ctx, old, codes.OK)
		b.complete(ctx, <-probes, codes.ResourceExhausted)
		b.complete(ctx, <-probes, codes.OK)
		if b.state != open || b.acquire(ctx) != nil {
			t.Fatal("failed probe did not reopen breaker")
		}
		time.Sleep(time.Second)
		b.complete(ctx, b.acquire(ctx), codes.OK)
		if b.state != halfOpen {
			t.Fatal("previous successes leaked into new cycle")
		}
	})
}

func TestBreakerInterruptsBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		stub := &pushStub{code: codes.Unavailable}
		c := Client{
			client: stub, breaker: testBreaker(t, 2), limit: newBucket(1, 2), timeout: time.Minute,
			logger: slog.New(slog.DiscardHandler), decisions: noop.Int64Counter{}, requests: noop.Int64Counter{},
			policy: retry.Policy{MaxAttempts: 3, Initial: time.Second, Max: time.Second, Multiplier: 2},
		}
		send := func() error { return c.RequestPosition(ctx, uuid.UUID{1}, uuid.UUID{2}) }
		start := time.Now()
		result := make(chan error, 1)
		go func() { result <- send() }()
		synctest.Wait()
		c.breaker.complete(ctx, c.breaker.acquire(ctx), codes.Unavailable)
		if status.Code(<-result) != codes.Unavailable || status.Code(send()) != codes.Unavailable {
			t.Fatal("expected a failed task")
		}
		if len(stub.ids) != 1 || time.Since(start) != 0 || !c.limit.allow() {
			t.Fatal("open breaker waited, consumed a token or sent another RPC")
		}
	})
}
