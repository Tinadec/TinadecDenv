package im

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/webp"
)

const (
	unfurlMaxRedirects        = 3
	unfurlTotalTimeout        = 4 * time.Second
	unfurlDNSTimeout          = 1500 * time.Millisecond
	unfurlDialTimeout         = 2 * time.Second
	unfurlTLSTimeout          = 2 * time.Second
	unfurlHeaderTimeout       = 3 * time.Second
	unfurlMaxHTMLBytes        = 512 * 1024 // 512 KiB decompressed
	unfurlMaxImageBytes       = 4 << 20    // 4 MiB decompressed
	unfurlMaxImageDecodeDim   = 4096
	unfurlMaxImageDecodePix   = 16_000_000
	unfurlThumbMaxW           = 640
	unfurlThumbMaxH           = 360
	unfurlCacheMaxEntries     = 256
	unfurlCacheTTL            = 15 * time.Minute
	unfurlImageCacheMaxFiles  = 256
	kvKeyLinkUnfurlEnabled    = "link_unfurl_enabled_v1"
)

var (
	ErrUnfurlSSRFBlocked = newIMError(400, "ssrf_blocked", "URL blocked by SSRF policy", nil)
	ErrUnfurlDisabled    = newIMError(403, "link_unfurl_disabled", "link preview unfurling is disabled by administrator", nil)

	// RFC 6890 special-purpose & non-global IPv4/IPv6 prefixes.
	blockedUnfurlPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),          // "This host on this network"
		netip.MustParsePrefix("10.0.0.0/8"),         // RFC 1918
		netip.MustParsePrefix("100.64.0.0/10"),      // Shared Address Space / CGNAT
		netip.MustParsePrefix("127.0.0.0/8"),        // Loopback
		netip.MustParsePrefix("169.254.0.0/16"),     // Link-local & cloud metadata (169.254.169.254)
		netip.MustParsePrefix("172.16.0.0/12"),      // RFC 1918
		netip.MustParsePrefix("192.0.0.0/24"),       // IETF Protocol Assignments
		netip.MustParsePrefix("192.0.2.0/24"),       // TEST-NET-1
		netip.MustParsePrefix("192.88.99.0/24"),     // 6to4 Relay Anycast
		netip.MustParsePrefix("192.168.0.0/16"),     // RFC 1918
		netip.MustParsePrefix("198.18.0.0/15"),      // Benchmarking
		netip.MustParsePrefix("198.51.100.0/24"),    // TEST-NET-2
		netip.MustParsePrefix("203.0.113.0/24"),     // TEST-NET-3
		netip.MustParsePrefix("224.0.0.0/4"),        // Multicast
		netip.MustParsePrefix("240.0.0.0/4"),        // Reserved + Broadcast
		netip.MustParsePrefix("::/128"),             // Unspecified
		netip.MustParsePrefix("::1/128"),            // Loopback
		netip.MustParsePrefix("64:ff9b::/96"),       // IPv4-IPv6 Translation (NAT64)
		netip.MustParsePrefix("64:ff9b:1::/48"),     // Local-Use IPv4/IPv6 Translation
		netip.MustParsePrefix("100::/64"),           // Discard-Only
		netip.MustParsePrefix("2001::/23"),          // IETF Protocol Assignments (incl. Teredo 2001::/32)
		netip.MustParsePrefix("2001:db8::/32"),      // Documentation
		netip.MustParsePrefix("2002::/16"),          // 6to4
		netip.MustParsePrefix("fc00::/7"),           // Unique Local Address (ULA)
		netip.MustParsePrefix("fe80::/10"),          // Link-Local Unicast
		netip.MustParsePrefix("ff00::/8"),           // Multicast
	}

	unfurlHashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	htmlTitleRegex    = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	htmlMetaTagRegex  = regexp.MustCompile(`(?is)<meta\s+([^>]{1,1000})>`)
	htmlAttrRegex     = regexp.MustCompile(`(?is)([a-zA-Z0-9_:-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
)

// LinkPreviewDto is the canonical response payload for GET /api/v1/links/unfurl.
type LinkPreviewDto struct {
	URL          string `json:"url"`
	CanonicalURL string `json:"canonical_url"`
	Domain       string `json:"domain"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	SiteName     string `json:"site_name"`
	ImageURL     string `json:"image_url,omitempty"`
	ImageWidth   int    `json:"image_width,omitempty"`
	ImageHeight  int    `json:"image_height,omitempty"`
	FetchedAt    int64  `json:"fetched_at"`
}

