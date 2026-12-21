package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/goleak"

	"github.com/Chillobass/fork_template/internal/config"
	"github.com/Chillobass/fork_template/internal/domain/trip"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type source func(uuid.UUID) (trip.Trip, error)

func (s source) GetByID(_ context.Context, id uuid.UUID) (trip.Trip, error) { return s(id) }

func newCache(t *testing.T, read source) *Trips {
	t.Helper()
	c, err := New(read, config.CacheConfig{Shards: 1, MaxEntries: 2, TTL: time.Second}, noop.Meter{})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := make(map[uuid.UUID]int)
		c := newCache(t, func(id uuid.UUID) (trip.Trip, error) {
			calls[id]++
			return trip.Trip{ID: id, Data: trip.Data{Price: int64(calls[id])}}, nil
		})
		check := func(id byte, want int64) {
			t.Helper()
			v, err := c.GetByID(t.Context(), uuid.UUID{id})
			if err != nil || v.Price != want {
				t.Fatalf("id %d: version %d, want %d, err %v", id, v.Price, want, err)
			}
		}
		check(1, 1)
		check(2, 1)
		check(1, 1)
		check(3, 1)
		check(1, 1)
		check(2, 2)
		c.Invalidate(t.Context(), uuid.UUID{1})
		check(1, 2)
		time.Sleep(time.Second)
		check(1, 3)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go c.Run(ctx)
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if len(c.shards[0].items) != 0 || c.shards[0].lru.Len() != 0 {
			t.Fatal("expired entries still in cache")
		}
	})
}

func TestSingleFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		c := newCache(t, func(id uuid.UUID) (trip.Trip, error) {
			calls.Add(1)
			<-release
			return trip.Trip{ID: id}, nil
		})
		id := uuid.UUID{1}
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				got, err := c.GetByID(t.Context(), id)
				if err != nil || got.ID != id {
					t.Errorf("get: %v, %v", got, err)
				}
			})
		}
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := c.GetByID(ctx, id); !errors.Is(err, context.Canceled) {
			t.Errorf("waiter: %v", err)
		}
		close(release)
		wg.Wait()
		if calls.Load() != 1 {
			t.Fatalf("repository calls: %d", calls.Load())
		}
	})
}

func TestInvalidateDuringLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		id := uuid.UUID{1}
		release := make(chan struct{})
		calls := 0
		c := newCache(t, func(id uuid.UUID) (trip.Trip, error) {
			calls++
			if calls == 1 {
				<-release
				return trip.Trip{ID: id, Status: trip.StatusActive}, nil
			}
			return trip.Trip{ID: id, Status: trip.StatusCompleted}, nil
		})
		go func() { _, _ = c.GetByID(t.Context(), id) }()
		synctest.Wait()
		c.Invalidate(t.Context(), id)
		checkCompleted := func() {
			t.Helper()
			got, err := c.GetByID(t.Context(), id)
			if err != nil || got.Status != trip.StatusCompleted {
				t.Errorf("stale value: %v, %v", got, err)
			}
		}
		checkCompleted()
		close(release)
		synctest.Wait()
		checkCompleted()
		if calls != 2 {
			t.Fatalf("repository calls: %d", calls)
		}
	})
}

func TestErrorsAreNotCached(t *testing.T) {
	calls := 0
	c := newCache(t, func(uuid.UUID) (trip.Trip, error) { calls++; return trip.Trip{}, trip.ErrTripNotFound })
	for range 2 {
		if _, err := c.GetByID(t.Context(), uuid.UUID{1}); !errors.Is(err, trip.ErrTripNotFound) {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatal("cached an error")
	}
}
