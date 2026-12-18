package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func createTestMigrateSchemas(t *testing.T, src, dst *sql.DB) {
	t.Helper()
	srcDDLs := []string{
		`CREATE TABLE local_users (id TEXT PRIMARY KEY, handle TEXT, email TEXT, email_verified INTEGER, password_hash TEXT, display_name TEXT, state TEXT, created_at INTEGER, updated_at INTEGER)`,
		`CREATE TABLE channels (id TEXT PRIMARY KEY, name TEXT, owner_user_id TEXT, created_at INTEGER, updated_at INTEGER)`,
		`CREATE TABLE conversations (id TEXT PRIMARY KEY, channel_id TEXT, kind TEXT, title TEXT, last_seq INTEGER, created_at INTEGER)`,
		`CREATE TABLE messages (id TEXT PRIMARY KEY, channel_id TEXT, conversation_id TEXT, seq INTEGER, sender_kind TEXT, sender_id TEXT, client_msg_id TEXT, kind TEXT, body_text TEXT, payload_json TEXT, created_at INTEGER)`,
		`CREATE TABLE attachments (id TEXT PRIMARY KEY, channel_id TEXT, uploader_id TEXT, file_name TEXT, mime_type TEXT, size_bytes INTEGER, sha256_hex TEXT, storage_backend TEXT, storage_key TEXT, created_at INTEGER)`,
	}
	dstDDLs := []string{
		`CREATE TABLE users (id TEXT PRIMARY KEY, handle TEXT, email TEXT, email_verified INTEGER, password_hash TEXT, display_name TEXT, state TEXT, created_at INTEGER, updated_at INTEGER)`,
		`CREATE TABLE channels (id TEXT PRIMARY KEY, name TEXT, owner_user_id TEXT, created_at INTEGER, updated_at INTEGER)`,
		`CREATE TABLE conversations (id TEXT PRIMARY KEY, channel_id TEXT, kind TEXT, title TEXT, last_seq INTEGER, created_at INTEGER)`,
		`CREATE TABLE messages (id TEXT PRIMARY KEY, channel_id TEXT, conversation_id TEXT, seq INTEGER, sender_kind TEXT, sender_id TEXT, client_msg_id TEXT, kind TEXT, body_text TEXT, payload_json TEXT, created_at INTEGER)`,
		`CREATE TABLE attachments (id TEXT PRIMARY KEY, channel_id TEXT, uploader_id TEXT, file_name TEXT, mime_type TEXT, size_bytes INTEGER, sha256_hex TEXT, storage_backend TEXT, storage_key TEXT, created_at INTEGER)`,
	}
	for _, ddl := range srcDDLs {
		if _, err := src.Exec(ddl); err != nil {
			t.Fatalf("src ddl: %v", err)
		}
	}
	for _, ddl := range dstDDLs {
		if _, err := dst.Exec(ddl); err != nil {
			t.Fatalf("dst ddl: %v", err)
		}
	}
}

func testSubsetManifest() []TableSpec {
	full := CanonicalSchemaManifest()
	want := map[string]bool{
		"users":         true,
		"channels":      true,
		"conversations": true,
		"messages":      true,
		"attachments":   true,
	}
	var out []TableSpec
	for _, spec := range full {
		if want[spec.PGTable] {
			out = append(out, spec)
		}
	}
	return out
}

func TestCanonicalSchemaManifest_TopologicalOrder_AndFTSStatements(t *testing.T) {
	manifest := CanonicalSchemaManifest()
	if err := ValidateTopologicalOrder(manifest); err != nil {
		t.Fatalf("CanonicalSchemaManifest topological validation failed: %v", err)
	}
	fts := PGFTSRebuildStatements()
	joined := strings.Join(fts, "\n")
	if !strings.Contains(joined, "idx_messages_tsv_gin") || !strings.Contains(joined, "idx_work_items_tsv_gin") || !strings.Contains(joined, "to_tsvector") {
		t.Fatalf("missing PG tsvector FTS rebuild statements: %v", fts)
	}
}

