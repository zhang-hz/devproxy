package ghcr

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParsePath(t *testing.T) {
	cases := []struct {
		path     string
		query    string
		token    string
		repo     string
		op       Operation
		ref      string
		upstream string
	}{
		{"/v2/dp-00000000000000000000000000000000/owner/image/manifests/latest", "", "dp-00000000000000000000000000000000", "owner/image", OpManifest, "latest", "/v2/owner/image/manifests/latest"},
		{"/v2/tok/owner/image/blobs/sha256:abc", "x=1", "tok", "owner/image", OpBlob, "sha256:abc", "/v2/owner/image/blobs/sha256:abc"},
		{"/v2/tok/owner/image/tags/list", "n=10", "tok", "owner/image", OpTags, "list", "/v2/owner/image/tags/list"},
		{"/v2/tok/owner/image/referrers/sha256:def", "", "tok", "owner/image", OpReferrers, "sha256:def", "/v2/owner/image/referrers/sha256:def"},
		{"/v2/tok/a/b/c/manifests/main", "", "tok", "a/b/c", OpManifest, "main", "/v2/a/b/c/manifests/main"},
	}
	for _, tc := range cases {
		req, err := ParsePath(tc.path, tc.query)
		if err != nil {
			t.Fatalf("ParsePath(%q): %v", tc.path, err)
		}
		if req.Token != tc.token || req.Repository != tc.repo || req.Operation != tc.op || req.Reference != tc.ref || req.UpstreamPath != tc.upstream || req.RawQuery != tc.query {
			t.Errorf("ParsePath(%q) = %+v", tc.path, req)
		}
	}
}

func TestParsePathErrors(t *testing.T) {
	for _, path := range []string{
		"/v2/",
		"/v2/_catalog",
		"/v2/tok",
		"/v2/tok/repo",
		"/v2/tok/repo/blobs/uploads",
		"/v2/tok/repo/blobs/uploads/uuid",
		"/v2/tok/repo/tags/notlist",
		"/v2/tok/repo/manifests/../token",
		"/v2/tok/repo/manifests/%2e%2e/token",
		"https://ghcr.io/v2/tok/repo/manifests/x",
	} {
		if _, err := ParsePath(path, ""); !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrInvalid) {
			t.Errorf("ParsePath(%q) error = %v", path, err)
		}
	}
	if _, err := ParsePath("/v2/tok/repo/manifests/"+strings.Repeat("x", MaxPathLength), ""); !errors.Is(err, ErrTooLong) {
		t.Errorf("too long path error = %v", err)
	}
}

type fakeDoer struct {
	mu      sync.Mutex
	calls   int
	urls    []string
	status  int
	body    string
	block   chan struct{}
	started chan struct{}
}

