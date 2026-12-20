package webui

import (
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

//go:embed all:dist
var distFS embed.FS

// DistFS returns the embedded dist filesystem rooted at dist/.
func DistFS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}

// PathTraversalGuard MUST wrap outside http.ServeMux so raw traversal targets
// (e.g. /../../etc/passwd, /%2e%2e/secret.txt, /_framework/%2e%2e/...) are
// rejected with 400 invalid_uri or 403 path_traversal_denied BEFORE ServeMux
// cleans paths or emits 301 Moved Permanently redirects.
// It never touches the OS filesystem and never hijacks non-WS Upgrade headers.
func PathTraversalGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawTarget := r.RequestURI
		if rawTarget == "" {
			if r.URL.RawPath != "" {
				rawTarget = r.URL.RawPath
			} else {
				rawTarget = r.URL.Path
			}
		}

		if idx := strings.IndexAny(rawTarget, "?#"); idx >= 0 {
			rawTarget = rawTarget[:idx]
		}

		// Handle absolute-form request-target if sent by proxy/client (http://host/path)
		if strings.HasPrefix(rawTarget, "http://") || strings.HasPrefix(rawTarget, "https://") {
			if u, err := url.Parse(rawTarget); err == nil {
				if u.RawPath != "" {
					rawTarget = u.RawPath
				} else {
					rawTarget = u.Path
				}
			}
		}

		lowerRaw := strings.ToLower(rawTarget)
		if strings.ContainsRune(rawTarget, '\\') ||
			strings.ContainsRune(rawTarget, 0) ||
			strings.Contains(lowerRaw, "%5c") ||
			strings.Contains(lowerRaw, "%00") {
			writeTraversalProblem(w, r, http.StatusForbidden, "path_traversal_denied", "path traversal denied")
			return
		}

		unescaped, err := url.PathUnescape(rawTarget)
		if err != nil {
			writeTraversalProblem(w, r, http.StatusBadRequest, "invalid_uri", "malformed percent-encoding in request URI")
			return
		}
		if strings.ContainsRune(unescaped, '\\') || strings.ContainsRune(unescaped, 0) {
			writeTraversalProblem(w, r, http.StatusForbidden, "path_traversal_denied", "path traversal denied")
			return
		}

		if hasDotDotSegment(rawTarget) || hasDotDotSegment(unescaped) || hasDotDotSegment(r.URL.Path) {
			writeTraversalProblem(w, r, http.StatusForbidden, "path_traversal_denied", "path traversal denied")
			return
		}

		next.ServeHTTP(w, r)
	})
}

func hasDotDotSegment(p string) bool {
	if p == "" {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// Handler serves embedded PWA static assets from embed.FS with SPA fallback for
// clean extensionless GET/HEAD routes and 404 not_found for missing assets.
func Handler() http.Handler {
	sub, err := DistFS()
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeTraversalProblem(w, r, http.StatusInternalServerError, "internal_error", "embedded webui unavailable")
		})
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeTraversalProblem(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}

		clean := path.Clean("/" + r.URL.Path)
		if strings.HasPrefix(clean, "/api/") || clean == "/api" ||
			strings.HasPrefix(clean, "/ws/") || clean == "/ws" ||
			strings.HasPrefix(clean, "/.well-known/") || clean == "/.well-known" ||
			strings.HasPrefix(clean, "/admin/") || clean == "/admin" {
			writeTraversalProblem(w, r, http.StatusNotFound, "not_found", "resource not found")
			return
		}

		rel := strings.TrimPrefix(clean, "/")
		if rel == "" || rel == "." {
			rel = "index.html"
		}

		if fs.ValidPath(rel) {
			if serveEmbeddedWithCompression(w, r, sub, rel) {
				return
			}
		}

		// Missing /_framework/* or any path containing a file extension MUST return 404, not SPA index.html.
		if strings.HasPrefix(clean, "/_framework/") || clean == "/_framework" || hasFileExtension(clean) {
			writeTraversalProblem(w, r, http.StatusNotFound, "not_found", "asset not found")
			return
		}

		if serveEmbeddedWithCompression(w, r, sub, "index.html") {
			return
		}
		writeTraversalProblem(w, r, http.StatusNotFound, "not_found", "index.html not found")
	})
}

