package blobstore

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var (
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
	benchPrefix = netip.MustParsePrefix("198.18.0.0/15")
)

// ValidateRemoteURL parses and validates an external HTTP(S) URL against SSRF targets.
// When allowLoopback is false (production default), loopback, private RFC1918, link-local,
// cloud metadata (169.254.169.254), CGNAT, ULA, multicast, and unspecified addresses are rejected.
func ValidateRemoteURL(rawURL string, allowLoopback bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: URL is required", ErrInvalidConfig)
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return nil, fmt.Errorf("%w: URL contains control characters", ErrSSRFBlocked)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL: %v", ErrInvalidConfig, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: URL scheme must be http or https", ErrSSRFBlocked)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: URL credentials in userinfo are not allowed", ErrSSRFBlocked)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, fmt.Errorf("%w: URL host is required", ErrInvalidConfig)
	}
	if err := validateHostForSSRF(host, allowLoopback); err != nil {
		return nil, err
	}
	return u, nil
}

func validateHostForSSRF(host string, allowLoopback bool) error {
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if lower == "" {
		return fmt.Errorf("%w: empty hostname", ErrSSRFBlocked)
	}
	if !allowLoopback {
		if lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
			lower == "metadata.google.internal" || lower == "metadata.goog" ||
			lower == "instance-data" || strings.HasSuffix(lower, ".internal") {
			return fmt.Errorf("%w: forbidden host %q", ErrSSRFBlocked, host)
		}
	}
	if addr, err := netip.ParseAddr(lower); err == nil {
		return validateIPForSSRF(addr, allowLoopback)
	}
	return nil
}

func validateIPForSSRF(addr netip.Addr, allowLoopback bool) error {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid IP address", ErrSSRFBlocked)
	}
	if allowLoopback && addr.IsLoopback() {
		return nil
	}
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() ||
		cgnatPrefix.Contains(addr) ||
		benchPrefix.Contains(addr) {
		return fmt.Errorf("%w: IP %s is not publicly routable", ErrSSRFBlocked, addr.String())
	}
	return nil
}

// NewSafeHTTPClient builds an http.Client that verifies resolved IP addresses at dial time
// (mitigating DNS rebinding SSRF) and validates redirect targets.
func NewSafeHTTPClient(timeout time.Duration, allowLoopback bool) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		// Explicitly disable environment HTTP_PROXY/HTTPS_PROXY so outbound requests
		// cannot bypass the custom DialContext SSRF IP validation.
		Proxy:                 nil,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if err := validateHostForSSRF(host, allowLoopback); err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("%w: host %q resolved to no IP addresses", ErrSSRFBlocked, host)
			}
			var allowedIP netip.Addr
			found := false
			for _, ip := range ips {
				if err := validateIPForSSRF(ip, allowLoopback); err != nil {
					return nil, err
				}
				if !found {
					allowedIP = ip.Unmap()
					found = true
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(allowedIP.String(), port))
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("%w: too many redirects", ErrSSRFBlocked)
			}
			if _, err := ValidateRemoteURL(req.URL.String(), allowLoopback); err != nil {
				return err
			}
			return nil
		},
	}
}
