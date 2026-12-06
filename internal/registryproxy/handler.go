package registryproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"devproxy/internal/config"
	"devproxy/internal/ghcr"
	"devproxy/internal/httpx"
	"devproxy/internal/limiter"
	"devproxy/internal/netguard"
)

type Provider interface {
	Snapshot() *config.Snapshot
}

type Handler struct {
	provider Provider
	limiter  *limiter.Limiter
	broker   *ghcr.Broker
	client   httpx.Doer
	log      *slog.Logger
	version  string
}

func New(provider Provider, lim *limiter.Limiter, broker *ghcr.Broker, client httpx.Doer, log *slog.Logger, version string) *Handler {
	if log == nil {
		log = slog.Default()
	}
	if version == "" {
		version = "dev"
	}
	return &Handler{provider: provider, limiter: lim, broker: broker, client: client, log: log, version: version}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := httpx.NewStatusRecorder(w)
	id := httpx.RequestID()
	rec.Header().Set("X-Request-Id", id)
	start := time.Now()

	var tokenName, repository, operation, upstreamPath, errKind string
	logStatus := 0

	defer func() {
		if p := recover(); p != nil {
			h.log.Error("panic", "entry", "registry", "request_id", id, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			errKind = "panic"
			if rec.Status == 0 {
				httpx.WriteRegistryError(rec, id, http.StatusInternalServerError, "UNKNOWN", "internal error")
			}
		}
		status := rec.Status
		if status == 0 {
			status = http.StatusOK
		}
		if logStatus != 0 {
			status = logStatus
		}
		attrs := []any{
			"entry", "registry",
			"request_id", id,
			"token", tokenName,
			"method", r.Method,
			"upstream_host", "ghcr.io",
			"upstream_path", upstreamPath,
			"repository", repository,
			"operation", operation,
			"status", status,
			"bytes", rec.Bytes,
			"duration_ms", time.Since(start).Milliseconds(),
			"client_ip", httpx.ClientIP(r, trustedProxies(h.provider)),
			"user_agent", truncate(r.UserAgent(), 256),
		}
		if errKind != "" {
			attrs = append(attrs, "error", errKind)
		}
		h.log.Info("request", attrs...)
	}()

	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	if path == "/healthz" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			registryMethodNotAllowed(rec, id)
			return
		}
		writePlain(rec, id, http.StatusOK, "ok\n")
		return
	}
	if path == "/v2/" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			registryMethodNotAllowed(rec, id)
			return
		}
		writePing(rec, id)
		return
	}
	if path == "/v2" {
		httpx.WriteRegistryError(rec, id, http.StatusNotFound, "NAME_UNKNOWN", "not found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		registryMethodNotAllowed(rec, id)
		return
	}

	req, err := ghcr.ParsePath(path, r.URL.RawQuery)
	if err != nil {
		switch {
		case errors.Is(err, ghcr.ErrTooLong):
			errKind = "path_too_long"
			httpx.WriteRegistryError(rec, id, http.StatusRequestURITooLong, "NAME_INVALID", "registry path too long")
		case errors.Is(err, ghcr.ErrInvalid):
			errKind = "invalid_path"
			httpx.WriteRegistryError(rec, id, http.StatusBadRequest, "NAME_INVALID", "invalid registry path")
		default:
			errKind = "not_found"
			httpx.WriteRegistryError(rec, id, http.StatusNotFound, "NAME_UNKNOWN", "not found")
		}
		return
	}
	repository, operation = req.Repository, string(req.Operation)
	upstreamPath = req.UpstreamPath

	snap := h.provider.Snapshot()
	if snap == nil {
		errKind = "no_snapshot"
		httpx.WriteRegistryError(rec, id, http.StatusServiceUnavailable, "UNKNOWN", "service unavailable")
		return
	}
	tok, found := snap.Lookup(req.Token)
	if !found || !tok.Active(time.Now()) {
		errKind = "invalid_token"
		httpx.WriteRegistryError(rec, id, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return
	}
	tokenName = tok.Name
	if !snap.Open && !snap.MatchRules("ghcr.io", req.UpstreamPath) {
		errKind = "rule_denied"
		httpx.WriteRegistryError(rec, id, http.StatusForbidden, "DENIED", "request denied")
		return
	}

	lease, decision := h.limiter.Admit(tok.Sum, tok.Limits, snap.GlobalMaxConcurrency)
	if lease == nil {
		errKind = "limit_" + string(decision.Reason)
		setRetryAfter(rec, decision.RetryAfter)
		httpx.WriteRegistryError(rec, id, http.StatusTooManyRequests, "TOOMANYREQUESTS", "rate limit exceeded")
		return
	}
	defer lease.Release()

	token, err := h.broker.Get(r.Context(), req.Repository)
	if err != nil {
		if r.Context().Err() != nil {
			logStatus = 499
			return
		}
		h.registryBrokerError(rec, id, err)
		errKind = "token_broker"
		return
	}

	upstreamCtx, cancelUpstream := context.WithTimeout(r.Context(), httpx.UpstreamTimeout)
	defer cancelUpstream()
	upstreamURL := "https://ghcr.io" + req.UpstreamPath
	if req.RawQuery != "" {
		upstreamURL += "?" + req.RawQuery
	}
	resp, err := h.doUpstream(upstreamCtx, r, upstreamURL, token)
	if err != nil {
		if r.Context().Err() != nil {
			logStatus = 499
			return
		}
		errKind = "upstream"
		status := http.StatusBadGateway
		if errors.Is(err, netguard.ErrBlockedAddress) {
			status = http.StatusForbidden
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			status = http.StatusGatewayTimeout
		}
		httpx.WriteRegistryError(rec, id, status, "UNKNOWN", "upstream error")
		return
	}

	if resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		h.broker.Invalidate(req.Repository)
		token, err = h.broker.Get(r.Context(), req.Repository)
		if err != nil {
			if r.Context().Err() != nil {
				logStatus = 499
				return
			}
			h.registryBrokerError(rec, id, err)
			errKind = "token_broker"
			return
		}
		resp, err = h.doUpstream(upstreamCtx, r, upstreamURL, token)
		if err != nil {
			if r.Context().Err() != nil {
				logStatus = 499
				return
			}
			errKind = "upstream"
			status := http.StatusBadGateway
			if errors.Is(err, netguard.ErrBlockedAddress) {
				status = http.StatusForbidden
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				status = http.StatusGatewayTimeout
			}
			httpx.WriteRegistryError(rec, id, status, "UNKNOWN", "upstream error")
			return
		}
		if resp.StatusCode == http.StatusUnauthorized {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			errKind = "upstream_auth"
			httpx.WriteRegistryError(rec, id, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
			return
		}
	}
	defer resp.Body.Close()

	var reserved int64
	hasBody := r.Method == http.MethodGet && resp.StatusCode != http.StatusNotModified &&
		resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusResetContent
	if hasBody && resp.ContentLength > 0 {
		if !lease.ReserveBytes(resp.ContentLength) {
			errKind = "limit_daily_bytes"
			setRetryAfter(rec, lease.RetryAfterDaily())
			httpx.WriteRegistryError(rec, id, http.StatusTooManyRequests, "TOOMANYREQUESTS", "daily byte quota exceeded")
			return
		}
		reserved = resp.ContentLength
	}

	httpx.CopyRegistryHeaders(rec.Header(), resp.Header)
	httpx.SecurityHeaders(rec.Header(), id)
	links := rewriteLinks(resp.Header.Values("Link"), snap.RegistryPublicURL, req.Token, req.RepositoryEscaped)
	rec.Header().Del("Link")
	for _, link := range links {
		rec.Header().Add("Link", link)
	}
	httpx.SetWriteDeadline(rec, httpx.WriteIdleTimeout)
	defer httpx.ClearWriteDeadline(rec)
	rec.WriteHeader(resp.StatusCode)
	if !hasBody {
		return
	}
	var writer io.Writer = httpx.DeadlineWriter{W: rec, Timeout: httpx.WriteIdleTimeout}
	if resp.ContentLength < 0 {
		writer = &limiter.QuotaWriter{W: writer, Lease: lease}
	}
	buf := make([]byte, 32*1024)
	n, copyErr := io.CopyBuffer(writer, resp.Body, buf)
	if reserved > n {
		lease.RefundBytes(reserved - n)
	}
	if copyErr != nil {
		if r.Context().Err() != nil || errors.Is(copyErr, context.Canceled) {
			logStatus = 499
			return
		}
		switch {
		case errors.Is(copyErr, limiter.ErrDailyBytes):
			errKind = "limit_daily_bytes"
		case errors.Is(copyErr, context.DeadlineExceeded):
			errKind = "upstream_timeout"
		default:
			errKind = "stream"
		}
		h.log.Warn("stream error", "entry", "registry", "request_id", id, "error", copyErr)
	}
}

func (h *Handler) doUpstream(ctx context.Context, r *http.Request, target, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, r.Method, target, nil)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"Accept", "Range", "If-Range", "If-None-Match", "If-Modified-Since"} {
		for _, v := range r.Header.Values(name) {
			req.Header.Add(name, v)
		}
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "devproxy/"+h.version)
	req.Header.Set("Authorization", "Bearer "+token)
	return h.client.Do(req)
}

