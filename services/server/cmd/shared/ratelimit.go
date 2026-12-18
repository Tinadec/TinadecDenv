package shared

import (
	"crypto/sha256"
	"encoding/hex"
	"hash/fnv"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	rateLimitNumShards        = 64
	defaultRateLimitMaxKeys   = 65536
	defaultRateLimitWindow    = time.Minute
	defaultAuthIPRateLimit    = 10
	defaultWriteRouteLimit    = 60
	defaultReadRouteLimit     = 300
	defaultStaleEvictInterval = 60 * time.Second
	maxXFFTotalBytes          = 4096
	maxXFFHops                = 32
)

// RateLimitTier identifies the enforcement tier for a request.
type RateLimitTier string

const (
	RateLimitTierNone        RateLimitTier = ""
	RateLimitTierAuthIP      RateLimitTier = "auth_ip"
	RateLimitTierAuthedWrite RateLimitTier = "authed_write"
	RateLimitTierAuthedRead  RateLimitTier = "authed_read"
)

// RateLimiterConfig configures the sharded bounded-LRU tiered rate limiter.
type RateLimiterConfig struct {
	TrustedProxies []netip.Prefix
	MaxKeys        int
	Window         time.Duration
	AuthIPLimit    int
	WriteLimit     int
	ReadLimit      int
	Clock          func() time.Time
}

// ParseTrustedProxies parses a comma-separated list of CIDRs or IP literals
// (e.g. DENV_TRUSTED_PROXIES="127.0.0.1/32,10.0.0.0/8,::1/128"), normalizing
// IPv4-mapped IPv6 addresses via netip.Addr.Unmap().
func ParseTrustedProxies(raw string) []netip.Prefix {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	out := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			pfx, err := netip.ParsePrefix(part)
			if err != nil {
				continue
			}
			addr := pfx.Addr()
			if addr.Is4In6() {
				bits := pfx.Bits() - 96
				if bits < 0 {
					bits = 0
				}
				pfx = netip.PrefixFrom(addr.Unmap(), bits).Masked()
			} else {
				pfx = pfx.Masked()
			}
			out = append(out, pfx)
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out
}

// ParseTrustedProxiesFromEnv reads DENV_TRUSTED_PROXIES from environment.
func ParseTrustedProxiesFromEnv() []netip.Prefix {
	return ParseTrustedProxies(os.Getenv("DENV_TRUSTED_PROXIES"))
}

