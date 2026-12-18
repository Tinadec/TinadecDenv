package blobstore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	s3ServiceName       = "s3"
	s3UnsignedPayload   = "UNSIGNED-PAYLOAD"
	defaultS3Region     = "us-east-1"
	defaultPresignTTL   = 15 * time.Minute
	maxPresignTTL       = 24 * time.Hour
)

// S3Driver implements Driver for AWS S3, Cloudflare R2, Aliyun OSS, Tencent COS, MinIO, and Garage
// using pure Go stdlib AWS Signature Version 4 (zero external SDK dependencies).
type S3Driver struct {
	cfg           S3Config
	endpointURL   *url.URL
	publicBaseURL *url.URL
	httpClient    *http.Client
	clock         func() time.Time
	allowLoopback bool
}

type S3Option func(*S3Driver)

func WithS3HTTPClient(c *http.Client) S3Option {
	return func(d *S3Driver) {
		if c != nil {
			d.httpClient = c
		}
	}
}

func WithS3Clock(fn func() time.Time) S3Option {
	return func(d *S3Driver) {
		if fn != nil {
			d.clock = fn
		}
	}
}

func WithS3AllowLoopback(allow bool) S3Option {
	return func(d *S3Driver) {
		d.allowLoopback = allow
	}
}

func NewS3Driver(cfg S3Config, opts ...S3Option) (*S3Driver, error) {
	d := &S3Driver{
		cfg:   cfg,
		clock: func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}

	d.cfg.Endpoint = strings.TrimSpace(d.cfg.Endpoint)
	d.cfg.Bucket = strings.TrimSpace(d.cfg.Bucket)
	d.cfg.Region = strings.TrimSpace(d.cfg.Region)
	if d.cfg.Region == "" {
		d.cfg.Region = defaultS3Region
	}
	d.cfg.AccessKey = strings.TrimSpace(d.cfg.AccessKey)
	d.cfg.SecretKey = strings.TrimSpace(d.cfg.SecretKey)
	d.cfg.KeyPrefix = strings.Trim(strings.TrimSpace(d.cfg.KeyPrefix), "/")
	d.cfg.PublicBaseURL = strings.TrimRight(strings.TrimSpace(d.cfg.PublicBaseURL), "/")
	if d.cfg.ReadMode == "" {
		d.cfg.ReadMode = ReadModeProxy
	}
	if !d.cfg.ReadMode.Valid() {
		return nil, fmt.Errorf("%w: invalid s3 read_mode %q", ErrInvalidConfig, d.cfg.ReadMode)
	}
	if d.cfg.Bucket == "" {
		return nil, fmt.Errorf("%w: s3 bucket is required", ErrInvalidConfig)
	}
	if strings.ContainsAny(d.cfg.Bucket, "/\\ \r\n\t") {
		return nil, fmt.Errorf("%w: invalid s3 bucket name", ErrInvalidConfig)
	}
	if d.cfg.AccessKey == "" || d.cfg.SecretKey == "" {
		return nil, fmt.Errorf("%w: s3 access_key and secret_key are required", ErrInvalidConfig)
	}
	if d.cfg.Endpoint == "" {
		d.cfg.Endpoint = fmt.Sprintf("https://s3.%s.amazonaws.com", d.cfg.Region)
	}

	epURL, err := ValidateRemoteURL(d.cfg.Endpoint, d.allowLoopback)
	if err != nil {
		return nil, err
	}
	d.endpointURL = epURL

	if d.cfg.PublicBaseURL != "" {
		pubURL, err := ValidateRemoteURL(d.cfg.PublicBaseURL, d.allowLoopback)
		if err != nil {
			return nil, fmt.Errorf("public_base_url: %w", err)
		}
		d.publicBaseURL = pubURL
	}

	if d.httpClient == nil {
		d.httpClient = NewSafeHTTPClient(30*time.Second, d.allowLoopback)
	}
	return d, nil
}

func (d *S3Driver) Kind() BackendKind {
	return BackendS3
}

