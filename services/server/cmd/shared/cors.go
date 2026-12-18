package shared

import (
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"

	"tinadec.dev/denv/server/internal/license"
)

const (
	corsAllowMethods  = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	corsAllowHeaders  = "Authorization, Content-Type, X-Requested-With, X-Denv-Channel-Id, X-Channel-Id, X-Channel-Secret, X-Request-Id, Last-Event-ID, Cache-Control, Accept"
	corsExposeHeaders = "X-Request-Id, Content-Type, Content-Disposition"
)

// CORSMiddleware governs cross-origin REST & SSE requests.
//
// Security model:
//   - Always emits `Vary: Origin` whenever an `Origin` header is present.
//   - Deliberately skips `/ws/v1` and `/ws/v1/office-bridge` so WebSocket handlers enforce
//     their own strict Origin / one-time ticket policies.
//   - When `DENV_CORS_ALLOWLIST` is set (comma-separated origins, e.g.
//     "https://app.example.com,http://127.0.0.1:5174"), only matching origins (plus
//     controlled desktop loopback origins when `DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS=true`)
//     are allowed. In production builds (`license.IsProductionBuild()`, `DENV_ENV=production`,
//     or `DENV_CORS_STRICT=true`), wildcard `*` is NEVER combined with credentials reflection.
//   - When `DENV_CORS_ALLOWLIST` is unset in production mode, blanket arbitrary-origin +
//     credentials reflection is DISABLED: only same-host requests (and controlled desktop
//     loopback `127.0.0.1:<port>` / `localhost:<port>` / `[::1]:<port>` when
//     `DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS=true`) are reflected.
//   - In non-production dev/test mode with `DENV_CORS_ALLOWLIST` unset, valid http(s) origins
//     remain allowed for local multi-server development compatibility.
func CORSMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws/v1" || r.URL.Path == "/ws/v1/office-bridge" {
			next.ServeHTTP(w, r)
			return
		}

		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			w.Header().Add("Vary", "Origin")
		}
		if origin != "" && isCORSOriginAllowed(r, origin) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Set("Access-Control-Allow-Methods", corsAllowMethods)
			h.Set("Access-Control-Allow-Headers", corsAllowHeaders)
			h.Set("Access-Control-Expose-Headers", corsExposeHeaders)
			h.Set("Access-Control-Max-Age", "600")
		}

		if r.Method == http.MethodOptions {
			h := w.Header()
			h.Add("Vary", "Access-Control-Request-Method")
			h.Add("Vary", "Access-Control-Request-Headers")
			if origin == "" {
				h.Set("Access-Control-Allow-Methods", corsAllowMethods)
				h.Set("Access-Control-Allow-Headers", corsAllowHeaders)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func isProductionCORSMode() bool {
	if license.IsProductionBuild() {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("DENV_ENV")), "production") {
		return true
	}
	return envCORSBool("DENV_CORS_STRICT")
}

func envCORSBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func isDesktopLoopbackCORSEnabled() bool {
	return envCORSBool("DENV_ALLOW_DESKTOP_LOOPBACK_ORIGINS")
}

func isLoopbackCORSOrigin(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func isCORSOriginAllowed(r *http.Request, origin string) bool {
	u, ok := parseValidCORSOrigin(origin)
	if !ok {
		return false
	}

	prod := isProductionCORSMode()
	rawAllowlist := strings.TrimSpace(os.Getenv("DENV_CORS_ALLOWLIST"))
	normOrigin := strings.TrimRight(origin, "/")
	normLower := strings.ToLower(normOrigin)

	if rawAllowlist != "" {
		for _, entry := range strings.Split(rawAllowlist, ",") {
			e := strings.TrimRight(strings.TrimSpace(entry), "/")
			if e == "" {
				continue
			}
			if e == "*" {
				// Never reflect arbitrary origin with Access-Control-Allow-Credentials: true in production.
				if !prod {
					return true
				}
				continue
			}
			if strings.EqualFold(e, normOrigin) {
				return true
			}
			if strings.Contains(e, "*") {
				if matched, err := path.Match(strings.ToLower(e), normLower); err == nil && matched {
					return true
				}
			}
		}
		if isDesktopLoopbackCORSEnabled() && isLoopbackCORSOrigin(u) {
			return true
		}
		return false
	}

	if prod {
		// Strict production default: NO blanket arbitrary-origin + credentials reflection.
		if r != nil && strings.TrimSpace(r.Host) != "" && strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) {
			return true
		}
		if isDesktopLoopbackCORSEnabled() && isLoopbackCORSOrigin(u) {
			return true
		}
		return false
	}

	// Non-production dev/test mode: retain multi-server compatibility unless explicitly disabled.
	return true
}

func parseValidCORSOrigin(origin string) (*url.URL, bool) {
	if strings.ContainsAny(origin, "\r\n") {
		return nil, false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return nil, false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, false
	}
	if u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, false
	}
	return u, true
}

func isValidCORSOrigin(origin string) bool {
	_, ok := parseValidCORSOrigin(origin)
	return ok
}

func requestHeaderChannelID(r *http.Request) string {
	if r == nil {
		return ""
	}
	if v := strings.TrimSpace(r.Header.Get("X-Channel-Id")); v != "" {
		return v
	}
	return strings.TrimSpace(r.Header.Get("X-Denv-Channel-Id"))
}

func requestServerURL(r *http.Request, fallback string) string {
	if r != nil && strings.TrimSpace(r.Host) != "" {
		scheme := "http"
		if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
			if idx := strings.IndexByte(proto, ','); idx >= 0 {
				proto = strings.TrimSpace(proto[:idx])
			}
			if proto == "https" || proto == "http" {
				scheme = proto
			}
		} else if r.TLS != nil {
			scheme = "https"
		}
		return scheme + "://" + strings.TrimSpace(r.Host)
	}
	return strings.TrimRight(strings.TrimSpace(fallback), "/")
}
