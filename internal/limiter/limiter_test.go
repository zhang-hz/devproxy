package limiter

import (
	"testing"
	"time"
)

type fakeClock struct {
	now time.Time
}

func (f *fakeClock) Now() time.Time { return f.now }

func TestQPS(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	l := NewWithClock(time.UTC, clock)
	limits := Limits{QPS: 1}
	h := [32]byte{1}
	lease, d := l.Admit(h, limits, 0)
	if lease == nil || !d.Allowed {
		t.Fatalf("first request denied: %+v", d)
	}
	lease.Release()
	if lease, d := l.Admit(h, limits, 0); lease != nil || d.Reason != ReasonQPS {
		t.Fatalf("second request not QPS-denied: %+v", d)
	}
	clock.now = clock.now.Add(time.Second)
	lease, d = l.Admit(h, limits, 0)
	if lease == nil || !d.Allowed {
		t.Fatalf("refilled request denied: %+v", d)
	}
	lease.Release()
}

func TestDailyRequests(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	clock := &fakeClock{now: time.Date(2026, 1, 1, 10, 0, 0, 0, loc)}
	l := NewWithClock(loc, clock)
	limits := Limits{DailyRequests: 1}
	h := [32]byte{2}
	lease, d := l.Admit(h, limits, 0)
	if lease == nil {
		t.Fatal("first request denied")
	}
	lease.Release()
	if lease, d := l.Admit(h, limits, 0); lease != nil || d.Reason != ReasonDailyRequests {
		t.Fatalf("daily request not denied: %+v", d)
	}
	clock.now = clock.now.Add(24 * time.Hour)
	lease, d = l.Admit(h, limits, 0)
	if lease == nil {
		t.Fatalf("request after day reset denied: %+v", d)
	}
	lease.Release()
}

func TestDailyBytes(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}
	l := NewWithClock(time.UTC, clock)
	limits := Limits{DailyBytes: 10}
	h := [32]byte{3}
	lease, _ := l.Admit(h, limits, 0)
	if lease == nil {
		t.Fatal("request denied")
	}
	if lease.AllowContentLength(11) {
		t.Fatal("oversized content length allowed")
	}
	lease.AddBytes(10)
	lease.Release()
	if lease, d := l.Admit(h, limits, 0); lease != nil || d.Reason != ReasonDailyBytes {
		t.Fatalf("daily bytes not denied: %+v", d)
	}
	clock.now = clock.now.Add(24 * time.Hour)
	lease, _ = l.Admit(h, limits, 0)
	if lease == nil {
		t.Fatal("request after day reset denied")
	}
	lease.Release()
}

func TestConcurrency(t *testing.T) {
	l := New(time.UTC)
	limits := Limits{MaxConcurrency: 1}
	h := [32]byte{4}
	lease, d := l.Admit(h, limits, 0)
	if lease == nil {
		t.Fatalf("first request denied: %+v", d)
	}
	if lease, d := l.Admit(h, limits, 0); lease != nil || d.Reason != ReasonConcurrency {
		t.Fatalf("concurrency not denied: %+v", d)
	}
	lease.Release()
	lease.Release()
	lease2, d := l.Admit(h, limits, 0)
	if lease2 == nil {
		t.Fatalf("request after release denied: %+v", d)
	}
	lease2.Release()
}

func TestGlobalConcurrency(t *testing.T) {
	l := New(time.UTC)
	lease, d := l.Admit([32]byte{5}, Limits{}, 1)
	if lease == nil {
		t.Fatalf("first request denied: %+v", d)
	}
	if lease2, d := l.Admit([32]byte{6}, Limits{}, 1); lease2 != nil || d.Reason != ReasonConcurrency {
		t.Fatalf("global concurrency not denied: %+v", d)
	}
	lease.Release()
	lease2, _ := l.Admit([32]byte{6}, Limits{}, 1)
	if lease2 == nil {
		t.Fatal("request after global release denied")
	}
	lease2.Release()
}

func TestRetryAfterDaily(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	clock := &fakeClock{now: time.Date(2026, 1, 1, 23, 30, 0, 0, loc)}
	l := NewWithClock(loc, clock)
	lease, _ := l.Admit([32]byte{7}, Limits{DailyRequests: 1}, 0)
	if lease == nil {
		t.Fatal("request denied")
	}
	if d := lease.RetryAfterDaily(); d != 30*time.Minute {
		t.Fatalf("RetryAfterDaily() = %v, want 30m", d)
	}
	lease.Release()
}
