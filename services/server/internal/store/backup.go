package store

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	DefaultBackupRetention = 7
	backupDBFilename       = "denv.sqlite"
	backupManifestFilename = "manifest.json"
)

// BackupFilenameRegex strictly constrains backup archive names to prevent path traversal or arbitrary file access.
var BackupFilenameRegex = regexp.MustCompile(`^denv-backup-[0-9]{8}T[0-9]{6}Z-[a-zA-Z0-9_-]{4,32}\.tar\.gz$`)

// ValidateBackupFilename returns true only if name matches the exact safe backup archive naming contract.
func ValidateBackupFilename(name string) bool {
	if strings.ContainsAny(name, `/\:`+"\x00") {
		return false
	}
	return BackupFilenameRegex.MatchString(name)
}

// BackupBlobEntry records metadata and integrity hash for one immutable local blob captured in the backup.
type BackupBlobEntry struct {
	Key       string `json:"key"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	Source    string `json:"source"`
}

// BackupManifest is stored as the first entry (manifest.json) inside every hot backup archive.
type BackupManifest struct {
	BackupID      string            `json:"backup_id"`
	CreatedAt     int64             `json:"created_at"`
	SchemaVersion int               `json:"schema_version"`
	AppVersion    string            `json:"app_version"`
	DBFilename    string            `json:"db_filename"`
	DBSizeBytes   int64             `json:"db_size_bytes"`
	DBSHA256      string            `json:"db_sha256"`
	MaxMessageSeq int64             `json:"max_message_seq"`
	Blobs         []BackupBlobEntry `json:"blobs"`
	MissingBlobs  []string          `json:"missing_blobs"`
	Warnings      []string          `json:"warnings"`
}

// BackupSummary describes a completed backup archive stored on disk.
type BackupSummary struct {
	Name              string   `json:"name"`
	BackupID          string   `json:"backup_id"`
	CreatedAt         int64    `json:"created_at"`
	SizeBytes         int64    `json:"size_bytes"`
	SchemaVersion     int      `json:"schema_version"`
	AppVersion        string   `json:"app_version"`
	DBSHA256          string   `json:"db_sha256"`
	MaxMessageSeq     int64    `json:"max_message_seq"`
	BlobCount         int      `json:"blob_count"`
	MissingBlobsCount int      `json:"missing_blobs_count"`
	Warnings          []string `json:"warnings"`
}

// BackupOptions configures SQLite + local Blob consistent hot backup.
type BackupOptions struct {
	DB          *sql.DB
	BlobRootDir string
	BackupDir   string
	AppVersion  string
	Retention   int
	Clock       func() int64
}

type referencedBlob struct {
	Key            string
	ExpectedSHA256 string
	Source         string
}

func newBackupID() string {
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	return "bkp_" + hex.EncodeToString(rnd[:])
}

func normalizeBackupBlobKey(rawKey string) (string, error) {
	if strings.ContainsRune(rawKey, 0) || strings.Contains(rawKey, `\`) {
		return "", fmt.Errorf("invalid blob key %q", rawKey)
	}
	trimmed := strings.TrimSpace(rawKey)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") {
		return "", fmt.Errorf("empty or absolute blob key %q", rawKey)
	}
	parts := strings.Split(trimmed, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", fmt.Errorf("unsafe blob key segment %q", rawKey)
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("traversal blob key %q", rawKey)
	}
	return cleaned, nil
}

func resolveSafeBackupBlobPath(rootDir, rawKey string) (normKey string, fullPath string, err error) {
	normKey, err = normalizeBackupBlobKey(rawKey)
	if err != nil {
		return "", "", err
	}
	absRoot, err := filepath.Abs(filepath.Clean(rootDir))
	if err != nil {
		return "", "", err
	}
	if resolved, rErr := filepath.EvalSymlinks(absRoot); rErr == nil {
		absRoot = resolved
	}
	relKey := normKey
	if strings.HasPrefix(relKey, "blobs/") && strings.EqualFold(filepath.Base(absRoot), "blobs") {
		relKey = strings.TrimPrefix(relKey, "blobs/")
	}
	target := filepath.Clean(filepath.Join(absRoot, filepath.FromSlash(relKey)))
	rel, err := filepath.Rel(absRoot, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", fmt.Errorf("blob path escapes root directory: %q", rawKey)
	}
	cur := absRoot
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", fmt.Errorf("unsafe blob path segment: %q", seg)
		}
		cur = filepath.Join(cur, seg)
		fi, lErr := os.Lstat(cur)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				return normKey, target, os.ErrNotExist
			}
			return "", "", lErr
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("symlink rejected inside blob root: %q", rawKey)
		}
	}
	return normKey, target, nil
}

func sqliteTableExists(ctx context.Context, db *sql.DB, tableName string) bool {
	var name string
	err := db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, tableName).Scan(&name)
	return err == nil && name == tableName
}

func inspectSnapshotDB(ctx context.Context, snapshotPath string) (schemaVersion int, maxMsgSeq int64, refs []referencedBlob, err error) {
	snapDB, err := sql.Open("sqlite", snapshotPath)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("backup: open snapshot sqlite: %w", err)
	}
	defer snapDB.Close()

	_, _ = snapDB.ExecContext(ctx, `PRAGMA query_only = ON`)
	_ = snapDB.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&schemaVersion)
	if schemaVersion == 0 {
		// Derive non-zero table count fallback if PRAGMA user_version was not bumped explicitly.
		var tableCount int
		if qErr := snapDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&tableCount); qErr == nil {
			schemaVersion = tableCount
		}
	}

	if sqliteTableExists(ctx, snapDB, "messages") {
		_ = snapDB.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM messages`).Scan(&maxMsgSeq)
	}

	seen := make(map[string]struct{})
	addRef := func(key, sha, source string) {
		k := strings.TrimSpace(key)
		if k == "" {
			return
		}
		if _, exists := seen[k]; exists {
			return
		}
		seen[k] = struct{}{}
		refs = append(refs, referencedBlob{
			Key:            k,
			ExpectedSHA256: strings.ToLower(strings.TrimSpace(sha)),
			Source:         source,
		})
	}

	if sqliteTableExists(ctx, snapDB, "attachments") {
		rows, qErr := snapDB.QueryContext(ctx, `
			SELECT storage_key, COALESCE(sha256_hex, '')
			FROM attachments
			WHERE (COALESCE(storage_backend, '') = '' OR storage_backend = 'local')
			  AND COALESCE(storage_key, '') != ''`)
		if qErr != nil {
			return 0, 0, nil, fmt.Errorf("backup: query attachments: %w", qErr)
		}
		for rows.Next() {
			var key, sha string
			if sErr := rows.Scan(&key, &sha); sErr != nil {
				rows.Close()
				return 0, 0, nil, sErr
			}
			addRef(key, sha, "attachments")
		}
		if rErr := rows.Err(); rErr != nil {
			rows.Close()
			return 0, 0, nil, rErr
		}
		rows.Close()
	}

	if sqliteTableExists(ctx, snapDB, "media_avatars") {
		rows, qErr := snapDB.QueryContext(ctx, `
			SELECT storage_key, COALESCE(sha256_hex, '')
			FROM media_avatars
			WHERE (COALESCE(storage_backend, '') = '' OR storage_backend = 'local')
			  AND COALESCE(storage_key, '') != ''`)
		if qErr != nil {
			return 0, 0, nil, fmt.Errorf("backup: query media_avatars: %w", qErr)
		}
		for rows.Next() {
			var key, sha string
			if sErr := rows.Scan(&key, &sha); sErr != nil {
				rows.Close()
				return 0, 0, nil, sErr
			}
			addRef(key, sha, "media_avatars")
		}
		if rErr := rows.Err(); rErr != nil {
			rows.Close()
			return 0, 0, nil, rErr
		}
		rows.Close()
	}

	sort.Slice(refs, func(i, j int) bool { return refs[i].Key < refs[j].Key })
	return schemaVersion, maxMsgSeq, refs, nil
}

