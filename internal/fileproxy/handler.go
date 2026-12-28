package fileproxy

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
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"devproxy/internal/config"
	"devproxy/internal/ghcdn"
	"devproxy/internal/httpx"
	"devproxy/internal/limiter"
	"devproxy/internal/netguard"
	"devproxy/internal/rewrite"
	"devproxy/internal/rules"
)

type Provider interface {
	Snapshot() *config.Snapshot
}

type GHResolver interface {
	Resolve(ctx context.Context, owner, repo, selector string) (string, error)
}

type Handler struct {
	provider   Provider
	limiter    *limiter.Limiter
	client     httpx.Doer
	ghResolver GHResolver
	log        *slog.Logger
	version    string
}

func New(provider Provider, lim *limiter.Limiter, client httpx.Doer, ghResolver GHResolver, log *slog.Logger, version string) *Handler {
	if log == nil {
		log = slog.Default()
	}
	if version == "" {
		version = "dev"
	}
	return &Handler{provider: provider, limiter: lim, client: client, ghResolver: ghResolver, log: log, version: version}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := httpx.NewStatusRecorder(w)
	id := httpx.RequestID()
	rec.Header().Set("X-Request-Id", id)
	start := time.Now()

	var tokenName, upHost, upPath, errKind string
	logStatus := 0

	defer func() {
		if p := recover(); p != nil {
			h.log.Error("panic", "entry", "files", "request_id", id, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			errKind = "panic"
			if rec.Status == 0 {
				httpx.WriteFileError(rec, id, http.StatusInternalServerError, "internal error")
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
			"entry", "files",
			"request_id", id,
			"token", tokenName,
			"method", r.Method,
			"upstream_host", upHost,
			"upstream_path", upPath,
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
	switch path {
	case "/healthz":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			httpx.MethodNotAllowed(rec, id)
			return
		}
		writePlain(rec, id, http.StatusOK, "ok\n")
		return
	case "/robots.txt":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			httpx.MethodNotAllowed(rec, id)
			return
		}
		writePlain(rec, id, http.StatusOK, "User-agent: *\nDisallow: /\n")
		return
	}
	if path == "/v2" || strings.HasPrefix(path, "/v2/") {
		httpx.WriteFileError(rec, id, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		httpx.MethodNotAllowed(rec, id)
		return
	}

	token, rest, ok := splitToken(path)
	if !ok || token == "" {
		errKind = "invalid_token"
		httpx.WriteFileError(rec, id, http.StatusUnauthorized, "invalid token")
		return
	}
	snap := h.provider.Snapshot()
	if snap == nil {
		errKind = "no_snapshot"
		httpx.WriteFileError(rec, id, http.StatusServiceUnavailable, "service unavailable")
		return
	}
	tok, found := snap.Lookup(token)
	if !found || !tok.Active(time.Now()) {
		errKind = "invalid_token"
		httpx.WriteFileError(rec, id, http.StatusUnauthorized, "invalid token")
		return
	}
	tokenName = tok.Name
	if rest == "" {
		errKind = "missing_url"
		httpx.WriteFileError(rec, id, http.StatusBadRequest, "missing upstream URL")
		return
	}

	var target *rewrite.Target
	var err error
	switch {
	case strings.HasPrefix(rest, ghcdn.RepoRoutePrefix):
		var ghReq *ghcdn.Request
		ghReq, err = ghcdn.Parse(rest, r.URL.RawQuery)
		if err != nil {
			errKind = "github_invalid"
			if errors.Is(err, ghcdn.ErrTooLong) {
				httpx.WriteFileError(rec, id, http.StatusRequestURITooLong, "github path too long")
			} else {
				httpx.WriteFileError(rec, id, http.StatusBadRequest, "invalid github path")
			}
			return
		}
		if !snap.Open && !rules.HasHost(snap.Rules, "raw.githubusercontent.com") {
			errKind = "rule_denied"
			httpx.WriteFileError(rec, id, http.StatusForbidden, "target not allowed")
			return
		}
		if h.ghResolver == nil {
			errKind = "github_unavailable"
			httpx.WriteFileError(rec, id, http.StatusServiceUnavailable, "github resolver unavailable")
			return
		}
		ref, resolveErr := h.ghResolver.Resolve(r.Context(), ghReq.Owner, ghReq.Repo, ghReq.Version)
		if resolveErr != nil {
			if r.Context().Err() != nil {
				logStatus = 499
				return
			}
			errKind = "github_resolve"
			switch {
			case errors.Is(resolveErr, ghcdn.ErrTooLong):
				httpx.WriteFileError(rec, id, http.StatusRequestURITooLong, "github path too long")
			case errors.Is(resolveErr, ghcdn.ErrInvalid):
				httpx.WriteFileError(rec, id, http.StatusBadRequest, "invalid github path")
			case errors.Is(resolveErr, ghcdn.ErrNotFound):
				httpx.WriteFileError(rec, id, http.StatusNotFound, "github repository or version not found")
			case errors.Is(resolveErr, ghcdn.ErrRateLimit):
				setRetryAfter(rec, time.Minute)
				httpx.WriteFileError(rec, id, http.StatusTooManyRequests, "github metadata rate limited")
			default:
				httpx.WriteFileError(rec, id, http.StatusBadGateway, "github metadata upstream error")
			}
			return
		}
		target, err = rewrite.Parse(ghReq.RawURL(ref), r.URL.RawQuery, snap.AllowedSchemes, snap.AllowedPorts)
	case strings.HasPrefix(rest, ghcdn.ReleaseRoutePrefix):
		relReq, parseErr := ghcdn.ParseRelease(rest, r.URL.RawQuery)
		if parseErr != nil {
			errKind = "github_invalid"
			if errors.Is(parseErr, ghcdn.ErrTooLong) {
				httpx.WriteFileError(rec, id, http.StatusRequestURITooLong, "github path too long")
			} else {
				httpx.WriteFileError(rec, id, http.StatusBadRequest, "invalid github path")
			}
			return
		}
		if !snap.Open && !rules.HasHost(snap.Rules, "github.com") {
			errKind = "rule_denied"
			httpx.WriteFileError(rec, id, http.StatusForbidden, "target not allowed")
			return
		}
		target, err = rewrite.Parse(relReq.ReleaseURL(), r.URL.RawQuery, snap.AllowedSchemes, snap.AllowedPorts)
	case strings.HasPrefix(rest, "gh/"):
		errKind = "github_invalid"
		httpx.WriteFileError(rec, id, http.StatusBadRequest, "invalid github path")
		return
	default:
		target, err = rewrite.Parse(rest, r.URL.RawQuery, snap.AllowedSchemes, snap.AllowedPorts)
	}
	if err != nil {
		errKind = "invalid_url"
		switch {
		case errors.Is(err, rewrite.ErrTooLong):
			httpx.WriteFileError(rec, id, http.StatusRequestURITooLong, "upstream URL too long")
		case errors.Is(err, rewrite.ErrForbidden):
			httpx.WriteFileError(rec, id, http.StatusForbidden, "upstream target forbidden")
		default:
			httpx.WriteFileError(rec, id, http.StatusBadRequest, "invalid upstream URL")
		}
		return
	}
	upHost, upPath = target.Host, target.Path
	if !snap.Open && !snap.MatchRules(target.OriginalHost, target.OriginalPath) &&
		!snap.MatchRules(target.Host, target.Path) {
		errKind = "rule_denied"
		httpx.WriteFileError(rec, id, http.StatusForbidden, "target not allowed")
		return
	}

	lease, decision := h.limiter.Admit(tok.Sum, tok.Limits, snap.GlobalMaxConcurrency)
	if lease == nil {
		errKind = "limit_" + string(decision.Reason)
		setRetryAfter(rec, decision.RetryAfter)
		httpx.WriteFileError(rec, id, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}
	defer lease.Release()

	upstreamCtx, cancelUpstream := context.WithTimeout(r.Context(), httpx.UpstreamTimeout)
	defer cancelUpstream()
	req, err := http.NewRequestWithContext(upstreamCtx, r.Method, target.URLString(), nil)
	if err != nil {
		errKind = "request"
		httpx.WriteFileError(rec, id, http.StatusInternalServerError, "internal error")
		return
	}
	copyRequestHeaders(req, r)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "devproxy/"+h.version)

	resp, err := h.client.Do(req)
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
		httpx.WriteFileError(rec, id, status, "upstream error")
		return
	}
	defer resp.Body.Close()

	var reserved int64
	hasBody := r.Method == http.MethodGet && resp.StatusCode != http.StatusNotModified &&
		resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusResetContent
	if hasBody && resp.ContentLength > 0 {
		if !lease.ReserveBytes(resp.ContentLength) {
			errKind = "limit_daily_bytes"
			setRetryAfter(rec, lease.RetryAfterDaily())
			httpx.WriteFileError(rec, id, http.StatusTooManyRequests, "daily byte quota exceeded")
			return
		}
		reserved = resp.ContentLength
	}

	httpx.CopyFileHeaders(rec.Header(), resp.Header)
	httpx.SecurityHeaders(rec.Header(), id)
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
		h.log.Warn("stream error", "entry", "files", "request_id", id, "error", copyErr)
	}
}

func splitToken(path string) (token, rest string, ok bool) {
	trimmed := strings.TrimPrefix(path, "/")
	if trimmed == path {
		return "", "", false
	}
	i := strings.IndexByte(trimmed, '/')
	if i < 0 {
		return trimmed, "", true
	}
	return trimmed[:i], trimmed[i+1:], true
}

func copyRequestHeaders(dst, src *http.Request) {
	for _, name := range []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since", "Accept"} {
		for _, v := range src.Header.Values(name) {
			dst.Header.Add(name, v)
		}
	}
}

func writePlain(w http.ResponseWriter, id string, status int, body string) {
	httpx.SecurityHeaders(w.Header(), id)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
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
