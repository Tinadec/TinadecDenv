package sqlitestore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func openTestSQLite(t *testing.T) *sqlitestore.SQLiteStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "denv_selfhost.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatalf("Open sqlite failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}
	return st
}

func appliedSQLiteVersions(t *testing.T, ctx context.Context, st *sqlitestore.SQLiteStore) []int {
	t.Helper()
	rows, err := st.DB().QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("read schema_migrations failed: %v", err)
	}
	defer rows.Close()
	var versions []int
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			t.Fatalf("scan schema_migrations failed: %v", err)
		}
		versions = append(versions, version)
	}
	return versions
}

func TestMigrateRecordsVersionOnce(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLite(t)

	wantVersions := []int{1, 2, 3}
	if versions := appliedSQLiteVersions(t, ctx, st); !slices.Equal(versions, wantVersions) {
		t.Fatalf("expected versions %v to be recorded, got %v", wantVersions, versions)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate failed: %v", err)
	}
	if versions := appliedSQLiteVersions(t, ctx, st); !slices.Equal(versions, wantVersions) {
		t.Fatalf("second Migrate changed the recorded versions: %v", versions)
	}
}

func TestSQLiteConversationDeletionsUpgrade(t *testing.T) {
	ctx := t.Context()
	st := openTestSQLite(t)
	db := st.DB()
	for _, stmt := range []string{
		`DROP TABLE conversation_deletions`,
		`DELETE FROM schema_migrations WHERE version = 3`,
		`INSERT INTO channel_members (channel_id,user_id,handle,display_name,joined_at,updated_at) VALUES ('ch','u','user','User',1,1)`,
		`INSERT INTO conversations (id,channel_id,kind,title,created_by,created_at,updated_at) VALUES ('room','ch','group','Room','u',1,1)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if versions := appliedSQLiteVersions(t, ctx, st); !slices.Equal(versions, []int{1, 2, 3}) {
		t.Fatalf("upgrading v2 recorded %v", versions)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM conversation_deletions`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected historical deletions: %d, err=%v", count, err)
	}
	for _, want := range []int64{1, 0} {
		res, err := db.ExecContext(ctx, store.InsertConversationDeletions, "ch", "room")
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.RowsAffected(); err != nil || n != want {
			t.Fatalf("deletion rows inserted: %d, want %d, err=%v", n, want, err)
		}
	}
}

