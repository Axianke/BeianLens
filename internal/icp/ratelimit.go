package icp

import (
	"context"
	"sync"
	"time"
)

// Limiter is a token bucket that paces outbound requests:
// max requests per duration window (default 5 per 1s), with an initial burst of max.
type Limiter struct {
	mu     sync.Mutex
	max    float64
	rate   float64 // tokens per second
	tokens float64
	last   time.Time
}

func NewLimiter(max int, duration time.Duration) *Limiter {
	if max < 1 {
		max = 1
	}
	if duration <= 0 {
		duration = time.Second
	}
	return &Limiter{
		max:    float64(max),
		rate:   float64(max) / duration.Seconds(),
		tokens: float64(max),
		last:   time.Now(),
	}
}

// Take blocks until a token is available or ctx is cancelled.
func (l *Limiter) Take(ctx context.Context) error {
	if l == nil {
		return nil
	}
	for {
		l.mu.Lock()
		now := time.Now()
		elapsed := now.Sub(l.last).Seconds()
		if elapsed > 0 {
			l.tokens += elapsed * l.rate
			if l.tokens > l.max {
				l.tokens = l.max
			}
			l.last = now
		}
		if l.tokens >= 1 {
			l.tokens -= 1
			l.mu.Unlock()
			return nil
		}
		wait := time.Duration((1 - l.tokens) / l.rate * float64(time.Second))
		l.mu.Unlock()
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
