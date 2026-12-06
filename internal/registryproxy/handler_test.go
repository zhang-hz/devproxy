package registryproxy

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"devproxy/internal/config"
	"devproxy/internal/ghcr"
	"devproxy/internal/limiter"
	"devproxy/internal/netguard"
)

const tokenSecret = "dp-00000000000000000000000000000000"

type testProvider struct{ snap *config.Snapshot }

func (p testProvider) Snapshot() *config.Snapshot { return p.snap }

type routeDoer struct {
	mu            sync.Mutex
	tokenCalls    int
	upstreamCalls int
	tokenFn       func(int) (*http.Response, error)
	upstreamFn    func(int, *http.Request) (*http.Response, error)
	upstreamReqs  []*http.Request
}

func (d *routeDoer) Do(r *http.Request) (*http.Response, error) {
	d.mu.Lock()
	var n int
	if r.URL.Host == "ghcr.io" && r.URL.Path == "/token" {
		d.tokenCalls++
		n = d.tokenCalls
		fn := d.tokenFn
		d.mu.Unlock()
		if fn == nil {
			return response(http.StatusOK, `{"token":"tok"}`, nil), nil
		}
		return fn(n)
	}
	d.upstreamCalls++
	n = d.upstreamCalls
	fn := d.upstreamFn
	d.upstreamReqs = append(d.upstreamReqs, r)
	d.mu.Unlock()
	if fn == nil {
		return response(http.StatusOK, "manifest", nil), nil
	}
	return fn(n, r)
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

func loadSnapshot(t *testing.T, extraToken string) *config.Snapshot {
	t.Helper()
	cfg := `
file_listen = "127.0.0.1:18080"
registry_listen = "127.0.0.1:18081"
registry_public_url = "https://ghcr.example.com"

[[tokens]]
name = "main"
secret = "` + tokenSecret + `"
` + extraToken + `
[[rules]]
name = "ghcr"
host = "ghcr.io"
path = "/v2/owner/image/**"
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

func newHandler(t *testing.T, snap *config.Snapshot, doer *routeDoer) (*Handler, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	broker := ghcr.NewBroker(doer, "devproxy/test", 16)
	return New(testProvider{snap: snap}, limiter.New(time.UTC), broker, doer, log, "test"), &buf
}

func request(method, target, query string) *http.Request {
	return &http.Request{
		Method:     method,
		URL:        &url.URL{Path: target, RawQuery: query},
		Header:     http.Header{},
		RemoteAddr: "127.0.0.1:1234",
	}
}

func TestPing(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/", ""))
	if rec.Code != http.StatusOK || rec.Body.String() != "{}" {
		t.Fatalf("ping = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Docker-Distribution-Api-Version") != "registry/2.0" {
		t.Fatal("missing registry version")
	}
	if doer.tokenCalls != 0 || doer.upstreamCalls != 0 {
		t.Fatal("ping must not call upstream")
	}
}

func TestAuthPathAndErrors(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{}
	h, _ := newHandler(t, snap, doer)
	cases := []struct {
		method string
		path   string
		status int
	}{
		{http.MethodPost, "/v2/", http.StatusMethodNotAllowed},
		{http.MethodGet, "/v2/_catalog", http.StatusNotFound},
		{http.MethodGet, "/v2/bad/owner/image/manifests/latest", http.StatusUnauthorized},
		{http.MethodGet, "/v2/" + tokenSecret + "/other/image/manifests/latest", http.StatusForbidden},
		{http.MethodGet, "/v2/" + tokenSecret + "/owner/image/blobs/uploads/x", http.StatusNotFound},
		{http.MethodGet, "/" + tokenSecret + "/https://raw.githubusercontent.com/", http.StatusNotFound},
		{http.MethodGet, "/v2/" + tokenSecret + "/owner/image/manifests/../token", http.StatusBadRequest},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(tc.method, tc.path, ""))
		if rec.Code != tc.status {
			t.Errorf("%s %s = %d, want %d (%q)", tc.method, tc.path, rec.Code, tc.status, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "WWW-Authenticate") || rec.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s leaked challenge", tc.path)
		}
	}
	if doer.tokenCalls != 0 || doer.upstreamCalls != 0 {
		t.Fatalf("unexpected upstream calls: token=%d upstream=%d", doer.tokenCalls, doer.upstreamCalls)
	}
}

func TestManifest(t *testing.T) {
	snap := loadSnapshot(t, "")
	header := http.Header{}
	header.Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
	header.Set("Docker-Content-Digest", "sha256:abc")
	header.Set("Set-Cookie", "a=b")
	header.Set("WWW-Authenticate", "Basic")
	doer := &routeDoer{upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
		return response(http.StatusOK, `{"schemaVersion":2}`, header), nil
	}}
	h, logs := newHandler(t, snap, doer)
	req := request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/manifests/latest", "")
	req.Header.Set("Authorization", "Bearer client")
	req.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"schemaVersion":2}` {
		t.Fatalf("manifest = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Docker-Content-Digest") != "sha256:abc" {
		t.Fatal("digest missing")
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("WWW-Authenticate") != "" {
		t.Fatal("unsafe headers passed")
	}
	if len(doer.upstreamReqs) != 1 {
		t.Fatalf("upstream calls = %d", len(doer.upstreamReqs))
	}
	up := doer.upstreamReqs[0]
	if got := up.Header.Get("Authorization"); got != "Bearer tok" {
		t.Fatalf("upstream Authorization = %q", got)
	}
	if got := up.Header.Get("Accept"); got == "" {
		t.Fatal("Accept not forwarded")
	}
	if strings.Contains(logs.String(), tokenSecret) || strings.Contains(logs.String(), `"tok"`) {
		t.Fatalf("log leaked token: %s", logs.String())
	}
}

func TestHead(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
		return response(http.StatusOK, "body", http.Header{"Content-Type": {"application/json"}}), nil
	}}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodHead, "/v2/"+tokenSecret+"/owner/image/manifests/latest", ""))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD = %d %q", rec.Code, rec.Body.String())
	}
}

