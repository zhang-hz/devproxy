package ghcdn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestParseAndRawURL(t *testing.T) {
	cases := []struct {
		rest    string
		owner   string
		repo    string
		version string
		file    string
	}{
		{"gh/repo/jquery/jquery@3.6.4/dist/jquery.min.js", "jquery", "jquery", "3.6.4", "dist/jquery.min.js"},
		{"gh/repo/jquery/jquery@latest/dist/jquery.min.js", "jquery", "jquery", "latest", "dist/jquery.min.js"},
		{"gh/repo/jquery/jquery/dist/jquery.min.js", "jquery", "jquery", "", "dist/jquery.min.js"},
		{"gh/repo/owner/repo@v1.2.3/a.js", "owner", "repo", "v1.2.3", "a.js"},
		{"gh/repo/owner/repo@main/a/b.js", "owner", "repo", "main", "a/b.js"},
		{"gh/repo/owner/repo@3/a.js", "owner", "repo", "3", "a.js"},
		{"gh/repo/owner/repo@3.6/a.js", "owner", "repo", "3.6", "a.js"},
	}
	for _, tc := range cases {
		got, err := Parse(tc.rest, "")
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.rest, err)
		}
		if got.Owner != tc.owner || got.Repo != tc.repo || got.Version != tc.version || got.File != tc.file {
			t.Errorf("Parse(%q) = %+v", tc.rest, got)
		}
	}
	req, _ := Parse("gh/repo/owner/repo@v1.2.3/a.js", "")
	if got := req.RawURL("v1.2.3"); got != "https://raw.githubusercontent.com/owner/repo/v1.2.3/a.js" {
		t.Fatalf("RawURL = %q", got)
	}
	if _, err := Parse("gh/repo/owner/repo@3.6/a.js", strings.Repeat("a", MaxLength)); !errors.Is(err, ErrTooLong) {
		t.Fatalf("too long error = %v", err)
	}
	bad := []string{
		"https://example.com/gh/owner/repo/file",
		"gh/repo/owner",
		"gh/repo/owner/repo",
		"gh/repo/owner/repo@",
		"gh/repo/owner/repo@/file",
		"gh/repo/owner/repo@bad ref/file",
		"gh/repo/owner/repo@../file",
		"gh/repo/owner/repo/../file",
		"gh/repo/owner/repo/%2e%2e/file",
		"gh/repo/owner/repo/a//b",
		"gh/repo/-owner/repo/file",
	}
	for _, rest := range bad {
		if _, err := Parse(rest, ""); err == nil {
			t.Errorf("Parse(%q) unexpectedly succeeded", rest)
		}
	}
}

func TestSemverSelection(t *testing.T) {
	tags := []string{"v3.6.3", "3.6.4", "4.0.0-beta", "4.1.0", "not-a-version"}
	if got, ok := latestTag(tags); !ok || got != "4.1.0" {
		t.Fatalf("latestTag = %q, %v", got, ok)
	}
	if got, ok := latestTag([]string{"4.0.0-beta", "not-a-version"}); !ok || got != "4.0.0-beta" {
		t.Fatalf("prerelease latest = %q, %v", got, ok)
	}
	if got, ok := latestTag([]string{"not-a-version"}); ok {
		t.Fatalf("non-semver latest = %q", got)
	}
	if got, ok := exactTag([]string{"v3.6.4", "3.6.4"}, "3.6.4"); !ok || got != "3.6.4" {
		t.Fatalf("exactTag exact match = %q, %v", got, ok)
	}
	if got, ok := exactTag([]string{"v3.6.4"}, "3.6.4"); !ok || got != "v3.6.4" {
		t.Fatalf("exactTag v-prefixed = %q, %v", got, ok)
	}
	if got, ok := exactTag([]string{"v3.6.4"}, "v3.6.4"); !ok || got != "v3.6.4" {
		t.Fatalf("exactTag selector v = %q, %v", got, ok)
	}
	if got, ok := matchingTag(tags, versionRange{major: 3, minor: 6, hasMinor: true}); !ok || got != "3.6.4" {
		t.Fatalf("matchingTag 3.6 = %q, %v", got, ok)
	}
	if got, ok := matchingTag(tags, versionRange{major: 3}); !ok || got != "3.6.4" {
		t.Fatalf("matchingTag 3 = %q, %v", got, ok)
	}
	if _, ok := matchingTag(tags, versionRange{major: 9}); ok {
		t.Fatal("matchingTag 9 matched")
	}
	valid := []string{"1.2.3", "v1.2.3", "1.2.3-rc.1", "1.2.3+build.1", "1.2.3-rc.1+build"}
	for _, s := range valid {
		if _, ok := parseSemver(s); !ok {
			t.Errorf("parseSemver(%q) failed", s)
		}
	}
	invalid := []string{"", "1.2", "v0.1", "01.2.3", "1.2.3-", "1.2.3+", "1.2.3-01", "1.2.3.4"}
	for _, s := range invalid {
		if _, ok := parseSemver(s); ok {
			t.Errorf("parseSemver(%q) succeeded", s)
		}
	}
	a, _ := parseSemver("1.2.3-rc.1")
	b, _ := parseSemver("1.2.3")
	if a.compare(b) >= 0 {
		t.Fatal("prerelease must sort before release")
	}
}