// UnfurlImageEntry represents a safely re-encoded, same-origin cached og:image thumbnail.
type UnfurlImageEntry struct {
	Hash        string
	ContentType string
	Data        []byte
	Width       int
	Height      int
	CreatedAt   int64
}

// HostIPResolver allows injecting deterministic DNS results in SSRF/DNS-rebinding unit tests.
type HostIPResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// UnfurlConfig configures the SSRF-hardened OpenGraph unfurler.
type UnfurlConfig struct {
	CacheDir      string
	Resolver      HostIPResolver
	AllowLoopback bool // MUST be false in production; true ONLY in unit tests targeting httptest.NewServer
	Clock         func() int64
}

type unfurlCacheEntry struct {
	preview   LinkPreviewDto
	expiresAt int64
}

// Unfurler fetches OpenGraph metadata and proxied og:image thumbnails with defense-in-depth SSRF protection.
type Unfurler struct {
	cacheDir      string
	resolver      HostIPResolver
	allowLoopback bool
	clock         func() int64

	mu        sync.RWMutex
	metaCache map[string]unfurlCacheEntry
	imgCache  map[string]UnfurlImageEntry
}

func NewUnfurler(cfg UnfurlConfig) *Unfurler {
	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	if cfg.CacheDir != "" {
		_ = os.MkdirAll(cfg.CacheDir, 0o755)
	}
	return &Unfurler{
		cacheDir:      cfg.CacheDir,
		resolver:      cfg.Resolver,
		allowLoopback: cfg.AllowLoopback,
		clock:         cfg.Clock,
		metaCache:     make(map[string]unfurlCacheEntry),
		imgCache:      make(map[string]UnfurlImageEntry),
	}
}

// IsSafeUnfurlIP normalizes IPv4-mapped IPv6 via Unmap() and enforces RFC 6890 public-routable IP checks.
func IsSafeUnfurlIP(addr netip.Addr, allowLoopback bool) error {
	if !addr.IsValid() {
		return newIMError(400, "ssrf_blocked", "invalid IP address", nil)
	}
	// Critical: Unmap IPv4-mapped IPv6 (e.g. ::ffff:127.0.0.1, ::ffff:10.0.0.1) BEFORE prefix checks!
	unmapped := addr.Unmap()
	if allowLoopback && unmapped.IsLoopback() {
		return nil
	}
	if unmapped.IsLoopback() ||
		unmapped.IsPrivate() ||
		unmapped.IsLinkLocalUnicast() ||
		unmapped.IsLinkLocalMulticast() ||
		unmapped.IsMulticast() ||
		unmapped.IsUnspecified() ||
		unmapped.IsInterfaceLocalMulticast() {
		return newIMError(400, "ssrf_blocked", fmt.Sprintf("non-public IP %s is blocked", unmapped.String()), nil)
	}
	for _, pref := range blockedUnfurlPrefixes {
		if pref.Contains(unmapped) {
			return newIMError(400, "ssrf_blocked", fmt.Sprintf("reserved IP %s is blocked", unmapped.String()), nil)
		}
	}
	return nil
}

// isObfuscatedNumericHost rejects integer IPv4 (2130706433), octal (0177.0.0.1), hex (0x7f.0.0.1),
// and shorthand IPv4 (127.1, 10.0.1) hostnames that different resolvers interpret inconsistently.
func isObfuscatedNumericHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" {
		return true
	}
	// If it parses cleanly as a canonical IPv4 or IPv6 address, it is NOT obfuscated (IP check handles it).
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	// Single-label integer or hex number (e.g. 2130706433, 0x7f000001, 017700000001)
	if !strings.Contains(h, ".") {
		if _, err := strconv.ParseUint(h, 0, 64); err == nil {
			return true
		}
		return false
	}
	// Dotted labels: if ALL labels parse as integer/octal/hex numbers (e.g. 0177.0.0.1, 127.1, 0x7f.1)
	parts := strings.Split(h, ".")
	allNumeric := true
	for _, p := range parts {
		if p == "" {
			return true
		}
		if _, err := strconv.ParseUint(p, 0, 64); err != nil {
			allNumeric = false
			break
		}
	}
	return allNumeric
}