func isTrustedProxyAddr(addr netip.Addr, trusted []netip.Prefix) bool {
	if !addr.IsValid() || len(trusted) == 0 {
		return false
	}
	addr = addr.Unmap()
	for _, pfx := range trusted {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func parseCanonicalAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	// Strip optional host:port (works for both IPv4:port and [IPv6]:port).
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	// Strip IPv6 zone identifier if present.
	if idx := strings.IndexByte(s, '%'); idx >= 0 {
		s = s[:idx]
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// ExtractClientIP resolves the true client IP with strict trusted-proxy enforcement:
//   - Parses r.RemoteAddr and normalizes IPv4-mapped IPv6 via Unmap().
//   - Parses X-Forwarded-For ONLY when RemoteAddr matches trustedProxies.
//   - Scans X-Forwarded-For strictly right-to-left and returns the first untrusted IP.
//   - Fails closed to the last valid trusted hop / RemoteAddr on malformed XFF entries.
func ExtractClientIP(r *http.Request, trustedProxies []netip.Prefix) netip.Addr {
	if r == nil {
		return netip.Addr{}
	}
	remoteIP, ok := parseCanonicalAddr(r.RemoteAddr)
	if !ok {
		return netip.Addr{}
	}
	if !isTrustedProxyAddr(remoteIP, trustedProxies) {
		return remoteIP
	}

	xffHeaders := r.Header.Values("X-Forwarded-For")
	if len(xffHeaders) == 0 {
		return remoteIP
	}

	// Enforce strict byte cap BEFORE scanning so huge spoofed XFF headers cannot cause OOM/CPU DoS.
	totalBytes := 0
	for _, hdr := range xffHeaders {
		totalBytes += len(hdr)
		if totalBytes > maxXFFTotalBytes {
			return remoteIP
		}
	}

	// Zero-allocation right-to-left index scan with strict hop cap.
	var leftmostValid netip.Addr
	hopsSeen := 0
	for hi := len(xffHeaders) - 1; hi >= 0; hi-- {
		hdr := xffHeaders[hi]
		end := len(hdr)
		for {
			comma := strings.LastIndexByte(hdr[:end], ',')
			part := strings.TrimSpace(hdr[comma+1 : end])
			hopsSeen++
			if hopsSeen > maxXFFHops {
				return remoteIP
			}
			addr, valid := parseCanonicalAddr(part)
			if !valid {
				// Malformed XFF hop from an untrusted source: fail closed rather than trusting left hops.
				if leftmostValid.IsValid() {
					return leftmostValid
				}
				return remoteIP
			}
			leftmostValid = addr
			if !isTrustedProxyAddr(addr, trustedProxies) {
				return addr
			}
			if comma < 0 {
				break
			}
			end = comma
		}
	}
	if leftmostValid.IsValid() {
		return leftmostValid
	}
	return remoteIP
}

type rlNode struct {
	key          string
	tokens       float64
	lastRefillNs int64
	lastSeenNs   int64
	prev, next   *rlNode
}

type rlShard struct {
	mu          sync.Mutex
	maxKeys     int
	items       map[string]*rlNode
	head, tail  *rlNode
	lastSweepNs int64
}

func newRLShard(maxKeys int) *rlShard {
	if maxKeys < 1 {
		maxKeys = 1
	}
	return &rlShard{
		maxKeys: maxKeys,
		items:   make(map[string]*rlNode, min(maxKeys, 64)),
	}
}

func (s *rlShard) moveToFront(n *rlNode) {
	if s.head == n {
		return
	}
	s.unlink(n)
	s.pushFront(n)
}

func (s *rlShard) pushFront(n *rlNode) {
	n.prev = nil
	n.next = s.head
	if s.head != nil {
		s.head.prev = n
	} else {
		s.tail = n
	}
	s.head = n
}

func (s *rlShard) unlink(n *rlNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		s.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		s.tail = n.prev
	}
	n.prev = nil
	n.next = nil
}

func (s *rlShard) evictLRU() {
	if s.tail == nil {
		return
	}
	victim := s.tail
	s.unlink(victim)
	delete(s.items, victim.key)
}

func (s *rlShard) sweepStale(nowNs, staleAfterNs int64) int {
	removed := 0
	for cur := s.tail; cur != nil; {
		prev := cur.prev
		if nowNs-cur.lastSeenNs >= staleAfterNs {
			s.unlink(cur)
			delete(s.items, cur.key)
			removed++
		} else {
			// Because the list is ordered by recency, once we hit a fresh node from the tail we can stop.
			break
		}
		cur = prev
	}
	s.lastSweepNs = nowNs
	return removed
}

func (s *rlShard) allow(key string, limit int, window time.Duration, nowNs int64) (allowed bool, remaining int, retryAfterSec int, resetUnix int64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.lastSweepNs == 0 {
		s.lastSweepNs = nowNs
	} else if nowNs-s.lastSweepNs >= defaultStaleEvictInterval.Nanoseconds() && len(s.items) > 0 {
		s.sweepStale(nowNs, (2 * window).Nanoseconds())
	}

	ratePerNs := float64(limit) / float64(window.Nanoseconds())
	capFloat := float64(limit)

	node, ok := s.items[key]
	if !ok {
		if len(s.items) >= s.maxKeys {
			s.evictLRU()
		}
		node = &rlNode{
			key:          key,
			tokens:       capFloat,
			lastRefillNs: nowNs,
			lastSeenNs:   nowNs,
		}
		s.items[key] = node
		s.pushFront(node)
	} else {
		elapsed := nowNs - node.lastRefillNs
		if elapsed > 0 {
			node.tokens = math.Min(capFloat, node.tokens+float64(elapsed)*ratePerNs)
			node.lastRefillNs = nowNs
		}
		node.lastSeenNs = nowNs
		s.moveToFront(node)
	}

	if node.tokens >= 1.0 {
		node.tokens -= 1.0
		rem := int(math.Floor(node.tokens))
		if rem < 0 {
			rem = 0
		}
		deficit := capFloat - node.tokens
		resetNs := nowNs + int64(deficit/ratePerNs)
		return true, rem, 0, time.Unix(0, resetNs).Unix()
	}

	needed := 1.0 - node.tokens
	waitSec := int(math.Ceil(needed / (float64(limit) / window.Seconds())))
	if waitSec < 1 {
		waitSec = 1
	}
	resetUnix = time.Unix(0, nowNs).Add(time.Duration(waitSec) * time.Second).Unix()
	return false, 0, waitSec, resetUnix
}

// TieredRateLimiter provides OOM-safe sharded bounded-LRU tiered rate limiting.
type TieredRateLimiter struct {
	trustedProxies []netip.Prefix
	maxKeys        int
	window         time.Duration
	authIPLimit    int
	writeLimit     int
	readLimit      int
	clock          func() time.Time
	shards         [rateLimitNumShards]*rlShard
}

// NewTieredRateLimiter builds a sharded bounded-LRU rate limiter.
func NewTieredRateLimiter(cfg RateLimiterConfig) *TieredRateLimiter {
	if cfg.MaxKeys <= 0 {
		cfg.MaxKeys = defaultRateLimitMaxKeys
	}
	if cfg.Window <= 0 {
		cfg.Window = defaultRateLimitWindow
	}
	if cfg.AuthIPLimit <= 0 {
		cfg.AuthIPLimit = defaultAuthIPRateLimit
	}
	if cfg.WriteLimit <= 0 {
		cfg.WriteLimit = defaultWriteRouteLimit
	}
	if cfg.ReadLimit <= 0 {
		cfg.ReadLimit = defaultReadRouteLimit
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}

	rl := &TieredRateLimiter{
		trustedProxies: append([]netip.Prefix(nil), cfg.TrustedProxies...),
		maxKeys:        cfg.MaxKeys,
		window:         cfg.Window,
		authIPLimit:    cfg.AuthIPLimit,
		writeLimit:     cfg.WriteLimit,
		readLimit:      cfg.ReadLimit,
		clock:          cfg.Clock,
	}

	perShard := cfg.MaxKeys / rateLimitNumShards
	rem := cfg.MaxKeys % rateLimitNumShards
	for i := 0; i < rateLimitNumShards; i++ {
		capI := perShard
		if i < rem {
			capI++
		}
		if capI < 1 {
			capI = 1
		}
		rl.shards[i] = newRLShard(capI)
	}
	return rl
}

func (rl *TieredRateLimiter) TrustedProxies() []netip.Prefix {
	return append([]netip.Prefix(nil), rl.trustedProxies...)
}

// ClientIP extracts the real client IP using this limiter's trusted proxy configuration.
func (rl *TieredRateLimiter) ClientIP(r *http.Request) netip.Addr {
	return ExtractClientIP(r, rl.trustedProxies)
}

func (rl *TieredRateLimiter) shardFor(key string) *rlShard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return rl.shards[h.Sum32()%rateLimitNumShards]
}

func normalizeRateLimitKey(raw string) string {
	if len(raw) <= 96 {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	return "h:" + hex.EncodeToString(sum[:16])
}

// Allow checks and consumes 1 token for the specified key and limit.
func (rl *TieredRateLimiter) Allow(key string, limit int) (allowed bool, remaining int, retryAfterSec int, resetUnix int64) {
	if limit <= 0 {
		return true, 0, 0, rl.clock().Unix()
	}
	normKey := normalizeRateLimitKey(key)
	nowNs := rl.clock().UnixNano()
	return rl.shardFor(normKey).allow(normKey, limit, rl.window, nowNs)
}

// SweepStale runs an explicit eviction sweep across all shards (periodic maintenance / tests).
func (rl *TieredRateLimiter) SweepStale() int {
	nowNs := rl.clock().UnixNano()
	staleAfterNs := (2 * rl.window).Nanoseconds()
	total := 0
	for _, s := range rl.shards {
		s.mu.Lock()
		total += s.sweepStale(nowNs, staleAfterNs)
		s.mu.Unlock()
	}
	return total
}

// TotalKeys returns the current number of tracked rate-limit keys across all shards.
func (rl *TieredRateLimiter) TotalKeys() int {
	total := 0
	for _, s := range rl.shards {
		s.mu.Lock()
		total += len(s.items)
		s.mu.Unlock()
	}
	return total
}

func stripChannelAliasForRateLimit(p string) string {
	const prefix = "/api/v1/channels/"
	if strings.HasPrefix(p, prefix) {
		rest := strings.TrimPrefix(p, prefix)
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			tail := rest[slash+1:]
			if tail != "" {
				return "/api/v1/" + tail
			}
		}
	}
	return p
}

// ClassifyRateLimitRoute classifies an HTTP request into a rate-limit tier and stable route bucket.
func ClassifyRateLimitRoute(method, rawPath, rawQuery string) (tier RateLimitTier, routeGroup string) {
	if method == http.MethodOptions {
		return RateLimitTierNone, ""
	}
	p := stripChannelAliasForRateLimit(rawPath)
	if !strings.HasPrefix(p, "/api/v1/") {
		return RateLimitTierNone, ""
	}
	if p == "/api/v1/health" {
		return RateLimitTierNone, ""
	}

	// Tier 1: Unauthenticated / sensitive auth & invite endpoints (10 req/min/IP).
	switch p {
	case "/api/v1/auth/login", "/api/v1/auth/register", "/api/v1/auth/refresh":
		return RateLimitTierAuthIP, "auth:" + p
	}
	if strings.HasPrefix(p, "/api/v1/auth/sso/") {
		return RateLimitTierAuthIP, "auth:sso"
	}
	if method == http.MethodPost && (strings.HasPrefix(p, "/api/v1/invites/") || strings.Contains(p, "/invites/redeem") || p == "/api/v1/invites/join") {
		return RateLimitTierAuthIP, "auth:invite"
	}

	// Tier 2: Expensive reads (unfurl, exports, backup downloads) & all mutations (60 req/min).
	if strings.HasPrefix(p, "/api/v1/links/unfurl") {
		return RateLimitTierAuthedWrite, "unfurl"
	}
	if p == "/api/v1/admin/audit-logs/export" || (p == "/api/v1/admin/audit-logs" && strings.Contains(strings.ToLower(rawQuery), "format=csv")) {
		return RateLimitTierAuthedWrite, "admin_audit_export"
	}
	if strings.HasPrefix(p, "/api/v1/admin/backups/") && strings.HasSuffix(p, "/download") {
		return RateLimitTierAuthedWrite, "admin_backup_download"
	}
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return RateLimitTierAuthedWrite, routeBucketName(p)
	default:
		return RateLimitTierAuthedRead, routeBucketName(p)
	}
}