func pkt(s string) string {
	return fmt.Sprintf("%04x%s", len(s)+4, s)
}

func refsFixture(tags []string, head string) []byte {
	var b strings.Builder
	b.WriteString(pkt("# service=git-upload-pack\n"))
	b.WriteString("0000")
	b.WriteString(pkt(fmt.Sprintf("%s HEAD\x00multi_ack symref=HEAD:refs/heads/main\n", head)))
	for _, tag := range tags {
		b.WriteString(pkt(fmt.Sprintf("%s refs/tags/%s\n", head, tag)))
		if strings.HasPrefix(tag, "v") {
			b.WriteString(pkt(fmt.Sprintf("%s refs/tags/%s^{}\n", head, tag)))
		}
	}
	b.WriteString(pkt(fmt.Sprintf("%s refs/heads/main\n", head)))
	b.WriteString("0000")
	return []byte(b.String())
}

func TestParseRefs(t *testing.T) {
	head := strings.Repeat("a", 40)
	data, err := parseRefs(refsFixture([]string{"v4.1.0", "3.6.4"}, head))
	if err != nil {
		t.Fatal(err)
	}
	if data.head != head {
		t.Fatalf("head = %q", data.head)
	}
	if len(data.tags) != 2 || data.tags[0] != "v4.1.0" || data.tags[1] != "3.6.4" {
		t.Fatalf("tags = %v", data.tags)
	}
	if _, err := parseRefs([]byte("0000")); err == nil {
		t.Fatal("missing HEAD accepted")
	}
	if _, err := parseRefs([]byte("zzzz")); err == nil {
		t.Fatal("malformed pkt-line accepted")
	}
}

type fakeDoer struct {
	calls   int
	lastURL string
	status  int
	body    []byte
	err     error
}

func (f *fakeDoer) Do(r *http.Request) (*http.Response, error) {
	f.calls++
	f.lastURL = r.URL.String()
	if f.err != nil {
		return nil, f.err
	}
	status := f.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(string(f.body))),
	}, nil
}

func newTestResolver(f *fakeDoer, now time.Time) *Resolver {
	r := NewResolver(f, "devproxy/test")
	r.now = func() time.Time { return now }
	return r
}