func (f *fakeDoer) Do(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls++
	f.urls = append(f.urls, r.URL.String())
	f.mu.Unlock()
	if f.started != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
	}
	if f.block != nil {
		<-f.block
	}
	status := f.status
	if status == 0 {
		status = http.StatusOK
	}
	body := f.body
	if body == "" {
		body = `{"token":"tok"}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestBrokerCacheAndInvalidate(t *testing.T) {
	f := &fakeDoer{}
	b := NewBroker(f, "devproxy/test", 2)
	tok, err := b.Get(context.Background(), "owner/image")
	if err != nil || tok != "tok" {
		t.Fatalf("Get = %q, %v", tok, err)
	}
	if _, err := b.Get(context.Background(), "owner/image"); err != nil {
		t.Fatal(err)
	}
	if f.calls != 1 {
		t.Fatalf("cache miss calls = %d", f.calls)
	}
	if !strings.Contains(f.urls[0], "scope=repository%3Aowner%2Fimage%3Apull") {
		t.Fatalf("token URL = %q", f.urls[0])
	}
	b.Invalidate("owner/image")
	if _, err := b.Get(context.Background(), "owner/image"); err != nil {
		t.Fatal(err)
	}
	if f.calls != 2 {
		t.Fatalf("calls after invalidate = %d", f.calls)
	}
}

func TestBrokerSingleflight(t *testing.T) {
	f := &fakeDoer{block: make(chan struct{}), started: make(chan struct{}, 1)}
	b := NewBroker(f, "devproxy/test", 2)
	var wg sync.WaitGroup
	results := make(chan string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := b.Get(context.Background(), "owner/image")
			if err != nil {
				results <- "error:" + err.Error()
				return
			}
			results <- tok
		}()
	}
	<-f.started
	close(f.block)
	wg.Wait()
	close(results)
	for r := range results {
		if r != "tok" {
			t.Fatalf("result = %q", r)
		}
	}
	if f.calls != 1 {
		t.Fatalf("singleflight calls = %d", f.calls)
	}
}

func TestBrokerLRU(t *testing.T) {
	f := &fakeDoer{}
	b := NewBroker(f, "devproxy/test", 2)
	for _, repo := range []string{"a/1", "b/2", "c/3"} {
		if _, err := b.Get(context.Background(), repo); err != nil {
			t.Fatal(err)
		}
	}
	if f.calls != 3 {
		t.Fatalf("calls = %d", f.calls)
	}
	if _, err := b.Get(context.Background(), "a/1"); err != nil {
		t.Fatal(err)
	}
	if f.calls != 4 {
		t.Fatalf("evicted repo was not refetched, calls = %d", f.calls)
	}
}

func TestBrokerRateLimit(t *testing.T) {
	f := &fakeDoer{status: http.StatusTooManyRequests}
	b := NewBroker(f, "devproxy/test", 2)
	_, err := b.Get(context.Background(), "a/1")
	var be *Error
	if !errors.As(err, &be) || be.Kind != KindRateLimit {
		t.Fatalf("error = %v", err)
	}
}

func TestBrokerAccessToken(t *testing.T) {
	f := &fakeDoer{body: `{"access_token":"alt"}`}
	b := NewBroker(f, "devproxy/test", 2)
	tok, err := b.Get(context.Background(), "a/1")
	if err != nil || tok != "alt" {
		t.Fatalf("Get = %q, %v", tok, err)
	}
}

func TestBrokerLeaderCancelDoesNotPoisonWaiter(t *testing.T) {
	f := &fakeDoer{block: make(chan struct{}), started: make(chan struct{}, 1)}
	b := NewBroker(f, "devproxy/test", 2)
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan error, 1)
	go func() {
		_, err := b.Get(leaderCtx, "owner/image")
		leaderDone <- err
	}()
	<-f.started
	followerDone := make(chan error, 1)
	go func() {
		tok, err := b.Get(context.Background(), "owner/image")
		if err == nil && tok != "tok" {
			err = errors.New("unexpected token")
		}
		followerDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancelLeader()
	close(f.block)
	if err := <-followerDone; err != nil {
		t.Fatalf("follower failed after leader cancellation: %v", err)
	}
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader failed after shared fetch: %v", err)
	}
	if f.calls != 1 {
		t.Fatalf("calls = %d", f.calls)
	}
}

func TestParsePathValidation(t *testing.T) {
	valid := []string{
		"/v2/tok/owner/image/manifests/latest",
		"/v2/tok/owner/image/blobs/sha256:abc",
		"/v2/tok/owner/image/referrers/sha256:abc",
	}
	for _, path := range valid {
		if _, err := ParsePath(path, ""); err != nil {
			t.Errorf("valid path %q rejected: %v", path, err)
		}
	}
	invalid := []string{
		"/v2/tok/Owner/image/manifests/latest",
		"/v2/tok/owner/image:tag/manifests/latest",
		"/v2/tok/owner//image/manifests/latest",
		"/v2/tok/owner/image/manifests/bad%2Ftag",
		"/v2/tok/owner/image/blobs/not-a-digest",
		"/v2/tok/owner/image/referrers/not-a-digest",
	}
	for _, path := range invalid {
		if _, err := ParsePath(path, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid path %q error = %v", path, err)
		}
	}
}
