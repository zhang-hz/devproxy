package netguard

import (
	"net/http"
	"net/netip"
	"net/url"
	"testing"
)

func TestIsPublicIP(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"2001:4860:4860::8888", true},
		{"127.0.0.1", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"169.254.1.1", false},
		{"100.64.0.1", false},
		{"192.0.2.1", false},
		{"198.18.0.1", false},
		{"240.0.0.1", false},
		{"0.0.0.0", false},
		{"255.255.255.255", false},
		{"::1", false},
		{"fc00::1", false},
		{"fe80::1", false},
		{"2001:db8::1", false},
		{"::ffff:127.0.0.1", false},
		{"::127.0.0.1", false},
		{"64:ff9b::7f00:1", false},
		{"64:ff9b:1::7f00:1", false},
		{"100::1", false},
		{"2001::1", false},
		{"2001:2::1", false},
		{"2002:7f00:1::", false},
		{"fec0::1", false},
		{"3fff::1", false},
	}
	for _, tc := range cases {
		ip, err := netip.ParseAddr(tc.ip)
		if err != nil {
			t.Fatalf("ParseAddr(%q): %v", tc.ip, err)
		}
		if got := IsPublicIP(ip); got != tc.want {
			t.Errorf("IsPublicIP(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
}

func TestValidateURL(t *testing.T) {
	schemes := map[string]bool{"https": true, "http": true}
	ports := map[int]bool{80: true, 443: true}
	cases := []struct {
		raw string
		ok  bool
	}{
		{"https://example.com/a", true},
		{"https://example.com:443/a", true},
		{"http://example.com:80/a", true},
		{"https://example.com:8443/a", false},
		{"http://example.com:443/a", true},
		{"ftp://example.com/a", false},
		{"https://user:pass@example.com/a", false},
		{"https:///a", false},
	}
	for _, tc := range cases {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.raw, err)
		}
		err = ValidateURL(u, schemes, ports)
		if (err == nil) != tc.ok {
			t.Errorf("ValidateURL(%q) error = %v, want ok=%v", tc.raw, err, tc.ok)
		}
	}
}

func TestPortForURL(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"https://example.com/a", 443},
		{"http://example.com/a", 80},
		{"https://example.com:9443/a", 9443},
	} {
		u, _ := url.Parse(tc.raw)
		if got := portForURL(u); got != tc.want {
			t.Errorf("portForURL(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestRedirectCheck(t *testing.T) {
	opts := Options{
		AllowedSchemes: map[string]bool{"https": true},
		AllowedPorts:   map[int]bool{443: true},
		MaxRedirects:   2,
		RedirectAllowed: func(from, to *url.URL) bool {
			return to.Hostname() == "cdn.example.com"
		},
	}
	check := redirectCheck(opts)
	from, _ := url.Parse("https://example.com/a")
	to, _ := url.Parse("https://cdn.example.com/b")
	req := &http.Request{URL: to, Header: http.Header{}}
	req.Header.Set("Referer", "https://secret/")
	req.Header.Set("Cookie", "a=b")
	req.Header.Set("Authorization", "Bearer x")
	if err := check(req, []*http.Request{{URL: from}}); err != nil {
		t.Fatalf("allowed redirect rejected: %v", err)
	}
	for _, h := range []string{"Referer", "Cookie", "Authorization"} {
		if req.Header.Get(h) != "" {
			t.Errorf("%s not stripped", h)
		}
	}

	if err := check(req, []*http.Request{{URL: from}, {URL: from}, {URL: from}}); err == nil {
		t.Error("max redirects not enforced")
	}
	if err := redirectCheck(Options{AllowedSchemes: map[string]bool{"https": true}, AllowedPorts: map[int]bool{443: true}})(req, []*http.Request{{URL: from}}); err == nil {
		t.Error("max redirects=0 not enforced")
	}
	for _, raw := range []string{
		"http://example.com/x",
		"https://example.com:8443/x",
		"https://user:pass@example.com/x",
	} {
		u, _ := url.Parse(raw)
		if err := check(&http.Request{URL: u, Header: http.Header{}}, []*http.Request{{URL: from}}); err == nil {
			t.Errorf("redirect %q accepted", raw)
		}
	}
	denied, _ := url.Parse("https://other.example/x")
	if err := check(&http.Request{URL: denied, Header: http.Header{}}, []*http.Request{{URL: from}}); err == nil {
		t.Error("callback-denied redirect accepted")
	}
}

func TestEnvironmentProxyIgnored(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	c := New(Options{
		AllowedSchemes: map[string]bool{"https": true},
		AllowedPorts:   map[int]bool{443: true},
	})
	st, ok := c.http.Transport.(*sensitiveTransport)
	if !ok {
		t.Fatalf("transport = %T", c.http.Transport)
	}
	base, ok := st.base.(*http.Transport)
	if !ok {
		t.Fatalf("base = %T", st.base)
	}
	if base.Proxy != nil {
		t.Fatal("environment proxy was used")
	}
}
