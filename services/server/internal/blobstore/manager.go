package blobstore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/store"
)

const (
	kvKeyBlobStoreConfig    = "blobstore_config_v1"
	kvKeyBlobStoreMasterKey = "blobstore_master_key_v1"
	aadBlobStoreConfig      = "blobstore:config:v1"
)

// ManagerConfig configures the dynamic hot-reload BlobStore Manager.
type ManagerConfig struct {
	Store         store.InstanceStateStore
	DataDir       string
	EncryptionKey []byte // optional 32-byte key (falls back to DENV_BLOBSTORE_MASTER_KEY / instance_kv)
	HTTPClient    *http.Client
	AllowLoopback bool // false in production; true only in unit tests with httptest
	Clock         func() int64
}

// Manager manages the active BlobStore driver with live hot-reload from encrypted instance_kv
// and per-record backend dispatch so switching backends never breaks existing links.
type Manager struct {
	kv            store.InstanceStateStore
	dataDir       string
	aesKey        []byte
	httpClient    *http.Client
	allowLoopback bool
	clock         func() int64

	mu         sync.RWMutex
	cfg        Config
	local      *LocalDriver
	s3         *S3Driver
	customHTTP *CustomHTTPDriver
}

func NewManager(ctx context.Context, mcfg ManagerConfig) (*Manager, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if mcfg.Clock == nil {
		mcfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	dataDir := strings.TrimSpace(mcfg.DataDir)
	if dataDir == "" {
		dataDir = filepath.Join(".", "data")
	}
	defaultRoot := strings.TrimSpace(os.Getenv("DENV_BLOB_ROOT_DIR"))
	if defaultRoot == "" {
		defaultRoot = filepath.Join(dataDir, "blobs")
	}

	aesKey, err := resolveManagerAESKey(ctx, mcfg)
	if err != nil {
		return nil, err
	}
	localDriver, err := NewLocalDriver(defaultRoot)
	if err != nil {
		return nil, err
	}

	m := &Manager{
		kv:            mcfg.Store,
		dataDir:       dataDir,
		aesKey:        aesKey,
		httpClient:    mcfg.HTTPClient,
		allowLoopback: mcfg.AllowLoopback,
		clock:         mcfg.Clock,
		cfg: Config{
			Backend:           BackendLocal,
			TransferMode:      TransferModeServerOnly,
			DirectThresholdMB: DefaultDirectThresholdMB,
			Local: LocalConfig{
				RootDir:     localDriver.RootDir(),
				MaxUploadMB: 64,
			},
			S3: S3Config{
				ProviderPreset:    "custom",
				Region:            defaultS3Region,
				ForcePathStyle:    true,
				ReadMode:          ReadModeProxy,
				PresignTTLSeconds: 900,
			},
			CustomHTTP: CustomHTTPConfig{
				Method:          http.MethodPost,
				FileField:       "file",
				AuthHeaderName:  "Authorization",
				ExtraFields:     map[string]string{},
				ResponseURLPath: "data.url",
				TimeoutSeconds:  30,
			},
		},
		local: localDriver,
	}

	if err := m.loadPersistedConfig(ctx); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) ActiveBackend() BackendKind {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Backend
}

func (m *Manager) RedactedConfig() RedactedConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Redact()
}

// TransferPolicy returns the non-sensitive file transfer policy (transfer_mode & direct_threshold_mb).
func (m *Manager) TransferPolicy() TransferPolicy {
	m.mu.RLock()
	defer m.mu.RUnlock()
	mode := m.cfg.TransferMode
	if !mode.Valid() {
		mode = TransferModeServerOnly
	}
	threshold := m.cfg.DirectThresholdMB
	if threshold < MinDirectThresholdMB || threshold > MaxDirectThresholdMB {
		threshold = DefaultDirectThresholdMB
	}
	return TransferPolicy{
		TransferMode:      mode,
		DirectThresholdMB: threshold,
	}
}

func (m *Manager) LocalDriver() *LocalDriver {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.local
}