func (d *S3Driver) fullObjectKey(rawKey string) (string, error) {
	normKey, err := NormalizeKey(rawKey)
	if err != nil {
		return "", err
	}
	if d.cfg.KeyPrefix == "" {
		return normKey, nil
	}
	return d.cfg.KeyPrefix + "/" + normKey, nil
}

func (d *S3Driver) buildObjectURL(objectKey string) (string, string, string) {
	// Returns (fullURL, hostHeader, canonicalURI)
	basePath := strings.TrimRight(d.endpointURL.Path, "/")
	scheme := d.endpointURL.Scheme
	host := d.endpointURL.Host

	var rawPath string
	if d.cfg.ForcePathStyle {
		if objectKey == "" {
			rawPath = basePath + "/" + awsEncodePathSegment(d.cfg.Bucket)
		} else {
			rawPath = basePath + "/" + awsEncodePathSegment(d.cfg.Bucket) + "/" + awsEncodeObjectKey(objectKey)
		}
	} else {
		host = d.cfg.Bucket + "." + host
		if objectKey == "" {
			if basePath == "" {
				rawPath = "/"
			} else {
				rawPath = basePath
			}
		} else {
			rawPath = basePath + "/" + awsEncodeObjectKey(objectKey)
		}
	}
	if !strings.HasPrefix(rawPath, "/") {
		rawPath = "/" + rawPath
	}
	fullURL := scheme + "://" + host + rawPath
	return fullURL, host, rawPath
}

func (d *S3Driver) Put(ctx context.Context, key, contentType string, data []byte) (ObjectMeta, error) {
	fullKey, err := d.fullObjectKey(key)
	if err != nil {
		return ObjectMeta{}, err
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	sum := sha256.Sum256(data)
	payloadHash := hex.EncodeToString(sum[:])

	fullURL, host, canonicalURI := d.buildObjectURL(fullKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, fullURL, bytes.NewReader(data))
	if err != nil {
		return ObjectMeta{}, err
	}
	req.ContentLength = int64(len(data))
	req.Host = host
	req.Header.Set("Content-Type", contentType)
	d.signRequest(req, host, canonicalURI, "", payloadHash, d.clock().UTC())

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(s3): put object: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ObjectMeta{}, fmt.Errorf("blobstore(s3): put object HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	etag := strings.TrimSpace(resp.Header.Get("ETag"))
	if etag == "" {
		etag = `"` + payloadHash + `"`
	}
	extURL := ""
	if d.publicBaseURL != nil {
		extURL = d.buildPublicURL(fullKey)
	}
	normKey, _ := NormalizeKey(key)
	return ObjectMeta{
		Backend:     BackendS3,
		Key:         normKey,
		ExternalURL: extURL,
		ContentType: contentType,
		SizeBytes:   int64(len(data)),
		SHA256Hex:   payloadHash,
		ETag:        etag,
		ModTime:     d.clock().UTC(),
	}, nil
}

func (d *S3Driver) Open(ctx context.Context, key string) (io.ReadCloser, ObjectMeta, error) {
	fullKey, err := d.fullObjectKey(key)
	if err != nil {
		return nil, ObjectMeta{}, err
	}
	fullURL, host, canonicalURI := d.buildObjectURL(fullKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, ObjectMeta{}, err
	}
	req.Host = host
	d.signRequest(req, host, canonicalURI, "", emptySHA256Hex, d.clock().UTC())

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, ObjectMeta{}, fmt.Errorf("blobstore(s3): get object: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, ObjectMeta{}, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, ObjectMeta{}, fmt.Errorf("blobstore(s3): get object HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	normKey, _ := NormalizeKey(key)
	meta := ObjectMeta{
		Backend:     BackendS3,
		Key:         normKey,
		ContentType: resp.Header.Get("Content-Type"),
		SizeBytes:   resp.ContentLength,
		ETag:        resp.Header.Get("ETag"),
	}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		if t, pErr := http.ParseTime(lm); pErr == nil {
			meta.ModTime = t
		}
	}
	return resp.Body, meta, nil
}

func (d *S3Driver) Stat(ctx context.Context, key string) (ObjectMeta, error) {
	fullKey, err := d.fullObjectKey(key)
	if err != nil {
		return ObjectMeta{}, err
	}
	fullURL, host, canonicalURI := d.buildObjectURL(fullKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, fullURL, nil)
	if err != nil {
		return ObjectMeta{}, err
	}
	req.Host = host
	d.signRequest(req, host, canonicalURI, "", emptySHA256Hex, d.clock().UTC())

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(s3): head object: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ObjectMeta{}, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ObjectMeta{}, fmt.Errorf("blobstore(s3): head object HTTP %d", resp.StatusCode)
	}
	normKey, _ := NormalizeKey(key)
	meta := ObjectMeta{
		Backend:     BackendS3,
		Key:         normKey,
		ContentType: resp.Header.Get("Content-Type"),
		SizeBytes:   resp.ContentLength,
		ETag:        resp.Header.Get("ETag"),
	}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		if t, pErr := http.ParseTime(lm); pErr == nil {
			meta.ModTime = t
		}
	}
	return meta, nil
}

