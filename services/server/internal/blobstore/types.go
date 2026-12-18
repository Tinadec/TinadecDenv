package blobstore

import (
	"context"
	"errors"
	"io"
	"time"
)

type BackendKind string

const (
	BackendLocal      BackendKind = "local"
	BackendS3         BackendKind = "s3"
	BackendCustomHTTP BackendKind = "custom_http"
)

func (b BackendKind) Valid() bool {
	return b == BackendLocal || b == BackendS3 || b == BackendCustomHTTP
}

type ReadMode string

const (
	ReadModeProxy     ReadMode = "proxy"
	ReadModePresigned ReadMode = "presigned"
	ReadModePublic    ReadMode = "public"
)

func (m ReadMode) Valid() bool {
	return m == ReadModeProxy || m == ReadModePresigned || m == ReadModePublic
}

// TransferMode controls how clients choose between server upload and direct P2P transfer.
type TransferMode string

const (
	TransferModeServerOnly   TransferMode = "server_only"
	TransferModeAuto         TransferMode = "auto"
	TransferModeDirectPrefer TransferMode = "direct_prefer"

	DefaultDirectThresholdMB = 20
	MinDirectThresholdMB     = 1
	MaxDirectThresholdMB     = 2048
)

func (m TransferMode) Valid() bool {
	return m == TransferModeServerOnly || m == TransferModeAuto || m == TransferModeDirectPrefer
}

// TransferPolicy is the non-sensitive client-facing file transfer policy.
type TransferPolicy struct {
	TransferMode      TransferMode `json:"transfer_mode"`
	DirectThresholdMB int          `json:"direct_threshold_mb"`
}

type ReadResolutionKind string

const (
	ReadResolutionProxy             ReadResolutionKind = "proxy"
	ReadResolutionRedirectPublic    ReadResolutionKind = "redirect_public"
	ReadResolutionRedirectPresigned ReadResolutionKind = "redirect_presigned"
)

var (
	ErrNotFound           = errors.New("blobstore: object not found")
	ErrInvalidKey         = errors.New("blobstore: invalid object key")
	ErrInvalidConfig      = errors.New("blobstore: invalid storage configuration")
	ErrSSRFBlocked        = errors.New("blobstore: target URL blocked by SSRF policy")
	ErrUnsupportedBackend = errors.New("blobstore: unsupported storage backend")
	ErrBackendUnavailable = errors.New("blobstore: storage backend not configured")
)

// ObjectMeta describes a stored blob object.
type ObjectMeta struct {
	Backend     BackendKind `json:"storage_backend"`
	Key         string      `json:"storage_key"`
	ExternalURL string      `json:"external_url,omitempty"`
	ContentType string      `json:"content_type,omitempty"`
	SizeBytes   int64       `json:"size_bytes"`
	SHA256Hex   string      `json:"sha256_hex,omitempty"`
	ETag        string      `json:"etag,omitempty"`
	ModTime     time.Time   `json:"mod_time,omitempty"`
}

// ReadOptions customizes ResolveRead behavior.
type ReadOptions struct {
	ExternalURL        string
	DownloadFilename   string
	ForceAttachment    bool
	PresignTTL         time.Duration
	InlineContentType  string
}

// ReadResolution tells an HTTP handler whether to stream bytes or issue a 302 redirect.
type ReadResolution struct {
	Kind      ReadResolutionKind
	URL       string
	ExpiresAt int64
}

// Driver is the unified storage backend abstraction for local disk, S3-compatible services, and custom HTTP image hosts.
type Driver interface {
	Kind() BackendKind
	Put(ctx context.Context, key, contentType string, data []byte) (ObjectMeta, error)
	Open(ctx context.Context, key string) (io.ReadCloser, ObjectMeta, error)
	Stat(ctx context.Context, key string) (ObjectMeta, error)
	Delete(ctx context.Context, key string) error
	ResolveRead(ctx context.Context, key string, opts ReadOptions) (ReadResolution, error)
	HealthCheck(ctx context.Context) error
}

// LocalConfig configures the built-in zero-config local filesystem driver.
type LocalConfig struct {
	RootDir     string `json:"root_dir"`
	MaxUploadMB int    `json:"max_upload_mb"`
}