func hasFileExtension(cleanPath string) bool {
	base := path.Base(cleanPath)
	if base == "" || base == "/" || base == "." {
		return false
	}
	return path.Ext(base) != ""
}

func acceptsEncoding(r *http.Request, enc string) bool {
	if r == nil {
		return false
	}
	ae := strings.ToLower(r.Header.Get("Accept-Encoding"))
	for _, part := range strings.Split(ae, ",") {
		tok := strings.TrimSpace(strings.Split(part, ";")[0])
		if tok == enc {
			return true
		}
	}
	return false
}

func isImmutableHashedAsset(rel string) bool {
	if strings.HasPrefix(rel, "assets/") {
		return true
	}
	if strings.HasPrefix(rel, "_framework/") {
		base := path.Base(rel)
		if base == "dotnet.js" || base == "denv-wasm-worker.mjs" || base == "blazor.boot.json" {
			return false
		}
		return true
	}
	return false
}

func serveEmbeddedWithCompression(w http.ResponseWriter, r *http.Request, sub fs.FS, rel string) bool {
	// Skip trying to double-compress already-compressed endpoints
	ext := strings.ToLower(path.Ext(rel))
	if ext != ".br" && ext != ".gz" && r != nil && r.Header.Get("Range") == "" {
		if acceptsEncoding(r, "br") {
			if brData, err := fs.ReadFile(sub, rel+".br"); err == nil {
				w.Header().Set("Content-Encoding", "br")
				w.Header().Add("Vary", "Accept-Encoding")
				serveEmbeddedFile(w, r, rel, brData)
				return true
			}
		}
		if acceptsEncoding(r, "gzip") {
			if gzData, err := fs.ReadFile(sub, rel+".gz"); err == nil {
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Add("Vary", "Accept-Encoding")
				serveEmbeddedFile(w, r, rel, gzData)
				return true
			}
		}
	}
	data, err := fs.ReadFile(sub, rel)
	if err != nil {
		return false
	}
	if ext != ".br" && ext != ".gz" && strings.HasPrefix(rel, "_framework/") {
		w.Header().Add("Vary", "Accept-Encoding")
	}
	serveEmbeddedFile(w, r, rel, data)
	return true
}

func serveEmbeddedFile(w http.ResponseWriter, r *http.Request, name string, data []byte) {
	ct := detectContentType(name, data)
	w.Header().Set("Content-Type", ct)
	if name == "index.html" || name == "manifest.webmanifest" ||
		strings.HasSuffix(name, "blazor.boot.json") ||
		strings.HasSuffix(name, "/dotnet.js") ||
		strings.HasSuffix(name, "/denv-wasm-worker.mjs") {
		w.Header().Set("Cache-Control", "no-cache")
	} else if isImmutableHashedAsset(name) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func detectContentType(name string, data []byte) string {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".wasm":
		return "application/wasm"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return http.DetectContentType(data)
}

func writeTraversalProblem(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	reqID := strings.TrimSpace(w.Header().Get("X-Request-Id"))
	if reqID == "" {
		reqID = strings.TrimSpace(r.Header.Get("X-Request-Id"))
	}
	if reqID == "" {
		reqID = protocol.NewID("req_")
		w.Header().Set("X-Request-Id", reqID)
	}
	typ := "https://tinadec.dev/errors/" + code
	title := code
	st := int32(status)
	detail := msg
	pd := protocol.ProblemDetails{
		Code:      code,
		Message:   msg,
		Details:   map[string]json.RawMessage{},
		RequestID: reqID,
		Type:      &typ,
		Title:     &title,
		Status:    &st,
		Detail:    &detail,
	}
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(pd)
}
