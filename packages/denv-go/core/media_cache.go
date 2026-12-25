package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxMediaBytes      = 12 * 1024 * 1024 // 12 MiB safety cap
	maxInMemoryEntries = 256
)

// MediaCache provides a two-tier (RAM + local disk) singleflight asset cache for
// channel icons, group avatars, user avatars, and inline chat images.
type MediaCache struct {
	mu        sync.RWMutex
	dir       string
	channelID string
	httpCli   *http.Client
	mem       map[string][]byte
	order     []string
	inFlight  map[string][]func(string, []byte)
	failedAt  map[string]time.Time
}

// NewMediaCache initializes a MediaCache under cacheDir/media.
func NewMediaCache(cacheDir string) *MediaCache {
	if strings.TrimSpace(cacheDir) == "" {
		cacheDir = DefaultCacheDir()
	}
	return &MediaCache{
		dir: filepath.Join(cacheDir, "media"),
		httpCli: &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: mediaRedirect,
		},
		mem:      make(map[string][]byte, 64),
		inFlight: make(map[string][]func(string, []byte)),
		failedAt: make(map[string]time.Time),
	}
}

func sameMediaOrigin(origin, target *url.URL) bool {
	return target.User == nil && strings.EqualFold(target.Scheme, origin.Scheme) && strings.EqualFold(target.Host, origin.Host)
}

func mediaRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 || req.URL.User != nil {
		return http.ErrUseLastResponse
	}
	if !sameMediaOrigin(via[0].URL, req.URL) {
		req.Header.Del("X-Channel-Id")
		req.Header.Del("Authorization")
	}
	return nil
}

// NewScopedMediaCache isolates private attachments from other accounts and channels.
func NewScopedMediaCache(cacheDir, scope, channelID string) *MediaCache {
	c := NewMediaCache(cacheDir)
	c.dir = filepath.Join(c.dir, mediaHashKey(scope))
	c.channelID = channelID
	return c
}

// ResolveMediaURL turns relative server asset paths ("/api/v1/...", "/media/...")
// into absolute URLs using baseURL.
func ResolveMediaURL(rawURL, baseURL string) string {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return ""
	}
	lower := strings.ToLower(u)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return u
	}
	if strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "vector:") {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return ""
	}
	if strings.HasPrefix(u, "/") {
		return base + u
	}
	return base + "/" + u
}

func mediaHashKey(fullURL string) string {
	sum := sha256.Sum256([]byte(fullURL))
	return hex.EncodeToString(sum[:16])
}

// Get returns cached bytes synchronously if warm in RAM or on disk.
func (c *MediaCache) Get(fullURL string) ([]byte, bool) {
	if fullURL == "" {
		return nil, false
	}
	c.mu.RLock()
	if data, ok := c.mem[fullURL]; ok {
		c.mu.RUnlock()
		return data, true
	}
	c.mu.RUnlock()

	diskPath := filepath.Join(c.dir, mediaHashKey(fullURL))
	if data, err := os.ReadFile(diskPath); err == nil && len(data) > 0 {
		c.putMem(fullURL, data)
		return data, true
	}
	return nil, false
}

// FetchAsync ensures fullURL is downloaded in the background (deduplicated via singleflight),
// stored on disk + RAM, and invokes onReady once bytes are available.
func (c *MediaCache) FetchAsync(ctx context.Context, rawURL, baseURL, bearer string, onReady func(fullURL string, data []byte)) {
	fullURL := ResolveMediaURL(rawURL, baseURL)
	if fullURL == "" {
		return
	}
	if data, ok := c.Get(fullURL); ok {
		if onReady != nil {
			onReady(fullURL, data)
		}
		return
	}

	c.mu.Lock()
	// A download may have published its result during the disk lookup.
	if data, ok := c.mem[fullURL]; ok {
		c.mu.Unlock()
		if onReady != nil {
			onReady(fullURL, data)
		}
		return
	}
	if ts, failed := c.failedAt[fullURL]; failed && time.Since(ts) < 20*time.Second {
		c.mu.Unlock()
		return
	}
	if waiters, busy := c.inFlight[fullURL]; busy {
		if onReady != nil {
			c.inFlight[fullURL] = append(waiters, onReady)
		}
		c.mu.Unlock()
		return
	}
	var waiters []func(string, []byte)
	if onReady != nil {
		waiters = append(waiters, onReady)
	}
	c.inFlight[fullURL] = waiters
	c.mu.Unlock()

	go func() {
		data := c.download(ctx, fullURL, baseURL, bearer)
		if len(data) > 0 {
			c.putMem(fullURL, data)
		}
		c.mu.Lock()
		cbs := c.inFlight[fullURL]
		delete(c.inFlight, fullURL)
		if len(data) == 0 {
			c.failedAt[fullURL] = time.Now()
		} else {
			delete(c.failedAt, fullURL)
		}
		c.mu.Unlock()

		if len(data) > 0 {
			_ = os.MkdirAll(c.dir, 0o700)
			_ = os.WriteFile(filepath.Join(c.dir, mediaHashKey(fullURL)), data, 0o600)
			for _, cb := range cbs {
				if cb != nil {
					cb(fullURL, data)
				}
			}
		}
	}()
}

func (c *MediaCache) download(ctx context.Context, fullURL, baseURL, bearer string) []byte {
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fullURL, nil)
	if err != nil || req.URL.User != nil {
		return nil
	}
	if base, err := url.Parse(baseURL); err == nil && sameMediaOrigin(base, req.URL) && strings.TrimSpace(bearer) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearer))
		if c.channelID != "" {
			req.Header.Set("X-Channel-Id", c.channelID)
		}
	}
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxMediaBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxMediaBytes {
		return nil
	}
	return data
}

func (c *MediaCache) putMem(fullURL string, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.mem[fullURL]; !exists {
		c.order = append(c.order, fullURL)
		if len(c.order) > maxInMemoryEntries {
			evict := c.order[0]
			c.order = c.order[1:]
			delete(c.mem, evict)
		}
	}
	c.mem[fullURL] = data
}
