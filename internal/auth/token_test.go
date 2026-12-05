package auth

import (
	"testing"
	"time"

	"devproxy/internal/limiter"
)

func TestTokenAndIndex(t *testing.T) {
	limits := limiter.Limits{QPS: 1}
	tok := NewToken("main", "dp-00000000000000000000000000000000", true, time.Time{}, limits)
	if tok.Sum != HashSecret("dp-00000000000000000000000000000000") {
		t.Fatal("hash mismatch")
	}
	idx := NewIndex()
	if err := idx.Add(tok); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add(tok); err == nil {
		t.Fatal("duplicate token accepted")
	}
	got, ok := idx.Lookup("dp-00000000000000000000000000000000")
	if !ok || got.Name != "main" {
		t.Fatal("lookup failed")
	}
	if _, ok := idx.Lookup("wrong"); ok {
		t.Fatal("wrong token found")
	}
	if idx.Len() != 1 {
		t.Fatalf("Len() = %d", idx.Len())
	}
}

func TestTokenActive(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if !(&Token{Enabled: true}).Active(now) {
		t.Error("non-expiring token inactive")
	}
	if (&Token{Enabled: false}).Active(now) {
		t.Error("disabled token active")
	}
	if (&Token{Enabled: true, ExpiresAt: now.Add(-time.Second)}).Active(now) {
		t.Error("expired token active")
	}
	if !(&Token{Enabled: true, ExpiresAt: now.Add(time.Second)}).Active(now) {
		t.Error("future token inactive")
	}
}