func TestMigrateUpgradesUnversionedDatabaseInPlace(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLite(t)
	db := st.DB()

	// A database written before versions were tracked: every table is there, schema_migrations is not.
	for _, stmt := range []string{
		`CREATE TABLE keep_probe (id INTEGER PRIMARY KEY, v TEXT NOT NULL)`,
		`INSERT INTO keep_probe (v) VALUES ('x')`,
		`INSERT INTO conversations (id,channel_id,kind,title,created_by,created_at,updated_at) VALUES ('cnv_empty','chn_test','group','empty','usr_cursor',1,1)`,
		`INSERT INTO conversation_members (conversation_id,member_kind,member_id,read_seq,joined_at) VALUES ('cnv_empty','user','usr_cursor',999,1)`,
		`INSERT INTO dm_conversations (id,last_seq,created_at,updated_at) VALUES ('dmc_over',5,1,1), ('dmc_gap',5,1,1)`,
		`INSERT INTO dm_members (dm_id,user_id,read_seq,joined_at) VALUES ('dmc_over','usr_cursor',999,1), ('dmc_gap','usr_cursor',3,1)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("prepare unversioned database failed on %q: %v", stmt, err)
		}
	}
	var tablesBefore int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table'`).Scan(&tablesBefore); err != nil {
		t.Fatalf("count tables failed: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DROP TABLE schema_migrations`); err != nil {
		t.Fatalf("drop schema_migrations failed: %v", err)
	}

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate on an unversioned database failed: %v", err)
	}

	var value string
	if err := db.QueryRowContext(ctx, `SELECT v FROM keep_probe`).Scan(&value); err != nil || value != "x" {
		t.Fatalf("existing row lost: value=%q err=%v", value, err)
	}
	var tablesAfter int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table'`).Scan(&tablesAfter); err != nil {
		t.Fatalf("count tables after Migrate failed: %v", err)
	}
	if tablesAfter != tablesBefore {
		t.Fatalf("table count changed: %d before, %d after re-migrating", tablesBefore, tablesAfter)
	}
	if versions := appliedSQLiteVersions(t, ctx, st); !slices.Equal(versions, []int{1, 2, 3}) {
		t.Fatalf("unexpected versions for the upgraded database: %v", versions)
	}
	var empty, over, gap int64
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT read_seq FROM conversation_members WHERE conversation_id='cnv_empty'),
		(SELECT read_seq FROM dm_members WHERE dm_id='dmc_over'),
		(SELECT read_seq FROM dm_members WHERE dm_id='dmc_gap')`).Scan(&empty, &over, &gap); err != nil || empty != 0 || over != 5 || gap != 3 {
		t.Fatalf("read cursor repair: empty=%d over=%d gap=%d err=%v", empty, over, gap, err)
	}
}

func TestSQLitePragmasAndSingletonLock(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLite(t)

	if st.Mode() != protocol.HostModeSelfhost {
		t.Fatalf("expected HostModeSelfhost, got %s", st.Mode())
	}

	var jm string
	var fk int
	if err := st.DB().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&jm); err != nil {
		t.Fatalf("pragma journal_mode failed: %v", err)
	}
	if err := st.DB().QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("pragma foreign_keys failed: %v", err)
	}
	if jm != "wal" || fk != 1 {
		t.Fatalf("unexpected pragmas: journal_mode=%q foreign_keys=%d", jm, fk)
	}

	if _, err := st.GetSingletonChannel(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound before setup, got %v", err)
	}

	now := int64(1795762800000)
	ch1 := store.ChannelRecord{
		ID:          protocol.NewID(protocol.IdPrefixChannel),
		Name:        "SelfHost Primary",
		OwnerUserID: "usr_owner1",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	created, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: ch1,
		OwnerMember: store.ChannelMemberRecord{
			UserID:      "usr_owner1",
			Handle:      "owner1",
			DisplayName: "Owner One",
			BaseRole:    protocol.BaseRoleOwner,
		},
	})
	if err != nil {
		t.Fatalf("CreateChannelSingleton 1 failed: %v", err)
	}
	if created.SingletonLock != 1 {
		t.Fatalf("expected SingletonLock=1, got %d", created.SingletonLock)
	}

	// Default conversation cnv_general must be seeded
	conv, err := st.GetConversation(ctx, ch1.ID, "cnv_general", "usr_owner1")
	if err != nil {
		t.Fatalf("expected cnv_general seeded: %v", err)
	}
	if conv.ID != "cnv_general" {
		t.Fatalf("unexpected conv id: %s", conv.ID)
	}

	// Second channel creation must fail with ErrSingletonLocked
	ch2 := ch1
	ch2.ID = protocol.NewID(protocol.IdPrefixChannel)
	ch2.Name = "Second Channel"
	if _, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: ch2,
		OwnerMember: store.ChannelMemberRecord{
			UserID:      "usr_owner2",
			Handle:      "owner2",
			DisplayName: "Owner Two",
		},
	}); !errors.Is(err, store.ErrSingletonLocked) {
		t.Fatalf("expected ErrSingletonLocked on 2nd channel, got %v", err)
	}

	// Even bypassing helper via raw SQL with singleton_lock=2 must fail CHECK constraint
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO channels (id, singleton_lock, name, owner_user_id, created_at, updated_at)
		VALUES ('chn_raw2', 2, 'Bypass', 'usr_x', 1, 1)`); err == nil {
		t.Fatalf("expected CHECK (singleton_lock = 1) failure on raw SQL insert")
	}
}

