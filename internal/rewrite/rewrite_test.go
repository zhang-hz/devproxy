package rewrite

import (
	"errors"
	"strings"
	"testing"
)

func allowed() (map[string]bool, map[int]bool) {
	return map[string]bool{"https": true, "http": true}, map[int]bool{80: true, 443: true}
}

func mustParse(t *testing.T, rest, query string) *Target {
	t.Helper()
	s, p := allowed()
	target, err := Parse(rest, query, s, p)
	if err != nil {
		t.Fatalf("Parse(%q): %v", rest, err)
	}
	return target
}

func TestParseForms(t *testing.T) {
	query := "a=1&b=2"
	cases := []string{
		"https://raw.githubusercontent.com/o/r/main/a.txt",
		"https:/raw.githubusercontent.com/o/r/main/a.txt",
		"raw.githubusercontent.com/o/r/main/a.txt",
	}
	for _, rest := range cases {
		target := mustParse(t, rest, query)
		if target.Scheme != "https" || target.Host != "raw.githubusercontent.com" || target.Path != "/o/r/main/a.txt" {
			t.Errorf("%q parsed as %+v", rest, target)
		}
		if target.RawQuery != query || !strings.HasSuffix(target.URLString(), "?a=1&b=2") {
			t.Errorf("%q query lost: %q", rest, target.URLString())
		}
	}
	httpTarget := mustParse(t, "http://example.com/x", "")
	if httpTarget.Scheme != "http" || httpTarget.Port != 80 {
		t.Fatalf("http target = %+v", httpTarget)
	}
}

func TestRewrite(t *testing.T) {
	cases := []struct {
		rest    string
		host    string
		path    string
		rewrite bool
	}{
		{"https://github.com/o/r/blob/main/a.txt", "raw.githubusercontent.com", "/o/r/main/a.txt", true},
		{"https://github.com/o/r/raw/refs/heads/main/a.txt", "raw.githubusercontent.com", "/o/r/refs/heads/main/a.txt", true},
		{"https://github.com/o/r/releases/download/v1/a.tgz", "github.com", "/o/r/releases/download/v1/a.tgz", false},
		{"https://github.com/o/r/archive/refs/tags/v1.zip", "github.com", "/o/r/archive/refs/tags/v1.zip", false},
		{"https://gitlab.com/g/p/-/blob/main/a.txt", "gitlab.com", "/g/p/-/raw/main/a.txt", true},
		{"https://codeberg.org/o/r/src/branch/main/a.txt", "codeberg.org", "/o/r/raw/branch/main/a.txt", true},
		{"https://gitea.com/o/r/src/tag/v1/a.txt", "gitea.com", "/o/r/raw/tag/v1/a.txt", true},
		{"https://example.com/a.txt", "example.com", "/a.txt", false},
	}
	for _, tc := range cases {
		target := mustParse(t, tc.rest, "")
		if target.Host != tc.host || target.Path != tc.path || target.Rewritten != tc.rewrite {
			t.Errorf("%q => host=%q path=%q rewritten=%v", tc.rest, target.Host, target.Path, target.Rewritten)
		}
	}
}

func TestPathSafety(t *testing.T) {
	s, p := allowed()
	cases := []struct {
		rest string
		err  error
	}{
		{"https://example.com/a/../b", ErrInvalid},
		{"https://example.com/a/%2e%2e/b", ErrInvalid},
		{"https://example.com/a\\b", ErrInvalid},
		{"https://example.com/a%00b", ErrInvalid},
		{"https://user:pass@example.com/a", ErrInvalid},
		{"https://example.com:8443/a", ErrForbidden},
		{"https://ghcr.io/v2/", ErrForbidden},
		{"//example.com/a", ErrInvalid},
		{"https://example.com/a?b=1", ErrInvalid},
		{strings.Repeat("a", MaxURLLength+1), ErrTooLong},
	}
	for _, tc := range cases {
		_, err := Parse(tc.rest, "", s, p)
		if !errors.Is(err, tc.err) {
			t.Errorf("Parse(%q) error = %v, want %v", tc.rest, err, tc.err)
		}
	}
}

func TestEncodedPathPreserved(t *testing.T) {
	target := mustParse(t, "https://example.com/a%20b", "x=1")
	if target.Path != "/a b" || !strings.Contains(target.URLString(), "/a%20b") {
		t.Fatalf("encoded path not preserved: %+v, %q", target, target.URLString())
	}
	if target.OriginalHost != "example.com" || target.OriginalPath != "/a b" {
		t.Fatalf("original fields wrong: %+v", target)
	}
}
