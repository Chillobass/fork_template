package push

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	api "github.com/Chillobass/fork_template/internal/generated/push/v1"
	"github.com/Chillobass/fork_template/internal/infra/retry"
)

func TestBucket(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBucket(10, 4)
		var allowed atomic.Int32
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				if b.allow() {
					allowed.Add(1)
				}
			})
		}
		wg.Wait()
		if allowed.Load() != 4 {
			t.Fatalf("burst: %d", allowed.Load())
		}
		for range 10 {
			time.Sleep(100 * time.Millisecond)
			if !b.allow() || b.allow() {
				t.Fatal("expected one token per 100ms")
			}
		}
		time.Sleep(time.Hour)
		for range 4 {
			if !b.allow() {
				t.Fatal("burst did not refill")
			}
		}
		if b.allow() {
			t.Fatal("burst exceeded")
		}
	})
}

type pushStub struct {
	code  codes.Code
	after string
	ids   []string
}

func (s *pushStub) SendPush(_ context.Context, req *api.SendPushRequest, opts ...grpc.CallOption) (*api.SendPushResponse, error) {
	s.ids = append(s.ids, req.GetRequestId())
	for _, opt := range opts {
		if header, ok := opt.(grpc.HeaderCallOption); ok && s.after != "" {
			*header.HeaderAddr = metadata.Pairs("retry-after", s.after)
		}
	}
	if len(s.ids) == 1 {
		return nil, status.Error(s.code, "failed")
	}
	return &api.SendPushResponse{}, nil
}

func TestPushRetries(t *testing.T) {
	for _, tc := range []struct {
		name         string
		code         codes.Code
		after        string
		burst, calls int
		elapsed      time.Duration
		want         codes.Code
	}{
		{"permanent", codes.InvalidArgument, "", 2, 1, 0, codes.InvalidArgument},
		{"unavailable", codes.Unavailable, "", 2, 2, 100 * time.Millisecond, codes.OK},
		{"timeout", codes.DeadlineExceeded, "", 2, 2, 100 * time.Millisecond, codes.OK},
		{"server delay", codes.ResourceExhausted, "1", 2, 2, time.Second, codes.OK},
		{"budget", codes.ResourceExhausted, "3", 2, 1, 2 * time.Second, codes.DeadlineExceeded},
		{"retry needs token", codes.Unavailable, "", 1, 1, 100 * time.Millisecond, codes.ResourceExhausted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stub := &pushStub{code: tc.code, after: tc.after}
				c := Client{
					breaker: testBreaker(t, 5), client: stub, limit: newBucket(1, tc.burst), timeout: 2 * time.Second, logger: slog.New(slog.DiscardHandler),
					policy:    retry.Policy{MaxAttempts: 3, Initial: 100 * time.Millisecond, Max: time.Second, Multiplier: 2},
					decisions: noop.Int64Counter{}, requests: noop.Int64Counter{},
				}
				start := time.Now()
				err := c.RequestPosition(t.Context(), uuid.UUID{1}, uuid.UUID{2})
				if status.Code(err) != tc.want || len(stub.ids) != tc.calls || time.Since(start) != tc.elapsed {
					t.Fatalf("%v, calls %d, elapsed %s", err, len(stub.ids), time.Since(start))
				}
				if tc.calls == 2 && stub.ids[0] != stub.ids[1] {
					t.Fatal("request ID changed")
				}
			})
		})
	}
}
