package hindsightview

import (
	"sync"
	"time"
)

// rateLimiter is a per-server token bucket for /api/recall so interactive
// semantic recall testing cannot drive unbounded model calls.
type rateLimiter struct {
	mu      sync.Mutex
	burst   float64
	perSec  float64
	now     func() time.Time
	buckets map[string]*tokenBucket
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(rpm int, burst int, now func() time.Time) *rateLimiter {
	if rpm <= 0 {
		rpm = 10
	}
	if burst <= 0 {
		burst = 5
	}
	if now == nil {
		now = time.Now
	}
	return &rateLimiter{
		burst:   float64(burst),
		perSec:  float64(rpm) / 60.0,
		now:     now,
		buckets: map[string]*tokenBucket{},
	}
}

// Allow consumes one token for server if available. When denied, it returns
// the duration until the next token is ready.
func (l *rateLimiter) Allow(server string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[server]
	if !ok {
		b = &tokenBucket{tokens: l.burst, last: now}
		l.buckets[server] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens = min(l.burst, b.tokens+elapsed*l.perSec)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens -= 1
		return true, 0
	}
	waitSec := (1 - b.tokens) / l.perSec
	wait := time.Duration(waitSec*float64(time.Second)) + time.Second
	return false, wait
}
