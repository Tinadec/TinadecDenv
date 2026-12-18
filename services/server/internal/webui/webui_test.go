package webui_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/webui"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok","service":"test"}`))
	})
	mux.Handle("/", webui.Handler())
	srv := httptest.NewServer(webui.PathTraversalGuard(mux))
	t.Cleanup(srv.Close)
	return srv
}

func TestWebUIServesEmbeddedAssetsAndSPAFallback(t *testing.T) {
	srv := newTestServer(t)

	// 1. Root index.html
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status=%d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET / Content-Type=%q, want text/html", ct)
	}
	if !strings.Contains(string(body), "<html") || !strings.Contains(string(body), "<title>Tinadec</title>") {
		t.Fatalf("GET / unexpected HTML: %s", string(body))
	}

	// 2. manifest.webmanifest
	resp, err = http.Get(srv.URL + "/manifest.webmanifest")
	if err != nil {
		t.Fatal(err)
	}
	mBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /manifest.webmanifest status=%d, want 200", resp.StatusCode)
	}
	var manifest map[string]any
	if err := json.Unmarshal(mBody, &manifest); err != nil {
		t.Fatalf("invalid manifest JSON: %v", err)
	}
	if manifest["start_url"] != "/" {
		t.Fatalf("manifest start_url=%v, want '/'", manifest["start_url"])
	}

	// 3. _framework/blazor.boot.json
	resp, err = http.Get(srv.URL + "/_framework/blazor.boot.json")
	if err != nil {
		t.Fatal(err)
	}
	fwBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /_framework/blazor.boot.json status=%d, want 200", resp.StatusCode)
	}
	var boot map[string]any
	if err := json.Unmarshal(fwBody, &boot); err != nil {
		t.Fatalf("invalid blazor.boot.json: %v", err)
	}

	// 4. Clean extensionless SPA route falls back to index.html
	resp, err = http.Get(srv.URL + "/channels/chn_123/board")
	if err != nil {
		t.Fatal(err)
	}
	spaBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SPA fallback status=%d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(spaBody), "<title>Tinadec</title>") {
		t.Fatalf("SPA fallback did not return index.html")
	}

	// 5. Missing _framework/* and missing extensioned asset return 404 (not SPA fallback)
	for _, p := range []string{"/_framework/missing.wasm", "/_framework/nonexistent", "/assets/missing.js"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s status=%d, want 404", p, resp.StatusCode)
		}
	}
}

func TestPathTraversalGuardRejectsMalformedAndTraversalTargets(t *testing.T) {
	srv := newTestServer(t)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	traversalPaths := []string{
		"/../../etc/passwd",
		"/../server/go.mod",
		"/%2e%2e/secret.txt",
		"/_framework/%2e%2e/%2e%2e/secret.txt",
		"/..%2fetc/passwd",
		"/foo\\..\\bar",
		"/%5c..%5csecret.txt",
	}
	for _, p := range traversalPaths {
		resp, err := client.Get(srv.URL + p)
		if err != nil {
			t.Fatalf("GET %s failed: %v", p, err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("GET %s status=%d (body=%s), want 403 (must never 301)", p, resp.StatusCode, string(b))
		}
		if strings.Contains(string(b), "module ") {
			t.Fatalf("GET %s leaked go.mod content", p)
		}
		var pd map[string]any
		if err := json.Unmarshal(b, &pd); err != nil || pd["code"] != "path_traversal_denied" {
			t.Fatalf("GET %s expected path_traversal_denied ProblemDetails, got %s", p, string(b))
		}
	}

	// Invalid percent-encoding -> 400 (net/http parser returns 400 over TCP, and PathTraversalGuard returns 400 invalid_uri ProblemDetails directly)
	addr := strings.TrimPrefix(srv.URL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("GET /%ZZinvalid HTTP/1.1\r\nHost: " + addr + "\r\nConnection: close\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("TCP GET /%%ZZinvalid status=%d, want 400", resp.StatusCode)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RequestURI = "/%ZZinvalid"
	rec := httptest.NewRecorder()
	webui.PathTraversalGuard(webui.Handler()).ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PathTraversalGuard /%%ZZinvalid status=%d, want 400", rec.Code)
	}
	var pd map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &pd); err != nil || pd["code"] != "invalid_uri" {
		t.Fatalf("expected invalid_uri ProblemDetails, got %s", rec.Body.String())
	}
}

func TestRawTCPSplitKeepAliveAndSpoofedUpgradeTraversal(t *testing.T) {
	srv := newTestServer(t)
	addr := strings.TrimPrefix(srv.URL, "http://")

	// 1. Split keep-alive raw TCP traversal: GET /api/v1/health then split GET /_framework/%2e + %2e/%2e%2e/secret.txt
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	if _, err := conn.Write([]byte("GET /api/v1/health HTTP/1.1\r\nHost: " + addr + "\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp1, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("first keep-alive response=%d, want 200", resp1.StatusCode)
	}

	if _, err := conn.Write([]byte("GET /_framework/%2e")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	if _, err := conn.Write([]byte("%2e/%2e%2e/secret.txt HTTP/1.1\r\nHost: " + addr + "\r\nConnection: close\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	resp2, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("split keep-alive traversal status=%d, want 403", resp2.StatusCode)
	}

	// 2. Pipelined spoofed Upgrade on /api/v1/health followed by traversal
	conn2, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	_ = conn2.SetDeadline(time.Now().Add(5 * time.Second))

	pipelined := "GET /api/v1/health HTTP/1.1\r\nHost: " + addr + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n" +
		"GET /_framework/%2e%2e/%2e%2e/secret.txt HTTP/1.1\r\nHost: " + addr + "\r\nConnection: close\r\n\r\n"
	if _, err := conn2.Write([]byte(pipelined)); err != nil {
		t.Fatal(err)
	}
	br2 := bufio.NewReader(conn2)
	r1, err := http.ReadResponse(br2, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(r1.Body)
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("spoofed Upgrade on /health status=%d, want 200", r1.StatusCode)
	}

	r2, err := http.ReadResponse(br2, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(r2.Body)
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusForbidden {
		t.Fatalf("pipelined traversal after spoofed Upgrade status=%d, want 403", r2.StatusCode)
	}
}
