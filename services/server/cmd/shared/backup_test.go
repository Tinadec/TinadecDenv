package shared

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestAdminBackupHandlers_AuthTraversalAndAudit(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(dataDir, "denv.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	srv, err := BuildServer(ctx, ServerConfig{
		Mode:      protocol.HostModeOfficialCloud,
		Store:     st,
		IssuerURL: "https://official.tinadec.dev",
		DataDir:   dataDir,
		Clock:     func() int64 { return time.Now().UnixMilli() },
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	defer srv.Close()
	registerAuditRoutes(srv.Mux(), srv)
	registerAdminBackupRoutes(srv.Mux(), srv)

	adminReg, err := srv.AuthProvider().Register(ctx, protocol.RegisterRequest{
		Handle: "bkp_admin", Email: "bkp_admin@example.com", Password: "StrongPass!2026", DisplayName: "Admin",
	})
	if err != nil {
		t.Fatalf("register admin: %v", err)
	}
	memberReg, err := srv.AuthProvider().Register(ctx, protocol.RegisterRequest{
		Handle: "bkp_member", Email: "bkp_member@example.com", Password: "StrongPass!2026", DisplayName: "Member",
	})
	if err != nil {
		t.Fatalf("register member: %v", err)
	}

	chID := protocol.NewID(protocol.IdPrefixChannel)
	nowMs := time.Now().UnixMilli()
	_, _ = st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{ID: chID, Name: "Backup Ch", OwnerUserID: adminReg.User.ID, CreatedAt: nowMs, UpdatedAt: nowMs},
		OwnerMember: store.ChannelMemberRecord{ChannelID: chID, UserID: adminReg.User.ID, Handle: "bkp_admin", DisplayName: "Admin", BaseRole: protocol.BaseRoleOwner, RoleTagIDs: []string{}, JoinedAt: nowMs, UpdatedAt: nowMs},
		DefaultConversationID: "cnv_general",
		DefaultConversation:   "General",
	})
	_, _, _ = st.JoinChannelWithQuotaCheck(ctx, chID, "", store.ChannelMemberRecord{ChannelID: chID, UserID: memberReg.User.ID, Handle: "bkp_member", DisplayName: "Member", BaseRole: protocol.BaseRoleMember, RoleTagIDs: []string{}, JoinedAt: nowMs, UpdatedAt: nowMs}, 50, nowMs)

	call := func(method, target, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		req.RemoteAddr = "198.51.100.30:4444"
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Non-admin member cannot list or run backups (403).
	if rec := call(http.MethodPost, "/api/v1/admin/backups/run?channel_id="+chID, memberReg.AccessToken); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for member backup run, got %d", rec.Code)
	}

	// 2. Admin triggers hot backup -> 201 + valid archive!
	runRec := call(http.MethodPost, "/api/v1/admin/backups/run?channel_id="+chID, adminReg.AccessToken)
	if runRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on backup run, got %d %s", runRec.Code, runRec.Body.String())
	}
	var runResp struct {
		Backup   store.BackupSummary  `json:"backup"`
		Manifest store.BackupManifest `json:"manifest"`
	}
	if err := json.Unmarshal(runRec.Body.Bytes(), &runResp); err != nil || runResp.Backup.Name == "" {
		t.Fatalf("invalid run response: %s", runRec.Body.String())
	}

	// 3. List backups returns our new backup.
	listRec := call(http.MethodGet, "/api/v1/admin/backups?channel_id="+chID, adminReg.AccessToken)
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on list backups, got %d", listRec.Code)
	}
	var listResp struct {
		Backups []store.BackupSummary `json:"backups"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Backups) != 1 || listResp.Backups[0].Name != runResp.Backup.Name {
		t.Fatalf("unexpected listed backups: %+v", listResp.Backups)
	}

	// 4. Negative: path traversal / invalid backup filenames MUST be rejected (400 from filename regex or 403 from PathTraversalGuard)!
	for _, badName := range []string{"invalid.tar.gz", "denv-backup-evil.tar.gz"} {
		rec := call(http.MethodGet, "/api/v1/admin/backups/"+badName+"/download?channel_id="+chID, adminReg.AccessToken)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid backup name %q, got %d", badName, rec.Code)
		}
	}
	if rec := call(http.MethodGet, "/api/v1/admin/backups/..%2Fdenv.sqlite/download?channel_id="+chID, adminReg.AccessToken); rec.Code != http.StatusBadRequest && rec.Code != http.StatusForbidden {
		t.Fatalf("expected 400 or 403 for traversal backup name, got %d", rec.Code)
	}

	// 5. Positive download returns valid gzipped backup archive and writes audit log entry!
	dlRec := call(http.MethodGet, "/api/v1/admin/backups/"+runResp.Backup.Name+"/download?channel_id="+chID, adminReg.AccessToken)
	if dlRec.Code != http.StatusOK || dlRec.Header().Get("Content-Type") != "application/gzip" {
		t.Fatalf("expected 200 application/gzip download, got %d ct=%q", dlRec.Code, dlRec.Header().Get("Content-Type"))
	}
	dlFile := filepath.Join(t.TempDir(), runResp.Backup.Name)
	if err := os.WriteFile(dlFile, bytes.Clone(dlRec.Body.Bytes()), 0o600); err != nil {
		t.Fatalf("write downloaded archive: %v", err)
	}
	if _, err := store.VerifyBackupArchive(dlFile); err != nil {
		t.Fatalf("downloaded backup archive failed verification: %v", err)
	}

	// Verify both admin.backup.created and admin.backup.downloaded were appended to hash-chained audit log!
	entries, _, err := srv.auditLogger().Query(ctx, SelfhostAuditFilter{ChannelID: chID, Limit: 20})
	if err != nil {
		t.Fatalf("query audit: %v", err)
	}
	seenActions := map[string]bool{}
	for _, e := range entries {
		seenActions[e.Action] = true
	}
	if !seenActions["admin.backup.created"] || !seenActions["admin.backup.downloaded"] {
		t.Fatalf("expected backup audit entries, got %+v", seenActions)
	}
}