func (d *S3Driver) Delete(ctx context.Context, key string) error {
	fullKey, err := d.fullObjectKey(key)
	if err != nil {
		return err
	}
	fullURL, host, canonicalURI := d.buildObjectURL(fullKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, fullURL, nil)
	if err != nil {
		return err
	}
	req.Host = host
	d.signRequest(req, host, canonicalURI, "", emptySHA256Hex, d.clock().UTC())

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("blobstore(s3): delete object: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("blobstore(s3): delete object HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
}

func (d *S3Driver) ResolveRead(_ context.Context, key string, opts ReadOptions) (ReadResolution, error) {
	fullKey, err := d.fullObjectKey(key)
	if err != nil {
		return ReadResolution{}, err
	}
	switch d.cfg.ReadMode {
	case ReadModePublic:
		if d.publicBaseURL != nil {
			return ReadResolution{
				Kind: ReadResolutionRedirectPublic,
				URL:  d.buildPublicURL(fullKey),
			}, nil
		}
		if strings.TrimSpace(opts.ExternalURL) != "" {
			return ReadResolution{
				Kind: ReadResolutionRedirectPublic,
				URL:  strings.TrimSpace(opts.ExternalURL),
			}, nil
		}
		return ReadResolution{Kind: ReadResolutionProxy}, nil

	case ReadModePresigned:
		ttl := opts.PresignTTL
		if ttl <= 0 {
			if d.cfg.PresignTTLSeconds > 0 {
				ttl = time.Duration(d.cfg.PresignTTLSeconds) * time.Second
			} else {
				ttl = defaultPresignTTL
			}
		}
		if ttl > maxPresignTTL {
			ttl = maxPresignTTL
		}
		presignedURL, expMs, err := d.PresignGetURL(key, ttl, opts)
		if err != nil {
			return ReadResolution{}, err
		}
		return ReadResolution{
			Kind:      ReadResolutionRedirectPresigned,
			URL:       presignedURL,
			ExpiresAt: expMs,
		}, nil

	default:
		return ReadResolution{Kind: ReadResolutionProxy}, nil
	}
}

// PresignGetURL generates an AWS SigV4 presigned GET URL with X-Amz-Signature.
func (d *S3Driver) PresignGetURL(key string, ttl time.Duration, opts ReadOptions) (string, int64, error) {
	fullKey, err := d.fullObjectKey(key)
	if err != nil {
		return "", 0, err
	}
	if ttl <= 0 {
		ttl = defaultPresignTTL
	}
	if ttl > maxPresignTTL {
		ttl = maxPresignTTL
	}
	expiresSec := int64(ttl / time.Second)
	if expiresSec < 1 {
		expiresSec = 1
	}

	now := d.clock().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	credentialScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, d.cfg.Region, s3ServiceName)

	fullURL, host, canonicalURI := d.buildObjectURL(fullKey)
	params := map[string]string{
		"X-Amz-Algorithm":     "AWS4-HMAC-SHA256",
		"X-Amz-Credential":    d.cfg.AccessKey + "/" + credentialScope,
		"X-Amz-Date":          amzDate,
		"X-Amz-Expires":       strconv.FormatInt(expiresSec, 10),
		"X-Amz-SignedHeaders": "host",
	}
	if opts.ForceAttachment && opts.DownloadFilename != "" {
		safeName := strings.ReplaceAll(opts.DownloadFilename, `"`, "")
		params["response-content-disposition"] = `attachment; filename="` + safeName + `"`
	}

	canonicalQuery := buildCanonicalQuery(params)
	canonicalHeaders := "host:" + strings.ToLower(host) + "\n"
	canonicalRequest := strings.Join([]string{
		http.MethodGet,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		"host",
		s3UnsignedPayload,
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256HexString(canonicalRequest),
	}, "\n")

	sigKey := deriveSigningKey(d.cfg.SecretKey, dateStamp, d.cfg.Region, s3ServiceName)
	signature := hex.EncodeToString(hmacSHA256(sigKey, stringToSign))

	signedURL := fullURL + "?" + canonicalQuery + "&X-Amz-Signature=" + signature
	return signedURL, now.Add(time.Duration(expiresSec) * time.Second).UnixMilli(), nil
}