func (m *Manager) driverForBackendLocked(backend BackendKind) (Driver, error) {
	if backend == "" {
		backend = BackendLocal
	}
	switch backend {
	case BackendLocal:
		if m.local == nil {
			return nil, ErrBackendUnavailable
		}
		return m.local, nil
	case BackendS3:
		if m.s3 == nil {
			return nil, ErrBackendUnavailable
		}
		return m.s3, nil
	case BackendCustomHTTP:
		if m.customHTTP == nil {
			return nil, ErrBackendUnavailable
		}
		return m.customHTTP, nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedBackend, backend)
	}
}

// Put writes an object to the currently active storage backend.
func (m *Manager) Put(ctx context.Context, key, contentType string, data []byte) (ObjectMeta, error) {
	m.mu.RLock()
	drv, err := m.driverForBackendLocked(m.cfg.Backend)
	m.mu.RUnlock()
	if err != nil {
		return ObjectMeta{}, err
	}
	return drv.Put(ctx, key, contentType, data)
}

// OpenByBackend reads an object using the specific backend stored on the DB record.
func (m *Manager) OpenByBackend(ctx context.Context, backend BackendKind, key, externalURL string) (io.ReadCloser, ObjectMeta, error) {
	m.mu.RLock()
	drv, err := m.driverForBackendLocked(backend)
	m.mu.RUnlock()
	if err != nil {
		return nil, ObjectMeta{}, err
	}
	if backend == BackendCustomHTTP && strings.TrimSpace(externalURL) != "" {
		return drv.Open(ctx, externalURL)
	}
	return drv.Open(ctx, key)
}

// StatByBackend inspects metadata using the record's own backend.
func (m *Manager) StatByBackend(ctx context.Context, backend BackendKind, key string) (ObjectMeta, error) {
	m.mu.RLock()
	drv, err := m.driverForBackendLocked(backend)
	m.mu.RUnlock()
	if err != nil {
		return ObjectMeta{}, err
	}
	return drv.Stat(ctx, key)
}

// DeleteByBackend removes an object using the record's own backend.
func (m *Manager) DeleteByBackend(ctx context.Context, backend BackendKind, key string) error {
	m.mu.RLock()
	drv, err := m.driverForBackendLocked(backend)
	m.mu.RUnlock()
	if err != nil {
		return err
	}
	return drv.Delete(ctx, key)
}

// ResolveReadByBackend resolves how a record should be served (proxy vs 302 public/presigned).
func (m *Manager) ResolveReadByBackend(ctx context.Context, backend BackendKind, key string, opts ReadOptions) (ReadResolution, error) {
	if backend == BackendCustomHTTP && strings.TrimSpace(opts.ExternalURL) != "" {
		return ReadResolution{
			Kind: ReadResolutionRedirectPublic,
			URL:  strings.TrimSpace(opts.ExternalURL),
		}, nil
	}
	m.mu.RLock()
	drv, err := m.driverForBackendLocked(backend)
	m.mu.RUnlock()
	if err != nil {
		// If backend was switched away from custom_http/s3 with external URL, still redirect cleanly if external_url exists.
		if strings.TrimSpace(opts.ExternalURL) != "" {
			return ReadResolution{
				Kind: ReadResolutionRedirectPublic,
				URL:  strings.TrimSpace(opts.ExternalURL),
			}, nil
		}
		return ReadResolution{}, err
	}
	return drv.ResolveRead(ctx, key, opts)
}

