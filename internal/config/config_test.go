package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"devproxy/internal/rules"
)

const validConfig = `
file_listen = "127.0.0.1:18080"
registry_listen = "127.0.0.1:18081"
registry_public_url = "https://ghcr.example.com"

[[tokens]]
name = "main"
secret = "dp-00000000000000000000000000000000"

[[rules]]
name = "raw"
host = "raw.githubusercontent.com"
path = "/o/r/**"
`

func writeConfig(t *testing.T, text string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadValid(t *testing.T) {
	loaded, err := Load(writeConfig(t, validConfig, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	s := loaded.Snapshot
	if s.FileListen != "127.0.0.1:18080" || s.RegistryListen != "127.0.0.1:18081" {
		t.Fatalf("listeners = %+v", s)
	}
	if s.RegistryPublicURL != "https://ghcr.example.com" {
		t.Fatalf("origin = %q", s.RegistryPublicURL)
	}
	if !s.AllowedSchemes["https"] || !s.AllowedPorts[443] {
		t.Fatalf("defaults = %+v %+v", s.AllowedSchemes, s.AllowedPorts)
	}
	if s.MaxRedirects != 10 {
		t.Fatalf("max redirects = %d", s.MaxRedirects)
	}
	if s.DefaultLimits.MaxConcurrency != 16 {
		t.Fatalf("default max concurrency = %d", s.DefaultLimits.MaxConcurrency)
	}
	if s.TokenCount() != 1 || s.RuleCount() != 1 {
		t.Fatalf("counts = %d %d", s.TokenCount(), s.RuleCount())
	}
	tok, ok := s.Lookup("dp-00000000000000000000000000000000")
	if !ok || tok.Name != "main" || !tok.Active(nowForTest()) {
		t.Fatalf("token = %+v, ok=%v", tok, ok)
	}
	if !s.MatchRules("raw.githubusercontent.com", "/o/r/main/a.txt") {
		t.Fatal("rule did not match")
	}
	if len(loaded.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", loaded.Warnings)
	}
}

func TestLoadUnknownField(t *testing.T) {
	_, err := Load(writeConfig(t, validConfig+"\nbogus = true\n", 0o600))
	if err == nil || !strings.Contains(err.Error(), "unknown config keys") {
		t.Fatalf("error = %v", err)
	}
}

func TestLoadDefaultsAndOverrides(t *testing.T) {
	cfg := `
file_listen = "127.0.0.1:18080"
registry_listen = "127.0.0.1:18081"
registry_public_url = "https://ghcr.example.com"
allowed_schemes = ["https", "http"]
allowed_ports = [443, 80]
redirect_hosts = ["assets.example.com", "*.cdn.example.com"]
trusted_proxies = ["127.0.0.1/32"]

[limits]
default_qps = 3

[[tokens]]
name = "main"
secret = "dp-00000000000000000000000000000000"
enabled = false
qps = 0
daily_requests = 7

[[rules]]
name = "all"
host = "*.example.com"
path = "/**"
enabled = false
`
	loaded, err := Load(writeConfig(t, cfg, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	s := loaded.Snapshot
	if !s.AllowedSchemes["http"] || !s.AllowedPorts[80] {
		t.Fatal("http not enabled")
	}
	if len(s.RedirectHosts) != 2 {
		t.Fatalf("redirect hosts = %v", s.RedirectHosts)
	}
	tok, _ := s.Lookup("dp-00000000000000000000000000000000")
	if tok.Active(nowForTest()) {
		t.Fatal("disabled token active")
	}
	if tok.Limits.QPS != 0 || tok.Limits.DailyRequests != 7 {
		t.Fatalf("token limits = %+v", tok.Limits)
	}
	if tok.Limits.DailyBytes != DefaultDailyBytes || tok.Limits.MaxConcurrency != DefaultConcurrency {
		t.Fatalf("inherited limits = %+v", tok.Limits)
	}
	if s.Rules[0].Enabled {
		t.Fatal("disabled rule enabled")
	}
	if s.MaxRedirects != 10 {
		t.Fatalf("max redirects = %d", s.MaxRedirects)
	}
	if s.DefaultLimits.MaxConcurrency != 16 {
		t.Fatalf("default max concurrency = %d", s.DefaultLimits.MaxConcurrency)
	}
}

func TestLoadErrors(t *testing.T) {
	base := validConfig
	cases := []struct {
		name string
		text string
		want string
	}{
		{"missing file listener", strings.Replace(base, "file_listen = \"127.0.0.1:18080\"", "", 1), "file_listen is required"},
		{"missing registry listener", strings.Replace(base, "registry_listen = \"127.0.0.1:18081\"", "", 1), "registry_listen is required"},
		{"same listeners", strings.Replace(base, "registry_listen = \"127.0.0.1:18081\"", "registry_listen = \"127.0.0.1:18080\"", 1), "must differ"},
		{"missing origin", strings.Replace(base, "registry_public_url = \"https://ghcr.example.com\"", "", 1), "registry_public_url"},
		{"origin path", strings.Replace(base, "https://ghcr.example.com", "https://ghcr.example.com/x", 1), "path is not allowed"},
		{"origin query", strings.Replace(base, "https://ghcr.example.com", "https://ghcr.example.com?x=1", 1), "query/fragment"},
		{"origin fragment", strings.Replace(base, "https://ghcr.example.com", "https://ghcr.example.com#x", 1), "query/fragment"},
		{"origin userinfo", strings.Replace(base, "https://ghcr.example.com", "https://u:p@ghcr.example.com", 1), "userinfo"},
		{"origin relative", strings.Replace(base, "https://ghcr.example.com", "ghcr.example.com", 1), "registry_public_url"},
		{"http missing 80", strings.Replace(base, "registry_public_url = \"https://ghcr.example.com\"", "registry_public_url = \"https://ghcr.example.com\"\nallowed_schemes = [\"http\"]\nallowed_ports = [443]", 1), "omits 80"},
		{"bad scheme", strings.Replace(base, "registry_public_url = \"https://ghcr.example.com\"", "registry_public_url = \"https://ghcr.example.com\"\nallowed_schemes = [\"ftp\"]", 1), "allowed_schemes"},
		{"bad port", strings.Replace(base, "registry_public_url = \"https://ghcr.example.com\"", "registry_public_url = \"https://ghcr.example.com\"\nallowed_ports = [0]", 1), "allowed_ports"},
		{"bad redirects", strings.Replace(base, "registry_public_url = \"https://ghcr.example.com\"", "registry_public_url = \"https://ghcr.example.com\"\nmax_redirects = 21", 1), "max_redirects"},
		{"bad proxy", strings.Replace(base, "registry_public_url = \"https://ghcr.example.com\"", "registry_public_url = \"https://ghcr.example.com\"\ntrusted_proxies = [\"bad\"]", 1), "trusted_proxies"},
		{"bad timezone", strings.Replace(base, "registry_public_url = \"https://ghcr.example.com\"", "registry_public_url = \"https://ghcr.example.com\"\nquota_timezone = \"Not/AZone\"", 1), "quota_timezone"},
		{"bad token", strings.Replace(base, "dp-00000000000000000000000000000000", "UPPER", 1), "secret"},
		{"empty token name", strings.Replace(base, "name = \"main\"", "name = \"\"", 1), "name is invalid"},
		{"bad expiry", strings.Replace(base, "secret = \"dp-00000000000000000000000000000000\"", "secret = \"dp-00000000000000000000000000000000\"\nexpires_at = \"not-time\"", 1), "expires_at"},
		{"duplicate token", base + "\n[[tokens]]\nname = \"other\"\nsecret = \"dp-00000000000000000000000000000000\"\n", "duplicate token"},
		{"bad rule", strings.Replace(base, "path = \"/o/r/**\"", "path = \"o/r\"", 1), "path must start with /"},
		{"bad rule host", strings.Replace(base, "host = \"raw.githubusercontent.com\"", "host = \"bad_host\"", 1), "rules[0]"},
		{"duplicate rule name", base + "\n[[rules]]\nname = \"raw\"\nhost = \"example.com\"\npath = \"/**\"\n", "duplicate rule name"},
		{"negative default qps", strings.Replace(base, "registry_public_url = \"https://ghcr.example.com\"", "registry_public_url = \"https://ghcr.example.com\"\n[limits]\ndefault_qps = -1", 1), "limits"},
		{"negative global", strings.Replace(base, "registry_public_url = \"https://ghcr.example.com\"", "registry_public_url = \"https://ghcr.example.com\"\n[limits]\nglobal_max_concurrency = -1", 1), "global_max_concurrency"},
		{"negative token quota", strings.Replace(base, "secret = \"dp-00000000000000000000000000000000\"", "secret = \"dp-00000000000000000000000000000000\"\nqps = -1", 1), "quota values"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tc.text, 0o600))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want contains %q", err, tc.want)
			}
		})
	}
}

func TestWarnings(t *testing.T) {
	cfg := `
file_listen = "0.0.0.0:18080"
registry_listen = "127.0.0.1:18081"
registry_public_url = "http://ghcr.example.com"
open = true
`
	path := writeConfig(t, cfg, 0o640)
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(loaded.Warnings, "\n")
	for _, want := range []string{"not loopback", "uses http", "no tokens", "open=true"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings missing %q: %v", want, loaded.Warnings)
		}
	}
	if len(loaded.SortedWarnings()) != len(loaded.Warnings) {
		t.Fatal("sorted warnings length mismatch")
	}
}