func TestSQLiteQuotasMember10AndWorker3(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLite(t)
	now := int64(1795762800000)

	chID := protocol.NewID(protocol.IdPrefixChannel)
	_, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID:          chID,
			Name:        "Quota Channel",
			OwnerUserID: "usr_0",
			CreatedAt:   now,
			UpdatedAt:   now,
		},
		OwnerMember: store.ChannelMemberRecord{
			UserID:      "usr_0",
			Handle:      "u0",
			DisplayName: "User 0",
		},
	})
	if err != nil {
		t.Fatalf("CreateChannelSingleton failed: %v", err)
	}

	// Create invite for guest with visibility whitelist
	invCode := "INVGUEST1"
	_, err = st.CreateInvite(ctx, store.ChannelInviteRecord{
		ID:                     protocol.NewID(protocol.IdPrefixInvite),
		ChannelID:              chID,
		Code:                   invCode,
		BaseRole:               protocol.InviteRoleGuest,
		VisibleConversationIDs: []string{"cnv_general"},
		CreatedBy:              "usr_0",
		CreatedAt:              now,
	})
	if err != nil {
		t.Fatalf("CreateInvite failed: %v", err)
	}

	// Join 9 more members (total 10 including owner; last one is guest)
	for i := 1; i <= 9; i++ {
		uid := fmt.Sprintf("usr_%d", i)
		invite := ""
		role := protocol.BaseRoleMember
		if i == 9 {
			invite = invCode
			role = "" // derived from invite
		}
		mem, _, err := st.JoinChannelWithQuotaCheck(ctx, chID, invite, store.ChannelMemberRecord{
			UserID:      uid,
			Handle:      fmt.Sprintf("u%d", i),
			DisplayName: fmt.Sprintf("User %d", i),
			BaseRole:    role,
		}, 10, now+int64(i))
		if err != nil {
			t.Fatalf("JoinChannel %d failed: %v", i, err)
		}
		if i == 9 && mem.BaseRole != protocol.BaseRoleGuest {
			t.Fatalf("expected guest role from invite, got %s", mem.BaseRole)
		}
	}

	// Check guest whitelist applied from invite
	vis, err := st.GetGuestVisibility(ctx, chID, "usr_9")
	if err != nil {
		t.Fatalf("GetGuestVisibility failed: %v", err)
	}
	if len(vis.ConversationIDs) != 1 || vis.ConversationIDs[0] != "cnv_general" {
		t.Fatalf("unexpected guest visibility: %+v", vis)
	}

	// Idempotent re-join for existing member succeeds
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, chID, "", store.ChannelMemberRecord{
		UserID:      "usr_1",
		Handle:      "u1",
		DisplayName: "User 1",
	}, 10, now+20); err != nil {
		t.Fatalf("idempotent rejoin failed: %v", err)
	}

	// 11th member rejected with ErrMemberQuotaExceeded
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, chID, "", store.ChannelMemberRecord{
		UserID:      "usr_10",
		Handle:      "u10",
		DisplayName: "User 10",
	}, 10, now+21); !errors.Is(err, store.ErrMemberQuotaExceeded) {
		t.Fatalf("expected ErrMemberQuotaExceeded on 11th member, got %v", err)
	}

	// Worker device quota: 3 succeed, 4th rejected, delete frees slot
	for i := 1; i <= 3; i++ {
		_, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
			ID:          fmt.Sprintf("dev_%d", i),
			ChannelID:   chID,
			OwnerUserID: "usr_0",
			DisplayName: fmt.Sprintf("Worker %d", i),
			OSPlatform:  "windows",
			CreatedAt:   now,
		}, 3)
		if err != nil {
			t.Fatalf("RegisterWorkerDevice %d failed: %v", i, err)
		}
	}
	if _, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID:          "dev_4",
		ChannelID:   chID,
		OwnerUserID: "usr_0",
		DisplayName: "Worker 4",
		OSPlatform:  "linux",
		CreatedAt:   now,
	}, 3); !errors.Is(err, store.ErrWorkerQuotaExceeded) {
		t.Fatalf("expected ErrWorkerQuotaExceeded on 4th worker, got %v", err)
	}
	if err := st.DeleteWorkerDevice(ctx, chID, "dev_2"); err != nil {
		t.Fatalf("DeleteWorkerDevice failed: %v", err)
	}
	if _, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID:          "dev_4",
		ChannelID:   chID,
		OwnerUserID: "usr_0",
		DisplayName: "Worker 4",
		OSPlatform:  "linux",
		CreatedAt:   now,
	}, 3); err != nil {
		t.Fatalf("RegisterWorkerDevice after delete failed: %v", err)
	}
}

