package shared

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestExtractClientIP_TrustedProxyRightToLeft_AndUnmapIPv4MappedIPv6(t *testing.T) {
	trusted := ParseTrustedProxies("127.0.0.1/32, 10.0.0.0/8, ::ffff:172.16.0.0/108, ::1/128")

	// 1. Untrusted RemoteAddr MUST ignore forged X-Forwarded-For completely!
	reqUntrusted := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqUntrusted.RemoteAddr = "198.51.100.77:54321"
	reqUntrusted.Header.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8")
	if got := ExtractClientIP(reqUntrusted, trusted).String(); got != "198.51.100.77" {
		t.Fatalf("untrusted RemoteAddr must ignore XFF; got %q, want 198.51.100.77", got)
	}

	// 2. Trusted proxy scans X-Forwarded-For RIGHT-TO-LEFT for the FIRST untrusted IP
	// (preventing attacker from spoofing leftmost XFF entry).
	reqTrusted := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqTrusted.RemoteAddr = "10.0.0.2:8080"
	reqTrusted.Header.Set("X-Forwarded-For", "8.8.8.8, 203.0.113.42, 10.1.2.3")
	if got := ExtractClientIP(reqTrusted, trusted).String(); got != "203.0.113.42" {
		t.Fatalf("expected right-to-left first untrusted IP 203.0.113.42, got %q", got)
	}

	// 3. IPv4-mapped IPv6 in RemoteAddr and XFF is normalized via Unmap() so ::ffff:203.0.113.42 == 203.0.113.42!
	reqMapped := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqMapped.RemoteAddr = "[::ffff:10.0.0.9]:9999"
	reqMapped.Header.Set("X-Forwarded-For", "9.9.9.9, ::ffff:203.0.113.42, ::ffff:172.16.5.4")
	if got := ExtractClientIP(reqMapped, trusted).String(); got != "203.0.113.42" {
		t.Fatalf("expected unmapped IPv4 203.0.113.42, got %q", got)
	}

	// 4. Malformed XFF hop fails closed rather than trusting spoofed left IP.
	reqBadXFF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqBadXFF.RemoteAddr = "127.0.0.1:1234"
	reqBadXFF.Header.Set("X-Forwarded-For", "1.1.1.1, not-an-ip, 10.0.0.5")
	if got := ExtractClientIP(reqBadXFF, trusted).String(); got != "10.0.0.5" {
		t.Fatalf("expected fail-closed on malformed XFF hop (10.0.0.5), got %q", got)
	}

	// 5. Multiple X-Forwarded-For headers scan right-to-left across headers cleanly.
	reqMultiHdr := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqMultiHdr.RemoteAddr = "10.0.0.1:8080"
	reqMultiHdr.Header.Add("X-Forwarded-For", "1.1.1.1, 203.0.113.55")
	reqMultiHdr.Header.Add("X-Forwarded-For", "10.0.0.2, 10.0.0.3")
	if got := ExtractClientIP(reqMultiHdr, trusted).String(); got != "203.0.113.55" {
		t.Fatalf("expected multi-header right-to-left IP 203.0.113.55, got %q", got)
	}

	// 6. Oversized XFF (>4096 bytes) fails closed to remoteIP without unbounded allocation.
	reqHugeXFF := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqHugeXFF.RemoteAddr = "10.0.0.4:8080"
	huge := make([]byte, 0, 5000)
	for len(huge) < 4200 {
		huge = append(huge, "10.0.0.9, "...)
	}
	huge = append(huge, "203.0.113.99"...)
	reqHugeXFF.Header.Set("X-Forwarded-For", string(huge))
	if got := ExtractClientIP(reqHugeXFF, trusted).String(); got != "10.0.0.4" {
		t.Fatalf("expected oversized XFF (>4096B) to fail closed to remoteIP 10.0.0.4, got %q", got)
	}

	// 7. Excessive XFF hops (>32 hops) fails closed to remoteIP.
	reqManyHops := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqManyHops.RemoteAddr = "10.0.0.5:8080"
	hops := "203.0.113.88"
	for i := 0; i < 35; i++ {
		hops += ", 10.0.0.6"
	}
	reqManyHops.Header.Set("X-Forwarded-For", hops)
	if got := ExtractClientIP(reqManyHops, trusted).String(); got != "10.0.0.5" {
		t.Fatalf("expected >32 XFF hops to fail closed to remoteIP 10.0.0.5, got %q", got)
	}
}

