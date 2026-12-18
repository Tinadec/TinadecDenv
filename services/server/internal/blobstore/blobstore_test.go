package blobstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/store"
)

type memKVStore struct {
	mu   sync.Mutex
	data map[string]string
}

func newMemKVStore() *memKVStore {
	return &memKVStore{data: make(map[string]string)}
}

func (m *memKVStore) GetInstanceKV(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	if !ok {
		return "", store.ErrNotFound
	}
	return v, nil
}

func (m *memKVStore) SetInstanceKV(_ context.Context, key, value string, _ int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
	return nil
}

func TestLocalDriverPutOpenStatDeleteAndSecurity(t *testing.T) {
	root := filepath.Join(t.TempDir(), "blobs")
	drv, err := NewLocalDriver(root)
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	ctx := context.Background()

	if err := drv.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}

	payload := []byte("hello tinadec local blob")
	meta, err := drv.Put(ctx, "avatars/test123.png", "image/png", payload)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if meta.Backend != BackendLocal || meta.SizeBytes != int64(len(payload)) {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	rc, openMeta, err := drv.Open(ctx, "avatars/test123.png")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, payload) || openMeta.SizeBytes != int64(len(payload)) {
		t.Fatalf("read mismatch: got=%q meta=%+v", string(got), openMeta)
	}

	st, err := drv.Stat(ctx, "avatars/test123.png")
	if err != nil || st.SizeBytes != int64(len(payload)) {
		t.Fatalf("Stat failed: st=%+v err=%v", st, err)
	}

	// Legacy "blobs/aa/sha" compatibility when root ends in "blobs"
	if _, err := drv.Put(ctx, "blobs/ab/abcdef", "application/octet-stream", []byte("legacy")); err != nil {
		t.Fatalf("Put legacy key: %v", err)
	}
	rc2, _, err := drv.Open(ctx, "blobs/ab/abcdef")
	if err != nil {
		t.Fatalf("Open legacy key: %v", err)
	}
	_ = rc2.Close()

	// Path traversal rejections
	badKeys := []string{
		"",
		"/etc/passwd",
		"../secret.txt",
		"avatars/../../secret.txt",
		`avatars\evil.png`,
		"avatars/null\x00.png",
		"avatars/./dot.png",
	}
	for _, bk := range badKeys {
		if _, err := drv.Put(ctx, bk, "text/plain", []byte("x")); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("expected ErrInvalidKey for key %q, got %v", bk, err)
		}
		if _, _, err := drv.Open(ctx, bk); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("expected ErrInvalidKey on Open for key %q, got %v", bk, err)
		}
	}

	// Symlink escape rejection (best-effort on OSes allowing symlink creation without elevation)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	_ = os.WriteFile(outside, []byte("secret"), 0o600)
	symPath := filepath.Join(root, "escape.txt")
	if err := os.Symlink(outside, symPath); err == nil {
		if _, _, err := drv.Open(ctx, "escape.txt"); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("expected ErrInvalidKey for symlink, got %v", err)
		}
	} else if runtime.GOOS != "windows" {
		t.Fatalf("os.Symlink failed: %v", err)
	}

	if err := drv.Delete(ctx, "avatars/test123.png"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, err := drv.Open(ctx, "avatars/test123.png"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestSSRFValidation(t *testing.T) {
	blocked := []string{
		"http://127.0.0.1:9000",
		"http://localhost:9000/bucket",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.5:9000",
		"http://192.168.1.10/upload",
		"http://172.16.0.1/upload",
		"http://100.64.0.1/upload",
		"http://[::1]:9000",
		"http://metadata.google.internal/computeMetadata/v1/",
		"file:///etc/passwd",
		"https://user:pass@s3.amazonaws.com",
		"https://example.com\r\nInjected: yes",
	}
	for _, raw := range blocked {
		if _, err := ValidateRemoteURL(raw, false); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected SSRF block for %q, got %v", raw, err)
		}
	}
	if _, err := ValidateRemoteURL("https://s3.us-east-1.amazonaws.com", false); err != nil {
		t.Fatalf("expected public AWS URL allowed, got %v", err)
	}
	if _, err := ValidateRemoteURL("http://127.0.0.1:9000", true); err != nil {
		t.Fatalf("expected loopback allowed in test opt-in, got %v", err)
	}
	safeCli := NewSafeHTTPClient(5*time.Second, false)
	tr, ok := safeCli.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", safeCli.Transport)
	}
	if tr.Proxy != nil {
		t.Fatalf("expected NewSafeHTTPClient Transport.Proxy == nil so HTTP_PROXY/HTTPS_PROXY cannot bypass SSRF DialContext")
	}
}

