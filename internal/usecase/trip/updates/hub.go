package updates

import (
	"sync"

	"github.com/google/uuid"

	"github.com/Chillobass/fork_template/internal/domain/trip"
)

type EndReason int

const (
	Finished EndReason = iota
	Overflow
	Shutdown
)

type Subscription struct {
	points chan trip.Position
	done   chan struct{}
	reason EndReason
}

func (s *Subscription) Points() <-chan trip.Position { return s.points }
func (s *Subscription) Done() <-chan struct{}        { return s.done }

// Reason is available after Done is closed.
func (s *Subscription) Reason() EndReason { return s.reason }

type Hub struct {
	mu     sync.Mutex
	size   int
	closed bool
	trips  map[uuid.UUID]map[*Subscription]struct{}
}

func NewHub(size int) *Hub {
	return &Hub{size: size, trips: make(map[uuid.UUID]map[*Subscription]struct{})}
}

func (h *Hub) subscribe(id uuid.UUID) (*Subscription, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sub := &Subscription{points: make(chan trip.Position, h.size), done: make(chan struct{})}
	if h.closed {
		sub.close(Shutdown)
	} else {
		if h.trips[id] == nil {
			h.trips[id] = make(map[*Subscription]struct{})
		}
		h.trips[id][sub] = struct{}{}
	}
	return sub, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.remove(id, sub, Shutdown)
	}
}

func (h *Hub) deliver(point trip.Position) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.trips[point.TripID] {
		select {
		case sub.points <- point:
		default:
			h.remove(point.TripID, sub, Overflow)
		}
	}
}

func (h *Hub) finish(id uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closeTrip(id, Finished)
}

func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for id := range h.trips {
		h.closeTrip(id, Shutdown)
	}
}

func (h *Hub) closeTrip(id uuid.UUID, reason EndReason) {
	for sub := range h.trips[id] {
		sub.close(reason)
	}
	delete(h.trips, id)
}

func (h *Hub) remove(id uuid.UUID, sub *Subscription, reason EndReason) {
	subs := h.trips[id]
	if _, exists := subs[sub]; !exists {
		return
	}
	sub.close(reason)
	delete(subs, sub)
	if len(subs) == 0 {
		delete(h.trips, id)
	}
}

func (s *Subscription) close(reason EndReason) {
	s.reason = reason
	close(s.done)
	close(s.points)
}