func (h *Handler) registryBrokerError(w http.ResponseWriter, id string, err error) {
	var be *ghcr.Error
	if errors.As(err, &be) {
		switch be.Kind {
		case ghcr.KindRateLimit:
			if be.RetryAfter != "" {
				w.Header().Set("Retry-After", be.RetryAfter)
			}
			httpx.WriteRegistryError(w, id, http.StatusTooManyRequests, "TOOMANYREQUESTS", "token endpoint rate limited")
			return
		case ghcr.KindTimeout:
			httpx.WriteRegistryError(w, id, http.StatusGatewayTimeout, "UNKNOWN", "token endpoint timeout")
			return
		}
	}
	httpx.WriteRegistryError(w, id, http.StatusBadGateway, "UNKNOWN", "token endpoint error")
}

func writePing(w http.ResponseWriter, id string) {
	h := w.Header()
	httpx.SecurityHeaders(h, id)
	h.Set("Content-Type", "application/json")
	h.Set("Docker-Distribution-Api-Version", "registry/2.0")
	h.Set("Content-Length", "2")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "{}")
}

func writePlain(w http.ResponseWriter, id string, status int, body string) {
	httpx.SecurityHeaders(w.Header(), id)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func registryMethodNotAllowed(w http.ResponseWriter, id string) {
	w.Header().Set("Allow", "GET, HEAD")
	httpx.WriteRegistryError(w, id, http.StatusMethodNotAllowed, "UNSUPPORTED", "method not allowed")
}

func rewriteLinks(values []string, origin, token, repo string) []string {
	var out []string
	wantPath := "/v2/" + repo + "/tags/list"
	for _, value := range values {
		for _, part := range splitLinks(value) {
			start := strings.IndexByte(part, '<')
			end := strings.IndexByte(part, '>')
			if start < 0 || end <= start {
				continue
			}
			raw := part[start+1 : end]
			u, err := url.Parse(raw)
			if err != nil {
				continue
			}
			host := strings.ToLower(u.Hostname())
			if host != "ghcr.io" && host != "" {
				continue
			}
			if u.EscapedPath() != wantPath {
				continue
			}
			target := strings.TrimSuffix(origin, "/") + "/v2/" + token + "/" + repo + "/tags/list"
			if u.RawQuery != "" {
				target += "?" + u.RawQuery
			}
			out = append(out, "<"+target+">"+part[end+1:])
		}
	}
	return out
}

func splitLinks(value string) []string {
	var parts []string
	start := 0
	inAngle := false
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '<':
			inAngle = true
		case '>':
			inAngle = false
		case ',':
			if !inAngle {
				parts = append(parts, strings.TrimSpace(value[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(value[start:]))
	return parts
}

func setRetryAfter(w http.ResponseWriter, d time.Duration) {
	sec := int(math.Ceil(d.Seconds()))
	if sec < 1 {
		sec = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(sec))
}

func trustedProxies(p Provider) []netip.Prefix {
	if p == nil {
		return nil
	}
	s := p.Snapshot()
	if s == nil {
		return nil
	}
	return s.TrustedProxies
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