func TestS3DriverSigV4AndPresign(t *testing.T) {
	var mu sync.Mutex
	objects := make(map[string][]byte)
	var lastAuthHeader string
	var lastAmzDate string
	var lastContentHash string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		lastAuthHeader = r.Header.Get("Authorization")
		lastAmzDate = r.Header.Get("X-Amz-Date")
		lastContentHash = r.Header.Get("X-Amz-Content-Sha256")

		if r.Method == http.MethodHead && r.URL.Path == "/my-bucket" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/my-bucket/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/my-bucket/")

		switch r.Method {
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			objects[key] = body
			sum := sha256.Sum256(body)
			w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			data, ok := objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case http.MethodHead:
			data, ok := objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", string(rune(len(data))))
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(objects, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	drv, err := NewS3Driver(S3Config{
		Endpoint:          srv.URL,
		Region:            "auto",
		Bucket:            "my-bucket",
		AccessKey:         "AKIAIOSFODNN7EXAMPLE",
		SecretKey:         "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		ForcePathStyle:    true,
		KeyPrefix:         "denv",
		PublicBaseURL:     "https://cdn.example.com",
		ReadMode:          ReadModePresigned,
		PresignTTLSeconds: 600,
	}, WithS3Clock(func() time.Time { return fixedNow }), WithS3AllowLoopback(true))
	if err != nil {
		t.Fatalf("NewS3Driver: %v", err)
	}

	ctx := context.Background()
	if err := drv.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}
	if !strings.HasPrefix(lastAuthHeader, "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20260601/auto/s3/aws4_request,") {
		t.Fatalf("unexpected SigV4 Authorization header: %s", lastAuthHeader)
	}
	if lastAmzDate != "20260601T120000Z" || lastContentHash != emptySHA256Hex {
		t.Fatalf("unexpected SigV4 headers: date=%s hash=%s", lastAmzDate, lastContentHash)
	}

	data := []byte("png-binary-payload")
	meta, err := drv.Put(ctx, "avatars/abc.png", "image/png", data)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if meta.Backend != BackendS3 || meta.ExternalURL != "https://cdn.example.com/denv/avatars/abc.png" {
		t.Fatalf("unexpected Put meta: %+v", meta)
	}

	rc, _, err := drv.Open(ctx, "avatars/abc.png")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatalf("Open payload mismatch: %q", string(got))
	}

	// Verify presigned GET URL structure & signature determinism
	res, err := drv.ResolveRead(ctx, "avatars/abc.png", ReadOptions{ForceAttachment: true, DownloadFilename: "pic.png"})
	if err != nil {
		t.Fatalf("ResolveRead presigned: %v", err)
	}
	if res.Kind != ReadResolutionRedirectPresigned {
		t.Fatalf("expected redirect_presigned, got %s", res.Kind)
	}
	pu, err := url.Parse(res.URL)
	if err != nil {
		t.Fatalf("parse presigned URL: %v", err)
	}
	q := pu.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" ||
		q.Get("X-Amz-Date") != "20260601T120000Z" ||
		q.Get("X-Amz-Expires") != "600" ||
		q.Get("X-Amz-SignedHeaders") != "host" ||
		len(q.Get("X-Amz-Signature")) != 64 {
		t.Fatalf("invalid presigned query params: %v", q)
	}

	// Verify Delete
	if err := drv.Delete(ctx, "avatars/abc.png"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, err := drv.Open(ctx, "avatars/abc.png"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestCustomHTTPDriverDotPathAndAuth(t *testing.T) {
	var gotAuth, gotExtra, gotFileName string
	var gotBytes []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		gotAuth = r.Header.Get("X-Api-Token")
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotExtra = r.FormValue("album")
		f, hdr, err := r.FormFile("image")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer f.Close()
		gotFileName = hdr.Filename
		gotBytes, _ = io.ReadAll(f)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": true,
			"data": map[string]any{
				"links": map[string]any{
					"url": "https://img.example.com/u/abc123.png",
				},
			},
		})
	}))
	defer srv.Close()

	drv, err := NewCustomHTTPDriver(CustomHTTPConfig{
		UploadURL:       srv.URL + "/api/v1/upload",
		Method:          http.MethodPost,
		FileField:       "image",
		AuthHeaderName:  "X-Api-Token",
		AuthHeaderValue: "secret-token-999",
		ExtraFields:     map[string]string{"album": "avatars"},
		ResponseURLPath: "data.links.url",
	}, WithCustomHTTPAllowLoopback(true))
	if err != nil {
		t.Fatalf("NewCustomHTTPDriver: %v", err)
	}

	ctx := context.Background()
	if err := drv.HealthCheck(ctx); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}
	meta, err := drv.Put(ctx, "avatars/u1.png", "image/png", []byte("imgdata"))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if gotAuth != "secret-token-999" || gotExtra != "avatars" || gotFileName != "u1.png" || string(gotBytes) != "imgdata" {
		t.Fatalf("unexpected upload capture: auth=%q extra=%q name=%q body=%q", gotAuth, gotExtra, gotFileName, string(gotBytes))
	}
	if meta.ExternalURL != "https://img.example.com/u/abc123.png" {
		t.Fatalf("unexpected external URL: %q", meta.ExternalURL)
	}

	res, err := drv.ResolveRead(ctx, meta.Key, ReadOptions{ExternalURL: meta.ExternalURL})
	if err != nil || res.Kind != ReadResolutionRedirectPublic || res.URL != meta.ExternalURL {
		t.Fatalf("unexpected ResolveRead: %+v err=%v", res, err)
	}
}

