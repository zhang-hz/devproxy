package auth

import (
	"crypto/sha256"
	"fmt"
	"time"

	"devproxy/internal/limiter"
)

// Token is the runtime form of a configured access token. The secret itself is
// never retained; only its SHA-256 is used as the index key.
type Token struct {
	Name      string
	Sum       [sha256.Size]byte
	Enabled   bool
	ExpiresAt time.Time
	Limits    limiter.Limits
}

func NewToken(name, secret string, enabled bool, expiresAt time.Time, limits limiter.Limits) *Token {
	return &Token{
		Name:      name,
		Sum:       HashSecret(secret),
		Enabled:   enabled,
		ExpiresAt: expiresAt,
		Limits:    limits,
	}
}

func HashSecret(secret string) [sha256.Size]byte {
	return sha256.Sum256([]byte(secret))
}

func (t *Token) Active(now time.Time) bool {
	if t == nil || !t.Enabled {
		return false
	}
	if t.ExpiresAt.IsZero() {
		return true
	}
	return now.Before(t.ExpiresAt)
}

type Index struct {
	byHash map[[sha256.Size]byte]*Token
}

func NewIndex() *Index {
	return &Index{byHash: make(map[[sha256.Size]byte]*Token)}
}

func (i *Index) Add(t *Token) error {
	if t == nil {
		return fmt.Errorf("token is nil")
	}
	if _, exists := i.byHash[t.Sum]; exists {
		return fmt.Errorf("duplicate token hash")
	}
	i.byHash[t.Sum] = t
	return nil
}

func (i *Index) Lookup(secret string) (*Token, bool) {
	if i == nil {
		return nil, false
	}
	t, ok := i.byHash[HashSecret(secret)]
	return t, ok
}

func (i *Index) Len() int {
	if i == nil {
		return 0
	}
	return len(i.byHash)
}
