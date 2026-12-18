package blobstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// LocalDriver persists blobs under a single root directory using os.OpenRoot
// directory-descriptor-relative file operations to eliminate symlink TOCTOU
// and path-traversal escapes.
type LocalDriver struct {
	rootDir string
}

func NewLocalDriver(rootDir string) (*LocalDriver, error) {
	trimmed := strings.TrimSpace(rootDir)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: local root_dir is required", ErrInvalidConfig)
	}
	absRoot, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid local root_dir: %v", ErrInvalidConfig, err)
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return nil, fmt.Errorf("blobstore: create local root_dir: %w", err)
	}
	if resolved, rErr := filepath.EvalSymlinks(absRoot); rErr == nil {
		absRoot = resolved
	}
	return &LocalDriver{rootDir: absRoot}, nil
}

func (d *LocalDriver) Kind() BackendKind {
	return BackendLocal
}

func (d *LocalDriver) RootDir() string {
	return d.rootDir
}

// NormalizeKey validates and normalizes a blob storage key into a safe forward-slash relative path.
func NormalizeKey(rawKey string) (string, error) {
	if strings.ContainsRune(rawKey, 0) {
		return "", fmt.Errorf("%w: null byte in key", ErrInvalidKey)
	}
	if strings.Contains(rawKey, `\`) {
		return "", fmt.Errorf("%w: backslash not allowed in key", ErrInvalidKey)
	}
	trimmed := strings.TrimSpace(rawKey)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") {
		return "", fmt.Errorf("%w: key must be a non-empty relative path", ErrInvalidKey)
	}
	parts := strings.Split(trimmed, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", fmt.Errorf("%w: invalid path segment %q", ErrInvalidKey, p)
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: traversal rejected", ErrInvalidKey)
	}
	return cleaned, nil
}

// resolveRelPath validates key and returns (normalizedKey, rootRelativeSlashPath).
func (d *LocalDriver) resolveRelPath(rawKey string) (string, string, error) {
	normKey, err := NormalizeKey(rawKey)
	if err != nil {
		return "", "", err
	}
	// Legacy attachment keys in older records may have been stored as "blobs/<aa>/<sha>"
	// when rootDir already ends with "/blobs". Handle both forms safely!
	relKey := normKey
	if strings.HasPrefix(relKey, "blobs/") && strings.EqualFold(filepath.Base(d.rootDir), "blobs") {
		relKey = strings.TrimPrefix(relKey, "blobs/")
	}
	relKey, err = NormalizeKey(relKey)
	if err != nil {
		return "", "", err
	}
	return normKey, relKey, nil
}

// rejectSymlinkComponents walks existing segments inside root via Lstat to reject
// even intra-root symlinks before any read/write/delete.
func rejectSymlinkComponents(root *os.Root, relKey string) error {
	parts := strings.Split(relKey, "/")
	cur := ""
	for _, seg := range parts {
		if cur == "" {
			cur = seg
		} else {
			cur = cur + "/" + seg
		}
		fi, err := root.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			// os.Root returns an error when traversing outside root via symlink.
			return fmt.Errorf("%w: %v", ErrInvalidKey, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink rejected inside blob root", ErrInvalidKey)
		}
	}
	return nil
}

func randomTempSuffix() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (d *LocalDriver) Put(_ context.Context, key, contentType string, data []byte) (ObjectMeta, error) {
	normKey, relKey, err := d.resolveRelPath(key)
	if err != nil {
		return ObjectMeta{}, err
	}
	if err := os.MkdirAll(d.rootDir, 0o755); err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(local): mkdir root: %w", err)
	}
	root, err := os.OpenRoot(d.rootDir)
	if err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(local): open root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if err := rejectSymlinkComponents(root, relKey); err != nil {
		return ObjectMeta{}, err
	}

	parentRel := path.Dir(relKey)
	if parentRel != "." && parentRel != "" {
		if err := root.MkdirAll(parentRel, 0o755); err != nil {
			return ObjectMeta{}, fmt.Errorf("blobstore(local): mkdir: %w", err)
		}
	}
	if err := rejectSymlinkComponents(root, relKey); err != nil {
		return ObjectMeta{}, err
	}

	tmpName := ".blob-" + randomTempSuffix() + ".tmp"
	tmpRel := tmpName
	if parentRel != "." && parentRel != "" {
		tmpRel = parentRel + "/" + tmpName
	}
	tmp, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(local): create temp: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpRel)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return ObjectMeta{}, fmt.Errorf("blobstore(local): write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return ObjectMeta{}, fmt.Errorf("blobstore(local): close temp: %w", err)
	}
	if err := root.Rename(tmpRel, relKey); err != nil {
		// On Windows, Rename over an existing file can fail if target exists; remove inside root and retry.
		_ = root.Remove(relKey)
		if err2 := root.Rename(tmpRel, relKey); err2 != nil {
			return ObjectMeta{}, fmt.Errorf("blobstore(local): rename: %w", err2)
		}
	}
	cleanup = false

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])
	fi, _ := root.Stat(relKey)
	meta := ObjectMeta{
		Backend:     BackendLocal,
		Key:         normKey,
		ContentType: contentType,
		SizeBytes:   int64(len(data)),
		SHA256Hex:   shaHex,
		ETag:        `"` + shaHex + `"`,
	}
	if fi != nil {
		meta.ModTime = fi.ModTime()
	}
	return meta, nil
}

func (d *LocalDriver) Open(_ context.Context, key string) (io.ReadCloser, ObjectMeta, error) {
	normKey, relKey, err := d.resolveRelPath(key)
	if err != nil {
		return nil, ObjectMeta{}, err
	}
	root, err := os.OpenRoot(d.rootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ObjectMeta{}, ErrNotFound
		}
		return nil, ObjectMeta{}, err
	}
	defer func() { _ = root.Close() }()

	if err := rejectSymlinkComponents(root, relKey); err != nil {
		return nil, ObjectMeta{}, err
	}
	fi, err := root.Lstat(relKey)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ObjectMeta{}, ErrNotFound
		}
		return nil, ObjectMeta{}, fmt.Errorf("%w: %v", ErrInvalidKey, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || fi.IsDir() {
		return nil, ObjectMeta{}, ErrInvalidKey
	}
	f, err := root.Open(relKey)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ObjectMeta{}, ErrNotFound
		}
		return nil, ObjectMeta{}, fmt.Errorf("%w: %v", ErrInvalidKey, err)
	}
	return f, ObjectMeta{
		Backend:   BackendLocal,
		Key:       normKey,
		SizeBytes: fi.Size(),
		ModTime:   fi.ModTime(),
	}, nil
}

func (d *LocalDriver) Stat(_ context.Context, key string) (ObjectMeta, error) {
	normKey, relKey, err := d.resolveRelPath(key)
	if err != nil {
		return ObjectMeta{}, err
	}
	root, err := os.OpenRoot(d.rootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ObjectMeta{}, ErrNotFound
		}
		return ObjectMeta{}, err
	}
	defer func() { _ = root.Close() }()

	if err := rejectSymlinkComponents(root, relKey); err != nil {
		return ObjectMeta{}, err
	}
	fi, err := root.Lstat(relKey)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ObjectMeta{}, ErrNotFound
		}
		return ObjectMeta{}, fmt.Errorf("%w: %v", ErrInvalidKey, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || fi.IsDir() {
		return ObjectMeta{}, ErrInvalidKey
	}
	return ObjectMeta{
		Backend:   BackendLocal,
		Key:       normKey,
		SizeBytes: fi.Size(),
		ModTime:   fi.ModTime(),
	}, nil
}

func (d *LocalDriver) Delete(_ context.Context, key string) error {
	_, relKey, err := d.resolveRelPath(key)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(d.rootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() { _ = root.Close() }()

	if err := rejectSymlinkComponents(root, relKey); err != nil {
		return err
	}
	if err := root.Remove(relKey); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d *LocalDriver) ResolveRead(_ context.Context, _ string, _ ReadOptions) (ReadResolution, error) {
	return ReadResolution{Kind: ReadResolutionProxy}, nil
}

func (d *LocalDriver) HealthCheck(_ context.Context) error {
	if err := os.MkdirAll(d.rootDir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(d.rootDir)
	if err != nil {
		return fmt.Errorf("blobstore(local): open root: %w", err)
	}
	defer func() { _ = root.Close() }()

	name := ".healthcheck-" + randomTempSuffix()
	tmp, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("blobstore(local): directory not writable: %w", err)
	}
	_, wErr := tmp.WriteString("ok")
	cErr := tmp.Close()
	rErr := root.Remove(name)
	if wErr != nil {
		return wErr
	}
	if cErr != nil {
		return cErr
	}
	return rErr
}