func TestSnapshotHelpers(t *testing.T) {
	loaded, err := Load(writeConfig(t, validConfig, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	s := loaded.Snapshot
	if !s.IsSchemeAllowed("HTTPS") || s.IsPortAllowed(8443) {
		t.Fatal("scheme/port helper")
	}
	if !s.IsTrustedProxy(parseAddr(t, "127.0.0.1")) || s.IsTrustedProxy(parseAddr(t, "8.8.8.8")) {
		t.Fatal("trusted proxy helper")
	}
	blocked, _ := rules.CompileHost("ghcr.io")
	if s.RedirectAllowed("github.com", "ghcr.io", []rules.HostPattern{blocked}) {
		t.Fatal("blocked redirect allowed")
	}
	if !s.RedirectAllowed("github.com", "objects.githubusercontent.com", nil) {
		t.Fatal("githubusercontent redirect denied")
	}
}

func nowForTest() time.Time { return time.Now() }

func parseAddr(t *testing.T, s string) netip.Addr {
	t.Helper()
	ip, err := netip.ParseAddr(s)
	if err != nil {
		t.Fatal(err)
	}
	return ip
}

func TestRedirectPathAllowed(t *testing.T) {
	loaded, err := Load(writeConfig(t, validConfig, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	s := loaded.Snapshot
	if !s.RedirectPathAllowed("raw.githubusercontent.com", "/o/r/main/a.txt") {
		t.Fatal("rule-allowed redirect path denied")
	}
	if s.RedirectPathAllowed("raw.githubusercontent.com", "/other/a.txt") {
		t.Fatal("rule-denied redirect path allowed")
	}
	if !s.RedirectPathAllowed("objects.githubusercontent.com", "/anything") {
		t.Fatal("host without rule denied")
	}
	s.Open = true
	if !s.RedirectPathAllowed("raw.githubusercontent.com", "/other/a.txt") {
		t.Fatal("open redirect path denied")
	}
}

func TestLoadRejectsWorldReadable(t *testing.T) {
	_, err := Load(writeConfig(t, validConfig, 0o644))
	if err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Fatalf("world-readable config accepted: %v", err)
	}
}