// ValidateUnfurlURL strictly validates scheme, credentials, obfuscated hosts, forbidden names, and ports.
func ValidateUnfurlURL(rawURL string, allowLoopback bool) (*url.URL, string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || len(trimmed) > 2048 {
		return nil, "", newIMError(400, "validation_error", "url must be 1..2048 characters", nil)
	}
	if strings.ContainsAny(trimmed, "\r\n\t\x00 ") {
		return nil, "", newIMError(400, "ssrf_blocked", "url contains forbidden whitespace or control characters", nil)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, "", newIMError(400, "validation_error", "malformed url", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, "", newIMError(400, "ssrf_blocked", "only http and https URLs are allowed", nil)
	}
	if u.User != nil {
		return nil, "", newIMError(400, "ssrf_blocked", "URL credentials are not allowed", nil)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, "", newIMError(400, "validation_error", "url host is required", nil)
	}
	lowerHost := strings.ToLower(strings.TrimSuffix(host, "."))
	if isObfuscatedNumericHost(lowerHost) {
		return nil, "", newIMError(400, "ssrf_blocked", "obfuscated numeric IP hostnames are rejected", nil)
	}
	if !allowLoopback {
		if lowerHost == "localhost" || strings.HasSuffix(lowerHost, ".localhost") ||
			lowerHost == "metadata.google.internal" || lowerHost == "metadata.goog" ||
			lowerHost == "instance-data" || strings.HasSuffix(lowerHost, ".internal") ||
			strings.HasSuffix(lowerHost, ".local") {
			return nil, "", newIMError(400, "ssrf_blocked", "forbidden internal hostname", nil)
		}
	}
	if addr, pErr := netip.ParseAddr(lowerHost); pErr == nil {
		if err := IsSafeUnfurlIP(addr, allowLoopback); err != nil {
			return nil, "", err
		}
	}

	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	} else {
		pNum, pErr := strconv.Atoi(port)
		if pErr != nil || pNum <= 0 || pNum > 65535 {
			return nil, "", newIMError(400, "ssrf_blocked", "invalid port", nil)
		}
		if !allowLoopback && port != "80" && port != "443" {
			return nil, "", newIMError(400, "ssrf_blocked", "non-standard ports are blocked", nil)
		}
	}
	return u, port, nil
}

// resolveAndPinIP resolves ALL A/AAAA records for host, rejects if ANY record is unsafe, and returns the pinned IP.
func (u *Unfurler) resolveAndPinIP(ctx context.Context, host string) (netip.Addr, error) {
	lowerHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if addr, err := netip.ParseAddr(lowerHost); err == nil {
		if err := IsSafeUnfurlIP(addr, u.allowLoopback); err != nil {
			return netip.Addr{}, err
		}
		return addr.Unmap(), nil
	}

	dnsCtx, cancel := context.WithTimeout(ctx, unfurlDNSTimeout)
	defer cancel()
	ips, err := u.resolver.LookupNetIP(dnsCtx, "ip", lowerHost)
	if err != nil {
		return netip.Addr{}, newIMError(400, "ssrf_blocked", "DNS resolution failed", err)
	}
	if len(ips) == 0 {
		return netip.Addr{}, newIMError(400, "ssrf_blocked", "host resolved to no IP addresses", nil)
	}
	var pinned netip.Addr
	for i, ip := range ips {
		if err := IsSafeUnfurlIP(ip, u.allowLoopback); err != nil {
			return netip.Addr{}, err
		}
		if i == 0 {
			pinned = ip.Unmap()
		}
	}
	return pinned, nil
}

