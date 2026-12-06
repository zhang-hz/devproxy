package netguard

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var ErrBlockedAddress = errors.New("blocked upstream address")

var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("fec0::/10"),
}

func IsPublicIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return false
	}
	if !addr.IsGlobalUnicast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

type Options struct {
	AllowedSchemes  map[string]bool
	AllowedPorts    map[int]bool
	MaxRedirects    int
	RedirectAllowed func(from, to *url.URL) bool
}

type Client struct {
	http *http.Client
}

func New(opts Options) *Client {
	if len(opts.AllowedSchemes) == 0 {
		opts.AllowedSchemes = map[string]bool{"https": true}
	}
	if len(opts.AllowedPorts) == 0 {
		opts.AllowedPorts = map[int]bool{443: true}
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !IsPublicIP(ip) {
				return fmt.Errorf("%w: %s", ErrBlockedAddress, host)
			}
			return nil
		},
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	check := redirectCheck(opts)
	return &Client{http: &http.Client{
		Transport:     &sensitiveTransport{base: tr},
		CheckRedirect: check,
	}}
}

func (c *Client) Do(req *http.Request) (*http.Response, error) {
	return c.http.Do(req)
}

func ValidateURL(u *url.URL, allowedSchemes map[string]bool, allowedPorts map[int]bool) error {
	return validateURL(u, allowedSchemes, allowedPorts)
}

func validateURL(u *url.URL, allowedSchemes map[string]bool, allowedPorts map[int]bool) error {
	if u == nil {
		return fmt.Errorf("nil URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if !allowedSchemes[scheme] {
		return fmt.Errorf("scheme %q not allowed", scheme)
	}
	if u.User != nil {
		return fmt.Errorf("userinfo not allowed")
	}
	if u.Hostname() == "" {
		return fmt.Errorf("host is required")
	}
	if strings.ContainsAny(u.Host, " \t\r\n\x00") {
		return fmt.Errorf("host contains control characters")
	}
	port := portForURL(u)
	if !allowedPorts[port] {
		return fmt.Errorf("port %d not allowed", port)
	}
	return nil
}

func portForURL(u *url.URL) int {
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0
		}
		return n
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return 80
	case "https":
		return 443
	default:
		return 0
	}
}

type sensitiveTransport struct {
	base http.RoundTripper
}

func (t *sensitiveTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Del("Referer")
	req.Header.Del("Cookie")
	req.Header.Del("Cookie2")
	req.Header.Del("Proxy-Authorization")
	return t.base.RoundTrip(req)
}

func redirectCheck(opts Options) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if opts.MaxRedirects == 0 {
			return fmt.Errorf("redirects disabled")
		}
		if len(via) > opts.MaxRedirects {
			return fmt.Errorf("too many redirects")
		}
		if err := validateURL(req.URL, opts.AllowedSchemes, opts.AllowedPorts); err != nil {
			return err
		}
		if opts.RedirectAllowed != nil {
			from := req.URL
			if len(via) > 0 {
				from = via[len(via)-1].URL
			}
			if !opts.RedirectAllowed(from, req.URL) {
				return fmt.Errorf("redirect host not allowed")
			}
		}
		req.Header.Del("Referer")
		req.Header.Del("Cookie")
		req.Header.Del("Cookie2")
		req.Header.Del("Authorization")
		req.Header.Del("Proxy-Authorization")
		return nil
	}
}