func TestTagsLinkRewrite(t *testing.T) {
	snap := loadSnapshot(t, "")
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("Link", `<https://ghcr.io/v2/owner/image/tags/list?n=10&last=x>; rel="next"`)
	doer := &routeDoer{upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
		return response(http.StatusOK, `{"tags":[]}`, header), nil
	}}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/tags/list", "n=10"))
	want := `<https://ghcr.example.com/v2/` + tokenSecret + `/owner/image/tags/list?n=10&last=x>; rel="next"`
	if rec.Header().Get("Link") != want {
		t.Fatalf("Link = %q, want %q", rec.Header().Get("Link"), want)
	}
}

func TestTagsLinkDropped(t *testing.T) {
	snap := loadSnapshot(t, "")
	for _, link := range []string{
		`<https://evil.example/v2/owner/image/tags/list?n=1>; rel="next"`,
		`<https://ghcr.io/v2/other/image/tags/list?n=1>; rel="next"`,
		`not-a-link`,
	} {
		header := http.Header{"Content-Type": {"application/json"}, "Link": {link}}
		doer := &routeDoer{upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
			return response(http.StatusOK, `{"tags":[]}`, header), nil
		}}
		h, _ := newHandler(t, snap, doer)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/tags/list", ""))
		if got := rec.Header().Get("Link"); got != "" {
			t.Errorf("link %q was not dropped: %q", link, got)
		}
	}
}

func Test401Refresh(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{
		tokenFn: func(n int) (*http.Response, error) {
			return response(http.StatusOK, `{"token":"tok`+string(rune('0'+n))+`"}`, nil), nil
		},
		upstreamFn: func(n int, r *http.Request) (*http.Response, error) {
			if n == 1 {
				return response(http.StatusUnauthorized, "unauthorized", nil), nil
			}
			return response(http.StatusOK, "manifest", nil), nil
		},
	}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/manifests/latest", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh status = %d %q", rec.Code, rec.Body.String())
	}
	if doer.tokenCalls != 2 || doer.upstreamCalls != 2 {
		t.Fatalf("calls token=%d upstream=%d", doer.tokenCalls, doer.upstreamCalls)
	}
	if got := doer.upstreamReqs[1].Header.Get("Authorization"); got != "Bearer tok2" {
		t.Fatalf("second Authorization = %q", got)
	}
}

func Test401AfterRefresh(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{
		tokenFn: func(_ int) (*http.Response, error) {
			return response(http.StatusOK, `{"token":"tok"}`, nil), nil
		},
		upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
			return response(http.StatusUnauthorized, "no", http.Header{"WWW-Authenticate": {"Bearer"}}), nil
		},
	}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/manifests/latest", ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Header().Get("WWW-Authenticate") != "" {
		t.Fatal("challenge leaked")
	}
}

func TestTokenEndpointRateLimit(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{tokenFn: func(_ int) (*http.Response, error) {
		header := http.Header{}
		header.Set("Retry-After", "7")
		return response(http.StatusTooManyRequests, "slow", header), nil
	}}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/manifests/latest", ""))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "7" {
		t.Fatalf("rate limit = %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestContentLengthQuota(t *testing.T) {
	snap := loadSnapshot(t, "daily_bytes = 1")
	doer := &routeDoer{}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/manifests/latest", ""))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("quota = %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestBlockedUpstream(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("%w: 10.0.0.1", netguard.ErrBlockedAddress)
	}}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/manifests/latest", ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("blocked upstream = %d %q", rec.Code, rec.Body.String())
	}
}

