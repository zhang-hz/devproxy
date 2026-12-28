package ghcdn

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"devproxy/internal/httpx"
)

const (
	refsCacheTTL     = 5 * time.Minute
	refsCacheMax     = 128
	refsFetchTimeout = 10 * time.Second
	refsMaxBody      = 8 << 20
)

type refsData struct {
	tags []string
	head string
}

type refsCacheEntry struct {
	data    refsData
	fetched time.Time
}

// Resolver resolves jsDelivr-style GitHub version selectors and owns only
// short-lived Git refs metadata. File contents are never cached here.
type Resolver struct {
	client httpx.Doer
	ua     string
	ttl    time.Duration
	max    int
	mu     sync.Mutex
	cache  map[string]refsCacheEntry
	now    func() time.Time
}

func NewResolver(client httpx.Doer, userAgent string) *Resolver {
	return &Resolver{
		client: client,
		ua:     userAgent,
		ttl:    refsCacheTTL,
		max:    refsCacheMax,
		cache:  make(map[string]refsCacheEntry),
		now:    time.Now,
	}
}

// Resolve returns a git ref or commit SHA suitable for the raw GitHub URL.
// exact non-semver refs (branches, commits, tags) are passed through without
// metadata lookup. Semver tags may have a leading v, which is ignored during
// comparison but preserved in the returned tag.
func (r *Resolver) Resolve(ctx context.Context, owner, repo, selector string) (string, error) {
	if r == nil || r.client == nil {
		return "", fmt.Errorf("%w: metadata client unavailable", ErrUpstream)
	}
	if selector == "" || strings.EqualFold(selector, "latest") {
		data, err := r.refs(ctx, owner, repo)
		if err != nil {
			return "", err
		}
		if tag, ok := latestTag(data.tags); ok {
			return tag, nil
		}
		if data.head != "" {
			return data.head, nil
		}
		return "", fmt.Errorf("%w: repository has no tags or HEAD", ErrNotFound)
	}
	if rng, ok := parseVersionRange(selector); ok {
		data, err := r.refs(ctx, owner, repo)
		if err != nil {
			return "", err
		}
		if tag, ok := matchingTag(data.tags, rng); ok {
			return tag, nil
		}
		return "", fmt.Errorf("%w: no matching version", ErrNotFound)
	}
	if _, ok := parseSemver(selector); ok {
		data, err := r.refs(ctx, owner, repo)
		if err != nil {
			return "", err
		}
		if tag, ok := exactTag(data.tags, selector); ok {
			return tag, nil
		}
		// A branch or non-semver ref can still have a semver-looking name.
		return selector, nil
	}
	return selector, nil
}

func latestTag(tags []string) (string, bool) {
	best := ""
	var bestV semver
	found := false
	for _, tag := range tags {
		v, ok := parseSemver(tag)
		if !ok {
			continue
		}
		if !found || v.compare(bestV) > 0 || (v.compare(bestV) == 0 && preferTag(tag, best)) {
			best, bestV, found = tag, v, true
		}
	}
	return best, found
}

func matchingTag(tags []string, rng versionRange) (string, bool) {
	best := ""
	var bestV semver
	found := false
	for _, tag := range tags {
		v, ok := parseSemver(tag)
		if !ok || !rng.matches(v) {
			continue
		}
		if !found || v.compare(bestV) > 0 || (v.compare(bestV) == 0 && preferTag(tag, best)) {
			best, bestV, found = tag, v, true
		}
	}
	return best, found
}

func exactTag(tags []string, selector string) (string, bool) {
	want, ok := parseSemver(selector)
	if !ok {
		return "", false
	}
	best := ""
	found := false
	for _, tag := range tags {
		v, ok := parseSemver(tag)
		if !ok || v.compare(want) != 0 {
			continue
		}
		if tag == selector {
			return tag, true
		}
		if !found || preferTag(tag, best) {
			best, found = tag, true
		}
	}
	return best, found
}

