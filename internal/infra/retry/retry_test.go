package retry

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestBackoff(t *testing.T) {
	p := Policy{MaxAttempts: 5, Initial: 100 * time.Millisecond, Max: 350 * time.Millisecond, Multiplier: 2}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		failed := errors.New("offline")
		var attempts []int64
		err := p.Do(t.Context(), func() error {
			attempts = append(attempts, time.Since(start).Milliseconds())
			return Again(failed, "")
		})
		if !errors.Is(err, failed) || !slices.Equal(attempts, []int64{0, 100, 300, 650, 1000}) {
			t.Fatalf("calls at %v ms, error %v", attempts, err)
		}
	})
	p.Jitter = 0.2
	for _, sample := range []float64{0, 0.25, 0.5, 0.75, 1} {
		got := p.delay(1, sample)
		if got < 160*time.Millisecond || got > 240*time.Millisecond || p.delay(20, sample) > p.Max {
			t.Fatalf("sample %v: %s", sample, got)
		}
	}
	if p.delay(0, 0) == p.delay(0, 1) {
		t.Fatal("jitter has no effect")
	}
}

func TestCancelBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := Policy{MaxAttempts: 3, Initial: time.Hour, Max: time.Hour, Multiplier: 2}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		result := make(chan error, 1)
		go func() { result <- p.Do(ctx, func() error { return Again(errors.New("retry"), "") }) }()
		synctest.Wait()
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) || time.Since(start) != 0 {
			t.Fatalf("cancel: %v after %v", err, time.Since(start))
		}
	})
}