// safeFetchManualRedirects executes a single-request fetch with Proxy=nil, pinned IP dialer,
// and a manual redirect loop (<= 3 hops) re-validating SSRF + DNS on every single hop.
func (u *Unfurler) safeFetchManualRedirects(
	ctx context.Context,
	rawURL string,
	acceptHeader string,
	maxDecompressedBytes int64,
	validateContentType func(ct string) bool,
) (finalURL *url.URL, contentType string, body []byte, err error) {
	reqCtx, cancel := context.WithTimeout(ctx, unfurlTotalTimeout)
	defer cancel()

	curURLStr := rawURL
	for hop := 0; hop <= unfurlMaxRedirects; hop++ {
		parsed, port, vErr := ValidateUnfurlURL(curURLStr, u.allowLoopback)
		if vErr != nil {
			return nil, "", nil, vErr
		}
		host := parsed.Hostname()
		pinnedIP, rErr := u.resolveAndPinIP(reqCtx, host)
		if rErr != nil {
			return nil, "", nil, rErr
		}

		dialer := &net.Dialer{
			Timeout:   unfurlDialTimeout,
			KeepAlive: -1,
		}
		transport := &http.Transport{
			Proxy:                 nil, // Explicitly ignore HTTP_PROXY / HTTPS_PROXY!
			DisableKeepAlives:     true,
			TLSHandshakeTimeout:   unfurlTLSTimeout,
			ResponseHeaderTimeout: unfurlHeaderTimeout,
			DisableCompression:    true, // We control decompression + strict decompressed LimitReader!
			TLSClientConfig: &tls.Config{
				ServerName: host,
				MinVersion: tls.VersionTLS12,
			},
			DialContext: func(dCtx context.Context, network, _ string) (net.Conn, error) {
				// Strictly dial the pre-validated pinned IP (zero second DNS resolution!).
				return dialer.DialContext(dCtx, network, net.JoinHostPort(pinnedIP.String(), port))
			},
		}
		client := &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}

		req, rErr := http.NewRequestWithContext(reqCtx, http.MethodGet, parsed.String(), nil)
		if rErr != nil {
			transport.CloseIdleConnections()
			return nil, "", nil, rErr
		}
		req.Host = parsed.Host
		req.Header.Set("User-Agent", "TinadecDenv-LinkPreview/1.0")
		req.Header.Set("Accept", acceptHeader)
		req.Header.Set("Accept-Encoding", "gzip, identity")

		resp, doErr := client.Do(req)
		if doErr != nil {
			transport.CloseIdleConnections()
			return nil, "", nil, newIMError(502, "unfurl_fetch_failed", "failed to fetch target URL", doErr)
		}

		// Handle redirect manually (max 3 hops)
		if resp.StatusCode == http.StatusMovedPermanently ||
			resp.StatusCode == http.StatusFound ||
			resp.StatusCode == http.StatusSeeOther ||
			resp.StatusCode == http.StatusTemporaryRedirect ||
			resp.StatusCode == http.StatusPermanentRedirect {
			loc := strings.TrimSpace(resp.Header.Get("Location"))
			_ = resp.Body.Close()
			transport.CloseIdleConnections()
			if loc == "" {
				return nil, "", nil, newIMError(502, "unfurl_fetch_failed", "redirect missing Location header", nil)
			}
			if hop >= unfurlMaxRedirects {
				return nil, "", nil, newIMError(400, "ssrf_blocked", "too many redirects", nil)
			}
			nextURL, pErr := parsed.Parse(loc)
			if pErr != nil {
				return nil, "", nil, newIMError(400, "ssrf_blocked", "invalid redirect Location URL", pErr)
			}
			curURLStr = nextURL.String()
			continue
		}

		defer transport.CloseIdleConnections()
		defer resp.Body.Close()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, "", nil, newIMError(502, "unfurl_fetch_failed", fmt.Sprintf("target returned HTTP %d", resp.StatusCode), nil)
		}

		ct := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
		if validateContentType != nil && !validateContentType(ct) {
			return nil, "", nil, newIMError(400, "validation_error", fmt.Sprintf("unsupported content-type %q", ct), nil)
		}

		var reader io.Reader = resp.Body
		ce := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
		if ce == "gzip" {
			gz, gzErr := gzip.NewReader(io.LimitReader(resp.Body, maxDecompressedBytes+1))
			if gzErr != nil {
				return nil, "", nil, newIMError(502, "unfurl_fetch_failed", "invalid gzip stream", gzErr)
			}
			defer gz.Close()
			reader = gz
		}

		data, readErr := io.ReadAll(io.LimitReader(reader, maxDecompressedBytes+1))
		if readErr != nil {
			return nil, "", nil, newIMError(502, "unfurl_fetch_failed", "failed reading response body", readErr)
		}
		if int64(len(data)) > maxDecompressedBytes {
			return nil, "", nil, newIMError(413, "payload_too_large", "response body exceeds decompressed size cap", nil)
		}
		return parsed, ct, data, nil
	}

	return nil, "", nil, newIMError(400, "ssrf_blocked", "too many redirects", nil)
}

