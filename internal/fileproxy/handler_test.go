package fileproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"devproxy/internal/config"
	"devproxy/internal/ghcdn"
	"devproxy/internal/limiter"
	"devproxy/internal/netguard"
)

const tokenSecret = "dp-00000000000000000000000000000000"

type testProvider struct{ snap *config.Snapshot }

func (p testProvider) Snapshot() *config.Snapshot { return p.snap }

type fakeDoer struct {
	req  *http.Request
	resp *http.Response
	err  error
}

func (f *fakeDoer) Do(r *http.Request) (*http.Response, error) {
	f.req = r
	if f.err != nil {
		return nil, f.err
	}
	return f.resp, nil
}

func loadSnapshot(t *testing.T, extra string) *config.Snapshot {
	t.Helper()
	cfg := `
file_listen = "127.0.0.1:18080"
registry_listen = "127.0.0.1:18081"
registry_public_url = "https://ghcr.example.com"

[[tokens]]
name = "main"
secret = "` + tokenSecret + `"
` + extra + `
[[rules]]
name = "raw"
host = "raw.githubusercontent.com"
path = "/**"
`
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return loaded.Snapshot
}

func newHandler(t *testing.T, snap *config.Snapshot, doer *fakeDoer) (*Handler, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	return New(testProvider{snap: snap}, limiter.New(time.UTC), doer, nil, log, "test"), &buf
}

func request(method, target, query string) *http.Request {
	return &http.Request{
		Method:     method,
		URL:        &url.URL{Path: target, RawQuery: query},
		Header:     http.Header{},
		RemoteAddr: "127.0.0.1:1234",
	}
}

func response(status int, body string, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{
		StatusCode:    status,
		Header:        header,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func TestHealthAndRoutes(t *testing.T) {
	snap := loadSnapshot(t, "")
	h, _ := newHandler(t, snap, &fakeDoer{})
	for _, tc := range []struct {
		method string
		path   string
		status int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodGet, "/robots.txt", http.StatusOK},
		{http.MethodGet, "/v2/", http.StatusNotFound},
		{http.MethodPost, "/" + tokenSecret + "/https://raw.githubusercontent.com/o/r/main/a", http.StatusMethodNotAllowed},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(tc.method, tc.path, ""))
		if rec.Code != tc.status {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
	}
}

func TestAuthRuleAndTargets(t *testing.T) {
	snap := loadSnapshot(t, "")
	h, _ := newHandler(t, snap, &fakeDoer{})
	for _, tc := range []struct {
		name   string
		path   string
		status int
	}{
		{"invalid token", "/bad/https://raw.githubusercontent.com/o/r/main/a", http.StatusUnauthorized},
		{"rule denied", "/" + tokenSecret + "/https://example.com/a", http.StatusForbidden},
		{"ghcr blocked", "/" + tokenSecret + "/https://ghcr.io/v2/", http.StatusForbidden},
		{"loopback not in rules", "/" + tokenSecret + "/https://127.0.0.1/", http.StatusForbidden},
		{"missing url", "/" + tokenSecret + "/", http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, tc.path, ""))
		if rec.Code != tc.status {
			t.Errorf("%s = %d, want %d (body %q)", tc.name, rec.Code, tc.status, rec.Body.String())
		}
	}
}

func TestProxySuccess(t *testing.T) {
	snap := loadSnapshot(t, "")
	header := http.Header{}
	header.Set("Content-Type", "text/plain")
	header.Set("Set-Cookie", "a=b")
	header.Set("Strict-Transport-Security", "max-age=1")
	header.Set("WWW-Authenticate", "Basic")
	doer := &fakeDoer{resp: response(http.StatusOK, "hello", header)}
	h, logs := newHandler(t, snap, doer)
	req := request(http.MethodGet, "/"+tokenSecret+"/https://raw.githubusercontent.com/o/r/main/a", "x=1")
	req.Header.Set("Range", "bytes=0-1")
	req.Header.Set("Cookie", "client=1")
	req.Header.Set("Authorization", "Bearer client")
	req.Header.Set("Referer", "https://secret.example/")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello" {
		t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("WWW-Authenticate") != "" || rec.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("unsafe response headers passed")
	}
	if rec.Header().Get("Content-Security-Policy") != "sandbox" || rec.Header().Get("X-Request-Id") == "" {
		t.Fatal("security headers missing")
	}
	if doer.req == nil {
		t.Fatal("upstream request missing")
	}
	if got := doer.req.Header.Get("Range"); got != "bytes=0-1" {
		t.Errorf("Range = %q", got)
	}
	if got := doer.req.Header.Get("Accept-Encoding"); got != "identity" {
		t.Errorf("Accept-Encoding = %q", got)
	}
	if doer.req.Header.Get("Cookie") != "" || doer.req.Header.Get("Authorization") != "" || doer.req.Header.Get("Referer") != "" {
		t.Error("client credentials forwarded")
	}
	if strings.Contains(logs.String(), tokenSecret) || strings.Contains(logs.String(), "x=1") {
		t.Fatalf("log leaked token/query: %s", logs.String())
	}
}

