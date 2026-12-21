package push

import (
	"sync"
	"time"
)

type bucket struct {
	mu      sync.Mutex
	tokens  float64
	burst   float64
	rps     float64
	updated time.Time
}

func newBucket(rps, burst int) *bucket {
	return &bucket{tokens: float64(burst), burst: float64(burst), rps: float64(rps), updated: time.Now()}
}

func (b *bucket) allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.tokens = min(b.burst, b.tokens+now.Sub(b.updated).Seconds()*b.rps)
	b.updated = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