func TestTieredRateLimiter_AuthIP_BypassProof_RFC9457_AndOOMBound(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	rl := NewTieredRateLimiter(RateLimiterConfig{
		TrustedProxies: ParseTrustedProxies("10.0.0.0/8"),
		MaxKeys:        256,
		Window:         time.Minute,
		AuthIPLimit:    10,
		WriteLimit:     60,
		ReadLimit:      300,
		Clock:          func() time.Time { return now },
	})

	handler := rl.Middleware(func(r *http.Request) string {
		return r.Header.Get("X-Test-User")
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Auth login endpoint enforces 10 req/min/IP; XFF spoofing from untrusted peer CANNOT bypass!
	for i := 1; i <= 10; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.RemoteAddr = "198.51.100.5:40000"
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i)) // spoofed!
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d expected 200, got %d", i, rec.Code)
		}
	}
	// 11th request (even via channel alias path AND different spoofed XFF) MUST return RFC 9457 429 + Retry-After!
	req11 := httptest.NewRequest(http.MethodPost, "/api/v1/channels/chn_123/auth/login", nil)
	req11.RemoteAddr = "[::ffff:198.51.100.5]:40001" // IPv4-mapped IPv6 of SAME IP!
	req11.Header.Set("X-Forwarded-For", "192.0.2.99")
	rec11 := httptest.NewRecorder()
	handler.ServeHTTP(rec11, req11)
	if rec11.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 11th auth login, got %d", rec11.Code)
	}
	if rec11.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429 response")
	}
	if ct := rec11.Header().Get("Content-Type"); ct != "application/problem+json; charset=utf-8" {
		t.Fatalf("expected RFC 9457 application/problem+json, got %q", ct)
	}
	var pd map[string]any
	if err := json.Unmarshal(rec11.Body.Bytes(), &pd); err != nil || pd["code"] != "rate_limited" {
		t.Fatalf("expected RFC 9457 code=rate_limited, got %s", rec11.Body.String())
	}

	// 2. Authenticated write/unfurl tier isolates by (user_id, route_group): 60 req/min per user.
	for i := 1; i <= 60; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/links/unfurl?url=https://example.com", nil)
		req.RemoteAddr = "198.51.100.9:1111"
		req.Header.Set("X-Test-User", "usr_alice")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("unfurl %d expected 200, got %d", i, rec.Code)
		}
	}
	reqAlice61 := httptest.NewRequest(http.MethodGet, "/api/v1/links/unfurl?url=https://example.com", nil)
	reqAlice61.RemoteAddr = "198.51.100.9:1111"
	reqAlice61.Header.Set("X-Test-User", "usr_alice")
	recAlice61 := httptest.NewRecorder()
	handler.ServeHTTP(recAlice61, reqAlice61)
	if recAlice61.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on alice 61st unfurl, got %d", recAlice61.Code)
	}
	// Bob on the SAME IP still has his own fresh authenticated quota!
	reqBob := httptest.NewRequest(http.MethodGet, "/api/v1/links/unfurl?url=https://example.com", nil)
	reqBob.RemoteAddr = "198.51.100.9:1112"
	reqBob.Header.Set("X-Test-User", "usr_bob")
	recBob := httptest.NewRecorder()
	handler.ServeHTTP(recBob, reqBob)
	if recBob.Code != http.StatusOK {
		t.Fatalf("expected bob unaffected by alice's user quota, got %d", recBob.Code)
	}

	// 3. OOM DoS Bound: flooding 5,000 distinct random IPs MUST stay strictly <= MaxKeys (256)!
	for i := 0; i < 5000; i++ {
		key := fmt.Sprintf("ip:203.%d.%d.%d|auth:/api/v1/auth/login", (i>>16)&0xff, (i>>8)&0xff, i&0xff)
		rl.Allow(key, 10)
	}
	if total := rl.TotalKeys(); total > 256 {
		t.Fatalf("OOM DoS violation: TotalKeys=%d exceeds MaxKeys=256", total)
	}

	// 4. Periodic stale eviction removes expired keys after >2*window.
	now = now.Add(3 * time.Minute)
	evicted := rl.SweepStale()
	if evicted == 0 || rl.TotalKeys() != 0 {
		t.Fatalf("expected SweepStale to clear stale keys, evicted=%d remaining=%d", evicted, rl.TotalKeys())
	}
}
