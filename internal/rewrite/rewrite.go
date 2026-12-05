package rewrite

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"devproxy/internal/rules"
)

var (
	ErrInvalid   = errors.New("invalid upstream URL")
	ErrForbidden = errors.New("forbidden upstream target")
	ErrTooLong   = errors.New("upstream URL too long")
)

const MaxURLLength = 8192

var schemeRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*)://`)

type Target struct {
	Scheme       string
	Host         string
	HostPort     string
	Port         int
	Path         string
	EscapedPath  string
	RawQuery     string
	OriginalHost string
	OriginalPath string
	Rewritten    bool
}

func (t *Target) URLString() string {
	var b strings.Builder
	b.WriteString(t.Scheme)
	b.WriteString("://")
	b.WriteString(t.HostPort)
	b.WriteString(t.EscapedPath)
	if t.RawQuery != "" {
		b.WriteByte('?')
		b.WriteString(t.RawQuery)
	}
	return b.String()
}

func Parse(rest, rawQuery string, allowedSchemes map[string]bool, allowedPorts map[int]bool) (*Target, error) {
	if rest == "" {
		return nil, fmt.Errorf("%w: empty upstream URL", ErrInvalid)
	}
	if len(rest)+len(rawQuery) > MaxURLLength {
		return nil, fmt.Errorf("%w: length exceeds %d", ErrTooLong, MaxURLLength)
	}
	if m := schemeRE.FindStringSubmatch(rest); m != nil {
		switch strings.ToLower(m[1]) {
		case "http", "https":
		default:
			return nil, fmt.Errorf("%w: scheme %q", ErrForbidden, m[1])
		}
	}

	rawURL, err := withScheme(rest)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: embedded query/fragment", ErrInvalid)
	}
	scheme := strings.ToLower(u.Scheme)
	if !allowedSchemes[scheme] {
		return nil, fmt.Errorf("%w: scheme %q", ErrForbidden, scheme)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: userinfo", ErrInvalid)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("%w: empty host", ErrInvalid)
	}
	if strings.ContainsAny(u.Host, " \t\r\n\x00") {
		return nil, fmt.Errorf("%w: host control characters", ErrInvalid)
	}
	host := rules.NormalizeHost(u.Hostname())
	if host == "" {
		return nil, fmt.Errorf("%w: empty host", ErrInvalid)
	}
	port, err := urlPort(u, scheme)
	if err != nil {
		return nil, err
	}
	if !allowedPorts[port] {
		return nil, fmt.Errorf("%w: port %d", ErrForbidden, port)
	}
	if host == "ghcr.io" {
		return nil, fmt.Errorf("%w: ghcr.io is registry-only", ErrForbidden)
	}

	escapedPath := u.EscapedPath()
	if escapedPath == "" {
		escapedPath = "/"
	}
	if escapedPath[0] != '/' {
		return nil, fmt.Errorf("%w: path must be absolute", ErrInvalid)
	}
	if hasBadRaw(escapedPath) || hasBadRaw(rawQuery) {
		return nil, fmt.Errorf("%w: control character or backslash", ErrInvalid)
	}
	decodedPath, err := url.PathUnescape(escapedPath)
	if err != nil {
		return nil, fmt.Errorf("%w: path escape: %v", ErrInvalid, err)
	}
	decodedPath, err = validatePath(decodedPath)
	if err != nil {
		return nil, err
	}
	if rawQuery != "" {
		q, err := url.QueryUnescape(rawQuery)
		if err != nil {
			return nil, fmt.Errorf("%w: query escape: %v", ErrInvalid, err)
		}
		if hasBadDecoded(q) {
			return nil, fmt.Errorf("%w: query control character", ErrInvalid)
		}
	}

	originalHost := host
	originalPath := decodedPath
	host2, escaped2, rewritten := rewriteSite(host, escapedPath)
	if host2 == "ghcr.io" {
		return nil, fmt.Errorf("%w: ghcr.io is registry-only", ErrForbidden)
	}
	if rewritten {
		decodedPath, err = url.PathUnescape(escaped2)
		if err != nil {
			return nil, fmt.Errorf("%w: rewritten path: %v", ErrInvalid, err)
		}
		decodedPath, err = validatePath(decodedPath)
		if err != nil {
			return nil, err
		}
		host = host2
		escapedPath = escaped2
	}

	hostPort := buildHostPort(host, u.Port(), scheme)
	return &Target{
		Scheme:       scheme,
		Host:         host,
		HostPort:     hostPort,
		Port:         port,
		Path:         decodedPath,
		EscapedPath:  escapedPath,
		RawQuery:     rawQuery,
		OriginalHost: originalHost,
		OriginalPath: originalPath,
		Rewritten:    rewritten,
	}, nil
}

func withScheme(rest string) (string, error) {
	lower := strings.ToLower(rest)
	switch {
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "http://"):
		return rest, nil
	case strings.HasPrefix(lower, "https:/"):
		return "https://" + rest[len("https:/"):], nil
	case strings.HasPrefix(lower, "http:/"):
		return "http://" + rest[len("http:/"):], nil
	default:
		return "https://" + rest, nil
	}
}

func urlPort(u *url.URL, scheme string) (int, error) {
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return 0, fmt.Errorf("%w: invalid port", ErrInvalid)
		}
		return n, nil
	}
	switch scheme {
	case "http":
		return 80, nil
	case "https":
		return 443, nil
	default:
		return 0, fmt.Errorf("%w: unsupported scheme", ErrInvalid)
	}
}

func buildHostPort(host, explicitPort, _ string) string {
	if explicitPort != "" {
		return net.JoinHostPort(host, explicitPort)
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

func validatePath(decodedPath string) (string, error) {
	if decodedPath == "" {
		decodedPath = "/"
	}
	if decodedPath[0] != '/' {
		return "", fmt.Errorf("%w: path must be absolute", ErrInvalid)
	}
	if hasBadDecoded(decodedPath) {
		return "", fmt.Errorf("%w: path control character or backslash", ErrInvalid)
	}
	for _, seg := range strings.Split(decodedPath, "/") {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: dot segment", ErrInvalid)
		}
	}
	return decodedPath, nil
}

func hasBadRaw(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '\\' || b == 0 || b < 0x20 || b == 0x7f {
			return true
		}
	}
	return false
}

func hasBadDecoded(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r == '\\' || r == 0 || r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func rewriteSite(host, escapedPath string) (string, string, bool) {
	seg := strings.Split(escapedPath, "/")
	switch host {
	case "github.com":
		if len(seg) >= 6 && (seg[3] == "blob" || seg[3] == "raw") {
			out := append([]string{""}, seg[1], seg[2])
			out = append(out, seg[4:]...)
			return "raw.githubusercontent.com", strings.Join(out, "/"), true
		}
	case "gitlab.com":
		for i := 1; i+1 < len(seg); i++ {
			if seg[i] == "-" && seg[i+1] == "blob" {
				out := append([]string(nil), seg...)
				out[i+1] = "raw"
				return host, strings.Join(out, "/"), true
			}
		}
	case "codeberg.org", "gitea.com":
		for i := 1; i+1 < len(seg); i++ {
			if seg[i] == "src" && (seg[i+1] == "branch" || seg[i+1] == "tag" || seg[i+1] == "commit") {
				out := append([]string(nil), seg...)
				out[i] = "raw"
				return host, strings.Join(out, "/"), true
			}
		}
	}
	return host, escapedPath, false
}