func hashAndSizeFile(p string) (size int64, shaHex string, err error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func writeTarBytes(tw *tar.Writer, tarName string, data []byte, modTime time.Time) error {
	hdr := &tar.Header{
		Name:    tarName,
		Mode:    0o644,
		Size:    int64(len(data)),
		ModTime: modTime,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func writeTarFile(tw *tar.Writer, tarName, srcPath string, size int64, modTime time.Time) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()
	hdr := &tar.Header{
		Name:    tarName,
		Mode:    0o644,
		Size:    size,
		ModTime: modTime,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// CreateHotBackup produces an atomic, consistent SQLite WAL (VACUUM INTO) + referenced local Blob
// hot backup archive with manifest.json, fsync + atomic rename, and safe retention pruning.
func CreateHotBackup(ctx context.Context, opts BackupOptions) (BackupSummary, BackupManifest, error) {
	if opts.DB == nil {
		return BackupSummary{}, BackupManifest{}, errors.New("backup: SQLite DB is required")
	}
	if strings.TrimSpace(opts.BackupDir) == "" {
		return BackupSummary{}, BackupManifest{}, errors.New("backup: BackupDir is required")
	}
	if opts.Retention <= 0 {
		opts.Retention = DefaultBackupRetention
	}
	if opts.Clock == nil {
		opts.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	if strings.TrimSpace(opts.AppVersion) == "" {
		opts.AppVersion = "dev"
	}

	absBackupDir, err := filepath.Abs(filepath.Clean(opts.BackupDir))
	if err != nil {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: resolve backup dir: %w", err)
	}
	if err := os.MkdirAll(absBackupDir, 0o755); err != nil {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: mkdir backup dir: %w", err)
	}

	nowMs := opts.Clock()
	nowTime := time.UnixMilli(nowMs).UTC()
	backupID := newBackupID()
	archiveName := fmt.Sprintf("denv-backup-%s-%s.tar.gz", nowTime.Format("20060102T150405Z"), backupID)
	if !ValidateBackupFilename(archiveName) {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: generated invalid archive name %q", archiveName)
	}

	workDir, err := os.MkdirTemp(absBackupDir, ".tmp-backup-*")
	if err != nil {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: create temp dir: %w", err)
	}
	defer os.RemoveAll(workDir)

	snapshotPath := filepath.Join(workDir, backupDBFilename)
	escapedSnapPath := strings.ReplaceAll(snapshotPath, "'", "''")
	// VACUUM INTO creates a standalone, consistent snapshot at a single SQLite read transaction point
	// (including all committed WAL frames) without blocking concurrent readers or writers.
	if _, err := opts.DB.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escapedSnapPath)); err != nil {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: sqlite VACUUM INTO failed: %w", err)
	}

	dbSize, dbSHA, err := hashAndSizeFile(snapshotPath)
	if err != nil {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: hash snapshot db: %w", err)
	}

	schemaVersion, maxMsgSeq, refs, err := inspectSnapshotDB(ctx, snapshotPath)
	if err != nil {
		return BackupSummary{}, BackupManifest{}, err
	}

	type resolvedBlob struct {
		entry   BackupBlobEntry
		srcPath string
	}
	capturedBlobs := make([]resolvedBlob, 0, len(refs))
	missingBlobs := make([]string, 0)
	warnings := make([]string, 0)

	for _, ref := range refs {
		if strings.TrimSpace(opts.BlobRootDir) == "" {
			missingBlobs = append(missingBlobs, ref.Key)
			warnings = append(warnings, fmt.Sprintf("blob_root_dir not configured; skipped %s (%s)", ref.Key, ref.Source))
			continue
		}
		normKey, fullPath, rErr := resolveSafeBackupBlobPath(opts.BlobRootDir, ref.Key)
		if rErr != nil {
			missingBlobs = append(missingBlobs, ref.Key)
			if errors.Is(rErr, os.ErrNotExist) {
				warnings = append(warnings, fmt.Sprintf("missing local blob %s (referenced by %s)", ref.Key, ref.Source))
			} else {
				warnings = append(warnings, fmt.Sprintf("unsafe local blob %s (%v)", ref.Key, rErr))
			}
			continue
		}
		fi, statErr := os.Stat(fullPath)
		if statErr != nil || fi.IsDir() {
			missingBlobs = append(missingBlobs, normKey)
			warnings = append(warnings, fmt.Sprintf("missing or non-file local blob %s", normKey))
			continue
		}
		bSize, bSHA, hErr := hashAndSizeFile(fullPath)
		if hErr != nil {
			missingBlobs = append(missingBlobs, normKey)
			warnings = append(warnings, fmt.Sprintf("failed reading local blob %s: %v", normKey, hErr))
			continue
		}
		if ref.ExpectedSHA256 != "" && !strings.EqualFold(ref.ExpectedSHA256, bSHA) {
			warnings = append(warnings, fmt.Sprintf("sha256 mismatch for blob %s: db=%s disk=%s", normKey, ref.ExpectedSHA256, bSHA))
		}
		capturedBlobs = append(capturedBlobs, resolvedBlob{
			entry: BackupBlobEntry{
				Key:       normKey,
				SizeBytes: bSize,
				SHA256:    bSHA,
				Source:    ref.Source,
			},
			srcPath: fullPath,
		})
	}

	manifest := BackupManifest{
		BackupID:      backupID,
		CreatedAt:     nowMs,
		SchemaVersion: schemaVersion,
		AppVersion:    opts.AppVersion,
		DBFilename:    backupDBFilename,
		DBSizeBytes:   dbSize,
		DBSHA256:      dbSHA,
		MaxMessageSeq: maxMsgSeq,
		Blobs:         make([]BackupBlobEntry, 0, len(capturedBlobs)),
		MissingBlobs:  missingBlobs,
		Warnings:      warnings,
	}
	for _, cb := range capturedBlobs {
		manifest.Blobs = append(manifest.Blobs, cb.entry)
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: marshal manifest: %w", err)
	}

	tmpArchivePath := filepath.Join(absBackupDir, "."+archiveName+".tmp")
	finalArchivePath := filepath.Join(absBackupDir, archiveName)
	defer os.Remove(tmpArchivePath)

	outFile, err := os.OpenFile(tmpArchivePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: create temp archive: %w", err)
	}
	gzw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gzw)

	// Write manifest.json FIRST so ListBackups can read metadata quickly without decompressing the entire archive.
	if err := writeTarBytes(tw, backupManifestFilename, manifestBytes, nowTime); err != nil {
		_ = tw.Close()
		_ = gzw.Close()
		_ = outFile.Close()
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: write manifest to tar: %w", err)
	}
	if err := writeTarFile(tw, backupDBFilename, snapshotPath, dbSize, nowTime); err != nil {
		_ = tw.Close()
		_ = gzw.Close()
		_ = outFile.Close()
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: write sqlite snapshot to tar: %w", err)
	}
	for _, cb := range capturedBlobs {
		tarKey := path.Join("blobs", strings.TrimPrefix(cb.entry.Key, "blobs/"))
		if err := writeTarFile(tw, tarKey, cb.srcPath, cb.entry.SizeBytes, nowTime); err != nil {
			_ = tw.Close()
			_ = gzw.Close()
			_ = outFile.Close()
			return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: write blob %s to tar: %w", cb.entry.Key, err)
		}
	}

	if err := tw.Close(); err != nil {
		_ = gzw.Close()
		_ = outFile.Close()
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: close tar writer: %w", err)
	}
	if err := gzw.Close(); err != nil {
		_ = outFile.Close()
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: close gzip writer: %w", err)
	}
	if err := outFile.Sync(); err != nil {
		_ = outFile.Close()
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: fsync temp archive: %w", err)
	}
	if err := outFile.Close(); err != nil {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: close temp archive: %w", err)
	}

	if err := os.Rename(tmpArchivePath, finalArchivePath); err != nil {
		return BackupSummary{}, BackupManifest{}, fmt.Errorf("backup: atomic rename archive: %w", err)
	}

	fi, err := os.Stat(finalArchivePath)
	if err != nil {
		return BackupSummary{}, BackupManifest{}, err
	}

	// Best-effort retention pruning AFTER the new valid backup is atomically committed.
	// Never deletes the last remaining valid backup.
	_ = PruneBackups(absBackupDir, opts.Retention)

	summary := BackupSummary{
		Name:              archiveName,
		BackupID:          manifest.BackupID,
		CreatedAt:         manifest.CreatedAt,
		SizeBytes:         fi.Size(),
		SchemaVersion:     manifest.SchemaVersion,
		AppVersion:        manifest.AppVersion,
		DBSHA256:          manifest.DBSHA256,
		MaxMessageSeq:     manifest.MaxMessageSeq,
		BlobCount:         len(manifest.Blobs),
		MissingBlobsCount: len(manifest.MissingBlobs),
		Warnings:          manifest.Warnings,
	}
	return summary, manifest, nil
}

// ReadBackupManifest extracts manifest.json from a backup .tar.gz archive.
func ReadBackupManifest(archivePath string) (BackupManifest, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return BackupManifest{}, err
	}
	defer f.Close()
	gzr, err := gzip.NewReader(f)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("backup: invalid gzip archive: %w", err)
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return BackupManifest{}, err
		}
		if hdr.Name == backupManifestFilename {
			raw, err := io.ReadAll(io.LimitReader(tr, 16<<20))
			if err != nil {
				return BackupManifest{}, err
			}
			var m BackupManifest
			if err := json.Unmarshal(raw, &m); err != nil {
				return BackupManifest{}, err
			}
			if m.Blobs == nil {
				m.Blobs = []BackupBlobEntry{}
			}
			if m.MissingBlobs == nil {
				m.MissingBlobs = []string{}
			}
			if m.Warnings == nil {
				m.Warnings = []string{}
			}
			return m, nil
		}
	}
	return BackupManifest{}, errors.New("backup: manifest.json not found in archive")
}

