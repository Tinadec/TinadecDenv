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

func startMockDenvServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/setup/status":
			_ = json.NewEncoder(w).Encode(sdk.SetupStatus{
				Initialized:    true,
				HostMode:       "official_cloud",
				WorkspaceName:  "Tinadec Official Cloud",
				AllowLocalAuth: true,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/login":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok_mygo_test",
				"refresh_token": "ref_mygo_test",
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
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/spaces":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []sdk.SpaceSummary{{ID: "spc_1", Name: "Tinadec Core"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "cnv_eng", "title": "工程协作群", "kind": "group", "last_preview_text": "MyGo 原生客户端已打通"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/conversations/cnv_eng/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "msg_1", "conversation_id": "cnv_eng", "sender_id": "usr_ada", "body_text": "欢迎来到 MyGo 原生客户端"},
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
					{"id": "wi_1", "title": "接入 MyGo 手机端底部 Tab", "status": protocol.WorkItemStatusInProgress, "priority": protocol.WorkItemPriorityHigh},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/work/items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "wi_2",
				"title":    "完成本地构建验证",
				"status":   protocol.WorkItemStatusTodo,
				"priority": protocol.WorkItemPriorityMedium,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		}
	}))
}

func TestMyGoClientDesktopAndMobileFlowsHeadless(t *testing.T) {
	srv := startMockDenvServer(t)
	defer srv.Close()

	m := NewAppModel(Options{
		ServerURL: srv.URL,
		StatePath: "memory",
		PostToUI:  func(fn func()) { fn() },
	})
	defer m.Close()

	tt := ui.NewTester(m.Render, 1280, 820)

	// 1. AuthGate renders presets & probes mock server
	probe := m.ProbeServerSync(context.Background(), srv.URL)
	if !probe.OK {
		t.Fatalf("expected ProbeServerSync OK, got %+v", probe)
	}

	// 2. Sign in and render Desktop 3-column Shell
	m.IdentInput.Set("ada")
	m.PasswordInput.Set("secret")
	if err := m.SignInSync(context.Background()); err != nil {
		t.Fatalf("SignInSync failed: %v", err)
	}
	if !m.Authenticated || len(m.Conversations) != 1 || len(m.Members) != 1 || len(m.WorkItems) != 1 {
		t.Fatalf("unexpected hydrated state: auth=%v convs=%d members=%d work=%d",
			m.Authenticated, len(m.Conversations), len(m.Members), len(m.WorkItems))
	}
	tt.Frame()

	// 3. Send a message & switch inline stage to Channel Agent Board
	m.ComposerInput.Set("实时消息发送成功")
	if err := m.SendMessageSync(context.Background()); err != nil {
		t.Fatalf("SendMessageSync failed: %v", err)
	}
	if len(m.Messages) != 2 {
		t.Fatalf("expected 2 messages after send, got %d", len(m.Messages))
	}

	m.StageMode = "board"
	m.QuickTaskInput.Set("完成本地构建验证")
	if err := m.CreateQuickTaskSync(context.Background()); err != nil {
		t.Fatalf("CreateQuickTaskSync failed: %v", err)
	}
	if len(m.WorkItems) != 2 {
		t.Fatalf("expected 2 work items after quick create, got %d", len(m.WorkItems))
	}
	tt.Frame()

	// 4. Switch to Mobile Bottom-Tab mode (420x820) and test all 4 tabs + chat drill-down
	m.ToggleMobilePreview()
	tt.Resize(420, 820)
	if !m.MobileMode {
		t.Fatal("expected MobileMode true")
	}
	for _, tab := range []string{"messages", "board", "contacts", "me"} {
		m.SelectMobileTab(tab)
		tt.Frame()
	}
	m.SelectConversation("cnv_eng")
	if !m.MobileInChat {
		t.Fatal("expected selecting conversation in mobile mode to enter full-screen chat")
	}
	tt.Frame()
}
