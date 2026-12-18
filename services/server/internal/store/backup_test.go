package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestCreateHotBackup_WALAndReferencedBlobs_MissingWarning_AndRetention(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "denv.sqlite")
	blobRoot := filepath.Join(tmp, "blobs")
	backupDir := filepath.Join(tmp, "backups")

	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	nowMs := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC).UnixMilli()
	chID := "chn_bkp_1"
	_, _ = st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{ID: chID, Name: "Backup Ch", OwnerUserID: "usr_1", CreatedAt: nowMs, UpdatedAt: nowMs},
		OwnerMember: store.ChannelMemberRecord{ChannelID: chID, UserID: "usr_1", Handle: "owner", DisplayName: "Owner", BaseRole: protocol.BaseRoleOwner, RoleTagIDs: []string{}, JoinedAt: nowMs, UpdatedAt: nowMs},
		DefaultConversationID: "cnv_1",
		DefaultConversation:   "General",
	})
	// Insert a message with seq=7 in WAL mode.
	_, err = st.DB().ExecContext(ctx, `
		INSERT INTO messages (id, channel_id, conversation_id, seq, sender_kind, sender_id, client_msg_id, kind, body_text, payload_json, created_at)
		VALUES ('msg_7', ?, 'cnv_1', 7, 'user', 'usr_1', 'cmsg_7', 'text', 'hello backup', '{}', ?)`, chID, nowMs)
	if err != nil {
		t.Fatalf("insert message: %v", err)
	}

	// Create one present attachment blob, one present avatar blob, and one MISSING blob reference!
	attData := []byte("attachment-immutable-payload-v1")
	attSum := sha256.Sum256(attData)
	attSHA := hex.EncodeToString(attSum[:])
	attKey := "att/aa/" + attSHA
	if err := os.MkdirAll(filepath.Join(blobRoot, "att", "aa"), 0o755); err != nil {
		t.Fatalf("mkdir att: %v", err)
	}
	if err := os.WriteFile(filepath.Join(blobRoot, "att", "aa", attSHA), attData, 0o600); err != nil {
		t.Fatalf("write att blob: %v", err)
	}

	avData := []byte("avatar-png-bytes")
	avSum := sha256.Sum256(avData)
	avSHA := hex.EncodeToString(avSum[:])
	avKey := "avatars/bb/" + avSHA
	if err := os.MkdirAll(filepath.Join(blobRoot, "avatars", "bb"), 0o755); err != nil {
		t.Fatalf("mkdir av: %v", err)
	}
	if err := os.WriteFile(filepath.Join(blobRoot, "avatars", "bb", avSHA), avData, 0o600); err != nil {
		t.Fatalf("write av blob: %v", err)
	}

	_, err = st.DB().ExecContext(ctx, `
		INSERT INTO attachments (id, channel_id, uploader_id, file_name, mime_type, size_bytes, sha256_hex, storage_backend, storage_key, scope_kind, scope_id, created_at)
		VALUES ('att_1', ?, 'usr_1', 'doc.txt', 'text/plain', ?, ?, 'local', ?, 'conversation', 'cnv_1', ?)`,
		chID, len(attData), attSHA, attKey, nowMs)
	if err != nil {
		t.Fatalf("insert att_1: %v", err)
	}
	_, err = st.DB().ExecContext(ctx, `
		INSERT INTO attachments (id, channel_id, uploader_id, file_name, mime_type, size_bytes, sha256_hex, storage_backend, storage_key, scope_kind, scope_id, created_at)
		VALUES ('att_missing', ?, 'usr_1', 'gone.txt', 'text/plain', 10, 'deadbeef', 'local', 'att/cc/does-not-exist', 'conversation', 'cnv_1', ?)`,
		chID, nowMs)
	if err != nil {
		t.Fatalf("insert att_missing: %v", err)
	}
	_, err = st.DB().ExecContext(ctx, `
		INSERT INTO media_avatars (id, user_id, storage_backend, storage_key, content_type, size_bytes, sha256_hex, created_at)
		VALUES ('av_1', 'usr_1', 'local', ?, 'image/png', ?, ?, ?)`,
		avKey, len(avData), avSHA, nowMs)
	if err != nil {
		t.Fatalf("insert av_1: %v", err)
	}

	// Run hot backup!
	summary, manifest, err := store.CreateHotBackup(ctx, store.BackupOptions{
		DB:          st.DB(),
		BlobRootDir: blobRoot,
		BackupDir:   backupDir,
		AppVersion:  "2.0.0-test",
		Retention:   3,
		Clock:       func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("CreateHotBackup: %v", err)
	}
	if !store.ValidateBackupFilename(summary.Name) {
		t.Fatalf("invalid archive name %q", summary.Name)
	}
	if manifest.MaxMessageSeq != 7 || manifest.AppVersion != "2.0.0-test" || manifest.DBSHA256 == "" {
		t.Fatalf("unexpected manifest header: %+v", manifest)
	}
	if len(manifest.Blobs) != 2 {
		t.Fatalf("expected 2 captured blobs (att_1 + av_1), got %d: %+v", len(manifest.Blobs), manifest.Blobs)
	}
	if len(manifest.MissingBlobs) != 1 || len(manifest.Warnings) == 0 {
		t.Fatalf("expected 1 missing blob warning, got missing=%v warnings=%v", manifest.MissingBlobs, manifest.Warnings)
	}

	// Verify archive full integrity (manifest + db_sha256 + every blob sha256/size).
	archivePath := filepath.Join(backupDir, summary.Name)
	if _, err := store.VerifyBackupArchive(archivePath); err != nil {
		t.Fatalf("VerifyBackupArchive failed: %v", err)
	}

	// Retention test: create 4 more backups with Retention=3 -> only newest 3 remain!
	for i := 1; i <= 4; i++ {
		ts := nowMs + int64(i)*1000
		if _, _, err := store.CreateHotBackup(ctx, store.BackupOptions{
			DB:          st.DB(),
			BlobRootDir: blobRoot,
			BackupDir:   backupDir,
			AppVersion:  "2.0.0-test",
			Retention:   3,
			Clock:       func() int64 { return ts },
		}); err != nil {
			t.Fatalf("backup %d: %v", i, err)
		}
	}
	listed, err := store.ListBackups(backupDir)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("expected retention to keep 3 backups, got %d", len(listed))
	}

	// PruneBackups with retention=0 MUST NEVER delete the last remaining valid backup!
	if err := store.PruneBackups(backupDir, 0); err != nil {
		t.Fatalf("PruneBackups(0): %v", err)
	}
	afterPrune, _ := store.ListBackups(backupDir)
	if len(afterPrune) != 1 {
		t.Fatalf("expected PruneBackups(0) to protect last valid backup (len=1), got %d", len(afterPrune))
	}

	// Filename validation negative tests (path traversal / arbitrary names).
	for _, bad := range []string{"../denv.sqlite", `..\secret`, "denv-backup-evil.tar.gz", "foo/bar.tar.gz", "denv-backup-20261209T020000Z-bkp_123.zip"} {
		if store.ValidateBackupFilename(bad) {
			t.Fatalf("expected ValidateBackupFilename(%q) == false", bad)
		}
	}
}
