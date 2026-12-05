package limiter

import (
	"sync"
	"time"
)

type Limits struct {
	QPS            int
	DailyRequests  int64
	DailyBytes     int64
	MaxConcurrency int
}

type Reason string

const (
	ReasonConcurrency   Reason = "concurrency"
	ReasonQPS           Reason = "qps"
	ReasonDailyRequests Reason = "daily_requests"
	ReasonDailyBytes    Reason = "daily_bytes"
)

type Decision struct {
	Allowed    bool
	Reason     Reason
	RetryAfter time.Duration
}

type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

type Limiter struct {
	mu           sync.Mutex
	clock        Clock
	loc          *time.Location
	tokens       map[[32]byte]*tokenState
	globalActive int
}

type tokenState struct {
	day       string
	requests  int64
	bytes     int64
	active    int
	qpsTokens float64
	qpsLast   time.Time
}

func New(loc *time.Location) *Limiter {
	return NewWithClock(loc, realClock{})
}

func NewWithClock(loc *time.Location, clock Clock) *Limiter {
	if loc == nil {
		loc = time.UTC
	}
	if clock == nil {
		clock = realClock{}
	}
	return &Limiter{
		clock:  clock,
		loc:    loc,
		tokens: make(map[[32]byte]*tokenState),
	}
}

// Admit checks global/token concurrency, QPS and daily quotas in that order.
// It returns a Lease on success. A nil Lease is returned on denial.
func (l *Limiter) Admit(hash [32]byte, limits Limits, globalMax int) (*Lease, Decision) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.clock.Now()
	st := l.stateLocked(hash)
	l.resetDayLocked(st, now)

	if globalMax > 0 && l.globalActive >= globalMax {
		return nil, Decision{Reason: ReasonConcurrency, RetryAfter: time.Second}
	}
	if limits.MaxConcurrency > 0 && st.active >= limits.MaxConcurrency {
		return nil, Decision{Reason: ReasonConcurrency, RetryAfter: time.Second}
	}

	var qpsAfter float64
	if limits.QPS > 0 {
		burst := float64(limits.QPS)
		if burst < 1 {
			burst = 1
		}
		var available float64
		if st.qpsLast.IsZero() {
			available = burst
		} else {
			elapsed := now.Sub(st.qpsLast).Seconds()
			if elapsed < 0 {
				elapsed = 0
			}
			available = st.qpsTokens + elapsed*float64(limits.QPS)
			if available > burst {
				available = burst
			}
		}
		if available < 1 {
			return nil, Decision{Reason: ReasonQPS, RetryAfter: time.Second}
		}
		qpsAfter = available - 1
	}

	if limits.DailyRequests > 0 && st.requests >= limits.DailyRequests {
		return nil, Decision{Reason: ReasonDailyRequests, RetryAfter: l.untilNextDay(now)}
	}
	if limits.DailyBytes > 0 && st.bytes >= limits.DailyBytes {
		return nil, Decision{Reason: ReasonDailyBytes, RetryAfter: l.untilNextDay(now)}
	}

	if limits.QPS > 0 {
		st.qpsTokens = qpsAfter
		st.qpsLast = now
	}
	st.active++
	st.requests++
	l.globalActive++
	return &Lease{l: l, hash: hash, limits: limits}, Decision{Allowed: true}
}

func (l *Limiter) stateLocked(hash [32]byte) *tokenState {
	st := l.tokens[hash]
	if st == nil {
		st = &tokenState{}
		l.tokens[hash] = st
	}
	return st
}

func (l *Limiter) resetDayLocked(st *tokenState, now time.Time) {
	day := now.In(l.loc).Format("2006-01-02")
	if st.day != day {
		st.day = day
		st.requests = 0
		st.bytes = 0
	}
}

func (l *Limiter) untilNextDay(now time.Time) time.Duration {
	local := now.In(l.loc)
	next := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, l.loc)
	d := next.Sub(now)
	if d <= 0 {
		return time.Second
	}
	return d
}

type Lease struct {
	l        *Limiter
	hash     [32]byte
	limits   Limits
	released bool
}

// Release releases the concurrency slots. It is idempotent.
func (l *Lease) Release() {
	if l == nil || l.l == nil {
		return
	}
	l.l.mu.Lock()
	defer l.l.mu.Unlock()
	if l.released {
		return
	}
	l.released = true
	if st := l.l.tokens[l.hash]; st != nil && st.active > 0 {
		st.active--
	}
	if l.l.globalActive > 0 {
		l.l.globalActive--
	}
}

func (l *Lease) AddBytes(n int64) {
	if l == nil || l.l == nil || n <= 0 {
		return
	}
	l.l.mu.Lock()
	defer l.l.mu.Unlock()
	st := l.l.stateLocked(l.hash)
	l.l.resetDayLocked(st, l.l.clock.Now())
	st.bytes += n
}

// AllowContentLength reports whether a GET body of n bytes fits in the
// remaining daily byte budget. It does not reserve the bytes; concurrent
// requests can still overshoot slightly.
func (l *Lease) AllowContentLength(n int64) bool {
	if l == nil || l.l == nil || n < 0 || l.limits.DailyBytes <= 0 {
		return true
	}
	l.l.mu.Lock()
	defer l.l.mu.Unlock()
	st := l.l.stateLocked(l.hash)
	l.l.resetDayLocked(st, l.l.clock.Now())
	return st.bytes+n <= l.limits.DailyBytes
}

// RetryAfterDaily returns the duration until the next local quota day. It is
// used when a Content-Length precheck rejects a request before streaming.
func (l *Lease) RetryAfterDaily() time.Duration {
	if l == nil || l.l == nil {
		return time.Minute
	}
	return l.l.untilNextDay(l.l.clock.Now())
}

// SetLocation changes the day-boundary timezone for future checks while
// retaining counters. Existing day keys are lazily reset on next use.
func (l *Limiter) SetLocation(loc *time.Location) {
	if l == nil {
		return
	}
	if loc == nil {
		loc = time.UTC
	}
	l.mu.Lock()
	l.loc = loc
	l.mu.Unlock()
}
