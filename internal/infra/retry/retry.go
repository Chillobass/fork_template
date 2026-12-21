package retry

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Policy struct {
	MaxAttempts int
	Initial     time.Duration
	Max         time.Duration
	Multiplier  float64
	Jitter      float64
}

type transient struct {
	error
	retryAfter string
	stop       <-chan struct{}
}

func Again(err error, retryAfter string) error {
	return AgainUntil(err, retryAfter, nil)
}

func AgainUntil(err error, retryAfter string, stop <-chan struct{}) error {
	return transient{error: err, retryAfter: retryAfter, stop: stop}
}

func (p Policy) Do(ctx context.Context, call func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := call()
		failure, ok := err.(transient)
		if !ok {
			return err
		}
		if attempt+1 >= p.MaxAttempts {
			return failure.error
		}
		delay, ok := serverDelay(failure.retryAfter)
		if !ok {
			var sample [4]byte
			rand.Read(sample[:])
			delay = p.delay(attempt, float64(binary.BigEndian.Uint32(sample[:]))/math.MaxUint32)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-failure.stop:
			return failure.error
		case <-time.After(delay):
		}
	}
}

func (p Policy) delay(attempt int, random float64) time.Duration {
	base := min(float64(p.Max), float64(p.Initial)*math.Pow(p.Multiplier, float64(attempt)))
	value := base * (1 + p.Jitter*(2*random-1))
	if value >= float64(p.Max) {
		return p.Max
	}
	return time.Duration(value)
}

func serverDelay(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if n, err := strconv.ParseUint(value, 10, 64); err == nil {
		if n > math.MaxInt64/uint64(time.Second) {
			return math.MaxInt64, true
		}
		return time.Duration(n) * time.Second, true
	}
	at, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	return max(0, time.Until(at)), true
}
