package blobstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"strconv"
	"strings"
	"time"
)

// CustomHTTPDriver uploads media to third-party or self-hosted HTTP image/file hosts
// (e.g. Lsky Pro, Chevereto, custom upload gateways) and extracts the returned URL via dot-path.
type CustomHTTPDriver struct {
	cfg           CustomHTTPConfig
	httpClient    *http.Client
	allowLoopback bool
}

type CustomHTTPOption func(*CustomHTTPDriver)

func WithCustomHTTPClient(c *http.Client) CustomHTTPOption {
	return func(d *CustomHTTPDriver) {
		if c != nil {
			d.httpClient = c
		}
	}
}

func WithCustomHTTPAllowLoopback(allow bool) CustomHTTPOption {
	return func(d *CustomHTTPDriver) {
		d.allowLoopback = allow
	}
}

func NewCustomHTTPDriver(cfg CustomHTTPConfig, opts ...CustomHTTPOption) (*CustomHTTPDriver, error) {
	d := &CustomHTTPDriver{cfg: cfg}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}

	d.cfg.UploadURL = strings.TrimSpace(d.cfg.UploadURL)
	if _, err := ValidateRemoteURL(d.cfg.UploadURL, d.allowLoopback); err != nil {
		return nil, err
	}

	method := strings.ToUpper(strings.TrimSpace(d.cfg.Method))
	if method == "" {
		method = http.MethodPost
	}
	if method != http.MethodPost && method != http.MethodPut {
		return nil, fmt.Errorf("%w: custom_http method must be POST or PUT", ErrInvalidConfig)
	}
	d.cfg.Method = method

	d.cfg.FileField = strings.TrimSpace(d.cfg.FileField)
	if d.cfg.FileField == "" {
		d.cfg.FileField = "file"
	}
	d.cfg.AuthHeaderName = strings.TrimSpace(d.cfg.AuthHeaderName)
	d.cfg.AuthHeaderValue = strings.TrimSpace(d.cfg.AuthHeaderValue)
	d.cfg.ResponseURLPath = strings.TrimSpace(d.cfg.ResponseURLPath)
	if d.cfg.ResponseURLPath == "" {
		d.cfg.ResponseURLPath = "data.url"
	}
	if d.cfg.TimeoutSeconds <= 0 {
		d.cfg.TimeoutSeconds = 30
	}
	if d.cfg.TimeoutSeconds > 120 {
		d.cfg.TimeoutSeconds = 120
	}
	if d.httpClient == nil {
		d.httpClient = NewSafeHTTPClient(time.Duration(d.cfg.TimeoutSeconds)*time.Second, d.allowLoopback)
	}
	return d, nil
}

func (d *CustomHTTPDriver) Kind() BackendKind {
	return BackendCustomHTTP
}

func (d *CustomHTTPDriver) Put(ctx context.Context, key, contentType string, data []byte) (ObjectMeta, error) {
	normKey, err := NormalizeKey(key)
	if err != nil {
		return ObjectMeta{}, err
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}

	var req *http.Request
	if d.cfg.Method == http.MethodPut {
		req, err = http.NewRequestWithContext(ctx, http.MethodPut, d.cfg.UploadURL, bytes.NewReader(data))
		if err != nil {
			return ObjectMeta{}, err
		}
		req.Header.Set("Content-Type", contentType)
	} else {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		for k, v := range d.cfg.ExtraFields {
			if strings.TrimSpace(k) == "" {
				continue
			}
			if err := mw.WriteField(k, v); err != nil {
				return ObjectMeta{}, err
			}
		}
		filename := path.Base(normKey)
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escapeQuotes(d.cfg.FileField), escapeQuotes(filename)))
		h.Set("Content-Type", contentType)
		part, err := mw.CreatePart(h)
		if err != nil {
			return ObjectMeta{}, err
		}
		if _, err := part.Write(data); err != nil {
			return ObjectMeta{}, err
		}
		if err := mw.Close(); err != nil {
			return ObjectMeta{}, err
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.UploadURL, &body)
		if err != nil {
			return ObjectMeta{}, err
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
	}

	req.Header.Set("Accept", "application/json")
	if d.cfg.AuthHeaderName != "" && d.cfg.AuthHeaderValue != "" {
		req.Header.Set(d.cfg.AuthHeaderName, d.cfg.AuthHeaderValue)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(custom_http): upload request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(custom_http): read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ObjectMeta{}, fmt.Errorf("blobstore(custom_http): upload HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var decoded any
	if err := json.Unmarshal(respBody, &decoded); err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(custom_http): response is not valid JSON: %w", err)
	}
	extractedURL, ok := ExtractDotPathString(decoded, d.cfg.ResponseURLPath)
	if !ok || strings.TrimSpace(extractedURL) == "" {
		return ObjectMeta{}, fmt.Errorf("blobstore(custom_http): response missing URL at path %q", d.cfg.ResponseURLPath)
	}
	extractedURL = strings.TrimSpace(extractedURL)
	if _, err := ValidateRemoteURL(extractedURL, d.allowLoopback); err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(custom_http): returned URL rejected: %w", err)
	}

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])
	return ObjectMeta{
		Backend:     BackendCustomHTTP,
		Key:         normKey,
		ExternalURL: extractedURL,
		ContentType: contentType,
		SizeBytes:   int64(len(data)),
		SHA256Hex:   shaHex,
		ETag:        `"` + shaHex + `"`,
		ModTime:     time.Now().UTC(),
	}, nil
}