// Unfurl fetches and parses OpenGraph metadata (and safely proxies/re-encodes og:image).
func (u *Unfurler) Unfurl(ctx context.Context, rawURL string) (LinkPreviewDto, error) {
	parsedInit, _, err := ValidateUnfurlURL(rawURL, u.allowLoopback)
	if err != nil {
		return LinkPreviewDto{}, err
	}
	cacheKey := parsedInit.String()
	nowMs := u.clock()

	u.mu.RLock()
	if cached, ok := u.metaCache[cacheKey]; ok && nowMs < cached.expiresAt {
		u.mu.RUnlock()
		return cached.preview, nil
	}
	u.mu.RUnlock()

	finalURL, _, htmlBytes, err := u.safeFetchManualRedirects(
		ctx,
		cacheKey,
		"text/html,application/xhtml+xml;q=0.9",
		unfurlMaxHTMLBytes,
		func(ct string) bool {
			return ct == "text/html" || ct == "application/xhtml+xml"
		},
	)
	if err != nil {
		return LinkPreviewDto{}, err
	}

	title, desc, siteName, rawImgURL := parseOpenGraphHTML(string(htmlBytes))
	if title == "" {
		title = finalURL.Hostname()
	}

	preview := LinkPreviewDto{
		URL:          cacheKey,
		CanonicalURL: finalURL.String(),
		Domain:       finalURL.Hostname(),
		Title:        truncateCleanText(title, 200),
		Description:  truncateCleanText(desc, 400),
		SiteName:     truncateCleanText(siteName, 80),
		FetchedAt:    nowMs,
	}

	if rawImgURL != "" {
		// Strictly resolve relative og:image against finalURL (never trusting <base> tags).
		if imgResolved, pErr := finalURL.Parse(strings.TrimSpace(rawImgURL)); pErr == nil {
			if entry, iErr := u.fetchAndCacheThumbnail(ctx, imgResolved.String()); iErr == nil {
				preview.ImageURL = "/api/v1/links/unfurl-image/" + entry.Hash
				preview.ImageWidth = entry.Width
				preview.ImageHeight = entry.Height
			}
		}
	}

	u.mu.Lock()
	if len(u.metaCache) >= unfurlCacheMaxEntries {
		for k, v := range u.metaCache {
			if nowMs >= v.expiresAt {
				delete(u.metaCache, k)
			}
		}
		if len(u.metaCache) >= unfurlCacheMaxEntries {
			for k := range u.metaCache {
				delete(u.metaCache, k)
				break
			}
		}
	}
	u.metaCache[cacheKey] = unfurlCacheEntry{
		preview:   preview,
		expiresAt: nowMs + unfurlCacheTTL.Milliseconds(),
	}
	u.mu.Unlock()

	return preview, nil
}

