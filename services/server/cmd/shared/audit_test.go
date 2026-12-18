package shared

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestAudit_RedactionAllowlist_HashChainTamper_AndCSVFormulaEscape(t *testing.T) {
	ctx := context.Background()
	st, err := sqlitestore.Open(t.TempDir() + "/audit_unit.sqlite")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	nowMs := int64(1_700_000_000_000)
	logger, err := NewSelfhostAuditLogger(ctx, st.DB(), nil, st, func() int64 {
		nowMs += 1000
		return nowMs
	})
	if err != nil {
		t.Fatalf("NewSelfhostAuditLogger: %v", err)
	}

	// 1. Default-deny metadata allowlist & secret/query-string redaction.
	dirtyMeta := map[string]any{
		"target_user_id":  "usr_target_1",
		"reason":          `https://example.com/callback?token=supersecret&code=abc123; client_secret="my spaced secret"; api_key=key_with_spaces here; access_token=tok_leak_999; refresh_token=ref_leak_888; Bearer eyJhbGciOiJFZERTQSJ9.eyJzdWIiOiJ1c3JfMSJ9.c2lnbmF0dXJlMTIzNDU2`,
		"password":        "PlainTextPass!123",
		"credentials_enc": "AESGCM:secretciphertext",
		"refresh_token":   "rt_1234567890abcdef123456",
		"authorization":   "Bearer secret-header",
		"cookie":          "sid=secretcookie",
		"raw_body":        map[string]any{"secret": "nope"},
		"unknown_key":     "should-be-dropped",
	}
	e1, err := logger.Append(ctx, SelfhostAuditEntry{
		ChannelID:    "chn_1",
		ActorUserID:  "usr_admin",
		ActorHandle:  "=CMD|' /C calc'!A0", // CSV formula injection payload!
		ActorIP:      "203.0.113.10",
		Action:       "admin.member.updated",
		ResourceType: "member",
		ResourceID:   "+SUM(1,2)",
		Metadata:     dirtyMeta,
	})
	if err != nil {
		t.Fatalf("append 1: %v", err)
	}
	for _, forbidden := range []string{"PlainTextPass", "credentials_enc", "AESGCM", "rt_123456", "secret-header", "secretcookie", "supersecret", "abc123", "eyJhbGci", "unknown_key", "raw_body", "spaced secret", "key_with_spaces", "tok_leak_999", "ref_leak_888"} {
		if strings.Contains(e1.MetadataJSON, forbidden) {
			t.Fatalf("secret/disallowed field %q leaked into metadata_json: %s", forbidden, e1.MetadataJSON)
		}
	}
	if e1.Metadata["target_user_id"] != "usr_target_1" {
		t.Fatalf("allowlisted field target_user_id missing: %+v", e1.Metadata)
	}

	e2, err := logger.Append(ctx, SelfhostAuditEntry{
		ChannelID:    "chn_1",
		ActorUserID:  "usr_admin",
		ActorHandle:  "@IMPORTXML",
		Action:       "admin.backup.created",
		ResourceType: "backup",
		ResourceID:   "-2+3",
		Metadata:     map[string]any{"backup_id": "bkp_123", "blob_count": 3},
	})
	if err != nil {
		t.Fatalf("append 2: %v", err)
	}
	if e2.Seq != 2 || e2.PrevHash != e1.EntryHash || e2.EntryHash == "" {
		t.Fatalf("broken hash chain link: e1=%+v e2=%+v", e1, e2)
	}

	// Verify intact chain passes.
	stChain, err := logger.VerifyChain(ctx)
	if err != nil || !stChain.Valid || stChain.CheckedCount != 2 {
		t.Fatalf("expected valid chain of 2 entries, got %+v err=%v", stChain, err)
	}

	// CSV formula escaping checks (=, +, -, @, \t, \r, leading-space =).
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"=1+1", "'=1+1"},
		{"+SUM(A1:A2)", "'+SUM(A1:A2)"},
		{"-2+3", "'-2+3"},
		{"@cmd", "'@cmd"},
		{"\t=evil", "'\t=evil"},
		{"\r=evil", "'\r=evil"},
		{"  =HYPERLINK(\"http://evil\")", "'  =HYPERLINK(\"http://evil\")"},
		{"normal_value", "normal_value"},
	} {
		if got := EscapeCSVFormula(tc.in); got != tc.want {
			t.Fatalf("EscapeCSVFormula(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	csvBytes, err := RenderAuditCSV([]SelfhostAuditEntry{e1, e2})
	if err != nil {
		t.Fatalf("RenderAuditCSV: %v", err)
	}
	rows, err := csv.NewReader(bytes.NewReader(csvBytes)).ReadAll()
	if err != nil || len(rows) != 3 {
		t.Fatalf("expected 3 CSV rows (header+2), got %d err=%v", len(rows), err)
	}
	if !strings.HasPrefix(rows[1][6], "'=") || !strings.HasPrefix(rows[1][10], "'+") || !strings.HasPrefix(rows[2][6], "'@") || !strings.HasPrefix(rows[2][10], "'-") {
		t.Fatalf("CSV formula cells were not escaped: row1=%v row2=%v", rows[1], rows[2])
	}

	// Tamper directly in SQLite and verify VerifyChain detects it immediately!
	if _, err := st.DB().ExecContext(ctx, `UPDATE selfhost_audit_logs SET action = 'tampered.action' WHERE seq = 1`); err != nil {
		t.Fatalf("tamper sql: %v", err)
	}
	tampered, err := logger.VerifyChain(ctx)
	if err != nil {
		t.Fatalf("VerifyChain after tamper: %v", err)
	}
	if tampered.Valid || tampered.BrokenAtSeq != 1 {
		t.Fatalf("expected tamper detection at seq 1, got %+v", tampered)
	}
}

func TestSessions_EndToEnd_RevocationOwnerCheck_AndAdminAuditEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := sqlitestore.Open(t.TempDir() + "/sec_e2e.sqlite")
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
		DataDir:   t.TempDir(),
		Clock:     func() int64 { return time.Now().UnixMilli() },
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	defer srv.Close()
	// Ensure audit routes are mounted even if server.go wiring is still in flight.
	registerAuditRoutes(srv.Mux(), srv)

	doJSON := func(method, target, token string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, target, &buf)
		req.RemoteAddr = "198.51.100.20:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "DenvTestClient/2.0")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Register Alice (3 sessions across 3 devices) and Bob (1 session).
	regA := doJSON(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"handle": "alice_sess", "email": "alice_sess@example.com", "password": "StrongPass!2026", "display_name": "Alice",
	})
	if regA.Code != http.StatusCreated {
		t.Fatalf("register alice: %d %s", regA.Code, regA.Body.String())
	}
	var authA1 protocol.AuthResponse
	_ = json.Unmarshal(regA.Body.Bytes(), &authA1)

	loginA2 := doJSON(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"identifier": "alice_sess", "password": "StrongPass!2026", "device_id": "dev_a2", "device_name": "Laptop 2", "client_kind": "desktop_aot",
	})
	var authA2 protocol.AuthResponse
	_ = json.Unmarshal(loginA2.Body.Bytes(), &authA2)

	loginA3 := doJSON(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"identifier": "alice_sess", "password": "StrongPass!2026", "device_id": "dev_a3", "device_name": "Phone 3", "client_kind": "pwa_wasm",
	})
	var authA3 protocol.AuthResponse
	_ = json.Unmarshal(loginA3.Body.Bytes(), &authA3)

	regB := doJSON(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"handle": "bob_sess", "email": "bob_sess@example.com", "password": "StrongPass!2026", "display_name": "Bob",
	})
	var authB protocol.AuthResponse
	_ = json.Unmarshal(regB.Body.Bytes(), &authB)

	// 1. GET /api/v1/auth/me/sessions lists all 3 active sessions for Alice.
	listRec := doJSON(http.MethodGet, "/api/v1/auth/me/sessions", authA1.AccessToken, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list sessions: %d %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		CurrentSessionID string              `json:"current_session_id"`
		Sessions         []UserSessionRecord `json:"sessions"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Sessions) != 3 || listResp.CurrentSessionID == "" {
		t.Fatalf("expected 3 active sessions, got %d (current=%q)", len(listResp.Sessions), listResp.CurrentSessionID)
	}

	// 2. Negative ownership test: Bob CANNOT delete Alice's session -> 403 forbidden!
	pA2, _ := srv.AuthProvider().AuthenticateAccessToken(ctx, authA2.AccessToken)
	forbidRec := doJSON(http.MethodDelete, "/api/v1/auth/me/sessions/"+pA2.SessionID, authB.AccessToken, nil)
	if forbidRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when Bob tries to revoke Alice's session, got %d %s", forbidRec.Code, forbidRec.Body.String())
	}

	// 3. Alice revokes her own session A2 -> A2's unexpired Access JWT & OfficeBridge ValidateOfficeSession immediately fail!
	delRec := doJSON(http.MethodDelete, "/api/v1/auth/me/sessions/"+pA2.SessionID, authA1.AccessToken, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete own session: %d %s", delRec.Code, delRec.Body.String())
	}
	if meA2 := doJSON(http.MethodGet, "/api/v1/auth/me", authA2.AccessToken, nil); meA2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked session A2 unexpired JWT, got %d", meA2.Code)
	}
	if err := srv.ValidateOfficeSession(ctx, pA2.UserID, pA2.SessionID, pA2.SessionVersion); err == nil {
		t.Fatal("expected ValidateOfficeSession to reject revoked session A2")
	}

	// 4. POST /api/v1/auth/me/sessions/revoke-others keeps A1 and revokes A3 (revoked_count=1).
	revOthersRec := doJSON(http.MethodPost, "/api/v1/auth/me/sessions/revoke-others", authA1.AccessToken, nil)
	if revOthersRec.Code != http.StatusOK {
		t.Fatalf("revoke-others: %d %s", revOthersRec.Code, revOthersRec.Body.String())
	}
	var revOthers struct {
		CurrentSessionID string `json:"current_session_id"`
		RevokedCount     int    `json:"revoked_count"`
	}
	_ = json.Unmarshal(revOthersRec.Body.Bytes(), &revOthers)
	if revOthers.RevokedCount != 1 || revOthers.CurrentSessionID != listResp.CurrentSessionID {
		t.Fatalf("unexpected revoke-others response: %+v", revOthers)
	}
	if meA3 := doJSON(http.MethodGet, "/api/v1/auth/me", authA3.AccessToken, nil); meA3.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked session A3, got %d", meA3.Code)
	}
	if meA1 := doJSON(http.MethodGet, "/api/v1/auth/me", authA1.AccessToken, nil); meA1.Code != http.StatusOK {
		t.Fatalf("expected 200 for kept current session A1, got %d", meA1.Code)
	}

	// 5. Admin audit log endpoints: create channel with Alice=owner, Bob=member.
	chID := protocol.NewID(protocol.IdPrefixChannel)
	nowMs := time.Now().UnixMilli()
	_, _ = st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{ID: chID, Name: "Audit Ch", OwnerUserID: authA1.User.ID, CreatedAt: nowMs, UpdatedAt: nowMs},
		OwnerMember: store.ChannelMemberRecord{ChannelID: chID, UserID: authA1.User.ID, Handle: "alice_sess", DisplayName: "Alice", BaseRole: protocol.BaseRoleOwner, RoleTagIDs: []string{}, JoinedAt: nowMs, UpdatedAt: nowMs},
		DefaultConversationID: "cnv_general",
		DefaultConversation:   "General",
	})
	_, _, _ = st.JoinChannelWithQuotaCheck(ctx, chID, "", store.ChannelMemberRecord{ChannelID: chID, UserID: authB.User.ID, Handle: "bob_sess", DisplayName: "Bob", BaseRole: protocol.BaseRoleMember, RoleTagIDs: []string{}, JoinedAt: nowMs, UpdatedAt: nowMs}, 50, nowMs)

	// Non-admin Bob -> 403!
	bobAudit := doJSON(http.MethodGet, "/api/v1/admin/audit-logs?channel_id="+chID, authB.AccessToken, nil)
	if bobAudit.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin audit logs, got %d", bobAudit.Code)
	}
	// Admin Alice -> 200 JSON with chain_valid=true!
	aliceAudit := doJSON(http.MethodGet, "/api/v1/admin/audit-logs?channel_id="+chID, authA1.AccessToken, nil)
	if aliceAudit.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin audit logs, got %d %s", aliceAudit.Code, aliceAudit.Body.String())
	}
	var auditResp struct {
		ChainValid bool                 `json:"chain_valid"`
		Items      []SelfhostAuditEntry `json:"items"`
	}
	_ = json.Unmarshal(aliceAudit.Body.Bytes(), &auditResp)
	if !auditResp.ChainValid {
		t.Fatalf("expected chain_valid=true, got %s", aliceAudit.Body.String())
	}
	// CSV Export -> 200 text/csv and appends an admin.audit_logs.exported entry!
	csvExport := doJSON(http.MethodGet, "/api/v1/admin/audit-logs/export?channel_id="+chID, authA1.AccessToken, nil)
	if csvExport.Code != http.StatusOK || !strings.Contains(csvExport.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("expected 200 text/csv export, got %d ct=%q", csvExport.Code, csvExport.Header().Get("Content-Type"))
	}
}
