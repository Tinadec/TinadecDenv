package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
	"tinadec.dev/denv/go-sdk/testutil"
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
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/channel":
			av := "/api/v1/media/avatars/abcdef0123456789"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"channel": map[string]any{
					"id":         "chn_official_1",
					"name":       "Tinadec Cloud HQ",
					"avatar_url": av,
				},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/channel":
			var req protocol.ChannelPatchRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			name := "Tinadec Cloud HQ"
			if req.Name != nil {
				name = *req.Name
			}
			av := ""
			if req.AvatarURL != nil {
				av = *req.AvatarURL
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"channel": map[string]any{
					"id":         "chn_official_1",
					"name":       name,
					"avatar_url": av,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "cnv_eng", "title": "官方云协作群", "kind": "group", "last_seq": 1, "read_seq": 0, "last_preview_text": "欢迎使用 MyGo 原生客户端"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/conversations":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    "cnv_new_grp",
				"title": req["title"],
				"kind":  "group",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/conversations/cnv_eng/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "msg_1", "conversation_id": "cnv_eng", "seq": 1, "sender_id": "usr_ada", "body_text": "你好 TinadecDenv"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/conversations/cnv_eng/messages":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":              "msg_2",
				"conversation_id": "cnv_eng",
				"seq":             2,
				"sender_id":       "usr_ada",
				"reply_to_id":     req["reply_to_id"],
				"body_text":       req["body_text"],
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/conversations/cnv_eng/messages/msg_2":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":              "msg_2",
				"conversation_id": "cnv_eng",
				"seq":             2,
				"sender_id":       "usr_ada",
				"body_text":       req["body_text"],
				"payload_json":    map[string]any{"edited_at": 1700000001},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/messages/msg_2/reactions":
			_ = json.NewEncoder(w).Encode(protocol.ReactionToggleDto{
				MessageID: "msg_2", UserID: "usr_ada", Emoji: "👍", Added: true, Counts: map[string]int32{"👍": 1},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/messages/msg_2/pin":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":              "msg_2",
				"conversation_id": "cnv_eng",
				"seq":             2,
				"sender_id":       "usr_ada",
				"body_text":       "已编辑消息",
				"payload_json":    map[string]any{"pinned": true, "reactions": map[string]any{"👍": []string{"usr_ada"}}},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/conversations/cnv_eng/messages/msg_2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":              "msg_2",
				"conversation_id": "cnv_eng",
				"seq":             2,
				"sender_id":       "usr_ada",
				"body_text":       "",
				"payload_json":    map[string]any{"recalled": true},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/conversations/cnv_eng":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         "cnv_eng",
				"channel_id": "chn_official_1",
				"title":      req["title"],
				"kind":       "group",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/conversations/cnv_eng/threads/msg_1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"root_message": map[string]any{"id": "msg_1", "conversation_id": "cnv_eng", "seq": 1, "sender_id": "usr_ada", "body_text": "你好 TinadecDenv"},
				"replies":      []any{},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/inbox":
			_ = json.NewEncoder(w).Encode(sdk.InboxResponse{
				UnreadCount: 1,
				Items: []sdk.InboxItem{
					{ItemID: "inb_1", Category: "mentions", ConversationID: "cnv_eng", Title: "@Ada 提及了你", Preview: "检查看板"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/inbox/read":
			_ = json.NewEncoder(w).Encode(map[string]any{"marked_count": 1, "unread_count": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"messages": []map[string]any{
					{"id": "msg_1", "conversation_id": "cnv_eng", "seq": 1, "sender_id": "usr_ada", "body_text": "你好 TinadecDenv"},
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
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/work/views/query":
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

func TestLandingCardsReflowAndScroll(t *testing.T) {
	m := NewAppModel(Options{StatePath: "memory", CacheDir: testutil.CacheDir(t)})
	defer m.Close()
	screen := ui.NewTester(m.Render, 1280, 820)
	defer screen.Close()
	screen.Frame()
	check := func(width, height float32, stacked bool) {
		t.Helper()
		screen.Resize(width, height)
		screen.Advance(time.Second)
		bounds := func(text string) ui.Rect {
			t.Helper()
			r, ok := screen.Find(text)
			if !ok || r.W <= 0 || r.H <= 0 || r.X < 0 || r.X+r.W > width+1 {
				t.Fatalf("%q at %.0fx%.0f: invalid bounds %+v", text, width, height, r)
			}
			return r
		}
		var last ui.Rect
		for i, card := range landingCards {
			title, body := bounds(card.title), bounds(card.description)
			if title.Y+title.H > body.Y || (i > 0 && stacked && last.Y+last.H >= title.Y) ||
				(i > 0 && !stacked && last.X+last.W >= title.X) {
				t.Fatalf("overlapping cards at %.0fx%.0f: previous=%+v title=%+v body=%+v", width, height, last, title, body)
			}
			last = body
		}
		center := ui.Point{X: width / 2, Y: height / 2}
		screen.Scroll(center, 0, 2000)
		screen.Advance(time.Second)
		tail := bounds(landingCards[len(landingCards)-1].description)
		if tail.Y < 0 || tail.Y+tail.H > height {
			t.Fatalf("last feature unreachable at %.0fx%.0f: %+v", width, height, tail)
		}
		screen.Scroll(center, 0, -2000)
		screen.Advance(time.Second)
		login := bounds("使用 GitHub 登录 Tinadec")
		if login.Y < 0 || login.Y+login.H > height {
			t.Fatalf("login unreachable at %.0fx%.0f: %+v", width, height, login)
		}
	}
	check(1280, 820, false)
	check(759, 560, true)
	check(360, 560, true)
	check(320, 640, true)
	check(760, 560, false)
	m.ToggleMobilePreview()
	check(420, 820, true)
	check(1280, 820, true)
	m.ToggleMobilePreview()
	check(1280, 820, false)
}

func TestOfficialGitHubOnlyLandingFramelessWindowAndSelfHostHandoff(t *testing.T) {
	officialSrv, selfHostSrv := startMockOfficialAndSelfHost(t)
	defer officialSrv.Close()
	defer selfHostSrv.Close()

	minimized := false
	maximized := false
	closed := false

	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	post, calls := testUIQueue(ctx)
	run := func(action func(context.Context) error) error {
		done := make(chan error, 1)
		go func() { done <- action(ctx) }()
		for {
			select {
			case fn := <-calls:
				fn()
			case err := <-done:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	m := NewAppModel(Options{
		OfficialURL: officialSrv.URL,
		StatePath:   "memory",
		PostToUI:    post,
		CacheDir:    testutil.CacheDir(t),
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
	defer tt.Close()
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
	if err := run(func(ctx context.Context) error { return m.CompleteOfficialGitHubCodeSync(ctx, "ohc_test_code") }); err != nil {
		t.Fatalf("CompleteOfficialGitHubCodeSync failed: %v", err)
	}
	if !m.Authenticated || len(m.OfficialChannels) != 1 || len(m.Conversations) != 1 {
		t.Fatalf("unexpected post-GitHub state: auth=%v offCh=%d convs=%d",
			m.Authenticated, len(m.OfficialChannels), len(m.Conversations))
	}
	if m.ActiveChannelAvatarURL() != "/api/v1/media/avatars/abcdef0123456789" {
		t.Fatalf("expected channel avatar synced, got %q", m.ActiveChannelAvatarURL())
	}
	tt.Frame()

	// 2b. Full IM pipeline: Quote Reply -> Edit -> Reaction -> Pin -> Search -> Recall -> Channel Icon Patch
	m.BeginReply(m.Messages[0])
	m.ComposerInput.Set("引用回复测试消息")
	if err := run(m.SendMessageSync); err != nil {
		t.Fatalf("SendMessageSync failed: %v", err)
	}
	if len(m.Messages) != 2 || m.Messages[1].ID != "msg_2" || m.Messages[1].ReplyToID == nil {
		t.Fatalf("expected msg_2 with reply_to_id, got %+v", m.Messages)
	}
	tt.Frame()

	m.BeginEdit(m.Messages[1])
	m.ComposerInput.Set("已编辑消息")
	if err := run(m.SendMessageSync); err != nil {
		t.Fatalf("EditMessage via SendMessageSync failed: %v", err)
	}
	if m.Messages[1].BodyText != "已编辑消息" {
		t.Fatalf("expected edited text, got %q", m.Messages[1].BodyText)
	}
	if err := run(func(ctx context.Context) error { return m.ToggleReactionSync(ctx, "msg_2", "👍") }); err != nil {
		t.Fatalf("ToggleReactionSync failed: %v", err)
	}
	if reactions := MessageReactions(m.Messages[1]); len(reactions) != 1 || reactions[0].Count != 1 || m.Messages[1].BodyText != "已编辑消息" {
		t.Fatalf("reaction replaced the message: %+v", m.Messages[1])
	}
	if err := run(func(ctx context.Context) error { return m.TogglePinMessageSync(ctx, m.Messages[1]) }); err != nil || len(m.PinnedMessages()) != 1 {
		t.Fatalf("TogglePinMessageSync failed: err=%v pinned=%d", err, len(m.PinnedMessages()))
	}
	tt.Frame()

	m.MsgSearchInput.Set("TinadecDenv")
	if err := run(m.SearchMessagesSync); err != nil {
		t.Fatal(err)
	}
	if got := m.msgSearch.results; len(got) != 1 || got[0].ID != "msg_1" {
		t.Fatalf("unexpected search results: %+v", got)
	}
	if err := run(func(ctx context.Context) error { return m.RecallMessageSync(ctx, m.Messages[1]) }); err != nil || !IsMessageRecalled(m.Messages[1]) {
		t.Fatalf("RecallMessageSync failed: err=%v recalled=%v", err, IsMessageRecalled(m.Messages[1]))
	}
	m.ChannelNameInput.Set("Tinadec Cloud HQ Pro")
	m.ChannelAvatarInput.Set("https://cdn.example.com/hq-icon.png")
	if err := run(m.SaveChannelProfileSync); err != nil || m.ActiveChannelAvatarURL() != "https://cdn.example.com/hq-icon.png" {
		t.Fatalf("SaveChannelProfileSync failed: err=%v avatar=%q", err, m.ActiveChannelAvatarURL())
	}
	// 2c. Thread drawer + Inbox + Group rename + Typing indicator
	if err := run(func(ctx context.Context) error { return m.OpenThreadSync(ctx, m.Messages[0]) }); err != nil || m.ActiveThreadRoot == nil {
		t.Fatalf("OpenThreadSync failed: %v", err)
	}
	m.ThreadReplyInput.Set("话题内回复")
	if err := run(m.SendThreadReplySync); err != nil || len(m.ThreadReplies) != 1 {
		t.Fatalf("SendThreadReplySync failed: err=%v replies=%d", err, len(m.ThreadReplies))
	}
	tt.Frame()
	m.CloseThread()
	group := newGroupDraft()
	group.id = m.ActiveConvID
	group.setProfile(m.ActiveConversation().Title, "")
	group.setMembers([]sdk.ConversationMember{{Kind: protocol.PrincipalKindUser, ID: m.SelfUser.ID, Role: "owner"}}, m.SelfUser.ID)
	m.newGroup.Set(group)
	group.editProfile()
	group.editTitle.Set("官方云协作群 Pro")
	if err := run(func(ctx context.Context) error { return m.saveGroup(ctx, false, group) }); err != nil || m.ActiveConversation().Title != "官方云协作群 Pro" {
		t.Fatalf("save group: %v; group: %+v", err, m.ActiveConversation())
	}
	m.newGroup.Set(nil)
	m.ShellState.SelectSection("inbox")
	if err := run(m.RefreshInboxSync); err != nil || m.InboxUnreadCount != 1 {
		t.Fatalf("RefreshInboxSync failed: err=%v unread=%d", err, m.InboxUnreadCount)
	}
	tt.Frame()
	if err := run(m.MarkAllInboxReadSync); err != nil || m.InboxUnreadCount != 0 {
		t.Fatalf("MarkAllInboxReadSync failed: err=%v unread=%d", err, m.InboxUnreadCount)
	}
	tt.Frame()

	// 3. Inline Agent Task Board & Contacts
	m.StageMode = "board"
	m.QuickTaskInput.Set("接入自部署频道")
	if err := run(m.CreateQuickTaskSync); err != nil {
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
	if err := run(m.JoinSelfHostViaOfficialSync); err != nil {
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
		if err := run(func(context.Context) error { m.SelectMobileTab(tab); return nil }); err != nil {
			t.Fatal(err)
		}
		for m.board.loading {
			select {
			case fn := <-calls:
				fn()
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		tt.Frame()
	}
	m.SelectConversation("cnv_sh_1")
	if !m.MobileInChat {
		t.Fatal("expected mobile full-screen chat entry")
	}
	tt.Frame()
}

func TestPlanAMessageGroupingDateDividersApprovalCardAndQuickSwitcher(t *testing.T) {
	base := int64(1734681600000) // fixed timestamp
	m1 := protocol.MessageDto{
		ID:         "m1",
		SenderID:   "usr_1",
		SenderKind: protocol.MessageSenderKindUser,
		BodyText:   "first",
		CreatedAt:  base,
	}
	m2 := protocol.MessageDto{
		ID:         "m2",
		SenderID:   "usr_1",
		SenderKind: protocol.MessageSenderKindUser,
		BodyText:   "within 2 min",
		CreatedAt:  base + 120_000,
	}
	m3 := protocol.MessageDto{
		ID:         "m3",
		SenderID:   "usr_1",
		SenderKind: protocol.MessageSenderKindUser,
		BodyText:   "after 10 min",
		CreatedAt:  base + 600_000,
	}
	if !shouldGroupWithPrev(m1, m2) {
		t.Fatal("expected same-author message within 5 minutes to group")
	}
	if shouldGroupWithPrev(m2, m3) {
		t.Fatal("expected message beyond 5 minutes not to group")
	}

	aprMsg := protocol.MessageDto{
		ID:         "m_apr",
		Kind:       protocol.MessageKindApprovalCard,
		SenderID:   "agt_1",
		SenderKind: protocol.MessageSenderKindAgent,
		BodyText:   "执行数据库迁移脚本",
		PayloadJSON: map[string]json.RawMessage{
			"approval_id":           json.RawMessage(`"apr_99"`),
			"eligible_approver_ids": json.RawMessage(`["usr_ada"]`),
			"tool_name":             json.RawMessage(`"pg_migrate"`),
			"risk_level":            json.RawMessage(`"high"`),
		},
	}
	card := extractInlineApprovalCard(aprMsg)
	if card == nil || card.ApprovalID != "apr_99" || card.ToolName != "pg_migrate" {
		t.Fatalf("expected inline approval card extracted, got %+v", card)
	}
	if !card.canDecide(&protocol.UserDto{ID: "usr_ada"}) || card.canDecide(&protocol.UserDto{ID: "usr_other"}) {
		t.Fatal("approval actions must be limited to the eligible user")
	}
	aprMsg.SenderKind = protocol.MessageSenderKindUser
	if extractInlineApprovalCard(aprMsg) != nil {
		t.Fatal("a user's payload must not turn into an execution approval")
	}
	aprMsg.SenderKind, aprMsg.Kind = protocol.MessageSenderKindAgent, protocol.MessageKindText
	if extractInlineApprovalCard(aprMsg) != nil {
		t.Fatal("a text message must not turn into an execution approval")
	}
}
