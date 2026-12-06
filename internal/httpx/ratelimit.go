package httpx

import (
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// IPLimiter is a small per-client token bucket used as a coarse defense
// against unauthenticated request floods. It is intentionally not backed by
// application configuration; token quotas remain the primary admission policy.
const maxIPBuckets = 10000

type IPLimiter struct {
	mu          sync.Mutex
	buckets     map[string]*ipBucket
	rate        float64
	burst       float64
	ttl         time.Duration
	lastCleanup time.Time
	now         func() time.Time
}

type ipBucket struct {
	tokens float64
	last   time.Time
	seen   time.Time
}

func NewIPLimiter(rate, burst float64, ttl time.Duration) *IPLimiter {
	if rate <= 0 {
		rate = 100
	}
	if burst < 1 {
		burst = rate
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	return &IPLimiter{
		buckets: make(map[string]*ipBucket),
		rate:    rate,
		burst:   burst,
		ttl:     ttl,
		now:     time.Now,
	}
}

func (l *IPLimiter) Allow(key string) bool {
	if l == nil {
		return true
	}
	if key == "" {
		key = "unknown"
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cleanupLocked(now)
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= maxIPBuckets {
			return false
		}
		b = &ipBucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
	}
	b.last = now
	b.seen = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (l *IPLimiter) cleanupLocked(now time.Time) {
	if !l.lastCleanup.IsZero() && now.Sub(l.lastCleanup) < time.Minute {
		return
	}
	l.lastCleanup = now
	for key, b := range l.buckets {
		if now.Sub(b.seen) > l.ttl {
			delete(l.buckets, key)
		}
	}
}

// Wrap applies the limiter before next. clientIP derives the rate-limit key;
// deny writes the entry-specific 429 response.
func (l *IPLimiter) Wrap(next http.Handler, deny http.HandlerFunc, clientIP func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := ""
		if clientIP != nil {
			key = clientIP(r)
		}
		if !l.Allow(key) {
			w.Header().Set("Retry-After", "1")
			deny(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// TrustedClientIP returns a client-IP function for middleware wiring.
func TrustedClientIP(trusted func() []netip.Prefix) func(*http.Request) string {
	return func(r *http.Request) string {
		var prefixes []netip.Prefix
		if trusted != nil {
			prefixes = trusted()
		}
		return ClientIP(r, prefixes)
	}
}
