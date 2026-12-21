package cache

import (
	"container/list"
	"context"
	"hash/maphash"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/Chillobass/fork_template/internal/config"
	"github.com/Chillobass/fork_template/internal/domain/trip"
)

type repository interface {
	GetByID(context.Context, uuid.UUID) (trip.Trip, error)
}

type entry struct {
	value   trip.Trip
	expires time.Time
}

type flight struct {
	done  chan struct{}
	value trip.Trip
	err   error
}

type shard struct {
	mu       sync.Mutex
	items    map[uuid.UUID]*list.Element
	loading  map[uuid.UUID]*flight
	lru      list.List
	capacity int
}

type Trips struct {
	repo      repository
	shards    []shard
	seed      maphash.Seed
	ttl       time.Duration
	requests  metric.Int64Counter
	evictions metric.Int64Counter
	size      metric.Int64UpDownCounter
}

func New(repo repository, cfg config.CacheConfig, meter metric.Meter) (*Trips, error) {
	requests, err := meter.Int64Counter("tripgo.cache.requests")
	if err != nil {
		return nil, err
	}
	evictions, err := meter.Int64Counter("tripgo.cache.evictions")
	if err != nil {
		return nil, err
	}
	size, err := meter.Int64UpDownCounter("tripgo.cache.size")
	if err != nil {
		return nil, err
	}
	c := &Trips{
		repo: repo, shards: make([]shard, cfg.Shards), seed: maphash.MakeSeed(), ttl: cfg.TTL,
		requests: requests, evictions: evictions, size: size,
	}
	for i := range c.shards {
		s := &c.shards[i]
		s.items = make(map[uuid.UUID]*list.Element)
		s.loading = make(map[uuid.UUID]*flight)
		s.capacity = cfg.MaxEntries / cfg.Shards
		if i < cfg.MaxEntries%cfg.Shards {
			s.capacity++
		}
	}
	return c, nil
}

func (c *Trips) shard(id uuid.UUID) *shard {
	return &c.shards[maphash.Bytes(c.seed, id[:])%uint64(len(c.shards))]
}

func (c *Trips) GetByID(ctx context.Context, id uuid.UUID) (trip.Trip, error) {
	s := c.shard(id)
	s.mu.Lock()
	if elem := s.items[id]; elem != nil {
		item := elem.Value.(entry)
		if time.Now().Before(item.expires) {
			s.lru.MoveToFront(elem)
			s.mu.Unlock()
			c.requests.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "hit")))
			return item.value, nil
		}
		c.remove(ctx, s, elem, "expired")
	}
	if f := s.loading[id]; f != nil {
		s.mu.Unlock()
		c.requests.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "shared")))
		select {
		case <-ctx.Done():
			return trip.Trip{}, ctx.Err()
		case <-f.done:
			return f.value, f.err
		}
	}

	f := &flight{done: make(chan struct{})}
	s.loading[id] = f
	s.mu.Unlock()
	c.requests.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "miss")))
	f.value, f.err = c.repo.GetByID(ctx, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(f.done)
	if s.loading[id] == f {
		delete(s.loading, id)
		if f.err == nil {
			if s.lru.Len() >= s.capacity {
				c.remove(ctx, s, s.lru.Back(), "capacity")
			}
			s.items[id] = s.lru.PushFront(entry{value: f.value, expires: time.Now().Add(c.ttl)})
			c.size.Add(ctx, 1)
		}
	}
	return f.value, f.err
}

func (c *Trips) Invalidate(ctx context.Context, id uuid.UUID) {
	s := c.shard(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.loading, id)
	if elem := s.items[id]; elem != nil {
		c.remove(ctx, s, elem, "invalidated")
	}
}

func (c *Trips) remove(ctx context.Context, s *shard, elem *list.Element, reason string) {
	item := s.lru.Remove(elem).(entry)
	delete(s.items, item.value.ID)
	c.size.Add(ctx, -1)
	c.evictions.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
}

func (c *Trips) Run(ctx context.Context) {
	ticker := time.NewTicker(c.ttl)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			for i := range c.shards {
				s := &c.shards[i]
				s.mu.Lock()
				for _, elem := range s.items {
					if !now.Before(elem.Value.(entry).expires) {
						c.remove(ctx, s, elem, "expired")
					}
				}
				s.mu.Unlock()
			}
		}
	}
}