func TestHead(t *testing.T) {
	snap := loadSnapshot(t, "")
	h, _ := newHandler(t, snap, &fakeDoer{resp: response(http.StatusOK, "body", http.Header{"Content-Type": {"text/plain"}})})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodHead, "/"+tokenSecret+"/https://raw.githubusercontent.com/o/r/main/a", ""))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD = %d %q", rec.Code, rec.Body.String())
	}
}

func TestQuotaContentLength(t *testing.T) {
	snap := loadSnapshot(t, "daily_bytes = 1")
	doer := &fakeDoer{resp: response(http.StatusOK, "hello", nil)}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/https://raw.githubusercontent.com/o/r/main/a", ""))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("quota status = %d, body %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("Retry-After missing")
	}
	if doer.req == nil {
		t.Fatal("precheck should have made upstream request")
	}
}

func TestUpstreamErrors(t *testing.T) {
	snap := loadSnapshot(t, "")
	for _, tc := range []struct {
		err    error
		status int
	}{
		{errors.New("network"), http.StatusBadGateway},
		{fmt.Errorf("%w: 127.0.0.1", netguard.ErrBlockedAddress), http.StatusForbidden},
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
	} {
		h, _ := newHandler(t, snap, &fakeDoer{err: tc.err})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/https://raw.githubusercontent.com/o/r/main/a", ""))
		if rec.Code != tc.status {
			t.Errorf("error %v => %d, want %d", tc.err, rec.Code, tc.status)
		}
	}
}

func TestOpenModeAndRangeAnd304(t *testing.T) {
	// Open bypasses rules for a non-GitHub host; ghcr is still a hard block.
	snap := loadSnapshot(t, "")
	snap.Open = true
	doer := &fakeDoer{resp: response(http.StatusOK, "open", nil)}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/https://example.com/", ""))
	if rec.Code != http.StatusOK || rec.Body.String() != "open" {
		t.Fatalf("open mode = %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/https://ghcr.io/v2/", ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("open mode ghcr = %d", rec.Code)
	}

	// Range is forwarded and 206 headers are preserved.
	header := http.Header{}
	header.Set("Content-Range", "bytes 0-2/10")
	doer = &fakeDoer{resp: response(http.StatusPartialContent, "abc", header)}
	h, _ = newHandler(t, snap, doer)
	req := request(http.MethodGet, "/"+tokenSecret+"/https://example.com/x", "")
	req.Header.Set("Range", "bytes=0-2")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "abc" || rec.Header().Get("Content-Range") != "bytes 0-2/10" {
		t.Fatalf("range = %d %q %q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Range"))
	}
	if got := doer.req.Header.Get("Range"); got != "bytes=0-2" {
		t.Fatalf("upstream Range = %q", got)
	}

	// 304 has no body and preserves the validator.
	header = http.Header{}
	header.Set("ETag", `"x"`)
	doer = &fakeDoer{resp: response(http.StatusNotModified, "ignored", header)}
	h, _ = newHandler(t, snap, doer)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/https://example.com/x", ""))
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("ETag") != `"x"` {
		t.Fatalf("304 = %d body=%q etag=%q", rec.Code, rec.Body.String(), rec.Header().Get("ETag"))
	}
}