func TestSQLiteMessagesSeqIdempotencyAndFTS5(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLite(t)
	now := int64(1795762800000)

	chID := protocol.NewID(protocol.IdPrefixChannel)
	_, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID:          chID,
			Name:        "IM Channel",
			OwnerUserID: "usr_alice",
			CreatedAt:   now,
			UpdatedAt:   now,
		},
		OwnerMember: store.ChannelMemberRecord{
			UserID:      "usr_alice",
			Handle:      "alice",
			DisplayName: "Alice",
		},
	})
	if err != nil {
		t.Fatalf("CreateChannelSingleton failed: %v", err)
	}
	_, _, err = st.JoinChannelWithQuotaCheck(ctx, chID, "", store.ChannelMemberRecord{
		UserID:      "usr_bob",
		Handle:      "bob",
		DisplayName: "Bob",
	}, 10, now)
	if err != nil {
		t.Fatalf("JoinChannel bob failed: %v", err)
	}

	// Insert message 1 + duplicate client_msg_id
	msg1ID := protocol.NewID(protocol.IdPrefixMessage)
	m1, dup1, err := st.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID:             msg1ID,
		ChannelID:      chID,
		ConversationID: "cnv_general",
		SenderKind:     protocol.MessageSenderKindUser,
		SenderID:       "usr_alice",
		ClientMsgID:    "cmsg_1",
		Kind:           protocol.MessageKindText,
		BodyText:       "Deploy rocket pipeline alpha",
		CreatedAt:      now + 10,
	}, []string{"usr_bob"})
	if err != nil || dup1 || m1.Seq != 1 {
		t.Fatalf("InsertMessage 1 unexpected: m=%+v dup=%v err=%v", m1, dup1, err)
	}

	m1Dup, dup2, err := st.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID:             protocol.NewID(protocol.IdPrefixMessage),
		ChannelID:      chID,
		ConversationID: "cnv_general",
		SenderKind:     protocol.MessageSenderKindUser,
		SenderID:       "usr_alice",
		ClientMsgID:    "cmsg_1",
		Kind:           protocol.MessageKindText,
		BodyText:       "Deploy rocket pipeline alpha",
		CreatedAt:      now + 11,
	}, nil)
	if err != nil || !dup2 || m1Dup.ID != msg1ID || m1Dup.Seq != 1 {
		t.Fatalf("Duplicate InsertMessage unexpected: m=%+v dup=%v err=%v", m1Dup, dup2, err)
	}

	convAlice, err := st.GetConversation(ctx, chID, "cnv_general", "usr_alice")
	if err != nil || convAlice.ReadSeq != m1.Seq || convAlice.LastSeq != m1.Seq {
		t.Fatalf("sender acquired an unread message after send/replay: %+v err=%v", convAlice, err)
	}

	// Check mention_unread incremented for bob, then cleared by UpdateReadAck
	convBob, err := st.GetConversation(ctx, chID, "cnv_general", "usr_bob")
	if err != nil || convBob.MentionUnread != 1 {
		t.Fatalf("expected MentionUnread=1 for bob, got %+v err=%v", convBob, err)
	}
	if err := st.UpdateReadAck(ctx, "cnv_general", protocol.PrincipalKindUser, "usr_bob", 1); err != nil {
		t.Fatalf("UpdateReadAck failed: %v", err)
	}
	convBob, _ = st.GetConversation(ctx, chID, "cnv_general", "usr_bob")
	if convBob.MentionUnread != 0 || convBob.ReadSeq != 1 {
		t.Fatalf("expected ReadSeq=1 MentionUnread=0, got %+v", convBob)
	}

	// Insert message 2 (to be recalled) & message 3 (CJK)
	msg2ID := protocol.NewID(protocol.IdPrefixMessage)
	_, _, err = st.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID:             msg2ID,
		ChannelID:      chID,
		ConversationID: "cnv_general",
		SenderKind:     protocol.MessageSenderKindUser,
		SenderID:       "usr_bob",
		ClientMsgID:    "cmsg_2",
		Kind:           protocol.MessageKindText,
		BodyText:       "Secret rocket launch code",
		CreatedAt:      now + 20,
	}, nil)
	if err != nil {
		t.Fatalf("InsertMessage 2 failed: %v", err)
	}

	msg3ID := protocol.NewID(protocol.IdPrefixMessage)
	_, _, err = st.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID:             msg3ID,
		ChannelID:      chID,
		ConversationID: "cnv_general",
		SenderKind:     protocol.MessageSenderKindUser,
		SenderID:       "usr_alice",
		ClientMsgID:    "cmsg_3",
		ThreadRootID:   &msg1ID,
		Kind:           protocol.MessageKindText,
		BodyText:       "核心服务部署成功验证通过",
		CreatedAt:      now + 30,
	}, nil)
	if err != nil {
		t.Fatalf("InsertMessage 3 failed: %v", err)
	}

	convAlice, err = st.GetConversation(ctx, chID, "cnv_general", "usr_alice")
	if err != nil || convAlice.ReadSeq != m1.Seq {
		t.Fatalf("sender skipped an unread message: %+v err=%v", convAlice, err)
	}

	// FTS5 finds both msg1 & msg2 for "rocket"
	hits, err := st.SearchMessages(ctx, store.SearchQuery{ChannelID: chID, Query: "rocket"})
	if err != nil || len(hits) != 2 {
		t.Fatalf("expected 2 FTS5 hits for rocket, got %d err=%v", len(hits), err)
	}

	// Recall msg2 -> trigger deletes from messages_fts
	if _, err := st.RecallMessage(ctx, chID, msg2ID, now+40); err != nil {
		t.Fatalf("RecallMessage failed: %v", err)
	}
	hitsAfterRecall, err := st.SearchMessages(ctx, store.SearchQuery{ChannelID: chID, Query: "rocket"})
	if err != nil || len(hitsAfterRecall) != 1 || hitsAfterRecall[0].ID != msg1ID {
		t.Fatalf("expected recalled message excluded from FTS5, got %+v err=%v", hitsAfterRecall, err)
	}

	// FTS5 special operators must not cause syntax error
	if _, err := st.SearchMessages(ctx, store.SearchQuery{ChannelID: chID, Query: `"rocket" OR (foo* -bar:baz)`}); err != nil {
		t.Fatalf("FTS5 special chars query failed: %v", err)
	}

	// CJK substring fallback
	cjkHits, err := st.SearchMessages(ctx, store.SearchQuery{ChannelID: chID, Query: "部署成功"})
	if err != nil || len(cjkHits) != 1 || cjkHits[0].ID != msg3ID {
		t.Fatalf("expected 1 CJK hit for 部署成功, got %+v err=%v", cjkHits, err)
	}

	// Guest visibility restriction with empty list must return 0 results
	emptyGuestHits, err := st.SearchMessages(ctx, store.SearchQuery{
		ChannelID:             chID,
		Query:                 "rocket",
		RestrictConversations: true,
	})
	if err != nil || len(emptyGuestHits) != 0 {
		t.Fatalf("expected 0 hits for restricted guest with empty list, got %d err=%v", len(emptyGuestHits), err)
	}

	// Thread retrieval with linked work item
	_, err = st.CreateWorkItemSequential(ctx, store.WorkItemRecord{
		ID:                   protocol.NewID(protocol.IdPrefixWorkItem),
		ChannelID:            chID,
		Title:                "Follow up",
		SourceConversationID: strPtr("cnv_general"),
		SourceMessageIDs:     []string{msg1ID},
		CreatedBy:            "usr_alice",
		CreatedAt:            now + 50,
		UpdatedAt:            now + 50,
	})
	if err != nil {
		t.Fatalf("CreateWorkItemSequential failed: %v", err)
	}
	thread, err := st.GetThread(ctx, chID, "cnv_general", msg1ID, nil, 50)
	if err != nil {
		t.Fatalf("GetThread failed: %v", err)
	}
	if thread.RootMessage.ID != msg1ID || len(thread.Replies) != 1 || len(thread.LinkedWorkItems) != 1 {
		t.Fatalf("unexpected thread: root=%s replies=%d linked=%d", thread.RootMessage.ID, len(thread.Replies), len(thread.LinkedWorkItems))
	}
}

