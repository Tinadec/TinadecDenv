package shared

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func TestMultiServerCORSPreviewEnrichedInviteAndCompanionNotice(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmpDir, "multiserver.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	nowMs := int64(1735689600000)
	signKey, err := auth.LoadOrCreateSigningKey(ctx, st, "auth_signing_key", "", nowMs)
	if err != nil {
		t.Fatalf("signing key: %v", err)
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519: %v", err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("gate: %v", err)
	}

	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1:8095",
		SigningKey:  signKey,
		DataDir:     tmpDir,
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	doReq := func(method, path, bearer string, headers map[string]string, body any) (*http.Response, []byte) {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp, out.Bytes()
	}

	// 1. CORS OPTIONS preflight & cross-origin headers
	remoteOrigin := "http://127.0.0.1:5174"
	resp, _ := doReq(http.MethodOptions, "/api/v1/channel/preview", "", map[string]string{
		"Origin":                         remoteOrigin,
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "Authorization, Content-Type, X-Denv-Channel-Id, Last-Event-ID",
	}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 on OPTIONS preflight, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != remoteOrigin {
		t.Fatalf("expected Access-Control-Allow-Origin=%q, got %q", remoteOrigin, got)
	}
	if !strings.Contains(resp.Header.Get("Vary"), "Origin") {
		t.Fatalf("expected Vary to contain Origin, got %q", resp.Header.Get("Vary"))
	}
	allowHeaders := resp.Header.Get("Access-Control-Allow-Headers")
	for _, hdr := range []string{"Authorization", "Content-Type", "X-Denv-Channel-Id", "Last-Event-ID"} {
		if !strings.Contains(allowHeaders, hdr) {
			t.Fatalf("expected Access-Control-Allow-Headers to include %q, got %q", hdr, allowHeaders)
		}
	}

	// Malformed origin MUST NOT be reflected
	respBad, _ := doReq(http.MethodGet, "/api/v1/channel/preview", "", map[string]string{
		"Origin": "javascript:alert(1)",
	}, nil)
	if got := respBad.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO for invalid origin, got %q", got)
	}

	// /ws/v1/office-bridge MUST NOT get permissive CORS headers (Codex P2-12 preserved)
	respOB, _ := doReq(http.MethodGet, "/ws/v1/office-bridge", "", map[string]string{
		"Origin": "https://evil.example",
	}, nil)
	if got := respOB.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected /ws/v1/office-bridge to skip CORS header, got %q", got)
	}

	// 2. Uninitialized GET /api/v1/channel/preview
	respPrev0, bodyPrev0 := doReq(http.MethodGet, "/api/v1/channel/preview", "", map[string]string{
		"Origin": remoteOrigin,
	}, nil)
	if respPrev0.StatusCode != http.StatusOK {
		t.Fatalf("uninitialized preview failed (%d): %s", respPrev0.StatusCode, string(bodyPrev0))
	}
	if respPrev0.Header.Get("Access-Control-Allow-Origin") != remoteOrigin {
		t.Fatalf("expected ACAO on GET /api/v1/channel/preview, got %q", respPrev0.Header.Get("Access-Control-Allow-Origin"))
	}
	var prev0 struct {
		HostMode    string `json:"host_mode"`
		Initialized bool   `json:"initialized"`
		MemberCount int    `json:"member_count"`
		ServerURL   string `json:"server_url"`
	}
	_ = json.Unmarshal(bodyPrev0, &prev0)
	if prev0.HostMode != "selfhost" || prev0.Initialized || prev0.MemberCount != 0 || prev0.ServerURL == "" {
		t.Fatalf("unexpected uninitialized channel preview: %+v (%s)", prev0, string(bodyPrev0))
	}

	// 3. Initialize selfhost server via POST /api/v1/setup/init
	respInit, bodyInit := doReq(http.MethodPost, "/api/v1/setup/init", "", nil, map[string]any{
		"workspace_name":      "Server Beta Engineering",
		"description":         "Dedicated selfhost engineering channel",
		"admin_handle":        "beta_admin",
		"admin_email":         "beta_admin@example.com",
		"password":            "BetaPass#2026",
		"display_name":        "Beta Owner",
		"registration_policy": "open",
	})
	if respInit.StatusCode != http.StatusCreated {
		t.Fatalf("setup/init failed (%d): %s", respInit.StatusCode, string(bodyInit))
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
		Channel     struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	_ = json.Unmarshal(bodyInit, &initResp)
	chID := initResp.Channel.ID
	tok := initResp.AccessToken

	// 4. Verify initialized GET /api/v1/channel/preview & enriched GET /api/v1/setup/status
	respPrev, bodyPrev := doReq(http.MethodGet, "/api/v1/channel/preview", "", map[string]string{
		"Origin": remoteOrigin,
	}, nil)
	if respPrev.StatusCode != http.StatusOK {
		t.Fatalf("initialized preview failed (%d): %s", respPrev.StatusCode, string(bodyPrev))
	}
	var prev struct {
		HostMode           string `json:"host_mode"`
		Initialized        bool   `json:"initialized"`
		ChannelID          string `json:"channel_id"`
		ChannelName        string `json:"channel_name"`
		Description        string `json:"description"`
		MemberCount        int    `json:"member_count"`
		RegistrationPolicy string `json:"registration_policy"`
		RequireApproval    bool   `json:"require_approval"`
		SpaceID            string `json:"space_id"`
		ServerURL          string `json:"server_url"`
	}
	_ = json.Unmarshal(bodyPrev, &prev)
	if !prev.Initialized || prev.HostMode != "selfhost" || prev.ChannelID != chID ||
		prev.ChannelName != "Server Beta Engineering" || prev.Description != "Dedicated selfhost engineering channel" ||
		prev.MemberCount != 1 || prev.RegistrationPolicy != "open" || prev.RequireApproval || prev.SpaceID != chID ||
		!strings.HasPrefix(prev.ServerURL, "http://") {
		t.Fatalf("unexpected initialized preview: %+v (%s)", prev, string(bodyPrev))
	}

	respStatus, bodyStatus := doReq(http.MethodGet, "/api/v1/setup/status", "", nil, nil)
	if respStatus.StatusCode != http.StatusOK {
		t.Fatalf("setup/status failed (%d): %s", respStatus.StatusCode, string(bodyStatus))
	}
	var setupSt struct {
		HostMode           string `json:"host_mode"`
		ChannelID          string `json:"channel_id"`
		ChannelName        string `json:"channel_name"`
		Description        string `json:"description"`
		MemberCount        int    `json:"member_count"`
		RegistrationPolicy string `json:"registration_policy"`
	}
	_ = json.Unmarshal(bodyStatus, &setupSt)
	if setupSt.HostMode != "selfhost" || setupSt.ChannelID != chID || setupSt.ChannelName != "Server Beta Engineering" ||
		setupSt.Description != "Dedicated selfhost engineering channel" || setupSt.MemberCount != 1 || setupSt.RegistrationPolicy != "open" {
		t.Fatalf("unexpected enriched setup/status: %+v (%s)", setupSt, string(bodyStatus))
	}

	// 5. Enriched GET /api/v1/invites/preview/{code}
	respInv, bodyInv := doReq(http.MethodPost, "/api/v1/invites", tok, nil, map[string]any{
		"default_role":     "member",
		"require_approval": true,
	})
	if respInv.StatusCode != http.StatusCreated {
		t.Fatalf("create invite failed (%d): %s", respInv.StatusCode, string(bodyInv))
	}
	var invCreated struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(bodyInv, &invCreated)

	respInvPrev, bodyInvPrev := doReq(http.MethodGet, "/api/v1/invites/preview/"+invCreated.Code, "", map[string]string{
		"Origin": remoteOrigin,
	}, nil)
	if respInvPrev.StatusCode != http.StatusOK {
		t.Fatalf("invite preview failed (%d): %s", respInvPrev.StatusCode, string(bodyInvPrev))
	}
	var invPrev struct {
		Valid              bool   `json:"valid"`
		HostMode           string `json:"host_mode"`
		ChannelID          string `json:"channel_id"`
		ChannelName        string `json:"channel_name"`
		Description        string `json:"description"`
		MemberCount        int    `json:"member_count"`
		InviterName        string `json:"inviter_name"`
		InviterHandle      string `json:"inviter_handle"`
		RegistrationPolicy string `json:"registration_policy"`
		RequireApproval    bool   `json:"require_approval"`
		SpaceID            string `json:"space_id"`
		ServerURL          string `json:"server_url"`
	}
	_ = json.Unmarshal(bodyInvPrev, &invPrev)
	if !invPrev.Valid || invPrev.HostMode != "selfhost" || invPrev.ChannelID != chID ||
		invPrev.ChannelName != "Server Beta Engineering" || invPrev.Description != "Dedicated selfhost engineering channel" ||
		invPrev.MemberCount != 1 || invPrev.InviterName != "Beta Owner" || invPrev.InviterHandle != "beta_admin" ||
		invPrev.RegistrationPolicy != "open" || !invPrev.RequireApproval || invPrev.SpaceID != chID || invPrev.ServerURL == "" {
		t.Fatalf("unexpected enriched invite preview: %+v (%s)", invPrev, string(bodyInvPrev))
	}

	// 6. POST /api/v1/conversations/{id}/members adding an AI companion with emit_notice: true
	respConvs, bodyConvs := doReq(http.MethodGet, "/api/v1/conversations", tok, nil, nil)
	if respConvs.StatusCode != http.StatusOK {
		t.Fatalf("list conversations failed (%d): %s", respConvs.StatusCode, string(bodyConvs))
	}
	var convList struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	_ = json.Unmarshal(bodyConvs, &convList)
	if len(convList.Items) == 0 {
		t.Fatalf("expected default General conversation, got %s", string(bodyConvs))
	}
	convID := convList.Items[0].ID
	SeedConversationCompanions(t, st.DB(), chID, "cmp_qa_bot")

	respAdd, bodyAdd := doReq(http.MethodPost, "/api/v1/conversations/"+convID+"/members", tok, nil, map[string]any{
		"companion_ids": []string{"cmp_qa_bot"},
		"emit_notice":   true,
	})
	if respAdd.StatusCode != http.StatusOK {
		t.Fatalf("add companion failed (%d): %s", respAdd.StatusCode, string(bodyAdd))
	}
	var addResp struct {
		Added         int                           `json:"added"`
		Members       []ConversationMemberDetailDTO `json:"members"`
		NoticeMessage *protocol.MessageDto          `json:"notice_message"`
	}
	if err := json.Unmarshal(bodyAdd, &addResp); err != nil {
		t.Fatalf("unmarshal add companion response: %v", err)
	}
	if addResp.Added != 1 || addResp.NoticeMessage == nil {
		t.Fatalf("expected added=1 and notice_message emitted, got %s", string(bodyAdd))
	}
	if addResp.NoticeMessage.Kind != protocol.MessageKindSystem || addResp.NoticeMessage.SenderKind != protocol.MessageSenderKindSystem {
		t.Fatalf("expected system notice message, got kind=%s sender_kind=%s", addResp.NoticeMessage.Kind, addResp.NoticeMessage.SenderKind)
	}
	if !strings.Contains(addResp.NoticeMessage.BodyText, "@cmp_qa_bot") {
		t.Fatalf("expected notice body to mention @cmp_qa_bot, got %q", addResp.NoticeMessage.BodyText)
	}
	foundComp := false
	for _, m := range addResp.Members {
		if m.MemberKind == "companion" && m.MemberID == "cmp_qa_bot" {
			foundComp = true
		}
	}
	if !foundComp {
		t.Fatalf("expected cmp_qa_bot in returned members, got %+v", addResp.Members)
	}

	// Verify system notice persisted in conversation message stream
	respMsgs, bodyMsgs := doReq(http.MethodGet, "/api/v1/conversations/"+convID+"/messages", tok, nil, nil)
	if respMsgs.StatusCode != http.StatusOK || !strings.Contains(string(bodyMsgs), addResp.NoticeMessage.ID) || !strings.Contains(string(bodyMsgs), `"conversation_members_added"`) {
		t.Fatalf("expected persisted system notice in messages (%d): %s", respMsgs.StatusCode, string(bodyMsgs))
	}

	// Re-adding same companion is idempotent (added=0, no duplicate notice_message)
	respAdd2, bodyAdd2 := doReq(http.MethodPost, "/api/v1/conversations/"+convID+"/members", tok, nil, map[string]any{
		"companion_ids": []string{"cmp_qa_bot"},
		"emit_notice":   true,
	})
	if respAdd2.StatusCode != http.StatusOK {
		t.Fatalf("duplicate add companion failed (%d): %s", respAdd2.StatusCode, string(bodyAdd2))
	}
	var addResp2 struct {
		Added         int                  `json:"added"`
		NoticeMessage *protocol.MessageDto `json:"notice_message"`
	}
	_ = json.Unmarshal(bodyAdd2, &addResp2)
	if addResp2.Added != 0 || addResp2.NoticeMessage != nil {
		t.Fatalf("expected added=0 and nil notice_message on duplicate add, got %s", string(bodyAdd2))
	}
}