func (m *Manager) mergeConfigUpdate(cur Config, upd ConfigUpdate) (Config, error) {
	next := cur
	if upd.Backend != "" {
		if !upd.Backend.Valid() {
			return Config{}, fmt.Errorf("%w: unsupported backend %q", ErrInvalidConfig, upd.Backend)
		}
		next.Backend = upd.Backend
	}

	// File transfer policy: transfer_mode + direct_threshold_mb (1..2048).
	if rawMode := strings.TrimSpace(string(upd.TransferMode)); rawMode != "" {
		tm := TransferMode(rawMode)
		if !tm.Valid() {
			return Config{}, fmt.Errorf("%w: invalid transfer_mode %q (expected server_only, auto, or direct_prefer)", ErrInvalidConfig, rawMode)
		}
		next.TransferMode = tm
	}
	if !next.TransferMode.Valid() {
		next.TransferMode = TransferModeServerOnly
	}
	if upd.DirectThresholdMB != nil {
		v := *upd.DirectThresholdMB
		if v < MinDirectThresholdMB || v > MaxDirectThresholdMB {
			return Config{}, fmt.Errorf("%w: direct_threshold_mb must be between %d and %d", ErrInvalidConfig, MinDirectThresholdMB, MaxDirectThresholdMB)
		}
		next.DirectThresholdMB = v
	}
	if next.DirectThresholdMB < MinDirectThresholdMB || next.DirectThresholdMB > MaxDirectThresholdMB {
		next.DirectThresholdMB = DefaultDirectThresholdMB
	}

	// Local config: keep root inside dataDir/blobs if unspecified.
	if strings.TrimSpace(upd.Local.RootDir) != "" {
		next.Local.RootDir = strings.TrimSpace(upd.Local.RootDir)
	}
	if upd.Local.MaxUploadMB > 0 {
		next.Local.MaxUploadMB = upd.Local.MaxUploadMB
	}
	if next.Local.MaxUploadMB <= 0 {
		next.Local.MaxUploadMB = 64
	}
	if next.Local.MaxUploadMB > 512 {
		next.Local.MaxUploadMB = 512
	}

	// S3 config: blank secret preserves stored secret unless explicitly cleared.
	if upd.S3.ProviderPreset != "" {
		next.S3.ProviderPreset = strings.TrimSpace(upd.S3.ProviderPreset)
	}
	next.S3.Endpoint = strings.TrimSpace(upd.S3.Endpoint)
	next.S3.Region = strings.TrimSpace(upd.S3.Region)
	if next.S3.Region == "" {
		next.S3.Region = defaultS3Region
	}
	next.S3.Bucket = strings.TrimSpace(upd.S3.Bucket)
	next.S3.AccessKey = strings.TrimSpace(upd.S3.AccessKey)
	if upd.ClearS3SecretKey {
		next.S3.SecretKey = ""
	} else if strings.TrimSpace(upd.S3.SecretKey) != "" {
		next.S3.SecretKey = strings.TrimSpace(upd.S3.SecretKey)
	}
	next.S3.ForcePathStyle = upd.S3.ForcePathStyle
	next.S3.KeyPrefix = strings.Trim(strings.TrimSpace(upd.S3.KeyPrefix), "/")
	next.S3.PublicBaseURL = strings.TrimRight(strings.TrimSpace(upd.S3.PublicBaseURL), "/")
	if upd.S3.ReadMode != "" {
		if !upd.S3.ReadMode.Valid() {
			return Config{}, fmt.Errorf("%w: invalid s3 read_mode %q", ErrInvalidConfig, upd.S3.ReadMode)
		}
		next.S3.ReadMode = upd.S3.ReadMode
	}
	if next.S3.ReadMode == "" {
		next.S3.ReadMode = ReadModeProxy
	}
	if upd.S3.PresignTTLSeconds > 0 {
		next.S3.PresignTTLSeconds = upd.S3.PresignTTLSeconds
	}
	if next.S3.PresignTTLSeconds <= 0 {
		next.S3.PresignTTLSeconds = 900
	}
	if next.S3.PresignTTLSeconds > 86400 {
		next.S3.PresignTTLSeconds = 86400
	}

	// Custom HTTP config: blank auth_header_value preserves stored secret unless explicitly cleared.
	next.CustomHTTP.UploadURL = strings.TrimSpace(upd.CustomHTTP.UploadURL)
	if strings.TrimSpace(upd.CustomHTTP.Method) != "" {
		next.CustomHTTP.Method = strings.ToUpper(strings.TrimSpace(upd.CustomHTTP.Method))
	}
	if next.CustomHTTP.Method == "" {
		next.CustomHTTP.Method = http.MethodPost
	}
	if strings.TrimSpace(upd.CustomHTTP.FileField) != "" {
		next.CustomHTTP.FileField = strings.TrimSpace(upd.CustomHTTP.FileField)
	}
	if next.CustomHTTP.FileField == "" {
		next.CustomHTTP.FileField = "file"
	}
	next.CustomHTTP.AuthHeaderName = strings.TrimSpace(upd.CustomHTTP.AuthHeaderName)
	if upd.ClearCustomAuthValue {
		next.CustomHTTP.AuthHeaderValue = ""
	} else if strings.TrimSpace(upd.CustomHTTP.AuthHeaderValue) != "" {
		next.CustomHTTP.AuthHeaderValue = strings.TrimSpace(upd.CustomHTTP.AuthHeaderValue)
	}
	if upd.CustomHTTP.ExtraFields != nil {
		cp := make(map[string]string, len(upd.CustomHTTP.ExtraFields))
		for k, v := range upd.CustomHTTP.ExtraFields {
			if strings.TrimSpace(k) != "" {
				cp[strings.TrimSpace(k)] = v
			}
		}
		next.CustomHTTP.ExtraFields = cp
	}
	if strings.TrimSpace(upd.CustomHTTP.ResponseURLPath) != "" {
		next.CustomHTTP.ResponseURLPath = strings.TrimSpace(upd.CustomHTTP.ResponseURLPath)
	}
	if next.CustomHTTP.ResponseURLPath == "" {
		next.CustomHTTP.ResponseURLPath = "data.url"
	}
	if upd.CustomHTTP.TimeoutSeconds > 0 {
		next.CustomHTTP.TimeoutSeconds = upd.CustomHTTP.TimeoutSeconds
	}
	if next.CustomHTTP.TimeoutSeconds <= 0 {
		next.CustomHTTP.TimeoutSeconds = 30
	}

	next.UpdatedAt = m.clock()
	return next, nil
}