func TestTokenEndpointError(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{tokenFn: func(_ int) (*http.Response, error) {
		return response(http.StatusInternalServerError, "boom", nil), nil
	}}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/manifests/latest", ""))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("token endpoint error = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("WWW-Authenticate") != "" {
		t.Fatal("challenge leaked")
	}
}

func TestMultipleLinks(t *testing.T) {
	snap := loadSnapshot(t, "")
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Add("Link", `<https://ghcr.io/v2/owner/image/tags/list?n=10>; rel="next"`)
	header.Add("Link", `<https://ghcr.io/v2/owner/image/tags/list?n=5>; rel="prev"`)
	doer := &routeDoer{upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
		return response(http.StatusOK, `{"tags":[]}`, header), nil
	}}
	h, _ := newHandler(t, snap, doer)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/tags/list", ""))
	values := rec.Header().Values("Link")
	if len(values) != 2 {
		t.Fatalf("Link values = %v", values)
	}
	for _, v := range values {
		if !strings.Contains(v, "https://ghcr.example.com/v2/"+tokenSecret+"/owner/image/tags/list") {
			t.Errorf("Link not rewritten: %q", v)
		}
	}
}

func TestPingHead(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{}
	h, _ := newHandler(t, snap, doer)
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, err := http.NewRequest(http.MethodHead, srv.URL+"/v2/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.Header.Get("Docker-Distribution-Api-Version") != "registry/2.0" {
		t.Fatalf("ping HEAD = %d %q", resp.StatusCode, body)
	}
}

func TestBlobRangeAndReferrers(t *testing.T) {
	snap := loadSnapshot(t, "")
	header := http.Header{}
	header.Set("Content-Range", "bytes 0-99/1000")
	header.Set("Content-Type", "application/octet-stream")
	doer := &routeDoer{upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
		return response(http.StatusPartialContent, strings.Repeat("x", 100), header), nil
	}}
	h, _ := newHandler(t, snap, doer)
	req := request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/blobs/sha256:abc", "")
	req.Header.Set("Range", "bytes=0-99")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.Len() != 100 || rec.Header().Get("Content-Range") != "bytes 0-99/1000" {
		t.Fatalf("blob range = %d %d %q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Range"))
	}
	if got := doer.upstreamReqs[0].Header.Get("Range"); got != "bytes=0-99" {
		t.Fatalf("upstream Range = %q", got)
	}

	header = http.Header{"Content-Type": {"application/vnd.oci.image.index.v1+json"}}
	doer = &routeDoer{upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
		return response(http.StatusOK, `{"manifests":[]}`, header), nil
	}}
	h, _ = newHandler(t, snap, doer)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/referrers/sha256:def", ""))
	if rec.Code != http.StatusOK || rec.Body.String() != `{"manifests":[]}` {
		t.Fatalf("referrers = %d %q", rec.Code, rec.Body.String())
	}
}

func TestUpstreamStatusPassthrough(t *testing.T) {
	snap := loadSnapshot(t, "")
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError, http.StatusBadGateway} {
		doer := &routeDoer{upstreamFn: func(_ int, _ *http.Request) (*http.Response, error) {
			return response(status, "upstream", http.Header{"Content-Type": {"text/plain"}, "WWW-Authenticate": {"Basic"}}), nil
		}}
		h, _ := newHandler(t, snap, doer)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(http.MethodGet, "/v2/"+tokenSecret+"/owner/image/manifests/latest", ""))
		if rec.Code != status || rec.Body.String() != "upstream" {
			t.Errorf("status %d => %d %q", status, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("status %d leaked challenge", status)
		}
	}
}

func TestUnsupportedAndTooLong(t *testing.T) {
	snap := loadSnapshot(t, "")
	doer := &routeDoer{}
	h, _ := newHandler(t, snap, doer)
	for _, tc := range []struct {
		method string
		path   string
		status int
	}{
		{http.MethodPost, "/v2/" + tokenSecret + "/owner/image/blobs/uploads/", http.StatusMethodNotAllowed},
		{http.MethodGet, "/v2/" + tokenSecret + "/owner/image/blobs/uploads/", http.StatusNotFound},
		{http.MethodGet, "/v2/" + tokenSecret + "/owner/image/manifests/" + strings.Repeat("x", ghcr.MaxPathLength), http.StatusRequestURITooLong},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, request(tc.method, tc.path, ""))
		if rec.Code != tc.status {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
	}
	if doer.tokenCalls != 0 || doer.upstreamCalls != 0 {
		t.Fatalf("unexpected upstream calls: token=%d upstream=%d", doer.tokenCalls, doer.upstreamCalls)
	}
}