// VerifyBackupArchive verifies the complete integrity of a backup archive (manifest, db_sha256, and every blob sha256/size).
func VerifyBackupArchive(archivePath string) (BackupManifest, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return BackupManifest{}, err
	}
	defer f.Close()
	gzr, err := gzip.NewReader(f)
	if err != nil {
		return BackupManifest{}, err
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)

	var manifest *BackupManifest
	actualHashes := make(map[string]struct {
		size int64
		sha  string
	})

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return BackupManifest{}, err
		}
		if hdr.Name == backupManifestFilename {
			raw, rErr := io.ReadAll(io.LimitReader(tr, 16<<20))
			if rErr != nil {
				return BackupManifest{}, rErr
			}
			var m BackupManifest
			if jErr := json.Unmarshal(raw, &m); jErr != nil {
				return BackupManifest{}, jErr
			}
			manifest = &m
			continue
		}
		h := sha256.New()
		n, cErr := io.Copy(h, tr)
		if cErr != nil {
			return BackupManifest{}, cErr
		}
		actualHashes[hdr.Name] = struct {
			size int64
			sha  string
		}{size: n, sha: hex.EncodeToString(h.Sum(nil))}
	}

	if manifest == nil {
		return BackupManifest{}, errors.New("backup: missing manifest.json")
	}
	dbEntry, ok := actualHashes[manifest.DBFilename]
	if !ok {
		return BackupManifest{}, fmt.Errorf("backup: missing db file %q", manifest.DBFilename)
	}
	if dbEntry.sha != manifest.DBSHA256 || dbEntry.size != manifest.DBSizeBytes {
		return BackupManifest{}, fmt.Errorf("backup: db integrity mismatch (got sha=%s size=%d, want sha=%s size=%d)",
			dbEntry.sha, dbEntry.size, manifest.DBSHA256, manifest.DBSizeBytes)
	}
	for _, b := range manifest.Blobs {
		tarKey := path.Join("blobs", strings.TrimPrefix(b.Key, "blobs/"))
		got, ok := actualHashes[tarKey]
		if !ok {
			return BackupManifest{}, fmt.Errorf("backup: missing blob %q in archive", tarKey)
		}
		if got.sha != b.SHA256 || got.size != b.SizeBytes {
			return BackupManifest{}, fmt.Errorf("backup: blob %q integrity mismatch", b.Key)
		}
	}
	return *manifest, nil
}

