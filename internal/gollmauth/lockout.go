package gollmauth

import (
	"sync"
	"time"
)

// Login lockout, mirroring the original's brute-force throttle in
// server/src/routes/auth.ts: 5 failures lock the bucket for 15
// minutes, the bucket map is bounded, and the key is the normalized
// email. gollm-api adds the client IP to the key, so one attacker
// cannot lock the owner out from everywhere, and the owner mistyping
// from home does not share a bucket with the internet.
const (
	MaxLoginAttempts = 5
	LoginLockout     = 15 * time.Minute
	maxTrackedKeys   = 10_000
)

type attemptBucket struct {
	count       int
	lockedUntil time.Time
}

// Limiter is the in-memory login throttle. A single-admin VPS tool
// does not need a distributed store; a restart clearing the buckets
// is acceptable and matches the original.
type Limiter struct {
	mu      sync.Mutex
	buckets map[string]*attemptBucket
	now     func() time.Time
}

func NewLimiter() *Limiter {
	return &Limiter{buckets: map[string]*attemptBucket{}, now: time.Now}
}

func limiterKey(email, ip string) string {
	return NormalizeEmail(email) + "|" + ip
}

// LockedFor reports how long the bucket stays locked (0 = not locked).
func (l *Limiter) LockedFor(email, ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[limiterKey(email, ip)]
	if b == nil {
		return 0
	}
	if remaining := b.lockedUntil.Sub(l.now()); remaining > 0 {
		return remaining
	}
	return 0
}

// RecordFailure counts one failed attempt and engages the lockout at
// MaxLoginAttempts, resetting the counter like the original.
func (l *Limiter) RecordFailure(email, ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := limiterKey(email, ip)
	b := l.buckets[key]
	if b == nil {
		b = &attemptBucket{}
		l.buckets[key] = b
	}
	b.count++
	if b.count >= MaxLoginAttempts {
		b.lockedUntil = l.now().Add(LoginLockout)
		b.count = 0
	}
	if len(l.buckets) > maxTrackedKeys {
		now := l.now()
		for tracked, state := range l.buckets {
			if tracked != key && !state.lockedUntil.After(now) {
				delete(l.buckets, tracked)
			}
		}
	}
}

// Clear forgets a bucket after a successful login.
func (l *Limiter) Clear(email, ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, limiterKey(email, ip))
}
