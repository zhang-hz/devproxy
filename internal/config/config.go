package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/BurntSushi/toml"

	"devproxy/internal/auth"
	"devproxy/internal/limiter"
	"devproxy/internal/rules"
)

var (
	tokenNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	tokenRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{14,62}[a-z0-9]$`)
)

const (
	DefaultQPS           = 10
	DefaultDailyRequests = 5000
	DefaultDailyBytes    = 5368709120
	DefaultConcurrency   = 16
	DefaultGlobalMax     = 64
	DefaultMaxRedirects  = 10
)

type Config struct {
	FileListen        string        `toml:"file_listen"`
	RegistryListen    string        `toml:"registry_listen"`
	RegistryPublicURL string        `toml:"registry_public_url"`
	Open              bool          `toml:"open"`
	AllowedSchemes    []string      `toml:"allowed_schemes"`
	AllowedPorts      []int         `toml:"allowed_ports"`
	MaxRedirects      int           `toml:"max_redirects"`
	RedirectHosts     []string      `toml:"redirect_hosts"`
	TrustedProxies    []string      `toml:"trusted_proxies"`
	QuotaTimezone     string        `toml:"quota_timezone"`
	Limits            LimitsConfig  `toml:"limits"`
	Tokens            []TokenConfig `toml:"tokens"`
	Rules             []RuleConfig  `toml:"rules"`
}

type LimitsConfig struct {
	DefaultQPS            int   `toml:"default_qps"`
	DefaultDailyRequests  int64 `toml:"default_daily_requests"`
	DefaultDailyBytes     int64 `toml:"default_daily_bytes"`
	DefaultMaxConcurrency int   `toml:"default_max_concurrency"`
	GlobalMaxConcurrency  int   `toml:"global_max_concurrency"`
}

type TokenConfig struct {
	Name           string `toml:"name"`
	Secret         string `toml:"secret"`
	Enabled        *bool  `toml:"enabled"`
	ExpiresAt      string `toml:"expires_at"`
	QPS            *int   `toml:"qps"`
	DailyRequests  *int64 `toml:"daily_requests"`
	DailyBytes     *int64 `toml:"daily_bytes"`
	MaxConcurrency *int   `toml:"max_concurrency"`
}

type RuleConfig struct {
	Name    string `toml:"name"`
	Host    string `toml:"host"`
	Path    string `toml:"path"`
	Enabled *bool  `toml:"enabled"`
}

type Snapshot struct {
	FileListen           string
	RegistryListen       string
	RegistryPublicURL    string
	Open                 bool
	AllowedSchemes       map[string]bool
	AllowedPorts         map[int]bool
	MaxRedirects         int
	RedirectHosts        []rules.HostPattern
	TrustedProxies       []netip.Prefix
	QuotaLocation        *time.Location
	Tokens               *auth.Index
	Rules                []rules.Rule
	DefaultLimits        limiter.Limits
	GlobalMaxConcurrency int
}

type Loaded struct {
	Snapshot *Snapshot
	Warnings []string
}

func defaults() Config {
	return Config{
		AllowedSchemes: []string{"https"},
		AllowedPorts:   []int{443},
		MaxRedirects:   DefaultMaxRedirects,
		TrustedProxies: []string{"127.0.0.1/32", "::1/128"},
		QuotaTimezone:  "Asia/Shanghai",
		Limits: LimitsConfig{
			DefaultQPS:            DefaultQPS,
			DefaultDailyRequests:  DefaultDailyRequests,
			DefaultDailyBytes:     DefaultDailyBytes,
			DefaultMaxConcurrency: DefaultConcurrency,
			GlobalMaxConcurrency:  DefaultGlobalMax,
		},
	}
}

func Load(path string) (*Loaded, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat config: %w", err)
	}
	cfg := defaults()
	md, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		return nil, fmt.Errorf("unknown config keys: %v", unknown)
	}
	// Arrays absent from the document need explicit defaults. The pre-filled
	// slices are not relied on because a present-but-empty array is an error.
	if !md.IsDefined("allowed_schemes") {
		cfg.AllowedSchemes = []string{"https"}
	}
	if !md.IsDefined("allowed_ports") {
		cfg.AllowedPorts = []int{443}
	}
	if !md.IsDefined("max_redirects") {
		cfg.MaxRedirects = DefaultMaxRedirects
	}
	if !md.IsDefined("trusted_proxies") {
		cfg.TrustedProxies = []string{"127.0.0.1/32", "::1/128"}
	}
	if !md.IsDefined("quota_timezone") || cfg.QuotaTimezone == "" {
		cfg.QuotaTimezone = "Asia/Shanghai"
	}

	if perm := info.Mode().Perm(); perm&0o007 != 0 || perm&0o030 != 0 {
		return nil, fmt.Errorf("config file permissions must be 0600 or 0640 (got %04o)", perm)
	}
	warnings := []string{}
	snap, err := build(&cfg, &warnings)
	if err != nil {
		return nil, err
	}
	return &Loaded{Snapshot: snap, Warnings: warnings}, nil
}

func build(cfg *Config, warnings *[]string) (*Snapshot, error) {
	if cfg.FileListen == "" {
		return nil, fmt.Errorf("file_listen is required")
	}
	if cfg.RegistryListen == "" {
		return nil, fmt.Errorf("registry_listen is required")
	}
	if cfg.FileListen == cfg.RegistryListen {
		return nil, fmt.Errorf("file_listen and registry_listen must differ")
	}
	fileHost, _, err := splitListen(cfg.FileListen)
	if err != nil {
		return nil, fmt.Errorf("file_listen: %w", err)
	}
	registryHost, _, err := splitListen(cfg.RegistryListen)
	if err != nil {
		return nil, fmt.Errorf("registry_listen: %w", err)
	}
	if !isLoopbackHost(fileHost) {
		*warnings = append(*warnings, fmt.Sprintf("file_listen %q is not loopback", cfg.FileListen))
	}
	if !isLoopbackHost(registryHost) {
		*warnings = append(*warnings, fmt.Sprintf("registry_listen %q is not loopback", cfg.RegistryListen))
	}

	publicOrigin, err := parseOrigin(cfg.RegistryPublicURL)
	if err != nil {
		return nil, fmt.Errorf("registry_public_url: %w", err)
	}
	if strings.HasPrefix(publicOrigin, "http://") {
		*warnings = append(*warnings, "registry_public_url uses http, not https")
	}

	schemes, err := normalizeSchemes(cfg.AllowedSchemes)
	if err != nil {
		return nil, err
	}
	ports, err := normalizePorts(cfg.AllowedPorts)
	if err != nil {
		return nil, err
	}
	if schemes["http"] && !ports[80] {
		return nil, fmt.Errorf("allowed_schemes includes http but allowed_ports omits 80")
	}
	if cfg.MaxRedirects < 0 || cfg.MaxRedirects > 20 {
		return nil, fmt.Errorf("max_redirects must be between 0 and 20")
	}

	redirectHosts := make([]rules.HostPattern, 0, len(cfg.RedirectHosts))
	for _, raw := range cfg.RedirectHosts {
		hp, err := rules.CompileHost(raw)
		if err != nil {
			return nil, fmt.Errorf("redirect_hosts: %w", err)
		}
		redirectHosts = append(redirectHosts, hp)
	}

	trusted, err := parseTrusted(cfg.TrustedProxies)
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(cfg.QuotaTimezone)
	if err != nil {
		return nil, fmt.Errorf("quota_timezone: %w", err)
	}

	defLimits := limiter.Limits{
		QPS:            cfg.Limits.DefaultQPS,
		DailyRequests:  cfg.Limits.DefaultDailyRequests,
		DailyBytes:     cfg.Limits.DefaultDailyBytes,
		MaxConcurrency: cfg.Limits.DefaultMaxConcurrency,
	}
	if err := validateLimits(defLimits); err != nil {
		return nil, fmt.Errorf("limits: %w", err)
	}
	if cfg.Limits.GlobalMaxConcurrency < 0 {
		return nil, fmt.Errorf("global_max_concurrency must be >= 0")
	}

	idx := auth.NewIndex()
	names := make(map[string]bool)
	for i, tc := range cfg.Tokens {
		if !tokenNameRE.MatchString(tc.Name) {
			return nil, fmt.Errorf("tokens[%d].name is invalid", i)
		}
		if names[tc.Name] {
			return nil, fmt.Errorf("duplicate token name %q", tc.Name)
		}
		names[tc.Name] = true
		if !tokenRE.MatchString(tc.Secret) {
			return nil, fmt.Errorf("tokens[%d].secret does not match token format", i)
		}
		enabled := true
		if tc.Enabled != nil {
			enabled = *tc.Enabled
		}
		var expiresAt time.Time
		if tc.ExpiresAt != "" {
			expiresAt, err = time.Parse(time.RFC3339, tc.ExpiresAt)
			if err != nil {
				return nil, fmt.Errorf("tokens[%d].expires_at: %w", i, err)
			}
		}
		limits := defLimits
		if tc.QPS != nil {
			limits.QPS = *tc.QPS
		}
		if tc.DailyRequests != nil {
			limits.DailyRequests = *tc.DailyRequests
		}
		if tc.DailyBytes != nil {
			limits.DailyBytes = *tc.DailyBytes
		}
		if tc.MaxConcurrency != nil {
			limits.MaxConcurrency = *tc.MaxConcurrency
		}
		if err := validateLimits(limits); err != nil {
			return nil, fmt.Errorf("tokens[%d]: %w", i, err)
		}
		tok := auth.NewToken(tc.Name, tc.Secret, enabled, expiresAt, limits)
		if err := idx.Add(tok); err != nil {
			return nil, fmt.Errorf("tokens[%d]: %w", i, err)
		}
	}

	compiledRules := make([]rules.Rule, 0, len(cfg.Rules))
	ruleNames := make(map[string]bool)
	for i, rc := range cfg.Rules {
		if ruleNames[rc.Name] {
			return nil, fmt.Errorf("duplicate rule name %q", rc.Name)
		}
		ruleNames[rc.Name] = true
		enabled := true
		if rc.Enabled != nil {
			enabled = *rc.Enabled
		}
		rule, err := rules.CompileRule(rc.Name, rc.Host, rc.Path, enabled)
		if err != nil {
			return nil, fmt.Errorf("rules[%d]: %w", i, err)
		}
		compiledRules = append(compiledRules, rule)
	}

	if idx.Len() == 0 {
		*warnings = append(*warnings, "no tokens configured; all requests will be 401")
	}
	if len(compiledRules) == 0 && !cfg.Open {
		*warnings = append(*warnings, "no rules configured and open=false; all proxy requests will be 403")
	}
	if cfg.Open {
		*warnings = append(*warnings, "open=true; rules are bypassed for both entries")
	}
	if schemes["http"] {
		*warnings = append(*warnings, "file entry allows http")
	}

	snap := &Snapshot{
		FileListen:           cfg.FileListen,
		RegistryListen:       cfg.RegistryListen,
		RegistryPublicURL:    publicOrigin,
		Open:                 cfg.Open,
		AllowedSchemes:       schemes,
		AllowedPorts:         ports,
		MaxRedirects:         cfg.MaxRedirects,
		RedirectHosts:        redirectHosts,
		TrustedProxies:       trusted,
		QuotaLocation:        loc,
		Tokens:               idx,
		Rules:                compiledRules,
		DefaultLimits:        defLimits,
		GlobalMaxConcurrency: cfg.Limits.GlobalMaxConcurrency,
	}
	return snap, nil
}

func splitListen(addr string) (host string, port int, err error) {
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, err
	}
	if h == "" {
		return "", 0, fmt.Errorf("host is required")
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return "", 0, fmt.Errorf("port must be 1-65535")
	}
	return h, n, nil
}

func isLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func parseOrigin(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("scheme must be http or https")
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("host is required")
	}
	if u.User != nil {
		return "", fmt.Errorf("userinfo is not allowed")
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("path is not allowed")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("query/fragment is not allowed")
	}
	return u.Scheme + "://" + u.Host, nil
}

func normalizeSchemes(in []string) (map[string]bool, error) {
	out := make(map[string]bool, len(in))
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "http" && s != "https" {
			return nil, fmt.Errorf("allowed_schemes contains %q", s)
		}
		out[s] = true
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("allowed_schemes must not be empty")
	}
	return out, nil
}

func normalizePorts(in []int) (map[int]bool, error) {
	out := make(map[int]bool, len(in))
	for _, p := range in {
		if p < 1 || p > 65535 {
			return nil, fmt.Errorf("allowed_ports contains %d", p)
		}
		out[p] = true
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("allowed_ports must not be empty")
	}
	return out, nil
}

func parseTrusted(in []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(in))
	for _, raw := range in {
		if p, err := netip.ParsePrefix(raw); err == nil {
			out = append(out, p)
			continue
		}
		a, err := netip.ParseAddr(raw)
		if err != nil {
			return nil, fmt.Errorf("trusted_proxies contains %q", raw)
		}
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

func validateLimits(l limiter.Limits) error {
	if l.QPS < 0 || l.DailyRequests < 0 || l.DailyBytes < 0 || l.MaxConcurrency < 0 {
		return fmt.Errorf("quota values must be >= 0")
	}
	return nil
}

func (s *Snapshot) Lookup(secret string) (*auth.Token, bool) {
	if s == nil || s.Tokens == nil {
		return nil, false
	}
	return s.Tokens.Lookup(secret)
}

func (s *Snapshot) MatchRules(host, path string) bool {
	if s == nil {
		return false
	}
	return rules.Match(s.Rules, host, path)
}

// RedirectPathAllowed re-checks path rules for a redirect target that is
// already covered by an enabled rule. Hosts without rules (for example
// GitHub's object CDN) remain governed by the redirect host policy.
func (s *Snapshot) RedirectPathAllowed(host, path string) bool {
	if s == nil || s.Open {
		return true
	}
	if !rules.HasHost(s.Rules, host) {
		return true
	}
	if path == "" {
		path = "/"
	}
	return s.MatchRules(host, path)
}

func (s *Snapshot) IsSchemeAllowed(scheme string) bool {
	return s != nil && s.AllowedSchemes[strings.ToLower(scheme)]
}

func (s *Snapshot) IsPortAllowed(port int) bool {
	return s != nil && s.AllowedPorts[port]
}

func (s *Snapshot) RedirectAllowed(fromHost, toHost string, blocked []rules.HostPattern) bool {
	if s == nil {
		return false
	}
	return rules.RedirectAllowed(fromHost, toHost, s.RedirectHosts, s.Open, blocked)
}

func (s *Snapshot) IsTrustedProxy(ip netip.Addr) bool {
	if s == nil {
		return false
	}
	for _, p := range s.TrustedProxies {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (s *Snapshot) TokenCount() int {
	if s == nil || s.Tokens == nil {
		return 0
	}
	return s.Tokens.Len()
}

func (s *Snapshot) RuleCount() int {
	if s == nil {
		return 0
	}
	return len(s.Rules)
}

func (s *Snapshot) Summary() string {
	return fmt.Sprintf("listeners=%s,%s registry_origin=%s open=%t tokens=%d rules=%d",
		s.FileListen, s.RegistryListen, s.RegistryPublicURL, s.Open, s.TokenCount(), s.RuleCount())
}

// SortedWarnings returns warnings in stable order for check output.
func (l *Loaded) SortedWarnings() []string {
	out := append([]string(nil), l.Warnings...)
	sort.Strings(out)
	return out
}