// ListBackups enumerates all valid backup archives in backupDir sorted newest-first.
func ListBackups(backupDir string) ([]BackupSummary, error) {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []BackupSummary{}, nil
		}
		return nil, err
	}
	out := make([]BackupSummary, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !ValidateBackupFilename(name) {
			continue
		}
		fullPath := filepath.Join(backupDir, name)
		fi, err := os.Lstat(fullPath)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		m, err := ReadBackupManifest(fullPath)
		if err != nil {
			continue
		}
		out = append(out, BackupSummary{
			Name:              name,
			BackupID:          m.BackupID,
			CreatedAt:         m.CreatedAt,
			SizeBytes:         fi.Size(),
			SchemaVersion:     m.SchemaVersion,
			AppVersion:        m.AppVersion,
			DBSHA256:          m.DBSHA256,
			MaxMessageSeq:     m.MaxMessageSeq,
			BlobCount:         len(m.Blobs),
			MissingBlobsCount: len(m.MissingBlobs),
			Warnings:          m.Warnings,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// PruneBackups retains the newest `retention` valid backups (always at least 1 valid backup).
// It never deletes the last remaining valid backup even if retention <= 0 or earlier deletes fail.
func PruneBackups(backupDir string, retention int) error {
	if retention < 1 {
		retention = 1
	}
	valid, err := ListBackups(backupDir)
	if err != nil || len(valid) <= retention {
		return err
	}
	var firstErr error
	remaining := len(valid)
	for i := len(valid) - 1; i >= retention; i-- {
		if remaining <= 1 {
			break
		}
		target := filepath.Join(backupDir, valid[i].Name)
		if rmErr := os.Remove(target); rmErr != nil {
			if firstErr == nil {
				firstErr = rmErr
			}
			continue
		}
		remaining--
	}
	return firstErr
}

// ResolveSafeBackupPath validates archive filename and resolves a non-symlink file path inside backupDir.
func ResolveSafeBackupPath(backupDir, name string) (string, error) {
	if !ValidateBackupFilename(name) {
		return "", fmt.Errorf("invalid backup filename %q", name)
	}
	absDir, err := filepath.Abs(filepath.Clean(backupDir))
	if err != nil {
		return "", err
	}
	target := filepath.Clean(filepath.Join(absDir, name))
	rel, err := filepath.Rel(absDir, target)
	if err != nil || rel != name || strings.ContainsAny(rel, `/\`) {
		return "", fmt.Errorf("backup filename escapes backup directory: %q", name)
	}
	fi, err := os.Lstat(target)
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("backup target is not a regular file")
	}
	return target, nil
}