func routeBucketName(p string) string {
	trimmed := strings.TrimPrefix(p, "/api/v1/")
	parts := strings.Split(trimmed, "/")
	if len(parts) == 0 || parts[0] == "" {
		return "api"
	}
	if len(parts) >= 2 && (parts[0] == "admin" || parts[0] == "auth" || parts[0] == "office-bridge" || parts[0] == "ops") {
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

// Middleware wraps an http.Handler with bypass-proof, OOM-safe tiered rate limiting.
// resolveUserID may return a verified user ID for authenticated requests (or "" for unauthenticated).
func (rl *TieredRateLimiter) Middleware(resolveUserID func(r *http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if rl == nil {
				next.ServeHTTP(w, r)
				return
			}
			tier, routeGroup := ClassifyRateLimitRoute(r.Method, r.URL.Path, r.URL.RawQuery)
			if tier == RateLimitTierNone {
				next.ServeHTTP(w, r)
				return
			}

			clientIP := rl.ClientIP(r)
			ipKey := "unknown"
			if clientIP.IsValid() {
				ipKey = clientIP.String()
			}

			var bucketKey string
			var limit int
			switch tier {
			case RateLimitTierAuthIP:
				bucketKey = "ip:" + ipKey + "|" + routeGroup
				limit = rl.authIPLimit
			case RateLimitTierAuthedWrite:
				limit = rl.writeLimit
				uid := ""
				if resolveUserID != nil {
					uid = strings.TrimSpace(resolveUserID(r))
				}
				if uid != "" {
					bucketKey = "usr:" + uid + "|w|" + routeGroup
				} else {
					bucketKey = "ip:" + ipKey + "|w|" + routeGroup
				}
			case RateLimitTierAuthedRead:
				limit = rl.readLimit
				uid := ""
				if resolveUserID != nil {
					uid = strings.TrimSpace(resolveUserID(r))
				}
				if uid != "" {
					bucketKey = "usr:" + uid + "|r|" + routeGroup
				} else {
					bucketKey = "ip:" + ipKey + "|r|" + routeGroup
				}
			}

			allowed, remaining, retryAfter, resetUnix := rl.Allow(bucketKey, limit)
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limit))
			w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetUnix, 10))
			if !allowed {
				w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
				WriteProblem(w, http.StatusTooManyRequests, "rate_limited", "rate limit exceeded; retry later", GetRequestID(r.Context()), map[string]any{
					"tier":                string(tier),
					"retry_after_seconds": retryAfter,
				})
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