func (m *Manager) buildDrivers(cfg Config) (*LocalDriver, *S3Driver, *CustomHTTPDriver, error) {
	localRoot := strings.TrimSpace(cfg.Local.RootDir)
	if localRoot == "" {
		localRoot = filepath.Join(m.dataDir, "blobs")
	}
	localDrv, err := NewLocalDriver(localRoot)
	if err != nil {
		return nil, nil, nil, err
	}

	var s3Drv *S3Driver
	s3HasAny := cfg.S3.Bucket != "" || cfg.S3.AccessKey != "" || cfg.S3.SecretKey != "" || cfg.S3.Endpoint != ""
	if cfg.Backend == BackendS3 || (s3HasAny && cfg.S3.Bucket != "" && cfg.S3.AccessKey != "" && cfg.S3.SecretKey != "") {
		var s3Err error
		s3Drv, s3Err = NewS3Driver(
			cfg.S3,
			WithS3HTTPClient(m.httpClient),
			WithS3AllowLoopback(m.allowLoopback),
		)
		if s3Err != nil {
			if cfg.Backend == BackendS3 {
				return nil, nil, nil, s3Err
			}
			// Non-active S3 partially configured: still validate URLs if provided.
			if cfg.S3.Endpoint != "" {
				if _, uErr := ValidateRemoteURL(cfg.S3.Endpoint, m.allowLoopback); uErr != nil {
					return nil, nil, nil, uErr
				}
			}
			if cfg.S3.PublicBaseURL != "" {
				if _, uErr := ValidateRemoteURL(cfg.S3.PublicBaseURL, m.allowLoopback); uErr != nil {
					return nil, nil, nil, uErr
				}
			}
		}
	}

	var customDrv *CustomHTTPDriver
	if cfg.Backend == BackendCustomHTTP || cfg.CustomHTTP.UploadURL != "" {
		var cErr error
		customDrv, cErr = NewCustomHTTPDriver(
			cfg.CustomHTTP,
			WithCustomHTTPClient(m.httpClient),
			WithCustomHTTPAllowLoopback(m.allowLoopback),
		)
		if cErr != nil {
			if cfg.Backend == BackendCustomHTTP || cfg.CustomHTTP.UploadURL != "" {
				return nil, nil, nil, cErr
			}
		}
	}

	return localDrv, s3Drv, customDrv, nil
}

