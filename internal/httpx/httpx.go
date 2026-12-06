package httpx

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"
)

const (
	WriteIdleTimeout = 60 * time.Second
	UpstreamTimeout  = 30 * time.Minute
)

type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// SetWriteDeadline applies an idle write deadline to the response connection.
// The deadline is refreshed before each body write by DeadlineWriter.
func SetWriteDeadline(w http.ResponseWriter, d time.Duration) {
	if w == nil || d <= 0 {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d))
}

// ClearWriteDeadline removes a previously applied write deadline.
func ClearWriteDeadline(w http.ResponseWriter) {
	if w == nil {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
}

// DeadlineWriter refreshes the write deadline before each write so a slow
// client cannot hold a concurrency slot indefinitely.
type DeadlineWriter struct {
	W       http.ResponseWriter
	Timeout time.Duration
}

func (w DeadlineWriter) Write(p []byte) (int, error) {
	SetWriteDeadline(w.W, w.Timeout)
	return w.W.Write(p)
}

func (w DeadlineWriter) Unwrap() http.ResponseWriter { return w.W }

var requestCounter atomic.Uint64

func RequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%016x", requestCounter.Add(1))
}

var fileHeaders = map[string]bool{
	"Content-Type":        true,
	"Content-Length":      true,
	"Content-Range":       true,
	"Accept-Ranges":       true,
	"ETag":                true,
	"Last-Modified":       true,
	"Cache-Control":       true,
	"Expires":             true,
	"Content-Disposition": true,
	"Content-Encoding":    true,
	"Vary":                true,
	"Retry-After":         true,
}

var registryExtraHeaders = map[string]bool{
	"Docker-Content-Digest":           true,
	"Docker-Distribution-Api-Version": true,
	"Oci-Subject":                     true,
	"Link":                            true,
}

func SecurityHeaders(h http.Header, requestID string) {
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("X-Accel-Buffering", "no")
	h.Set("Server", "devproxy")
	if requestID != "" {
		h.Set("X-Request-Id", requestID)
	}
}

func CopyFileHeaders(dst, src http.Header) {
	copyAllowed(dst, src, fileHeaders)
}

func CopyRegistryHeaders(dst, src http.Header) {
	copyAllowed(dst, src, fileHeaders)
	copyAllowed(dst, src, registryExtraHeaders)
}

func copyAllowed(dst, src http.Header, allowed map[string]bool) {
	for name := range allowed {
		values := src.Values(name)
		if len(values) == 0 {
			continue
		}
		dst.Del(name)
		for _, v := range values {
			dst.Add(name, v)
		}
	}
}

func WriteFileError(w http.ResponseWriter, requestID string, status int, msg string) {
	h := w.Header()
	SecurityHeaders(h, requestID)
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintln(w, msg)
}

func WriteRegistryError(w http.ResponseWriter, requestID string, status int, code, msg string) {
	h := w.Header()
	SecurityHeaders(h, requestID)
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"errors": []map[string]string{{"code": code, "message": msg}},
	})
}

func MethodNotAllowed(w http.ResponseWriter, requestID string) {
	w.Header().Set("Allow", "GET, HEAD")
	WriteFileError(w, requestID, http.StatusMethodNotAllowed, "method not allowed")
}

func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	remote := remoteIP(r.RemoteAddr)
	if !remote.IsValid() {
		return ""
	}
	if !trustedIP(remote, trusted) {
		return remote.String()
	}
	parts := xffParts(r)
	for i := len(parts) - 1; i >= 0; i-- {
		ip := parseIP(parts[i])
		if !ip.IsValid() {
			continue
		}
		if trustedIP(ip, trusted) {
			continue
		}
		return ip.String()
	}
	return remote.String()
}

func remoteIP(addr string) netip.Addr {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		addr = host
	}
	return parseIP(addr)
}

func parseIP(s string) netip.Addr {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}
	}
	return ip.Unmap()
}

func xffParts(r *http.Request) []string {
	var parts []string
	for _, value := range r.Header.Values("X-Forwarded-For") {
		for _, p := range strings.Split(value, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				parts = append(parts, p)
			}
		}
	}
	return parts
}

func trustedIP(ip netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

type StatusRecorder struct {
	http.ResponseWriter
	Status int
	Bytes  int64
}

func NewStatusRecorder(w http.ResponseWriter) *StatusRecorder {
	return &StatusRecorder{ResponseWriter: w}
}

func (r *StatusRecorder) WriteHeader(status int) {
	if r.Status != 0 {
		return
	}
	r.Status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *StatusRecorder) Write(p []byte) (int, error) {
	if r.Status == 0 {
		r.WriteHeader(http.StatusOK)
	}
	n, err := r.ResponseWriter.Write(p)
	r.Bytes += int64(n)
	return n, err
}

func (r *StatusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}
