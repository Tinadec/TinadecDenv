package shared

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func SeedConversationCompanions(t *testing.T, db *sql.DB, spaceID string, ids ...string) {
	t.Helper()
	nodeID := "node_" + spaceID
	if _, err := db.Exec(`INSERT INTO office_bridge_nodes
		(node_id, node_name, token_hash, space_id, created_at, updated_at) VALUES (?, 'Office', '', ?, 1, 1)`, nodeID, spaceID); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := db.Exec(`INSERT INTO office_bridge_companions
			(companion_id, node_id, space_id, name, updated_at) VALUES (?, ?, ?, ?, 1)`, id, nodeID, spaceID, id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAddCompanionToConversation_StrictChannelAndSpaceOwnership(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "ownership.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{OfficialLicensePubkey: pub})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8090",
		DataDir:     tmpDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	db := srv.sqlDB()
	nowMs := srv.clock()
	chA := "chn_alpha"
	chForeign := "chn_foreign"
	spcDef := chA
	spcB := "spc_alpha_beta"
	spcForeign := chForeign
	convDef := "cnv_alpha_def"
	convB := "cnv_alpha_beta"
	convForeign := "cnv_foreign_1"

	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO spaces (id, channel_id, name, description, owner_user_id, archived, created_at, updated_at) VALUES (?, ?, 'Default', '', 'usr_1', 0, ?, ?)`, []any{spcDef, chA, nowMs, nowMs}},
		{`INSERT INTO spaces (id, channel_id, name, description, owner_user_id, archived, created_at, updated_at) VALUES (?, ?, 'Beta', '', 'usr_1', 0, ?, ?)`, []any{spcB, chA, nowMs, nowMs}},
		{`INSERT INTO spaces (id, channel_id, name, description, owner_user_id, archived, created_at, updated_at) VALUES (?, ?, 'Foreign', '', 'usr_2', 0, ?, ?)`, []any{spcForeign, chForeign, nowMs, nowMs}},
		{`INSERT INTO conversations (id, channel_id, kind, title, space_id, created_by, created_at, updated_at) VALUES (?, ?, 'group', 'Def Group', '', 'usr_1', ?, ?)`, []any{convDef, chA, nowMs, nowMs}},
		{`INSERT INTO conversations (id, channel_id, kind, title, space_id, created_by, created_at, updated_at) VALUES (?, ?, 'group', 'Beta Group', ?, 'usr_1', ?, ?)`, []any{convB, chA, spcB, nowMs, nowMs}},
		{`INSERT INTO conversations (id, channel_id, kind, title, space_id, created_by, created_at, updated_at) VALUES (?, ?, 'group', 'Foreign Group', ?, 'usr_2', ?, ?)`, []any{convForeign, chForeign, spcForeign, nowMs, nowMs}},
	} {
		if _, err := db.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("seed %s: %v", q.sql, err)
		}
	}

	SeedConversationCompanions(t, db, spcB, "cmp_ok", "cmp_cross_space_2", "cmp_cross_channel", "cmp_wrong_ch")
	SeedConversationCompanions(t, db, spcDef, "cmp_cross_space_1")
	if err := srv.AddCompanionToConversation(ctx, chA, spcB, convB, "cmp_cross_space_1"); err == nil {
		t.Fatal("expected companion from the default space to be rejected in Beta")
	}
	// Positive: matching (channelID, spaceID, convID) succeeds
	if err := srv.AddCompanionToConversation(ctx, chA, spcB, convB, "cmp_ok"); err != nil {
		t.Fatalf("expected matching AddCompanionToConversation to succeed, got %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversation_members WHERE conversation_id = ? AND member_kind = 'companion' AND member_id = 'cmp_ok'`, convB).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected cmp_ok inserted into convB, count=%d err=%v", count, err)
	}

	// Negative 1: same-channel cross-space (spcDef -> convB)
	if err := srv.AddCompanionToConversation(ctx, chA, spcDef, convB, "cmp_cross_space_1"); err == nil {
		t.Fatal("expected error for same-channel cross-space spcDef -> convB")
	}
	// Negative 2: same-channel cross-space (spcB -> convDef)
	if err := srv.AddCompanionToConversation(ctx, chA, spcB, convDef, "cmp_cross_space_2"); err == nil {
		t.Fatal("expected error for same-channel cross-space spcB -> convDef")
	}
	// Negative 3: cross-channel (chA/spcB -> convForeign)
	if err := srv.AddCompanionToConversation(ctx, chA, spcB, convForeign, "cmp_cross_channel"); err == nil {
		t.Fatal("expected error for cross-channel chA/spcB -> convForeign")
	}
	// Negative 4: wrong channelID paired with valid spaceID (chForeign + spcB -> convB)
	if err := srv.AddCompanionToConversation(ctx, chForeign, spcB, convB, "cmp_wrong_ch"); err == nil {
		t.Fatal("expected error for mismatched channelID chForeign with spcB")
	}
	// Negative 5: ValidateConversationInSpace with channelID="" resolves spaceID -> chA and still rejects cross-space
	if err := srv.ValidateConversationInSpace(ctx, "", spcB, convDef); err == nil {
		t.Fatal("expected ValidateConversationInSpace to reject cross-space when channelID resolved from spaceID")
	}

	// Verify ZERO unauthorized companions were written
	var badCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversation_members WHERE member_kind = 'companion' AND member_id != 'cmp_ok'`).Scan(&badCount); err != nil || badCount != 0 {
		t.Fatalf("expected 0 unauthorized companion memberships, got %d (err=%v)", badCount, err)
	}
}

// nonSQLiteRollbackTestStore wraps *sqlitestore.SQLiteStore without exposing DB(),
// forcing handlers_social_admin.go into the non-SQLite/non-PG fallback path so we can
// test deterministic rollback on JoinChannelWithQuotaCheck and AssignMemberRoleTags failures.
type nonSQLiteRollbackTestStore struct {
	store.Store
	raw             *sqlitestore.SQLiteStore
	failJoin        bool
	failAssignRoles bool
}

func (n *nonSQLiteRollbackTestStore) JoinChannelWithQuotaCheck(ctx context.Context, channelID, inviteCode string, member store.ChannelMemberRecord, maxMembers int32, now int64) (store.ChannelMemberRecord, store.ChannelRecord, error) {
	if n.failJoin {
		return store.ChannelMemberRecord{}, store.ChannelRecord{}, auth.ErrMemberQuotaExceeded
	}
	return n.Store.JoinChannelWithQuotaCheck(ctx, channelID, inviteCode, member, maxMembers, now)
}

func (n *nonSQLiteRollbackTestStore) AssignMemberRoleTags(ctx context.Context, channelID, userID string, roleIDs []string) error {
	if n.failAssignRoles {
		return errors.New("injected role-tag assignment failure")
	}
	return n.Store.AssignMemberRoleTags(ctx, channelID, userID, roleIDs)
}

func (n *nonSQLiteRollbackTestStore) DeleteUser(ctx context.Context, userID string) error {
	_, err := n.raw.DB().ExecContext(ctx, `DELETE FROM local_users WHERE id = ?`, userID)
	return err
}

func (n *nonSQLiteRollbackTestStore) DeleteChannelMember(ctx context.Context, channelID, userID string) error {
	_, err := n.raw.DB().ExecContext(ctx, `DELETE FROM channel_members WHERE channel_id = ? AND user_id = ?`, channelID, userID)
	return err
}

func TestAdminCreateMember_NonSQLiteRollbackZeroOrphans(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	rawSQLite, err := sqlitestore.Open(filepath.Join(tmpDir, "rollback.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = rawSQLite.Close() })
	if err := rawSQLite.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	wrapped := &nonSQLiteRollbackTestStore{
		Store: rawSQLite,
		raw:   rawSQLite,
	}

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := license.NewGate(ctx, wrapped, wrapped, wrapped, license.GateConfig{OfficialLicensePubkey: pub})
	if err != nil {
		t.Fatal(err)
	}

	nowMs := int64(1735689600000)
	signKey, err := auth.LoadOrCreateSigningKey(ctx, wrapped, "auth_signing_key", "", nowMs)
	if err != nil {
		t.Fatal(err)
	}

	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       rawSQLite,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8091",
		SigningKey:  signKey,
		DataDir:     tmpDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	// Enable local auth on selfhost test instance via setup/init, then swap in wrapped non-SQLite store
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	postJSON := func(path, bearer string, body any) (int, []byte) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	code, body := postJSON("/api/v1/setup/init", "", map[string]any{
		"channel_name": "RollbackTest",
		"admin_handle": "rootadmin",
		"admin_email":  "rootadmin@example.com",
		"password":     "AdminPass#2026",
		"display_name": "Root Admin",
	})
	if code != http.StatusCreated {
		t.Fatalf("setup/init failed (%d): %s", code, string(body))
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
		Channel     struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	_ = json.Unmarshal(body, &initResp)
	chID := initResp.Channel.ID
	if initResp.AccessToken == "" || chID == "" {
		t.Fatalf("missing token or channel in setup/init response: %s", string(body))
	}

	roleTag, err := rawSQLite.CreateRoleTag(ctx, store.RoleTagRecord{
		ID:          protocol.NewID("rol_"),
		ChannelID:   chID,
		Name:        "Eng",
		ColorHex:    "#6366f1",
		Permissions: protocol.RolePermissions{},
		SortOrder:   1,
		CreatedAt:   nowMs,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Swap in wrapped non-SQLite/non-PG store after setup/init so POST /api/v1/admin/members
	// exercises the generic rollback path (no DB() or Pool() shortcut).
	srv.store = wrapped
	srv.authMW.store = wrapped
	srv.permSvc = perm.NewService(wrapped, wrapped, wrapped, gate, srv.clock)

	// Sanity check: wrapped store must NOT take the SQLite or PG shortcut paths
	if srv.sqlDB() != nil || srv.pgPool() != nil {
		t.Fatal("expected nonSQLiteRollbackTestStore to hit generic non-SQLite/non-PG path")
	}

	// Case A: JoinChannelWithQuotaCheck fails -> newly created user MUST be rolled back (zero orphan)
	wrapped.failJoin = true
	wrapped.failAssignRoles = false
	code, body = postJSON("/api/v1/admin/members", initResp.AccessToken, map[string]any{
		"handle":       "orphan_join_fail",
		"email":        "orphan_join_fail@example.com",
		"password":     "MemberPass#2026",
		"display_name": "Join Fail",
		"base_role":    "member",
	})
	if code == http.StatusCreated {
		t.Fatalf("expected failure when JoinChannelWithQuotaCheck fails, got 201: %s", string(body))
	}
	if _, err := wrapped.GetUserByIdentifier(ctx, "orphan_join_fail"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected orphan_join_fail user rolled back (ErrNotFound), got err=%v", err)
	}

	// Case B: AssignMemberRoleTags fails -> BOTH channel membership AND user MUST be rolled back
	wrapped.failJoin = false
	wrapped.failAssignRoles = true
	code, body = postJSON("/api/v1/admin/members", initResp.AccessToken, map[string]any{
		"handle":       "orphan_role_fail",
		"email":        "orphan_role_fail@example.com",
		"password":     "MemberPass#2026",
		"display_name": "Role Fail",
		"base_role":    "member",
		"role_tag_ids": []string{roleTag.ID},
	})
	if code == http.StatusCreated {
		t.Fatalf("expected failure when AssignMemberRoleTags fails, got 201: %s", string(body))
	}
	if _, err := wrapped.GetUserByIdentifier(ctx, "orphan_role_fail"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected orphan_role_fail user rolled back (ErrNotFound), got err=%v", err)
	}
	mems, err := wrapped.ListChannelMembers(ctx, chID)
	if err != nil {
		t.Fatal(err)
	}
	if len(mems) != 1 {
		t.Fatalf("expected only 1 channel member (rootadmin) after role-tag rollback, got %d", len(mems))
	}
}
