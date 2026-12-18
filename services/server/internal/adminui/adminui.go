package adminui

import (
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

//go:embed all:dist
var distFS embed.FS

// DistFS returns the embedded selfhost-admin dist filesystem rooted at dist/.
func DistFS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}

// Handler serves the embedded selfhost-admin SPA under /admin/ with strict
// isolation from user client-web (/) assets:
//   - GET/HEAD /admin -> 301 redirect to /admin/ (preserving query string)
//   - GET/HEAD /admin/assets/... -> embedded static asset with Content-Type
//   - GET/HEAD /admin/<missing.ext> -> 404 not_found ProblemDetails
//   - GET/HEAD /admin/<clean-spa-route> -> SPA fallback to dist/index.html
func Handler() http.Handler {
	sub, err := DistFS()
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeProblem(w, r, http.StatusInternalServerError, "internal_error", "embedded adminui unavailable")
		})
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeProblem(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}

		// Canonical redirect /admin -> /admin/ so relative/base assets resolve cleanly.
		if r.URL.Path == "/admin" {
			target := "/admin/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}

		if !strings.HasPrefix(r.URL.Path, "/admin/") {
			writeProblem(w, r, http.StatusNotFound, "not_found", "admin resource not found")
			return
		}

		trimmed := strings.TrimPrefix(r.URL.Path, "/admin")
		clean := path.Clean("/" + trimmed)
		rel := strings.TrimPrefix(clean, "/")
		if rel == "" || rel == "." {
			rel = "index.html"
		}

		if fs.ValidPath(rel) {
			if data, readErr := fs.ReadFile(sub, rel); readErr == nil {
				serveEmbeddedFile(w, r, rel, data)
				return
			}
		}

		// Missing asset with file extension or under /assets/* MUST return 404, not SPA index.html.
		if strings.HasPrefix(clean, "/assets/") || clean == "/assets" || hasFileExtension(clean) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "admin asset not found")
			return
		}

		indexBytes, readErr := fs.ReadFile(sub, "index.html")
		if readErr != nil {
			writeProblem(w, r, http.StatusNotFound, "not_found", "admin console bundle not built")
			return
		}
		serveEmbeddedFile(w, r, "index.html", indexBytes)
	})
}

func hasFileExtension(cleanPath string) bool {
	base := path.Base(cleanPath)
	if base == "" || base == "/" || base == "." {
		return false
	}
	return path.Ext(base) != ""
}

func serveEmbeddedFile(w http.ResponseWriter, r *http.Request, name string, data []byte) {
	ct := detectContentType(name, data)
	w.Header().Set("Content-Type", ct)
	if name == "index.html" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func detectContentType(name string, data []byte) string {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	case ".woff2":
		return "font/woff2"
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return http.DetectContentType(data)
}

func writeProblem(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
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