func (u *Unfurler) fetchAndCacheThumbnail(ctx context.Context, imgURL string) (UnfurlImageEntry, error) {
	_, _, raw, err := u.safeFetchManualRedirects(
		ctx,
		imgURL,
		"image/png,image/jpeg,image/webp,image/gif;q=0.8",
		unfurlMaxImageBytes,
		func(ct string) bool {
			// Strictly reject SVG/HTML/XML/scripts!
			return ct == "image/png" || ct == "image/jpeg" || ct == "image/gif" || ct == "image/webp"
		},
	)
	if err != nil {
		return UnfurlImageEntry{}, err
	}

	encoded, contentType, w, h, err := sanitizeAndReencodeThumbnail(raw)
	if err != nil {
		return UnfurlImageEntry{}, err
	}
	sum := sha256.Sum256(encoded)
	hash := hex.EncodeToString(sum[:])

	entry := UnfurlImageEntry{
		Hash:        hash,
		ContentType: contentType,
		Data:        encoded,
		Width:       w,
		Height:      h,
		CreatedAt:   u.clock(),
	}

	u.mu.Lock()
	if len(u.imgCache) >= unfurlImageCacheMaxFiles {
		for k := range u.imgCache {
			delete(u.imgCache, k)
			break
		}
	}
	u.imgCache[hash] = entry
	u.mu.Unlock()

	if u.cacheDir != "" {
		ext := "jpg"
		if contentType == "image/png" {
			ext = "png"
		}
		_ = os.WriteFile(filepath.Join(u.cacheDir, hash+"."+ext), encoded, 0o600)
	}
	return entry, nil
}

// GetCachedImage returns a safely re-encoded thumbnail by its 64-char SHA-256 hex hash.
func (u *Unfurler) GetCachedImage(hash string) (UnfurlImageEntry, bool) {
	h := strings.ToLower(strings.TrimSpace(hash))
	if !unfurlHashPattern.MatchString(h) {
		return UnfurlImageEntry{}, false
	}
	u.mu.RLock()
	entry, ok := u.imgCache[h]
	u.mu.RUnlock()
	if ok {
		return entry, true
	}
	if u.cacheDir != "" {
		for _, pair := range []struct {
			ext string
			ct  string
		}{{"jpg", "image/jpeg"}, {"png", "image/png"}} {
			p := filepath.Join(u.cacheDir, h+"."+pair.ext)
			if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
				return UnfurlImageEntry{
					Hash:        h,
					ContentType: pair.ct,
					Data:        data,
				}, true
			}
		}
	}
	return UnfurlImageEntry{}, false
}

func sanitizeAndReencodeThumbnail(raw []byte) ([]byte, string, int, int, error) {
	if len(raw) == 0 || len(raw) > unfurlMaxImageBytes {
		return nil, "", 0, 0, errors.New("invalid thumbnail size")
	}
	headLower := strings.ToLower(string(bytes.TrimSpace(raw[:min(len(raw), 512)])))
	if strings.Contains(headLower, "<svg") || strings.Contains(headLower, "<?xml") ||
		strings.Contains(headLower, "<html") || strings.Contains(headLower, "<script") {
		return nil, "", 0, 0, errors.New("svg/html rejected for og:image")
	}
	sniffed := strings.ToLower(strings.TrimSpace(http.DetectContentType(raw)))
	switch sniffed {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return nil, "", 0, 0, fmt.Errorf("unsupported og:image sniffed type %q", sniffed)
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", 0, 0, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > unfurlMaxImageDecodeDim || cfg.Height > unfurlMaxImageDecodeDim ||
		int64(cfg.Width)*int64(cfg.Height) > unfurlMaxImageDecodePix {
		return nil, "", 0, 0, errors.New("og:image dimensions exceed limit")
	}
	img, decFmt, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, "", 0, 0, err
	}
	if decFmt != "" {
		format = decFmt
	}

	resized := resizeThumbnailFit(img, unfurlThumbMaxW, unfurlThumbMaxH)
	b := resized.Bounds()
	var out bytes.Buffer
	if format == "png" {
		if err := png.Encode(&out, resized); err != nil {
			return nil, "", 0, 0, err
		}
		return out.Bytes(), "image/png", b.Dx(), b.Dy(), nil
	}
	if err := jpeg.Encode(&out, resized, &jpeg.Options{Quality: 82}); err != nil {
		return nil, "", 0, 0, err
	}
	return out.Bytes(), "image/jpeg", b.Dx(), b.Dy(), nil
}