func TestSQLiteLocalAuthRefreshFamilyRevocationAndWorkDAG(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLite(t)
	now := int64(1795762800000)

	// Enterprise local auth + refresh family revocation
	uid := protocol.NewID(protocol.IdPrefixUser)
	_, err := st.CreateUser(ctx, store.UserRecord{
		ID:           uid,
		Handle:       "LocalAdmin",
		Email:        "Admin@Example.com",
		PasswordHash: "$argon2id$dummy",
		DisplayName:  "Local Admin",
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}
	found, err := st.GetUserByIdentifier(ctx, "admin@example.com")
	if err != nil || found.ID != uid {
		t.Fatalf("case-insensitive GetUserByIdentifier failed: %+v err=%v", found, err)
	}

	famID := "fam_1"
	s1 := protocol.NewID(protocol.IdPrefixSession)
	if err := st.CreateAuthSession(ctx, store.AuthSessionRecord{
		ID:               s1,
		UserID:           uid,
		TokenFamilyID:    famID,
		RefreshTokenHash: "hash_r1",
		DeviceID:         "dev_1",
		DeviceName:       "Laptop",
		ClientKind:       protocol.ClientKindMygoDesktop,
		ExpiresAt:        now + 86400_000,
		CreatedAt:        now,
	}); err != nil {
		t.Fatalf("CreateAuthSession failed: %v", err)
	}

	// Legitimate rotation R1 -> R2
	s2 := protocol.NewID(protocol.IdPrefixSession)
	if _, err := st.RotateAuthSession(ctx, "hash_r1", store.AuthSessionRecord{
		ID:               s2,
		RefreshTokenHash: "hash_r2",
		DeviceID:         "dev_1",
		DeviceName:       "Laptop",
		ClientKind:       protocol.ClientKindMygoDesktop,
		ExpiresAt:        now + 86400_000,
		CreatedAt:        now + 100,
	}, now+100); err != nil {
		t.Fatalf("RotateAuthSession R1->R2 failed: %v", err)
	}

	// Replay R1 -> must return ErrRefreshTokenReused AND revoke R2 in same family
	s3 := protocol.NewID(protocol.IdPrefixSession)
	if _, err := st.RotateAuthSession(ctx, "hash_r1", store.AuthSessionRecord{
		ID:               s3,
		RefreshTokenHash: "hash_r3",
		DeviceID:         "dev_1",
		DeviceName:       "Laptop",
		ClientKind:       protocol.ClientKindMygoDesktop,
		ExpiresAt:        now + 86400_000,
		CreatedAt:        now + 200,
	}, now+200); !errors.Is(err, store.ErrRefreshTokenReused) {
		t.Fatalf("expected ErrRefreshTokenReused on R1 replay, got %v", err)
	}

	// Now R2 must also be revoked!
	s4 := protocol.NewID(protocol.IdPrefixSession)
	if _, err := st.RotateAuthSession(ctx, "hash_r2", store.AuthSessionRecord{
		ID:               s4,
		RefreshTokenHash: "hash_r4",
		DeviceID:         "dev_1",
		DeviceName:       "Laptop",
		ClientKind:       protocol.ClientKindMygoDesktop,
		ExpiresAt:        now + 86400_000,
		CreatedAt:        now + 300,
	}, now+300); !errors.Is(err, store.ErrRefreshTokenReused) {
		t.Fatalf("expected R2 revoked after family revocation, got %v", err)
	}

	// Work DAG cycle guard + Exec lease/approval
	chID := protocol.NewID(protocol.IdPrefixChannel)
	_, err = st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel:     store.ChannelRecord{ID: chID, Name: "Work", OwnerUserID: uid, CreatedAt: now, UpdatedAt: now},
		OwnerMember: store.ChannelMemberRecord{UserID: uid, Handle: "localadmin", DisplayName: "Local Admin"},
	})
	if err != nil {
		t.Fatalf("CreateChannelSingleton failed: %v", err)
	}

	wA, _ := st.CreateWorkItemSequential(ctx, store.WorkItemRecord{ID: protocol.NewID(protocol.IdPrefixWorkItem), ChannelID: chID, Title: "A", CreatedBy: uid, CreatedAt: now, UpdatedAt: now})
	wB, _ := st.CreateWorkItemSequential(ctx, store.WorkItemRecord{ID: protocol.NewID(protocol.IdPrefixWorkItem), ChannelID: chID, Title: "B", CreatedBy: uid, CreatedAt: now, UpdatedAt: now})
	wC, _ := st.CreateWorkItemSequential(ctx, store.WorkItemRecord{ID: protocol.NewID(protocol.IdPrefixWorkItem), ChannelID: chID, Title: "C", CreatedBy: uid, CreatedAt: now, UpdatedAt: now})

	if _, err := st.CreateWorkDependencyChecked(ctx, store.WorkDependencyRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkDependency), ChannelID: chID, PredecessorID: wA.ID, SuccessorID: wB.ID, CreatedAt: now,
	}); err != nil {
		t.Fatalf("A->B failed: %v", err)
	}
	if _, err := st.CreateWorkDependencyChecked(ctx, store.WorkDependencyRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkDependency), ChannelID: chID, PredecessorID: wB.ID, SuccessorID: wC.ID, CreatedAt: now,
	}); err != nil {
		t.Fatalf("B->C failed: %v", err)
	}
	if _, err := st.CreateWorkDependencyChecked(ctx, store.WorkDependencyRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkDependency), ChannelID: chID, PredecessorID: wC.ID, SuccessorID: wA.ID, CreatedAt: now,
	}); !errors.Is(err, store.ErrDependencyCycle) {
		t.Fatalf("expected ErrDependencyCycle on C->A, got %v", err)
	}
	if _, err := st.CreateWorkDependencyChecked(ctx, store.WorkDependencyRecord{
		ID: protocol.NewID(protocol.IdPrefixWorkDependency), ChannelID: chID, PredecessorID: wA.ID, SuccessorID: wA.ID, CreatedAt: now,
	}); !errors.Is(err, store.ErrDependencyCycle) {
		t.Fatalf("expected ErrDependencyCycle on self-loop A->A, got %v", err)
	}

	// Exec + Approval idempotency
	_, err = st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: "dev_w1", ChannelID: chID, OwnerUserID: uid, DisplayName: "W1", OSPlatform: "windows", CreatedAt: now,
	}, 3)
	if err != nil {
		t.Fatalf("RegisterWorkerDevice failed: %v", err)
	}
	agt, err := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID: protocol.NewID(protocol.IdPrefixAgentProfile), ChannelID: chID, OwnerUserID: uid,
		WorkerDeviceID: "dev_w1", CoreAgentSlug: "coder", Handle: "coder1", DisplayName: "Coder",
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("CreateAgentProfile failed: %v", err)
	}
	exID := protocol.NewID(protocol.IdPrefixTaskExecution)
	_, err = st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID: exID, ChannelID: chID, ConversationID: "cnv_general", AgentID: agt.ID,
		WorkerDeviceID: "dev_w1", RequesterUserID: uid, LeaseID: "lse_1", LeaseToken: "tok_1",
		LeaseExpiresAt: now + 45000, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("CreateTaskExecution failed: %v", err)
	}
	if _, err := st.RenewExecutionLease(ctx, exID, "wrong_tok", protocol.ExecutionPhaseExecuting, nil, nil, nil, now+60000, now+1000); !errors.Is(err, store.ErrLeaseMismatch) {
		t.Fatalf("expected ErrLeaseMismatch, got %v", err)
	}
	if _, err := st.RenewExecutionLease(ctx, exID, "tok_1", protocol.ExecutionPhaseExecuting, nil, nil, nil, now+60000, now+1000); err != nil {
		t.Fatalf("RenewExecutionLease failed: %v", err)
	}

	aprID := protocol.NewID(protocol.IdPrefixApprovalRequest)
	_, err = st.CreateApprovalRequest(ctx, store.ApprovalRequestRecord{
		ID: aprID, ChannelID: chID, ExecutionID: exID, ConversationID: "cnv_general",
		CardMessageID: "msg_card1", CorePermissionReqID: "perm_1", ToolName: "write_file",
		ParamsSummary: map[string]json.RawMessage{"path": json.RawMessage(`"foo.txt"`)},
		RiskLevel:     protocol.ApprovalRiskLevelHigh, EligibleApproverIDs: []string{uid}, CreatedAt: now + 2000,
	})
	if err != nil {
		t.Fatalf("CreateApprovalRequest failed: %v", err)
	}
	rec1, dedup1, err := st.DecideApprovalIdempotent(ctx, chID, aprID, protocol.ApprovalDecisionValueApproved, nil, nil, "idem_1", uid, now+3000)
	if err != nil || dedup1 || rec1.Status != protocol.ApprovalStatusValueApproved {
		t.Fatalf("DecideApprovalIdempotent 1 unexpected: %+v dedup=%v err=%v", rec1, dedup1, err)
	}
	rec2, dedup2, err := st.DecideApprovalIdempotent(ctx, chID, aprID, protocol.ApprovalDecisionValueApproved, nil, nil, "idem_1", uid, now+3001)
	if err != nil || !dedup2 || rec2.Status != protocol.ApprovalStatusValueApproved {
		t.Fatalf("DecideApprovalIdempotent replay unexpected: %+v dedup=%v err=%v", rec2, dedup2, err)
	}
}

func strPtr(s string) *string { return &s }
