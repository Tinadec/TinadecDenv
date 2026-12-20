package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func startMockOfficialAndSelfHost(t *testing.T) (officialSrv *httptest.Server, selfHostSrv *httptest.Server) {
	t.Helper()

	officialSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/official/handoff/exchange":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "off_jwt_mygo",
				"refresh_token": "off_ref_mygo",
				"user": map[string]any{
					"id":           "usr_ada",
					"handle":       "ada",
					"display_name": "Ada Lovelace",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/auth/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user": map[string]any{
					"id":           "usr_ada",
					"handle":       "ada",
					"display_name": "Ada Lovelace",
				},
				"channel_id": "chn_official_1",
				"base_role":  "owner",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/official/my-channels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"channels": []sdk.OfficialChannelSummary{
					{ID: "chn_official_1", Name: "Tinadec Cloud HQ", HostMode: "official"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/official/handoff/create":
			_ = json.NewEncoder(w).Encode(sdk.OfficialHandoffCreateResponse{
				Code:   "ohc_selfhost_ticket",
				Intent: "channel_login",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "cnv_eng", "title": "官方云协作群", "kind": "group", "last_preview_text": "欢迎使用 MyGo 原生客户端"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/conversations/cnv_eng/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "msg_1", "conversation_id": "cnv_eng", "sender_id": "usr_ada", "body_text": "你好 TinadecDenv"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/conversations/cnv_eng/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": map[string]any{
					"id":              "msg_2",
					"conversation_id": "cnv_eng",
					"sender_id":       "usr_ada",
					"body_text":       "实时消息发送成功",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/directory/members":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []sdk.DirectoryMember{
					{UserID: "usr_ada", Handle: "ada", DisplayName: "Ada Lovelace", Online: true},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/agents":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "agt_coder", "handle": "codex", "display_name": "Codex Partner", "state": "online"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/work/views":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "wi_1", "title": "无边框自绘标题栏与 GitHub 登录", "status": protocol.WorkItemStatusInProgress, "priority": protocol.WorkItemPriorityHigh},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/work/items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "wi_2",
				"title":    "接入自部署频道",
				"status":   protocol.WorkItemStatusTodo,
				"priority": protocol.WorkItemPriorityMedium,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		}
	}))

	selfHostSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/setup/status":
			_ = json.NewEncoder(w).Encode(sdk.SetupStatus{
				Initialized: true,
				HostMode:    "selfhost",
				ChannelID:   "chn_sh_team",
				ChannelName: "团队自部署工作区",
				SpaceID:     "spc_sh_1",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/official/exchange":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "sh_jwt_ok",
				"refresh_token": "sh_ref_ok",
				"channel": map[string]any{
					"id":   "chn_sh_team",
					"name": "团队自部署工作区",
				},
				"space_id": "spc_sh_1",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "cnv_sh_1", "title": "自部署核心研发群", "kind": "group"},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		}
	}))

	return officialSrv, selfHostSrv
}

func TestOfficialGitHubOnlyLandingFramelessWindowAndSelfHostHandoff(t *testing.T) {
	officialSrv, selfHostSrv := startMockOfficialAndSelfHost(t)
	defer officialSrv.Close()
	defer selfHostSrv.Close()

	minimized := false
	maximized := false
	closed := false

	m := NewAppModel(Options{
		OfficialURL: officialSrv.URL,
		StatePath:   "memory",
		PostToUI:    func(fn func()) { fn() },
		Window: &WindowControls{
			Minimize:    func() { minimized = true },
			ToggleMax:   func() { maximized = !maximized },
			IsMaximized: func() bool { return maximized },
			Close:       func() { closed = true },
		},
	})
	defer m.Close()

	// 1. Pre-login renders Brand Landing with GitHub-only auth + frameless custom titlebar
	tt := ui.NewTester(m.Render, 1280, 820)
	tt.Frame()
	if m.Authenticated {
		t.Fatal("expected unauthenticated initial state")
	}

	// Verify window control hooks are wired
	m.windowControls.Minimize()
	m.windowControls.ToggleMax()
	if !minimized || !maximized || closed {
		t.Fatalf("unexpected window controls state: min=%v max=%v close=%v", minimized, maximized, closed)
	}

	// 2. Complete Official GitHub desktop_login code exchange
	if err := m.CompleteOfficialGitHubCodeSync(context.Background(), "ohc_test_code"); err != nil {
		t.Fatalf("CompleteOfficialGitHubCodeSync failed: %v", err)
	}
	if !m.Authenticated || len(m.OfficialChannels) != 1 || len(m.Conversations) != 1 {
		t.Fatalf("unexpected post-GitHub state: auth=%v offCh=%d convs=%d",
			m.Authenticated, len(m.OfficialChannels), len(m.Conversations))
	}
	tt.Frame()

	// 3. Inline Agent Task Board & Contacts
	m.StageMode = "board"
	m.QuickTaskInput.Set("接入自部署频道")
	if err := m.CreateQuickTaskSync(context.Background()); err != nil {
		t.Fatalf("CreateQuickTaskSync failed: %v", err)
	}
	if len(m.WorkItems) != 2 {
		t.Fatalf("expected 2 work items, got %d", len(m.WorkItems))
	}
	tt.Frame()

	// 4. Join Self-Hosted instance STRICTLY via Official Hub Handoff
	m.ShellState.SelectSection("channels")
	tt.Frame()
	m.JoinSelfHostURL.Set(selfHostSrv.URL)
	if err := m.JoinSelfHostViaOfficialSync(context.Background()); err != nil {
		t.Fatalf("JoinSelfHostViaOfficialSync failed: %v", err)
	}
	if m.ActiveChannelName() != "团队自部署工作区" || m.ActiveChannelBadge() != "官方授权自部署" {
		t.Fatalf("expected active selfhost channel, got name=%q badge=%q",
			m.ActiveChannelName(), m.ActiveChannelBadge())
	}
	if len(m.Conversations) != 1 || m.Conversations[0].ID != "cnv_sh_1" {
		t.Fatalf("expected selfhost conversations loaded, got %+v", m.Conversations)
	}
	tt.Frame()

	// 5. Switch to Mobile Bottom-Tab mode (420x820) and cycle all 4 tabs + chat drill-down
	m.ToggleMobilePreview()
	tt.Resize(420, 820)
	for _, tab := range []string{"messages", "board", "contacts", "me"} {
		m.SelectMobileTab(tab)
		tt.Frame()
	}
	m.SelectConversation("cnv_sh_1")
	if !m.MobileInChat {
		t.Fatal("expected mobile full-screen chat entry")
	}
	tt.Frame()
}