func resizeThumbnailFit(src image.Image, maxW, maxH int) image.Image {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return src
	}
	srcRGBA := image.NewNRGBA(image.Rect(0, 0, sw, sh))
	draw.Draw(srcRGBA, srcRGBA.Bounds(), src, sb.Min, draw.Src)
	if sw <= maxW && sh <= maxH {
		return srcRGBA
	}
	scaleW := float64(maxW) / float64(sw)
	scaleH := float64(maxH) / float64(sh)
	scale := scaleW
	if scaleH < scale {
		scale = scaleH
	}
	dw := max(int(float64(sw)*scale), 1)
	dh := max(int(float64(sh)*scale), 1)

	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	xRatio := float64(sw-1) / float64(max(dw-1, 1))
	yRatio := float64(sh-1) / float64(max(dh-1, 1))
	for y := 0; y < dh; y++ {
		sy := float64(y) * yRatio
		y0 := int(sy)
		y1 := min(y0+1, sh-1)
		wy := sy - float64(y0)
		for x := 0; x < dw; x++ {
			sx := float64(x) * xRatio
			x0 := int(sx)
			x1 := min(x0+1, sw-1)
			wx := sx - float64(x0)

			c00 := srcRGBA.NRGBAAt(x0, y0)
			c10 := srcRGBA.NRGBAAt(x1, y0)
			c01 := srcRGBA.NRGBAAt(x0, y1)
			c11 := srcRGBA.NRGBAAt(x1, y1)
			dst.SetNRGBA(x, y, color.NRGBA{
				R: lerpChannel(c00.R, c10.R, c01.R, c11.R, wx, wy),
				G: lerpChannel(c00.G, c10.G, c01.G, c11.G, wx, wy),
				B: lerpChannel(c00.B, c10.B, c01.B, c11.B, wx, wy),
				A: lerpChannel(c00.A, c10.A, c01.A, c11.A, wx, wy),
			})
		}
	}
	return dst
}

func lerpChannel(v00, v10, v01, v11 uint8, wx, wy float64) uint8 {
	top := float64(v00)*(1-wx) + float64(v10)*wx
	bot := float64(v01)*(1-wx) + float64(v11)*wx
	v := top*(1-wy) + bot*wy
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func parseOpenGraphHTML(doc string) (title, description, siteName, imageURL string) {
	meta := make(map[string]string)
	for _, match := range htmlMetaTagRegex.FindAllStringSubmatch(doc, 128) {
		if len(match) < 2 {
			continue
		}
		attrs := make(map[string]string)
		for _, am := range htmlAttrRegex.FindAllStringSubmatch(match[1], 16) {
			if len(am) < 5 {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(am[1]))
			val := am[2]
			if val == "" {
				val = am[3]
			}
			if val == "" {
				val = am[4]
			}
			attrs[key] = html.UnescapeString(strings.TrimSpace(val))
		}
		content := attrs["content"]
		if content == "" {
			continue
		}
		if prop := strings.ToLower(attrs["property"]); prop != "" {
			if _, exists := meta[prop]; !exists {
				meta[prop] = content
			}
		}
		if name := strings.ToLower(attrs["name"]); name != "" {
			if _, exists := meta[name]; !exists {
				meta[name] = content
			}
		}
	}

	title = firstNonEmptyStr(meta["og:title"], meta["twitter:title"])
	if title == "" {
		if m := htmlTitleRegex.FindStringSubmatch(doc); len(m) >= 2 {
			title = html.UnescapeString(m[1])
		}
	}
	description = firstNonEmptyStr(meta["og:description"], meta["twitter:description"], meta["description"])
	siteName = firstNonEmptyStr(meta["og:site_name"], meta["application-name"])
	imageURL = firstNonEmptyStr(meta["og:image:secure_url"], meta["og:image"], meta["twitter:image"])
	return title, description, siteName, imageURL
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func truncateCleanText(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)), " ")
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	return string(runes[:maxRunes])
}