func (d *CustomHTTPDriver) Open(ctx context.Context, key string) (io.ReadCloser, ObjectMeta, error) {
	// If key is an http(s) URL, safely proxy-fetch it.
	if strings.HasPrefix(strings.ToLower(key), "http://") || strings.HasPrefix(strings.ToLower(key), "https://") {
		if _, err := ValidateRemoteURL(key, d.allowLoopback); err != nil {
			return nil, ObjectMeta{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, key, nil)
		if err != nil {
			return nil, ObjectMeta{}, err
		}
		resp, err := d.httpClient.Do(req)
		if err != nil {
			return nil, ObjectMeta{}, err
		}
		if resp.StatusCode == http.StatusNotFound {
			_ = resp.Body.Close()
			return nil, ObjectMeta{}, ErrNotFound
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			return nil, ObjectMeta{}, fmt.Errorf("blobstore(custom_http): fetch HTTP %d", resp.StatusCode)
		}
		return resp.Body, ObjectMeta{
			Backend:     BackendCustomHTTP,
			Key:         key,
			ExternalURL: key,
			ContentType: resp.Header.Get("Content-Type"),
			SizeBytes:   resp.ContentLength,
			ETag:        resp.Header.Get("ETag"),
		}, nil
	}
	return nil, ObjectMeta{}, ErrNotFound
}

func (d *CustomHTTPDriver) Stat(_ context.Context, _ string) (ObjectMeta, error) {
	return ObjectMeta{}, ErrNotFound
}

func (d *CustomHTTPDriver) Delete(_ context.Context, _ string) error {
	// Custom HTTP image hosts typically do not expose a standardized delete API.
	return nil
}

func (d *CustomHTTPDriver) ResolveRead(_ context.Context, key string, opts ReadOptions) (ReadResolution, error) {
	target := strings.TrimSpace(opts.ExternalURL)
	if target == "" && (strings.HasPrefix(strings.ToLower(key), "http://") || strings.HasPrefix(strings.ToLower(key), "https://")) {
		target = key
	}
	if target == "" {
		return ReadResolution{}, ErrNotFound
	}
	return ReadResolution{
		Kind: ReadResolutionRedirectPublic,
		URL:  target,
	}, nil
}

func (d *CustomHTTPDriver) HealthCheck(ctx context.Context) error {
	if _, err := ValidateRemoteURL(d.cfg.UploadURL, d.allowLoopback); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, d.cfg.UploadURL, nil)
	if err != nil {
		return err
	}
	if d.cfg.AuthHeaderName != "" && d.cfg.AuthHeaderValue != "" {
		req.Header.Set(d.cfg.AuthHeaderName, d.cfg.AuthHeaderValue)
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("blobstore(custom_http): endpoint unreachable: %w", err)
	}
	defer resp.Body.Close()
	// Many upload endpoints return 405 Method Not Allowed or 400 on HEAD while still proving TLS & reachability.
	if resp.StatusCode >= 500 {
		return fmt.Errorf("blobstore(custom_http): endpoint returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// ExtractDotPathString extracts a string value from decoded JSON using a dot-separated path
// (e.g. "data.url", "url", "data.links.url", "items.0.url").
func ExtractDotPathString(doc any, dotPath string) (string, bool) {
	p := strings.TrimSpace(dotPath)
	if p == "" {
		return "", false
	}
	cur := doc
	for _, seg := range strings.Split(p, ".") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			return "", false
		}
		switch node := cur.(type) {
		case map[string]any:
			val, ok := node[seg]
			if !ok {
				return "", false
			}
			cur = val
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return "", false
			}
			cur = node[idx]
		default:
			return "", false
		}
	}
	s, ok := cur.(string)
	return s, ok
}

func escapeQuotes(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}