func TestMigrator_ResumableCheckpoint_Idempotency_AndDeepVerification(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcDB, err := sql.Open("sqlite", filepath.Join(tmp, "src.sqlite"))
	if err != nil {
		t.Fatalf("open src: %v", err)
	}
	defer srcDB.Close()

	dstDB, err := sql.Open("sqlite", filepath.Join(tmp, "dst.sqlite"))
	if err != nil {
		t.Fatalf("open dst: %v", err)
	}
	defer dstDB.Close()

	createTestMigrateSchemas(t, srcDB, dstDB)

	// Seed source DB with 1 user, 1 channel, 1 conversation, 7 messages (to test BatchSize=2 + crash/resume), and 1 local blob.
	_, _ = srcDB.Exec(`INSERT INTO local_users VALUES ('usr_1','alice','a@example.com',1,'hash','Alice','active',1000,1000)`)
	_, _ = srcDB.Exec(`INSERT INTO channels VALUES ('chn_1','Main','usr_1',1000,1000)`)
	_, _ = srcDB.Exec(`INSERT INTO conversations VALUES ('cnv_1','chn_1','topic','General',7,1000)`)
	for i := 1; i <= 7; i++ {
		_, err := srcDB.Exec(
			`INSERT INTO messages VALUES (?, 'chn_1', 'cnv_1', ?, 'user', 'usr_1', ?, 'text', ?, '{}', ?)`,
			fmt.Sprintf("msg_%02d", i), i, fmt.Sprintf("cmsg_%02d", i), fmt.Sprintf("message body %d", i), 1000+i,
		)
		if err != nil {
			t.Fatalf("insert msg %d: %v", i, err)
		}
	}

	blobsDir := filepath.Join(tmp, "blobs")
	blobBytes := []byte("migrated-blob-content")
	blobSum := sha256.Sum256(blobBytes)
	blobSHA := hex.EncodeToString(blobSum[:])
	blobRel := "att/aa/" + blobSHA
	_ = os.MkdirAll(filepath.Join(blobsDir, "att", "aa"), 0o755)
	_ = os.WriteFile(filepath.Join(blobsDir, "att", "aa", blobSHA), blobBytes, 0o600)
	_, _ = srcDB.Exec(`INSERT INTO attachments VALUES ('att_1','chn_1','usr_1','a.txt','text/plain',21,?,'local',?,1000)`, blobSHA, blobRel)

	cpPath := filepath.Join(tmp, "checkpoint.json")
	dst := NewSQLiteTargetBackend(dstDB)
	manifest := testSubsetManifest()

	// 1. First run crashes right after batch 2 of `messages`!
	simulatedCrash := errors.New("simulated power loss")
	_, err = RunMigration(ctx, srcDB, dst, MigrateOptions{
		Manifest:       manifest,
		BatchSize:      2,
		CheckpointPath: cpPath,
		AfterBatchHook: func(table string, batchIdx int) error {
			if table == "messages" && batchIdx == 2 {
				return simulatedCrash
			}
			return nil
		},
	})
	if !errors.Is(err, simulatedCrash) {
		t.Fatalf("expected simulated crash, got %v", err)
	}

	// Verify checkpoint was atomically written mid-table on `messages`.
	cpMid, err := loadCheckpoint(cpPath)
	if err != nil {
		t.Fatalf("loadCheckpoint: %v", err)
	}
	if cpMid.CurrentTable != "messages" || len(cpMid.LastPKValues) != 1 || cpMid.LastPKValues[0] != "msg_04" {
		t.Fatalf("expected mid-table checkpoint at messages/msg_04, got %+v", cpMid)
	}

	// 2. Resume from checkpoint -> completes cleanly with ZERO duplicates!
	cpDone, err := RunMigration(ctx, srcDB, dst, MigrateOptions{
		Manifest:       manifest,
		BatchSize:      2,
		CheckpointPath: cpPath,
	})
	if err != nil {
		t.Fatalf("resumed migration failed: %v", err)
	}
	if len(cpDone.CompletedTables) != len(manifest) {
		t.Fatalf("expected all %d tables completed, got %v", len(manifest), cpDone.CompletedTables)
	}

	// 3. Re-running without checkpoint on already-populated target is 100% idempotent (ON CONFLICT DO NOTHING)!
	if _, err := RunMigration(ctx, srcDB, dst, MigrateOptions{
		Manifest:  manifest,
		BatchSize: 2,
	}); err != nil {
		t.Fatalf("idempotent re-run failed: %v", err)
	}

	// 4. Deep Verification passes with OK=true!
	report, err := VerifyMigration(ctx, srcDB, dst, MigrateOptions{
		Manifest:     manifest,
		BlobsDir:     blobsDir,
		SampleStride: 2,
		RebuildFTS:   true,
	})
	if err != nil {
		t.Fatalf("VerifyMigration: %v", err)
	}
	if !report.OK {
		t.Fatalf("expected VerifyMigration OK=true, got %+v", report)
	}
	if report.BlobCheckedCount != 1 || len(report.BlobErrors) != 0 {
		t.Fatalf("expected 1 verified blob, got count=%d errs=%v", report.BlobCheckedCount, report.BlobErrors)
	}

	// --- NEGATIVE VERIFICATION TESTS ---

	// N1: Tampered row content (same row count & same PKs!) caught by sampled content hash!
	_, _ = dstDB.Exec(`UPDATE messages SET body_text = 'TAMPERED' WHERE id = 'msg_01'`)
	repTamper, _ := VerifyMigration(ctx, srcDB, dst, MigrateOptions{Manifest: manifest, SampleStride: 2})
	if repTamper.OK {
		t.Fatal("expected VerifyMigration to fail when row content is tampered")
	}
	_, _ = dstDB.Exec(`UPDATE messages SET body_text = 'message body 1' WHERE id = 'msg_01'`)

	// N2: Duplicate client_msg_id & non-monotonic seq caught!
	_, _ = dstDB.Exec(`INSERT INTO messages VALUES ('msg_08','chn_1','cnv_1',7,'user','usr_1','cmsg_07','text','dup','{}',1008)`)
	repDup, _ := VerifyMigration(ctx, srcDB, dst, MigrateOptions{Manifest: manifest, SampleStride: 2})
	if repDup.OK || len(repDup.SeqMonotonicityErrors) == 0 || len(repDup.ClientMsgIDDuplicates) == 0 {
		t.Fatalf("expected seq monotonicity & client_msg_id duplicate errors, got %+v", repDup)
	}
	_, _ = dstDB.Exec(`DELETE FROM messages WHERE id = 'msg_08'`)

	// N3: FK orphan caught!
	_, _ = dstDB.Exec(`INSERT INTO messages VALUES ('msg_orphan','chn_1','cnv_nonexistent',1,'user','usr_1','cmsg_orph','text','orphan','{}',1009)`)
	repOrphan, _ := VerifyMigration(ctx, srcDB, dst, MigrateOptions{Manifest: manifest, SampleStride: 2})
	if repOrphan.OK || repOrphan.FKOrphanCounts["messages.conversation_id->conversations.id"] != 1 {
		t.Fatalf("expected FK orphan count=1, got %+v", repOrphan.FKOrphanCounts)
	}
	_, _ = dstDB.Exec(`DELETE FROM messages WHERE id = 'msg_orphan'`)

	// N4: Corrupt blob caught by Blob Manifest verification!
	_ = os.WriteFile(filepath.Join(blobsDir, "att", "aa", blobSHA), []byte("corrupted"), 0o600)
	repBlob, _ := VerifyMigration(ctx, srcDB, dst, MigrateOptions{Manifest: manifest, BlobsDir: blobsDir, SampleStride: 2})
	if repBlob.OK || len(repBlob.BlobErrors) == 0 {
		t.Fatalf("expected blob corruption detected, got %+v", repBlob)
	}

	// N5: Schema Manifest drift detection (missing required column in target)!
	driftDstDB, _ := sql.Open("sqlite", filepath.Join(tmp, "drift.sqlite"))
	defer driftDstDB.Close()
	_, _ = driftDstDB.Exec(`CREATE TABLE users (id TEXT PRIMARY KEY, handle TEXT)`)
	drifts, err := ValidateSchemaManifest(ctx, srcDB, NewSQLiteTargetBackend(driftDstDB), manifest[:1])
	if err != nil || len(drifts) == 0 {
		t.Fatalf("expected schema manifest drift errors, got drifts=%v err=%v", drifts, err)
	}
}