func TestResolver(t *testing.T) {
	head := strings.Repeat("b", 40)
	f := &fakeDoer{body: refsFixture([]string{"v3.6.4", "4.0.0-beta", "4.1.0", "not-a-version"}, head)}
	r := newTestResolver(f, time.Unix(100, 0))
	ctx := context.Background()
	for _, tc := range []struct {
		selector string
		want     string
	}{
		{"", "4.1.0"},
		{"latest", "4.1.0"},
		{"3.6", "v3.6.4"},
		{"v3.6.4", "v3.6.4"},
		{"3.6.4", "v3.6.4"},
		{"main", "main"},
	} {
		got, err := r.Resolve(ctx, "owner", "repo", tc.selector)
		if err != nil || got != tc.want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", tc.selector, got, err, tc.want)
		}
	}
	if f.calls != 1 {
		t.Fatalf("calls = %d, want cached 1", f.calls)
	}
	if !strings.Contains(f.lastURL, "github.com/owner/repo.git/info/refs?service=git-upload-pack") {
		t.Fatalf("metadata URL = %q", f.lastURL)
	}
	r.now = func() time.Time { return time.Unix(100+301, 0) }
	if _, err := r.Resolve(ctx, "owner", "repo", "latest"); err != nil {
		t.Fatal(err)
	}
	if f.calls != 2 {
		t.Fatalf("calls after TTL = %d", f.calls)
	}
}

func TestResolverFallbackAndErrors(t *testing.T) {
	head := strings.Repeat("c", 40)
	f := &fakeDoer{body: refsFixture([]string{"latest", "stable"}, head)}
	r := newTestResolver(f, time.Unix(100, 0))
	if got, err := r.Resolve(context.Background(), "owner", "repo", "latest"); err != nil || got != head {
		t.Fatalf("fallback = %q, %v", got, err)
	}
	f.calls = 0
	f.status = http.StatusNotFound
	if _, err := r.Resolve(context.Background(), "owner", "missing", "latest"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("404 error = %v", err)
	}
	f.status = http.StatusTooManyRequests
	if _, err := r.Resolve(context.Background(), "owner", "limited", "latest"); !errors.Is(err, ErrRateLimit) {
		t.Fatalf("429 error = %v", err)
	}
	f.status = http.StatusInternalServerError
	if _, err := r.Resolve(context.Background(), "owner", "broken", "latest"); !errors.Is(err, ErrUpstream) {
		t.Fatalf("500 error = %v", err)
	}
}

func TestParseRelease(t *testing.T) {
	cases := []struct {
		rest    string
		owner   string
		repo    string
		version string
		asset   string
		url     string
	}{
		{"gh/rel/cli/cli@latest/gh_2.108.0_linux_amd64.tar.gz", "cli", "cli", "latest", "gh_2.108.0_linux_amd64.tar.gz", "https://github.com/cli/cli/releases/latest/download/gh_2.108.0_linux_amd64.tar.gz"},
		{"gh/rel/cli/cli@v2.108.0/gh_2.108.0_linux_amd64.tar.gz", "cli", "cli", "v2.108.0", "gh_2.108.0_linux_amd64.tar.gz", "https://github.com/cli/cli/releases/download/v2.108.0/gh_2.108.0_linux_amd64.tar.gz"},
		{"gh/rel/cli/cli/gh_2.108.0_linux_amd64.tar.gz", "cli", "cli", "", "gh_2.108.0_linux_amd64.tar.gz", "https://github.com/cli/cli/releases/latest/download/gh_2.108.0_linux_amd64.tar.gz"},
	}
	for _, tc := range cases {
		req, err := ParseRelease(tc.rest, "")
		if err != nil {
			t.Fatalf("ParseRelease(%q): %v", tc.rest, err)
		}
		if req.Owner != tc.owner || req.Repo != tc.repo || req.Version != tc.version || req.Asset != tc.asset {
			t.Errorf("ParseRelease(%q) = %+v", tc.rest, req)
		}
		if got := req.ReleaseURL(); got != tc.url {
			t.Errorf("ReleaseURL(%q) = %q, want %q", tc.rest, got, tc.url)
		}
	}
	for _, rest := range []string{
		"gh/rel/cli",
		"gh/rel/cli/cli",
		"gh/rel/cli/cli@latest/",
		"gh/rel/cli/cli@latest/../x",
		"gh/rel/cli/cli@bad ref/x",
	} {
		if _, err := ParseRelease(rest, ""); err == nil {
			t.Errorf("ParseRelease(%q) unexpectedly succeeded", rest)
		}
	}
}