func TestUpstreamStatusAnd416(t *testing.T) {
	snap := loadSnapshot(t, "")
	for _, tc := range []struct {
		status int
		header http.Header
	}{
		{http.StatusUnauthorized, http.Header{"WWW-Authenticate": {"Basic"}}},
		{http.StatusForbidden, http.Header{"Set-Cookie": {"a=b"}, "Alt-Svc": {`h3=":443"`}}},
		{http.StatusRequestedRangeNotSatisfiable, http.Header{"Content-Range": {"bytes */10"}}},
	} {
		doer := &fakeDoer{resp: response(tc.status, "upstream", tc.header)}
		h, _ := newHandler(t, snap, doer)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/https://raw.githubusercontent.com/o/r/main/a", ""))
		if rec.Code != tc.status || rec.Body.String() != "upstream" {
			t.Errorf("status %d => %d %q", tc.status, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("WWW-Authenticate") != "" || rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("Alt-Svc") != "" {
			t.Errorf("status %d leaked unsafe header", tc.status)
		}
	}
}

func TestClientAbortLogs499(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &fakeDoer{err: context.Canceled}
	h, logs := newHandler(t, snap, doer)
	req := request(http.MethodGet, "/"+tokenSecret+"/https://raw.githubusercontent.com/o/r/main/a", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(logs.String(), `"status":499`) {
		t.Fatalf("499 not logged: %s", logs.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("abort wrote body: %q", rec.Body.String())
	}
}

func TestUnknownLengthQuotaStopsStream(t *testing.T) {
	snap := loadSnapshot(t, "daily_bytes = 5")
	doer := &fakeDoer{resp: &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": {"application/octet-stream"}},
		Body:          io.NopCloser(strings.NewReader("0123456789")),
		ContentLength: -1,
	}}
	h, logs := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/https://raw.githubusercontent.com/o/r/main/a", ""))
	if rec.Code != http.StatusOK || rec.Body.Len() != 5 {
		t.Fatalf("unknown length quota = %d %q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), `"error":"limit_daily_bytes"`) {
		t.Fatalf("quota error not logged: %s", logs.String())
	}
}

type fakeGHResolver struct {
	calls       int
	owner, repo string
	selector    string
	result      string
	err         error
}

func (f *fakeGHResolver) Resolve(_ context.Context, owner, repo, selector string) (string, error) {
	f.calls++
	f.owner, f.repo, f.selector = owner, repo, selector
	if f.err != nil {
		return "", f.err
	}
	return f.result, nil
}

func newGHHandler(t *testing.T, snap *config.Snapshot, doer *fakeDoer, resolver GHResolver) *Handler {
	t.Helper()
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	return New(testProvider{snap: snap}, limiter.New(time.UTC), doer, resolver, log, "test")
}

func TestGHRouteResolution(t *testing.T) {
	snap := loadSnapshot(t, "")
	caseData := []struct {
		path     string
		selector string
		ref      string
		rawPath  string
	}{
		{"/" + tokenSecret + "/gh/repo/jquery/jquery@3.6.4/dist/jquery.min.js", "3.6.4", "v3.6.4", "/jquery/jquery/v3.6.4/dist/jquery.min.js"},
		{"/" + tokenSecret + "/gh/repo/jquery/jquery@latest/dist/jquery.min.js", "latest", "4.1.0", "/jquery/jquery/4.1.0/dist/jquery.min.js"},
		{"/" + tokenSecret + "/gh/repo/jquery/jquery/dist/jquery.min.js", "", "4.1.0", "/jquery/jquery/4.1.0/dist/jquery.min.js"},
		{"/" + tokenSecret + "/gh/repo/jquery/jquery@3.6/dist/jquery.min.js", "3.6", "3.6.4", "/jquery/jquery/3.6.4/dist/jquery.min.js"},
	}
	for _, tc := range caseData {
		resolver := &fakeGHResolver{result: tc.ref}
		doer := &fakeDoer{resp: response(http.StatusOK, "jquery", nil)}
		h := newGHHandler(t, snap, doer, resolver)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, tc.path, "x=1"))
		if rec.Code != http.StatusOK || rec.Body.String() != "jquery" {
			t.Fatalf("%s => %d %q", tc.path, rec.Code, rec.Body.String())
		}
		if resolver.calls != 1 || resolver.owner != "jquery" || resolver.repo != "jquery" || resolver.selector != tc.selector {
			t.Fatalf("resolver calls=%d owner=%q repo=%q selector=%q", resolver.calls, resolver.owner, resolver.repo, resolver.selector)
		}
		if doer.req == nil || doer.req.URL.Host != "raw.githubusercontent.com" || doer.req.URL.Path != tc.rawPath {
			t.Fatalf("upstream = %v", doer.req)
		}
		if doer.req.URL.RawQuery != "x=1" {
			t.Fatalf("query = %q", doer.req.URL.RawQuery)
		}
	}
}

func TestGHRouteRuleAndErrors(t *testing.T) {
	doer := &fakeDoer{resp: response(http.StatusOK, "ok", nil)}
	resolver := &fakeGHResolver{result: "4.1.0"}
	noRules := loadSnapshot(t, "")
	noRules.Rules = nil
	h := newGHHandler(t, noRules, doer, resolver)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/gh/repo/jquery/jquery@latest/dist/jquery.min.js", ""))
	if rec.Code != http.StatusForbidden || resolver.calls != 0 {
		t.Fatalf("no raw rule = %d resolver calls=%d", rec.Code, resolver.calls)
	}

	for _, tc := range []struct {
		err    error
		status int
	}{
		{ghcdn.ErrNotFound, http.StatusNotFound},
		{ghcdn.ErrRateLimit, http.StatusTooManyRequests},
		{ghcdn.ErrUpstream, http.StatusBadGateway},
	} {
		resolver := &fakeGHResolver{err: tc.err}
		h := newGHHandler(t, loadSnapshot(t, ""), doer, resolver)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/gh/repo/jquery/jquery@latest/dist/jquery.min.js", ""))
		if rec.Code != tc.status {
			t.Errorf("resolver error %v => %d, want %d", tc.err, rec.Code, tc.status)
		}
		if tc.status == http.StatusTooManyRequests && rec.Header().Get("Retry-After") == "" {
			t.Error("rate limit missing Retry-After")
		}
	}

	h = newGHHandler(t, loadSnapshot(t, ""), doer, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/gh/repo/jquery/jquery@latest/dist/jquery.min.js", ""))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil resolver = %d", rec.Code)
	}

	for _, path := range []string{
		"/" + tokenSecret + "/gh/repo/jquery",
		"/" + tokenSecret + "/gh/repo/jquery/jquery@/dist/x.js",
		"/" + tokenSecret + "/gh/repo/jquery/jquery@../x.js",
	} {
		h := newGHHandler(t, loadSnapshot(t, ""), doer, &fakeGHResolver{result: "1.0.0"})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, path, ""))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s => %d, want 400", path, rec.Code)
		}
	}
}

