package rules

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// HostPattern matches an exact host, a *.domain wildcard, or an exact IP.
type HostPattern struct {
	pattern  string
	wildcard bool
}

func CompileHost(raw string) (HostPattern, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return HostPattern{}, fmt.Errorf("host is empty")
	}
	if strings.HasPrefix(s, "*.") {
		suffix := strings.TrimPrefix(s, "*.")
		if suffix == "" || strings.ContainsAny(suffix, "/:@") || !validDNSName(suffix) {
			return HostPattern{}, fmt.Errorf("invalid wildcard host %q", raw)
		}
		return HostPattern{pattern: suffix, wildcard: true}, nil
	}
	if strings.ContainsAny(s, "/ @") || strings.Contains(s, "*") {
		return HostPattern{}, fmt.Errorf("invalid host %q", raw)
	}
	candidate := strings.Trim(s, "[]")
	if ip, err := netip.ParseAddr(candidate); err == nil {
		return HostPattern{pattern: ip.String()}, nil
	}
	if !validDNSName(s) {
		return HostPattern{}, fmt.Errorf("invalid host %q", raw)
	}
	return HostPattern{pattern: s}, nil
}

func (p HostPattern) String() string {
	if p.wildcard {
		return "*." + p.pattern
	}
	return p.pattern
}

func (p HostPattern) Match(host string) bool {
	h := NormalizeHost(host)
	if h == "" {
		return false
	}
	if p.wildcard {
		return strings.HasSuffix(h, "."+p.pattern) && h != p.pattern
	}
	return h == p.pattern
}

// NormalizeHost lowercases, strips a trailing dot and brackets, and
// canonicalizes IP literals.
func NormalizeHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimRight(h, ".")
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.String()
	}
	return h
}

func validDNSName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
				continue
			}
			return false
		}
	}
	return true
}

// Rule is a compiled host + path-glob allow rule.
type Rule struct {
	Name        string
	Host        HostPattern
	Path        *regexp.Regexp
	PathPattern string
	Enabled     bool
}

func CompileRule(name, host, path string, enabled bool) (Rule, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Rule{}, fmt.Errorf("rule name is empty")
	}
	hp, err := CompileHost(host)
	if err != nil {
		return Rule{}, fmt.Errorf("rule %q: %w", name, err)
	}
	if path == "" {
		path = "/**"
	}
	if !strings.HasPrefix(path, "/") {
		return Rule{}, fmt.Errorf("rule %q: path must start with /", name)
	}
	re, err := compileGlob(path)
	if err != nil {
		return Rule{}, fmt.Errorf("rule %q: %w", name, err)
	}
	return Rule{Name: name, Host: hp, Path: re, PathPattern: path, Enabled: enabled}, nil
}

func (r Rule) Match(host, decodedPath string) bool {
	return r.Enabled && r.Host.Match(host) && r.Path.MatchString(decodedPath)
}

// HasHost reports whether an enabled rule targets the host. It is used to
// re-check path restrictions on redirect targets that are themselves covered
// by a rule.
func HasHost(rs []Rule, host string) bool {
	for _, r := range rs {
		if r.Enabled && r.Host.Match(host) {
			return true
		}
	}
	return false
}

func Match(rs []Rule, host, decodedPath string) bool {
	for _, r := range rs {
		if r.Match(host, decodedPath) {
			return true
		}
	}
	return false
}

func compileGlob(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				b.WriteString(".*")
				i += 2
			} else {
				b.WriteString("[^/]*")
				i++
			}
		case '?':
			b.WriteString("[^/]")
			i++
		default:
			b.WriteString(regexp.QuoteMeta(string(pattern[i])))
			i++
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("invalid path glob %q: %w", pattern, err)
	}
	return re, nil
}

// RedirectAllowed applies the shared redirect policy. fromHost is the host of
// the previous hop, toHost is the redirect target. Blocked hosts are checked
// before same-host/open rules.
func RedirectAllowed(fromHost, toHost string, allowed []HostPattern, open bool, blocked []HostPattern) bool {
	from := NormalizeHost(fromHost)
	to := NormalizeHost(toHost)
	if from == "" || to == "" {
		return false
	}
	for _, b := range blocked {
		if b.Match(to) {
			return false
		}
	}
	if to == from || (!isIP(from) && strings.HasSuffix(to, "."+from)) {
		return true
	}
	if to == "githubusercontent.com" || strings.HasSuffix(to, ".githubusercontent.com") {
		return true
	}
	for _, p := range allowed {
		if p.Match(to) {
			return true
		}
	}
	return open
}

func isIP(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}