func (r *Resolver) refs(ctx context.Context, owner, repo string) (refsData, error) {
	key := strings.ToLower(owner + "/" + repo)
	r.mu.Lock()
	if entry, ok := r.cache[key]; ok && r.now().Sub(entry.fetched) < r.ttl {
		data := entry.data
		r.mu.Unlock()
		return data, nil
	}
	r.mu.Unlock()

	data, err := r.fetchRefs(ctx, owner, repo)
	if err != nil {
		return refsData{}, err
	}
	r.mu.Lock()
	if len(r.cache) >= r.max {
		for k := range r.cache {
			delete(r.cache, k)
			break
		}
	}
	r.cache[key] = refsCacheEntry{data: data, fetched: r.now()}
	r.mu.Unlock()
	return data, nil
}

func (r *Resolver) fetchRefs(ctx context.Context, owner, repo string) (refsData, error) {
	ctx, cancel := context.WithTimeout(ctx, refsFetchTimeout)
	defer cancel()
	endpoint := "https://github.com/" +
		url.PathEscape(owner) + "/" + url.PathEscape(repo) +
		".git/info/refs?service=git-upload-pack"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return refsData{}, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	req.Header.Set("User-Agent", r.ua)
	req.Header.Set("Accept", "application/x-git-upload-pack-advertisement")
	resp, err := r.client.Do(req)
	if err != nil {
		return refsData{}, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone:
		return refsData{}, fmt.Errorf("%w: repository not found", ErrNotFound)
	case http.StatusTooManyRequests, http.StatusForbidden:
		return refsData{}, fmt.Errorf("%w: status %d", ErrRateLimit, resp.StatusCode)
	default:
		return refsData{}, fmt.Errorf("%w: status %d", ErrUpstream, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, refsMaxBody+1))
	if err != nil {
		return refsData{}, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	if len(body) > refsMaxBody {
		return refsData{}, fmt.Errorf("%w: refs response too large", ErrUpstream)
	}
	data, err := parseRefs(body)
	if err != nil {
		return refsData{}, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	return data, nil
}

func parseRefs(body []byte) (refsData, error) {
	var out refsData
	for i := 0; i < len(body); {
		if i+4 > len(body) {
			return refsData{}, fmt.Errorf("truncated pkt-line header")
		}
		length, err := strconv.ParseUint(string(body[i:i+4]), 16, 32)
		if err != nil {
			return refsData{}, fmt.Errorf("invalid pkt-line length")
		}
		i += 4
		if length == 0 {
			continue
		}
		if length < 4 {
			continue
		}
		n := int(length) - 4
		if n > len(body)-i {
			return refsData{}, fmt.Errorf("truncated pkt-line payload")
		}
		payload := body[i : i+n]
		i += n
		payload = bytes.TrimSuffix(payload, []byte("\n"))
		if len(payload) == 0 || bytes.HasPrefix(payload, []byte("# service=")) ||
			bytes.HasPrefix(payload, []byte("version ")) {
			continue
		}
		refPart := payload
		if nul := bytes.IndexByte(payload, 0); nul >= 0 {
			refPart = payload[:nul]
		}
		fields := strings.Fields(string(refPart))
		if len(fields) < 2 {
			continue
		}
		sha, name := fields[0], fields[1]
		if name == "HEAD" {
			if !validSHA(sha) {
				return refsData{}, fmt.Errorf("invalid HEAD sha")
			}
			out.head = sha
			continue
		}
		if strings.HasPrefix(name, "refs/tags/") && !strings.HasSuffix(name, "^{}") {
			tag := strings.TrimPrefix(name, "refs/tags/")
			if tag != "" {
				out.tags = append(out.tags, tag)
			}
		}
	}
	if out.head == "" {
		return refsData{}, fmt.Errorf("missing HEAD ref")
	}
	return out, nil
}

func validSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