// UpdateConfig validates, encrypts, persists, and hot-reloads the storage configuration live without restart.
func (m *Manager) UpdateConfig(ctx context.Context, upd ConfigUpdate) (RedactedConfig, error) {
	m.mu.Lock()
	cur := m.cfg
	m.mu.Unlock()

	next, err := m.mergeConfigUpdate(cur, upd)
	if err != nil {
		return RedactedConfig{}, err
	}
	localDrv, s3Drv, customDrv, err := m.buildDrivers(next)
	if err != nil {
		return RedactedConfig{}, err
	}

	if m.kv != nil {
		raw, err := json.Marshal(next)
		if err != nil {
			return RedactedConfig{}, err
		}
		enc, err := m.encrypt(raw)
		if err != nil {
			return RedactedConfig{}, err
		}
		if err := m.kv.SetInstanceKV(ctx, kvKeyBlobStoreConfig, enc, next.UpdatedAt); err != nil {
			return RedactedConfig{}, err
		}
	}

	m.mu.Lock()
	m.cfg = next
	m.local = localDrv
	if s3Drv != nil {
		m.s3 = s3Drv
	} else if next.S3.Bucket == "" {
		m.s3 = nil
	}
	if customDrv != nil {
		m.customHTTP = customDrv
	} else if next.CustomHTTP.UploadURL == "" {
		m.customHTTP = nil
	}
	redacted := m.cfg.Redact()
	m.mu.Unlock()

	return redacted, nil
}

// TestConfig tests either the supplied candidate configuration (without modifying active state)
// or the currently saved active configuration if candidate is nil.
func (m *Manager) TestConfig(ctx context.Context, candidate *ConfigUpdate) TestResult {
	start := time.Now()
	m.mu.RLock()
	cur := m.cfg
	m.mu.RUnlock()

	targetCfg := cur
	if candidate != nil {
		merged, err := m.mergeConfigUpdate(cur, *candidate)
		if err != nil {
			return TestResult{
				OK:        false,
				Backend:   candidate.Backend,
				LatencyMs: time.Since(start).Milliseconds(),
				Message:   "Configuration validation failed",
				Error:     err.Error(),
			}
		}
		targetCfg = merged
	}

	localDrv, s3Drv, customDrv, err := m.buildDrivers(targetCfg)
	if err != nil {
		return TestResult{
			OK:        false,
			Backend:   targetCfg.Backend,
			LatencyMs: time.Since(start).Milliseconds(),
			Message:   "Driver initialization failed",
			Error:     err.Error(),
		}
	}

	var drv Driver
	switch targetCfg.Backend {
	case BackendLocal:
		drv = localDrv
	case BackendS3:
		drv = s3Drv
	case BackendCustomHTTP:
		drv = customDrv
	}
	if drv == nil {
		return TestResult{
			OK:        false,
			Backend:   targetCfg.Backend,
			LatencyMs: time.Since(start).Milliseconds(),
			Message:   "Selected storage backend is not configured",
			Error:     ErrBackendUnavailable.Error(),
		}
	}

	if err := drv.HealthCheck(ctx); err != nil {
		return TestResult{
			OK:        false,
			Backend:   targetCfg.Backend,
			LatencyMs: time.Since(start).Milliseconds(),
			Message:   "Connection test failed",
			Error:     err.Error(),
		}
	}
	return TestResult{
		OK:        true,
		Backend:   targetCfg.Backend,
		LatencyMs: time.Since(start).Milliseconds(),
		Message:   fmt.Sprintf("%s storage backend reachable and ready", targetCfg.Backend),
	}
}