// S3Config configures standard S3-compatible object storage (AWS S3, Cloudflare R2, Aliyun OSS, Tencent COS, MinIO, Garage).
type S3Config struct {
	ProviderPreset    string   `json:"provider_preset,omitempty"`
	Endpoint          string   `json:"endpoint"`
	Region            string   `json:"region"`
	Bucket            string   `json:"bucket"`
	AccessKey         string   `json:"access_key"`
	SecretKey         string   `json:"secret_key,omitempty"`
	ForcePathStyle    bool     `json:"force_path_style"`
	KeyPrefix         string   `json:"key_prefix,omitempty"`
	PublicBaseURL     string   `json:"public_base_url,omitempty"`
	ReadMode          ReadMode `json:"read_mode"`
	PresignTTLSeconds int      `json:"presign_ttl_seconds,omitempty"`
}

// CustomHTTPConfig configures third-party or self-hosted HTTP image hosts (Lsky, Chevereto, custom uploaders).
type CustomHTTPConfig struct {
	UploadURL       string            `json:"upload_url"`
	Method          string            `json:"method"`
	FileField       string            `json:"file_field"`
	AuthHeaderName  string            `json:"auth_header_name,omitempty"`
	AuthHeaderValue string            `json:"auth_header_value,omitempty"`
	ExtraFields     map[string]string `json:"extra_fields,omitempty"`
	ResponseURLPath string            `json:"response_url_path"`
	TimeoutSeconds  int               `json:"timeout_seconds,omitempty"`
}

// Config is the full persisted storage configuration (encrypted at rest in instance_kv).
type Config struct {
	Backend           BackendKind      `json:"backend"`
	TransferMode      TransferMode     `json:"transfer_mode"`
	DirectThresholdMB int              `json:"direct_threshold_mb"`
	Local             LocalConfig      `json:"local"`
	S3                S3Config         `json:"s3"`
	CustomHTTP        CustomHTTPConfig `json:"custom_http"`
	UpdatedAt         int64            `json:"updated_at"`
}

// ConfigUpdate represents an admin PUT payload with optional secret preservation/clearing flags.
type ConfigUpdate struct {
	Backend              BackendKind      `json:"backend"`
	TransferMode         TransferMode     `json:"transfer_mode,omitempty"`
	DirectThresholdMB    *int             `json:"direct_threshold_mb,omitempty"`
	Local                LocalConfig      `json:"local"`
	S3                   S3Config         `json:"s3"`
	CustomHTTP           CustomHTTPConfig `json:"custom_http"`
	ClearS3SecretKey     bool             `json:"clear_secret_key,omitempty"`
	ClearCustomAuthValue bool             `json:"clear_auth_header_value,omitempty"`
}

// RedactedS3Config is returned by GET/PUT /api/v1/admin/storage with secrets scrubbed.
type RedactedS3Config struct {
	ProviderPreset    string   `json:"provider_preset"`
	Endpoint          string   `json:"endpoint"`
	Region            string   `json:"region"`
	Bucket            string   `json:"bucket"`
	AccessKey         string   `json:"access_key"`
	HasAccessKey      bool     `json:"has_access_key"`
	SecretKey         string   `json:"secret_key"`
	HasSecretKey      bool     `json:"has_secret_key"`
	SecretKeyMasked   string   `json:"secret_key_masked"`
	ForcePathStyle    bool     `json:"force_path_style"`
	KeyPrefix         string   `json:"key_prefix"`
	PublicBaseURL     string   `json:"public_base_url"`
	ReadMode          ReadMode `json:"read_mode"`
	PresignTTLSeconds int      `json:"presign_ttl_seconds"`
}

// RedactedCustomHTTPConfig is returned by GET/PUT /api/v1/admin/storage with auth header values scrubbed.
type RedactedCustomHTTPConfig struct {
	UploadURL              string            `json:"upload_url"`
	Method                 string            `json:"method"`
	FileField              string            `json:"file_field"`
	AuthHeaderName         string            `json:"auth_header_name"`
	AuthHeaderValue        string            `json:"auth_header_value"`
	HasAuthHeaderValue     bool              `json:"has_auth_header_value"`
	AuthHeaderValueMasked  string            `json:"auth_header_value_masked"`
	ExtraFields            map[string]string `json:"extra_fields"`
	ResponseURLPath        string            `json:"response_url_path"`
	TimeoutSeconds         int               `json:"timeout_seconds"`
}

