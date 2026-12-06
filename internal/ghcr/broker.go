package ghcr

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"
)

type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

type ErrorKind string

const (
	KindUpstream  ErrorKind = "upstream"
	KindRateLimit ErrorKind = "rate_limit"
	KindTimeout   ErrorKind = "timeout"
	KindInvalid   ErrorKind = "invalid"
)

type Error struct {
	Kind       ErrorKind
	Status     int
	RetryAfter string
	Err        error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("ghcr token broker: %s: %v", e.Kind, e.Err)
	}
	return fmt.Sprintf("ghcr token broker: %s (status %d)", e.Kind, e.Status)
}

func (e *Error) Unwrap() error { return e.Err }

type entry struct {
	repo  string
	token string
}

type call struct {
	done  chan struct{}
	token string
	err   error
}

type Broker struct {
	client Doer
	ua     string
	max    int
	mu     sync.Mutex
	lru    *list.List
	cache  map[string]*list.Element
	in     map[string]*call
}

func NewBroker(client Doer, userAgent string, maxEntries int) *Broker {
	if maxEntries <= 0 {
		maxEntries = 512
	}
	return &Broker{
		client: client,
		ua:     userAgent,
		max:    maxEntries,
		lru:    list.New(),
		cache:  make(map[string]*list.Element),
		in:     make(map[string]*call),
	}
}

func (b *Broker) Get(ctx context.Context, repo string) (string, error) {
	b.mu.Lock()
	if el := b.cache[repo]; el != nil {
		b.lru.MoveToFront(el)
		tok := el.Value.(*entry).token
		b.mu.Unlock()
		return tok, nil
	}
	if c := b.in[repo]; c != nil {
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-c.done:
			return c.token, c.err
		}
	}
	c := &call{done: make(chan struct{})}
	b.in[repo] = c
	b.mu.Unlock()

	token, err := b.fetch(context.WithoutCancel(ctx), repo)

	b.mu.Lock()
	c.token, c.err = token, err
	delete(b.in, repo)
	if err == nil {
		b.addLocked(repo, token)
	}
	close(c.done)
	b.mu.Unlock()
	return token, err
}

func (b *Broker) Invalidate(repo string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if el := b.cache[repo]; el != nil {
		b.lru.Remove(el)
		delete(b.cache, repo)
	}
}

func (b *Broker) addLocked(repo, token string) {
	if el := b.cache[repo]; el != nil {
		el.Value.(*entry).token = token
		b.lru.MoveToFront(el)
		return
	}
	el := b.lru.PushFront(&entry{repo: repo, token: token})
	b.cache[repo] = el
	for b.lru.Len() > b.max {
		back := b.lru.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*entry)
		delete(b.cache, ent.repo)
		b.lru.Remove(back)
	}
}

func (b *Broker) fetch(ctx context.Context, repo string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	q := url.Values{}
	q.Set("service", "ghcr.io")
	q.Set("scope", "repository:"+repo+":pull")
	endpoint := "https://ghcr.io/token?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", &Error{Kind: KindInvalid, Err: err}
	}
	req.Header.Set("User-Agent", b.ua)
	resp, err := b.client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", &Error{Kind: KindTimeout, Err: err}
		}
		return "", &Error{Kind: KindUpstream, Err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", &Error{Kind: KindRateLimit, Status: resp.StatusCode, RetryAfter: resp.Header.Get("Retry-After")}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &Error{Kind: KindUpstream, Status: resp.StatusCode}
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "", &Error{Kind: KindInvalid, Err: err}
	}
	if body.Token == "" {
		body.Token = body.AccessToken
	}
	if body.Token == "" {
		return "", &Error{Kind: KindInvalid, Err: fmt.Errorf("empty token")}
	}
	return body.Token, nil
}