func (m *Manager) loadPersistedConfig(ctx context.Context) error {
	if m.kv == nil {
		return nil
	}
	rawEnc, err := m.kv.GetInstanceKV(ctx, kvKeyBlobStoreConfig)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	rawEnc = strings.TrimSpace(rawEnc)
	if rawEnc == "" {
		return nil
	}
	plain, err := m.decrypt(rawEnc)
	if err != nil {
		return fmt.Errorf("blobstore: decrypt persisted config: %w", err)
	}
	var persisted Config
	if err := json.Unmarshal(plain, &persisted); err != nil {
		return fmt.Errorf("blobstore: decode persisted config: %w", err)
	}
	if !persisted.Backend.Valid() {
		persisted.Backend = BackendLocal
	}
	if !persisted.TransferMode.Valid() {
		persisted.TransferMode = TransferModeServerOnly
	}
	if persisted.DirectThresholdMB < MinDirectThresholdMB || persisted.DirectThresholdMB > MaxDirectThresholdMB {
		persisted.DirectThresholdMB = DefaultDirectThresholdMB
	}
	localDrv, s3Drv, customDrv, err := m.buildDrivers(persisted)
	if err != nil {
		// Never block server boot if a previously configured remote endpoint became temporarily invalid;
		// preserve local driver and keep config loaded.
		m.mu.Lock()
		m.cfg = persisted
		m.mu.Unlock()
		return nil
	}
	m.mu.Lock()
	m.cfg = persisted
	m.local = localDrv
	m.s3 = s3Drv
	m.customHTTP = customDrv
	m.mu.Unlock()
	return nil
}

func (m *Manager) encrypt(plain []byte) (string, error) {
	block, err := aes.NewCipher(m.aesKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, plain, []byte(aadBlobStoreConfig))
	return "v1:" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (m *Manager) decrypt(ciphertext string) ([]byte, error) {
	if !strings.HasPrefix(ciphertext, "v1:") {
		return nil, errors.New("blobstore: unsupported secret envelope version")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ciphertext, "v1:"))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(m.aesKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return nil, errors.New("blobstore: truncated ciphertext")
	}
	return gcm.Open(nil, raw[:ns], raw[ns:], []byte(aadBlobStoreConfig))
}

func resolveManagerAESKey(ctx context.Context, cfg ManagerConfig) ([]byte, error) {
	var master []byte
	var err error
	if len(cfg.EncryptionKey) > 0 {
		if len(cfg.EncryptionKey) != 32 {
			return nil, errors.New("blobstore: EncryptionKey must be exactly 32 bytes")
		}
		master = append([]byte(nil), cfg.EncryptionKey...)
	} else if envKey := strings.TrimSpace(os.Getenv("DENV_BLOBSTORE_MASTER_KEY")); envKey != "" {
		master, err = decodeKeyMaterial(envKey)
		if err != nil {
			return nil, fmt.Errorf("blobstore: invalid DENV_BLOBSTORE_MASTER_KEY: %w", err)
		}
	} else if cfg.Store != nil {
		raw, kvErr := cfg.Store.GetInstanceKV(ctx, kvKeyBlobStoreMasterKey)
		if kvErr == nil && strings.TrimSpace(raw) != "" {
			master, err = decodeKeyMaterial(raw)
			if err != nil {
				return nil, fmt.Errorf("blobstore: corrupt persisted master key: %w", err)
			}
		} else if kvErr != nil && !errors.Is(kvErr, store.ErrNotFound) {
			return nil, kvErr
		} else {
			master = make([]byte, 32)
			if _, rErr := io.ReadFull(rand.Reader, master); rErr != nil {
				return nil, rErr
			}
			nowMs := time.Now().UnixMilli()
			if cfg.Clock != nil {
				nowMs = cfg.Clock()
			}
			if sErr := cfg.Store.SetInstanceKV(ctx, kvKeyBlobStoreMasterKey, hex.EncodeToString(master), nowMs); sErr != nil {
				return nil, sErr
			}
		}
	} else {
		master = make([]byte, 32)
		if _, rErr := io.ReadFull(rand.Reader, master); rErr != nil {
			return nil, rErr
		}
	}
	sum := sha256.Sum256(append(append([]byte(nil), master...), []byte(":blobstore:aes256gcm:v1")...))
	return sum[:], nil
}

func decodeKeyMaterial(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, errors.New("expected 32-byte hex or base64 key")
}
