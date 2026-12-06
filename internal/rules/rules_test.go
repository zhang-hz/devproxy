package rules

import "testing"

func TestHostPattern(t *testing.T) {
	cases := []struct {
		pattern string
		host    string
		want    bool
	}{
		{"example.com", "example.com", true},
		{"example.com", "EXAMPLE.COM.", true},
		{"example.com", "example.com...", true},
		{"example.com", "www.example.com", false},
		{"*.example.com", "www.example.com", true},
		{"*.example.com", "example.com", false},
		{"127.0.0.1", "127.0.0.1", true},
		{"2001:db8::1", "2001:db8::1", true},
	}
	for _, tc := range cases {
		p, err := CompileHost(tc.pattern)
		if err != nil {
			t.Fatalf("CompileHost(%q): %v", tc.pattern, err)
		}
		if got := p.Match(tc.host); got != tc.want {
			t.Errorf("CompileHost(%q).Match(%q) = %v, want %v", tc.pattern, tc.host, got, tc.want)
		}
	}
	for _, bad := range []string{"", "http://example.com", "example.com:443", "bad_host", "*.example..com", "*example.com"} {
		if _, err := CompileHost(bad); err == nil {
			t.Errorf("CompileHost(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestRuleGlob(t *testing.T) {
	r, err := CompileRule("test", "example.com", "/a/**/c?", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/a/b/c1", true},
		{"/a/b/d/c9", true},
		{"/a/c1", false},
		{"/a/b/cc", true},
		{"/a/b/c", false},
		{"/a/b/c/", false},
		{"/b/c1", false},
	} {
		if got := r.Match("example.com", tc.path); got != tc.want {
			t.Errorf("Match(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
	disabled := Rule{Name: "x", Host: r.Host, Path: r.Path, Enabled: false}
	if disabled.Match("example.com", "/a/c1") {
		t.Error("disabled rule matched")
	}
	if _, err := CompileRule("x", "example.com", "a/**", true); err == nil {
		t.Error("path without leading slash accepted")
	}
}

func TestRedirectAllowed(t *testing.T) {
	allowed, err := CompileHost("assets.example.com")
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := CompileHost("ghcr.io")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		from    string
		to      string
		allowed []HostPattern
		open    bool
		blocked []HostPattern
		want    bool
	}{
		{"same host", "github.com", "github.com", nil, false, nil, true},
		{"subdomain", "github.com", "raw.githubusercontent.com", nil, false, nil, true},
		{"githubusercontent", "github.com", "objects.githubusercontent.com", nil, false, nil, true},
		{"configured", "github.com", "assets.example.com", []HostPattern{allowed}, false, nil, true},
		{"denied", "github.com", "evil.example", nil, false, nil, false},
		{"open", "github.com", "evil.example", nil, true, nil, true},
		{"blocked ghcr", "github.com", "ghcr.io", nil, true, []HostPattern{blocked}, false},
		{"blocked ghcr trailing dots", "github.com", "ghcr.io...", nil, true, []HostPattern{blocked}, false},
		{"foreign", "ghcr.io", "evil.example", nil, false, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedirectAllowed(tc.from, tc.to, tc.allowed, tc.open, tc.blocked); got != tc.want {
				t.Errorf("RedirectAllowed() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHasHost(t *testing.T) {
	enabled, _ := CompileRule("a", "*.example.com", "/**", true)
	disabled, _ := CompileRule("b", "disabled.example.com", "/**", false)
	if !HasHost([]Rule{enabled}, "sub.example.com") {
		t.Fatal("enabled wildcard host not found")
	}
	if HasHost([]Rule{disabled}, "disabled.example.com") {
		t.Fatal("disabled host found")
	}
	if HasHost(nil, "example.com") {
		t.Fatal("empty rule set has host")
	}
}