func TestInvalidGHRoute(t *testing.T) {
	h := newGHHandler(t, loadSnapshot(t, ""), &fakeDoer{}, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/gh/jquery/jquery@3.6.4/dist/x.js", "a=1"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid gh route = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("invalid gh route redirects to %q", got)
	}
}

func TestReleaseRoute(t *testing.T) {
	extra := `
[[rules]]
name = "cli releases"
host = "github.com"
path = "/cli/cli/releases/**"
`
	snap := loadSnapshot(t, extra)
	cases := []struct {
		path string
		want string
	}{
		{"/" + tokenSecret + "/gh/rel/cli/cli@latest/gh_2.108.0_linux_amd64.tar.gz", "https://github.com/cli/cli/releases/latest/download/gh_2.108.0_linux_amd64.tar.gz"},
		{"/" + tokenSecret + "/gh/rel/cli/cli@v2.108.0/gh_2.108.0_linux_amd64.tar.gz", "https://github.com/cli/cli/releases/download/v2.108.0/gh_2.108.0_linux_amd64.tar.gz"},
		{"/" + tokenSecret + "/gh/rel/cli/cli/gh_2.108.0_linux_amd64.tar.gz", "https://github.com/cli/cli/releases/latest/download/gh_2.108.0_linux_amd64.tar.gz"},
	}
	for _, tc := range cases {
		doer := &fakeDoer{resp: response(http.StatusOK, "asset", nil)}
		h := newGHHandler(t, snap, doer, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, tc.path, "x=1"))
		if rec.Code != http.StatusOK || rec.Body.String() != "asset" {
			t.Fatalf("%s => %d %q", tc.path, rec.Code, rec.Body.String())
		}
		if doer.req == nil || doer.req.URL.String() != tc.want+"?x=1" {
			t.Fatalf("%s upstream = %v", tc.path, doer.req.URL)
		}
	}
}

func TestReleaseRouteRulesAndErrors(t *testing.T) {
	doer := &fakeDoer{resp: response(http.StatusOK, "asset", nil)}
	noRules := loadSnapshot(t, "")
	noRules.Rules = nil
	h := newGHHandler(t, noRules, doer, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/gh/rel/cli/cli@latest/a.tar.gz", ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("release without github rule = %d", rec.Code)
	}
	for _, path := range []string{
		"/" + tokenSecret + "/gh/rel/cli/cli@latest",
		"/" + tokenSecret + "/gh/rel/cli/cli@latest/",
		"/" + tokenSecret + "/gh/rel/cli/cli@../a.tar.gz",
		"/" + tokenSecret + "/gh/rel/cli/cli@bad ref/a.tar.gz",
	} {
		h := newGHHandler(t, loadSnapshot(t, ""), doer, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, path, ""))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s => %d, want 400", path, rec.Code)
		}
	}
	h = newGHHandler(t, loadSnapshot(t, ""), doer, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/"+tokenSecret+"/gh/unknown/x", ""))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown github namespace = %d", rec.Code)
	}
}
