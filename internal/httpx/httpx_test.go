package httpx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestRequestID(t *testing.T) {
	id := RequestID()
	if len(id) != 16 {
		t.Fatalf("RequestID length = %d", len(id))
	}
	if strings.Trim(id, "0123456789abcdef") != "" {
		t.Fatalf("RequestID = %q", id)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := http.Header{}
	SecurityHeaders(h, "abc")
	for _, name := range []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "Server", "X-Request-Id"} {
		if h.Get(name) == "" {
			t.Errorf("missing %s", name)
		}
	}
}

func TestCopyHeaders(t *testing.T) {
	src := http.Header{}
	src.Set("Content-Type", "text/plain")
	src.Set("ETag", "x")
	src.Set("Set-Cookie", "a=b")
	src.Set("Strict-Transport-Security", "max-age=1")
	src.Set("WWW-Authenticate", "Basic")
	src.Set("Docker-Content-Digest", "sha256:abc")
	src.Set("OCI-Subject", "sha256:def")
	src.Set("Link", "</x>; rel=next")
	dst := http.Header{}
	CopyFileHeaders(dst, src)
	if dst.Get("Content-Type") == "" || dst.Get("ETag") == "" {
		t.Fatal("file headers missing")
	}
	for _, name := range []string{"Set-Cookie", "Strict-Transport-Security", "WWW-Authenticate", "Docker-Content-Digest", "Link"} {
		if dst.Get(name) != "" {
			t.Errorf("file copy included %s", name)
		}
	}
	dst = http.Header{}
	CopyRegistryHeaders(dst, src)
	for _, name := range []string{"Docker-Content-Digest", "Oci-Subject", "Link"} {
		if dst.Get(name) == "" {
			t.Errorf("registry copy missing %s", name)
		}
	}
}

func TestErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteFileError(rec, "id", http.StatusForbidden, "no")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "no") {
		t.Fatalf("file error = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing no-store")
	}
	rec = httptest.NewRecorder()
	WriteRegistryError(rec, "id", http.StatusForbidden, "DENIED", "no")
	var body struct {
		Errors []struct {
			Code string `json:"code"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusForbidden || len(body.Errors) != 1 || body.Errors[0].Code != "DENIED" {
		t.Fatalf("registry error = %d %s", rec.Code, rec.Body.String())
	}
}

func TestClientIP(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "1.1.1.1, 127.0.0.2")
	if got := ClientIP(r, trusted); got != "1.1.1.1" {
		t.Errorf("ClientIP = %q", got)
	}
	r.RemoteAddr = "8.8.8.8:1234"
	if got := ClientIP(r, trusted); got != "8.8.8.8" {
		t.Errorf("untrusted ClientIP = %q", got)
	}
	r.Header.Del("X-Forwarded-For")
	r.RemoteAddr = "[2001:4860:4860::8888]:443"
	if got := ClientIP(r, trusted); got != "2001:4860:4860::8888" {
		t.Errorf("IPv6 ClientIP = %q", got)
	}
}

func TestStatusRecorder(t *testing.T) {
	rec := httptest.NewRecorder()
	sr := NewStatusRecorder(rec)
	sr.WriteHeader(http.StatusCreated)
	_, _ = sr.Write([]byte("abc"))
	if sr.Status != http.StatusCreated || sr.Bytes != 3 || rec.Body.String() != "abc" {
		t.Fatalf("recorder = %+v", sr)
	}
}

func TestIPLimiter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := NewIPLimiter(1, 1, time.Minute)
	l.now = func() time.Time { return now }
	if !l.Allow("a") {
		t.Fatal("first request denied")
	}
	if l.Allow("a") {
		t.Fatal("second request allowed")
	}
	if !l.Allow("b") {
		t.Fatal("independent IP denied")
	}
	now = now.Add(time.Second)
	if !l.Allow("a") {
		t.Fatal("refill denied")
	}
}
