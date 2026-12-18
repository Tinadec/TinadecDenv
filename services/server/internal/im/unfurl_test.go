package im

import (
	"bytes"
	"compress/gzip"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

type stubResolver struct {
	fn func(ctx context.Context, host string) ([]netip.Addr, error)
}

func (s stubResolver) LookupNetIP(ctx context.Context, _ string, host string) ([]netip.Addr, error) {
	return s.fn(ctx, host)
}

func makeSmallPNG(w, h int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 40, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestUnfurlSSRFNegativeMatrix(t *testing.T) {
	// Production mode (AllowLoopback: false)
	u := NewUnfurler(UnfurlConfig{
		AllowLoopback: false,
		Resolver: stubResolver{fn: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "rebind.example.com":
				// Multi-record response where ONE record is public and ONE is IPv4-mapped private -> MUST REJECT!
				return []netip.Addr{
					netip.MustParseAddr("93.184.216.34"),
					netip.MustParseAddr("::ffff:10.0.0.1"),
				}, nil
			case "mapped-loopback.example.com":
				return []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")}, nil
			case "metadata.example.com":
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			case "ula.example.com":
				return []netip.Addr{netip.MustParseAddr("fc00::1")}, nil
			default:
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			}
		}},
	})

	blockedURLs := []string{
		"http://127.0.0.1/",
		"http://[::1]/",
		"http://[::ffff:127.0.0.1]/",
		"http://[::ffff:10.0.0.1]/",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/secret",
		"http://192.168.1.1/",
		"http://172.16.0.1/",
		"http://100.64.0.1/",
		"http://localhost/admin",
		"http://sub.localhost/admin",
		"http://metadata.google.internal/",
		"http://2130706433/",               // Decimal integer IPv4 (127.0.0.1)
		"http://0177.0.0.1/",               // Octal IPv4
		"http://0x7f.0.0.1/",               // Hex IPv4
		"http://127.1/",                    // Shorthand IPv4
		"http://user:pass@example.com/",    // Credentials in URL
		"https://example.com:22/",          // Dangerous non-standard port
		"https://example.com:6379/",        // Redis port
		"file:///etc/passwd",               // Non-HTTP scheme
		"http://rebind.example.com/",       // Multi-A/AAAA containing ::ffff:10.0.0.1
		"http://mapped-loopback.example.com/",
		"http://metadata.example.com/",
		"http://ula.example.com/",
	}

	ctx := context.Background()
	for _, raw := range blockedURLs {
		if _, err := u.Unfurl(ctx, raw); err == nil {
			t.Fatalf("expected SSRF block for %q, but succeeded!", raw)
		}
	}
}

func TestUnfurlRedirectToPrivateBlockedAndEnvProxyIgnored(t *testing.T) {
	// Even if HTTP_PROXY is set to a bogus/private address, Transport.Proxy MUST be nil!
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")

	var hopCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect-to-metadata":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/redirect-loop":
			hopCount.Add(1)
			http.Redirect(w, r, "/redirect-loop", http.StatusFound)
		case "/gzip-bomb":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			// Write 700 KiB (> 512 KiB decompressed cap)
			chunk := bytes.Repeat([]byte("A"), 1024)
			for i := 0; i < 700; i++ {
				_, _ = gz.Write(chunk)
			}
			_ = gz.Close()
		case "/svg-og-image":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><head><title>SVG Test</title><meta property="og:image" content="/evil.svg"></head></html>`))
		case "/evil.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`))
		case "/good":
			// Ensure Cookie/Authorization headers are NEVER sent
			if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head>
				<base href="http://169.254.169.254/">
				<meta property="og:title" content="Tinadec &amp; Denv Docs">
				<meta property="og:description" content="SSRF-hardened preview card">
				<meta property="og:site_name" content="Tinadec">
				<meta property="og:image" content="/thumb.png">
			</head><body>ok</body></html>`))
		case "/thumb.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(makeSmallPNG(800, 600))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u := NewUnfurler(UnfurlConfig{
		CacheDir:      t.TempDir(),
		AllowLoopback: true, // Loopback allowed for local httptest; 169.254.169.254 still strictly blocked!
	})
	ctx := context.Background()

	// 1. Redirect to cloud metadata 169.254.169.254 MUST be blocked!
	if _, err := u.Unfurl(ctx, srv.URL+"/redirect-to-metadata"); err == nil {
		t.Fatalf("expected 302 to 169.254.169.254 to be blocked")
	}

	// 2. Redirect loop > 3 hops MUST be blocked!
	if _, err := u.Unfurl(ctx, srv.URL+"/redirect-loop"); err == nil {
		t.Fatalf("expected redirect loop > 3 hops to be blocked")
	}
	if hopCount.Load() > 4 {
		t.Fatalf("too many redirect hops executed: %d", hopCount.Load())
	}

	// 3. Decompressed gzip bomb (> 512 KiB) MUST be rejected!
	if _, err := u.Unfurl(ctx, srv.URL+"/gzip-bomb"); err == nil {
		t.Fatalf("expected >512KiB decompressed gzip bomb to be rejected")
	}

	// 4. SVG og:image MUST be rejected (preview succeeds without hotlinking SVG!)
	svgPrev, err := u.Unfurl(ctx, srv.URL+"/svg-og-image")
	if err != nil {
		t.Fatalf("expected SVG og:image page to still return text preview, got err: %v", err)
	}
	if svgPrev.ImageURL != "" {
		t.Fatalf("expected SVG og:image to be rejected/omitted, got %q", svgPrev.ImageURL)
	}

	// 5. Valid HTML with <base> hijack attempt + valid PNG og:image -> ignores <base>, proxies & resizes PNG cleanly!
	goodPrev, err := u.Unfurl(ctx, srv.URL+"/good")
	if err != nil {
		t.Fatalf("good unfurl failed: %v", err)
	}
	if goodPrev.Title != "Tinadec & Denv Docs" || goodPrev.SiteName != "Tinadec" {
		t.Fatalf("unexpected metadata: %+v", goodPrev)
	}
	if !strings.HasPrefix(goodPrev.ImageURL, "/api/v1/links/unfurl-image/") {
		t.Fatalf("expected same-origin proxied image_url, got %q", goodPrev.ImageURL)
	}
	if goodPrev.ImageWidth > unfurlThumbMaxW || goodPrev.ImageHeight > unfurlThumbMaxH {
		t.Fatalf("thumbnail not resized within bounds: %dx%d", goodPrev.ImageWidth, goodPrev.ImageHeight)
	}
	hash := strings.TrimPrefix(goodPrev.ImageURL, "/api/v1/links/unfurl-image/")
	imgEntry, ok := u.GetCachedImage(hash)
	if !ok || len(imgEntry.Data) == 0 || imgEntry.ContentType != "image/png" {
		t.Fatalf("cached thumbnail missing or invalid: ok=%v ct=%q len=%d", ok, imgEntry.ContentType, len(imgEntry.Data))
	}
}