// RedactedConfig is the safe admin API view of Config.
type RedactedConfig struct {
	Backend           BackendKind              `json:"backend"`
	TransferMode      TransferMode             `json:"transfer_mode"`
	DirectThresholdMB int                      `json:"direct_threshold_mb"`
	Local             LocalConfig              `json:"local"`
	S3                RedactedS3Config         `json:"s3"`
	CustomHTTP        RedactedCustomHTTPConfig `json:"custom_http"`
	UpdatedAt         int64                    `json:"updated_at"`
}

// TestResult is returned by POST /api/v1/admin/storage/test.
type TestResult struct {
	OK        bool        `json:"ok"`
	Backend   BackendKind `json:"backend"`
	LatencyMs int64       `json:"latency_ms"`
	Message   string      `json:"message"`
	Error     string      `json:"error,omitempty"`
}

func maskSecret(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "****"
	}
	return "****" + s[len(s)-4:]
}

func (c Config) Redact() RedactedConfig {
	extra := make(map[string]string, len(c.CustomHTTP.ExtraFields))
	for k, v := range c.CustomHTTP.ExtraFields {
		extra[k] = v
	}
	readMode := c.S3.ReadMode
	if readMode == "" {
		readMode = ReadModeProxy
	}
	ttl := c.S3.PresignTTLSeconds
	if ttl <= 0 {
		ttl = 900
	}
	method := c.CustomHTTP.Method
	if method == "" {
		method = "POST"
	}
	fileField := c.CustomHTTP.FileField
	if fileField == "" {
		fileField = "file"
	}
	respPath := c.CustomHTTP.ResponseURLPath
	if respPath == "" {
		respPath = "data.url"
	}
	timeout := c.CustomHTTP.TimeoutSeconds
	if timeout <= 0 {
		timeout = 30
	}
	preset := c.S3.ProviderPreset
	if preset == "" {
		preset = "custom"
	}
	transferMode := c.TransferMode
	if !transferMode.Valid() {
		transferMode = TransferModeServerOnly
	}
	directThresholdMB := c.DirectThresholdMB
	if directThresholdMB < MinDirectThresholdMB || directThresholdMB > MaxDirectThresholdMB {
		directThresholdMB = DefaultDirectThresholdMB
	}
	return RedactedConfig{
		Backend:           c.Backend,
		TransferMode:      transferMode,
		DirectThresholdMB: directThresholdMB,
		Local:             c.Local,
		S3: RedactedS3Config{
			ProviderPreset:    preset,
			Endpoint:          c.S3.Endpoint,
			Region:            c.S3.Region,
			Bucket:            c.S3.Bucket,
			AccessKey:         c.S3.AccessKey,
			HasAccessKey:      c.S3.AccessKey != "",
			SecretKey:         "",
			HasSecretKey:      c.S3.SecretKey != "",
			SecretKeyMasked:   maskSecret(c.S3.SecretKey),
			ForcePathStyle:    c.S3.ForcePathStyle,
			KeyPrefix:         c.S3.KeyPrefix,
			PublicBaseURL:     c.S3.PublicBaseURL,
			ReadMode:          readMode,
			PresignTTLSeconds: ttl,
		},
		CustomHTTP: RedactedCustomHTTPConfig{
			UploadURL:             c.CustomHTTP.UploadURL,
			Method:                method,
			FileField:             fileField,
			AuthHeaderName:        c.CustomHTTP.AuthHeaderName,
			AuthHeaderValue:       "",
			HasAuthHeaderValue:    c.CustomHTTP.AuthHeaderValue != "",
			AuthHeaderValueMasked: maskSecret(c.CustomHTTP.AuthHeaderValue),
			ExtraFields:           extra,
			ResponseURLPath:       respPath,
			TimeoutSeconds:        timeout,
		},
		UpdatedAt: c.UpdatedAt,
	}
}