func TestManagerHotReloadZeroBrokenLinksAndSecretPreservation(t *testing.T) {
	ctx := context.Background()
	kv := newMemKVStore()
	dataDir := t.TempDir()

	// Mock S3 server
	var mu sync.Mutex
	s3Objs := make(map[string][]byte)
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodHead && r.URL.Path == "/bkt" {
			w.WriteHeader(http.StatusOK)
			return
		}
		k := strings.TrimPrefix(r.URL.Path, "/bkt/")
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			s3Objs[k] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := s3Objs[k]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		}
	}))
	defer s3Srv.Close()

	mgr, err := NewManager(ctx, ManagerConfig{
		Store:         kv,
		DataDir:       dataDir,
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	// 1. Write object while on local backend
	localMeta, err := mgr.Put(ctx, "attachments/00/localobj", "text/plain", []byte("from-local"))
	if err != nil || localMeta.Backend != BackendLocal {
		t.Fatalf("local Put failed: meta=%+v err=%v", localMeta, err)
	}

	// 2. Hot-switch to S3 without restart
	redacted, err := mgr.UpdateConfig(ctx, ConfigUpdate{
		Backend: BackendS3,
		S3: S3Config{
			Endpoint:       s3Srv.URL,
			Region:         "us-east-1",
			Bucket:         "bkt",
			AccessKey:      "AK_TEST",
			SecretKey:      "SUPER_SECRET_KEY_1234",
			ForcePathStyle: true,
			ReadMode:       ReadModeProxy,
		},
	})
	if err != nil {
		t.Fatalf("UpdateConfig S3: %v", err)
	}
	if redacted.S3.SecretKey != "" || !redacted.S3.HasSecretKey || redacted.S3.SecretKeyMasked != "****1234" {
		t.Fatalf("secret not properly redacted: %+v", redacted.S3)
	}

	// 3. Verify blank secret on subsequent PUT preserves stored secret!
	redacted2, err := mgr.UpdateConfig(ctx, ConfigUpdate{
		Backend: BackendS3,
		S3: S3Config{
			Endpoint:       s3Srv.URL,
			Region:         "us-east-1",
			Bucket:         "bkt",
			AccessKey:      "AK_TEST",
			SecretKey:      "", // blank -> must preserve!
			ForcePathStyle: true,
			KeyPrefix:      "pfx",
			ReadMode:       ReadModeProxy,
		},
	})
	if err != nil {
		t.Fatalf("UpdateConfig preserve secret: %v", err)
	}
	if !redacted2.S3.HasSecretKey || redacted2.S3.SecretKeyMasked != "****1234" {
		t.Fatalf("blank secret did not preserve stored secret: %+v", redacted2.S3)
	}

	// 4. Write new object on S3
	s3Meta, err := mgr.Put(ctx, "attachments/11/s3obj", "text/plain", []byte("from-s3"))
	if err != nil || s3Meta.Backend != BackendS3 {
		t.Fatalf("s3 Put failed: meta=%+v err=%v", s3Meta, err)
	}

	// 5. ZERO BROKEN LINKS: Both old local object AND new S3 object read cleanly via OpenByBackend!
	rcLocal, _, err := mgr.OpenByBackend(ctx, BackendLocal, localMeta.Key, "")
	if err != nil {
		t.Fatalf("OpenByBackend(local) after switch to S3 failed: %v", err)
	}
	bLocal, _ := io.ReadAll(rcLocal)
	_ = rcLocal.Close()
	if string(bLocal) != "from-local" {
		t.Fatalf("local data mismatch: %q", string(bLocal))
	}

	rcS3, _, err := mgr.OpenByBackend(ctx, BackendS3, s3Meta.Key, "")
	if err != nil {
		t.Fatalf("OpenByBackend(s3) failed: %v", err)
	}
	bS3, _ := io.ReadAll(rcS3)
	_ = rcS3.Close()
	if string(bS3) != "from-s3" {
		t.Fatalf("s3 data mismatch: %q", string(bS3))
	}

	// 6. Test reload from encrypted instance_kv in a fresh Manager instance
	mgrReloaded, err := NewManager(ctx, ManagerConfig{
		Store:         kv,
		DataDir:       dataDir,
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("NewManager reload: %v", err)
	}
	if mgrReloaded.ActiveBackend() != BackendS3 {
		t.Fatalf("expected reloaded backend s3, got %s", mgrReloaded.ActiveBackend())
	}
	testRes := mgrReloaded.TestConfig(ctx, nil)
	if !testRes.OK {
		t.Fatalf("expected TestConfig OK, got %+v", testRes)
	}
}

func TestManagerTransferPolicyDefaultsValidationAndPersistence(t *testing.T) {
	ctx := context.Background()
	kv := newMemKVStore()
	dataDir := t.TempDir()

	mgr, err := NewManager(ctx, ManagerConfig{Store: kv, DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	pol := mgr.TransferPolicy()
	if pol.TransferMode != TransferModeServerOnly || pol.DirectThresholdMB != DefaultDirectThresholdMB {
		t.Fatalf("unexpected default transfer policy: %+v", pol)
	}
	red := mgr.RedactedConfig()
	if red.TransferMode != TransferModeServerOnly || red.DirectThresholdMB != 20 {
		t.Fatalf("unexpected default redacted transfer policy: %+v", red)
	}

	// Reject invalid transfer_mode and out-of-range direct_threshold_mb
	zero := 0
	neg := -5
	over := 2049
	if _, err := mgr.UpdateConfig(ctx, ConfigUpdate{TransferMode: "p2p"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for invalid transfer_mode, got %v", err)
	}
	for _, bad := range []*int{&zero, &neg, &over} {
		if _, err := mgr.UpdateConfig(ctx, ConfigUpdate{DirectThresholdMB: bad}); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("expected ErrInvalidConfig for direct_threshold_mb=%d, got %v", *bad, err)
		}
	}

	// Valid update persists across reload
	fifty := 50
	updated, err := mgr.UpdateConfig(ctx, ConfigUpdate{
		Backend:           BackendLocal,
		TransferMode:      TransferModeAuto,
		DirectThresholdMB: &fifty,
	})
	if err != nil {
		t.Fatalf("UpdateConfig auto/50: %v", err)
	}
	if updated.TransferMode != TransferModeAuto || updated.DirectThresholdMB != 50 {
		t.Fatalf("unexpected updated transfer policy: %+v", updated)
	}

	// Omitting transfer fields preserves existing values
	preserved, err := mgr.UpdateConfig(ctx, ConfigUpdate{Backend: BackendLocal})
	if err != nil {
		t.Fatalf("UpdateConfig preserve transfer policy: %v", err)
	}
	if preserved.TransferMode != TransferModeAuto || preserved.DirectThresholdMB != 50 {
		t.Fatalf("transfer policy was not preserved: %+v", preserved)
	}

	// Reload from encrypted instance_kv
	mgr2, err := NewManager(ctx, ManagerConfig{Store: kv, DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager reload: %v", err)
	}
	if p2 := mgr2.TransferPolicy(); p2.TransferMode != TransferModeAuto || p2.DirectThresholdMB != 50 {
		t.Fatalf("transfer policy did not survive reload: %+v", p2)
	}
}
