package im_test

import (
	"context"
	"path/filepath"
	"testing"

	"tinadec.dev/denv/server/internal/blobstore"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestPurgeExpiredFreeRelayMediaDeletesOnlyExpiredRelayPrefix(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "relay_sweep.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	nowMs := int64(1_798_000_000_000)
	bm, err := blobstore.NewManager(ctx, blobstore.ManagerConfig{
		Store:   st,
		DataDir: tmpDir,
		Clock:   func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	svc, err := im.NewService(im.ServiceConfig{
		Store:     st,
		BlobStore: bm,
		DataDir:   tmpDir,
		Clock:     func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Seed 3 blobs: 1 expired relay-media (8d old), 1 fresh relay-media (1d old), 1 old permanent attachment (30d old)
	expiredKey := im.FreeRelayStoragePrefix + "aa/expired_relay_hash"
	freshKey := im.FreeRelayStoragePrefix + "bb/fresh_relay_hash"
	permKey := "attachments/cc/permanent_hash"

	for _, k := range []string{expiredKey, freshKey, permKey} {
		if _, err := bm.Put(ctx, k, "image/png", []byte("payload-"+k)); err != nil {
			t.Fatalf("Put %s: %v", k, err)
		}
	}

	dayMs := int64(24 * 60 * 60 * 1000)
	seed := func(id, key string, ageDays int64) {
		_, err := st.CreateAttachment(ctx, store.AttachmentRecord{
			ID:             id,
			ChannelID:      "chn_1",
			UploaderID:     "usr_1",
			FileName:       id + ".png",
			MimeType:       "image/png",
			SizeBytes:      16,
			SHA256Hex:      id,
			StorageBackend: string(blobstore.BackendLocal),
			StorageKey:     key,
			ScopeKind:      protocol.AttachmentScopeKindConversation,
			ScopeID:        "cnv_1",
			CreatedAt:      nowMs - ageDays*dayMs,
		})
		if err != nil {
			t.Fatalf("CreateAttachment %s: %v", id, err)
		}
	}
	seed("att_exp", expiredKey, 8)
	seed("att_fresh", freshKey, 1)
	seed("att_perm", permKey, 30)

	purged, err := svc.PurgeExpiredFreeRelayMedia(ctx)
	if err != nil || purged != 1 {
		t.Fatalf("expected purged=1 err=nil, got purged=%d err=%v", purged, err)
	}

	// Expired relay blob must be deleted
	if _, err := bm.StatByBackend(ctx, blobstore.BackendLocal, expiredKey); err == nil {
		t.Fatal("expected expired relay blob to be deleted")
	}
	// Fresh relay blob and permanent attachment must stay intact
	if _, err := bm.StatByBackend(ctx, blobstore.BackendLocal, freshKey); err != nil {
		t.Fatalf("expected fresh relay blob intact, got %v", err)
	}
	if _, err := bm.StatByBackend(ctx, blobstore.BackendLocal, permKey); err != nil {
		t.Fatalf("expected permanent attachment intact, got %v", err)
	}
}