func (d *S3Driver) HealthCheck(ctx context.Context) error {
	fullURL, host, canonicalURI := d.buildObjectURL("")
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, fullURL, nil)
	if err != nil {
		return err
	}
	req.Host = host
	d.signRequest(req, host, canonicalURI, "", emptySHA256Hex, d.clock().UTC())

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("blobstore(s3): healthcheck failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return fmt.Errorf("blobstore(s3): bucket head returned HTTP %d", resp.StatusCode)
}

func (d *S3Driver) buildPublicURL(fullKey string) string {
	return strings.TrimRight(d.publicBaseURL.String(), "/") + "/" + awsEncodeObjectKey(fullKey)
}

const emptySHA256Hex = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func (d *S3Driver) signRequest(req *http.Request, host, canonicalURI, canonicalQuery, payloadHash string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	credentialScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, d.cfg.Region, s3ServiceName)

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	headersToSign := map[string]string{
		"host":                 strings.ToLower(host),
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if ct := strings.TrimSpace(req.Header.Get("Content-Type")); ct != "" {
		headersToSign["content-type"] = ct
	}

	keys := make([]string, 0, len(headersToSign))
	for k := range headersToSign {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonHeaders strings.Builder
	for _, k := range keys {
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(headersToSign[k])
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(keys, ";")

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256HexString(canonicalRequest),
	}, "\n")

	sigKey := deriveSigningKey(d.cfg.SecretKey, dateStamp, d.cfg.Region, s3ServiceName)
	signature := hex.EncodeToString(hmacSHA256(sigKey, stringToSign))

	authHeader := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		d.cfg.AccessKey,
		credentialScope,
		signedHeaders,
		signature,
	)
	req.Header.Set("Authorization", authHeader)
}

func deriveSigningKey(secretKey, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func buildCanonicalQuery(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, awsURIEncode(k)+"="+awsURIEncode(params[k]))
	}
	return strings.Join(parts, "&")
}

func awsEncodeObjectKey(key string) string {
	segs := strings.Split(key, "/")
	for i, seg := range segs {
		segs[i] = awsURIEncode(seg)
	}
	return strings.Join(segs, "/")
}

func awsEncodePathSegment(seg string) string {
	return awsURIEncode(seg)
}

// awsURIEncode implements RFC 3986 percent-encoding required by AWS Signature Version 4.
func awsURIEncode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte("0123456789ABCDEF"[c>>4])
			b.WriteByte("0123456789ABCDEF"[c&0x0F])
		}
	}
	return b.String()
}
