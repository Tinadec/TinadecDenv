package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func groupModel(t *testing.T, url string) (*AppModel, func()) {
	t.Helper()
	m, deliver := newChatTestModel(t, url)
	m.activeClient = m.officialClient.ForChannel("chn_one")
	m.Authenticated, m.BaseRole = true, "member"
	m.hydrateWorkspace()
	m.Members = []sdk.DirectoryMember{
		{UserID: "usr_ada", ChannelID: "chn_one", DisplayName: "Ada"},
		{UserID: "usr_lin", ChannelID: "chn_one", DisplayName: "Lin", Handle: "lin", Status: "active"},
		{UserID: "usr_tao", ChannelID: "chn_one", DisplayName: "Tao", Handle: "tao", Status: "active"},
		{UserID: "usr_no", ChannelID: "chn_one", DisplayName: "Inactive", Status: "suspended"},
		{UserID: "usr_visitor", ChannelID: "chn_one", DisplayName: "Visitor", BaseRole: "guest"},
		{UserID: "usr_foreign", ChannelID: "chn_other", DisplayName: "Foreign"},
	}
	m.Conversations = []protocol.ConversationDto{
		{ID: "cnv_eng", ChannelID: "chn_one", Title: "Team", Kind: protocol.ConversationKindGroup, LastSeq: 7, ReadSeq: 2},
		{ID: "cnv_other", ChannelID: "chn_one", Title: "Other", Kind: protocol.ConversationKindGroup, CreatedAt: 8},
	}
	m.showConversation("cnv_eng")
	m.bumpLocked()
	return m, deliver
}

func groupUI(t *testing.T, m *AppModel, width int) (*ui.Tester, func(string)) {
	t.Helper()
	screen := ui.NewTester(m.Render, 1220, 800)
	t.Cleanup(screen.Close)
	screen.Frame()
	if width < 840 {
		screen.Resize(float32(width), 640)
	}
	screen.Advance(time.Second)
	click := func(label string) {
		t.Helper()
		if err := screen.Click(label); err != nil {
			t.Fatalf("click %q: %v; displayed %v", label, err, screen.Texts())
		}
		screen.Advance(300 * time.Millisecond)
	}
	return screen, click
}

func TestConversationReadOnlyControlsAndDraftOnRenewal(t *testing.T) {
	for _, width := range []int{320, 360, 1220} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			m, _ := groupModel(t, "https://chat.example")
			item, err := m.localStore.QueueDraft("cnv_eng", core.OutboxItem{ConvID: "cnv_eng", SenderID: m.SelfUser.ID, Body: "pending"})
			if err != nil || !m.localStore.MarkOutboxFailed(item.ConvID, item.LocalID, "offline") {
				t.Fatalf("could not queue the pending message: %v", err)
			}
			m.Messages = m.localStore.GetMessages(item.ConvID)
			m.ComposerInput.Set("unchanged")
			screen, _ := groupUI(t, m, width)
			if m.MobileMode && !m.MobileInChat {
				m.showConversation(item.ConvID)
				m.bumpLocked()
				screen.Advance(time.Second)
			}
			policyHello(t, m, m.SelfUser.ID, "chn_one", "chn_one", protocol.LicenseStateReadonlyExpired)
			screen.Advance(time.Second)
			field, ok := screen.AccessNamed("消息输入框")
			if !ok || !field.ReadOnly || !screen.HasText(readonlyNotice) || slices.Contains(screen.Texts(), "重试") || !slices.Contains(screen.Texts(), "移除") {
				t.Fatalf("read-only chat controls: %+v %v", field, screen.Texts())
			}
			if err := screen.Focus("消息输入框"); err != nil {
				t.Fatal(err)
			}
			screen.Type("blocked")
			screen.Key(0, ui.KeyEnter)
			screen.Frame()
			if m.ComposerInput.Peek() != "unchanged" || len(m.pendingMessages()) != 1 {
				t.Fatal("read-only keyboard input replaced or submitted the draft")
			}
			m.setChannelReadOnly(false)
			m.bumpLocked()
			screen.Advance(time.Second)
			field, ok = screen.AccessNamed("消息输入框")
			if !ok || field.ReadOnly || screen.HasText(readonlyNotice) || !slices.Contains(screen.Texts(), "重试") || m.ComposerInput.Peek() != "unchanged" {
				t.Fatalf("renewed controls or draft missing: %+v %v", field, screen.Texts())
			}
		})
	}
}

func TestConversationPickerAndRetry(t *testing.T) {
	for _, width := range []int{1220, 360} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			var attempts int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == "GET" && r.URL.Path == "/api/v1/conversations/cnv_created/messages" {
					fmt.Fprint(w, `{"items":[]}`)
					return
				}
				var request protocol.CreateConversationRequest
				if r.Method != "POST" || r.URL.Path != "/api/v1/conversations" || r.Header.Get("X-Channel-Id") != "chn_one" || json.NewDecoder(r.Body).Decode(&request) != nil || request.Title != "Project" || request.Visibility == nil || *request.Visibility != protocol.ConversationVisibilityPrivate || !slices.Equal(request.MemberRefs, []protocol.PrincipalRef{{Kind: protocol.PrincipalKindUser, ID: "usr_lin"}}) {
					t.Errorf("unexpected group request %s %s: %+v", r.Method, r.URL, request)
				}
				attempts++
				if attempts == 1 {
					fmt.Fprint(w, `{"id":"cnv_bad","channel_id":"chn_one","title":"Project","kind":"group","visibility":"private","members":[]}`)
					return
				}
				fmt.Fprint(w, `{"id":"cnv_created","channel_id":"chn_one","title":"Project","kind":"group","visibility":"private","members":[{"member_kind":"user","member_id":"usr_lin"}]}`)
			}))
			t.Cleanup(srv.Close)
			m, deliver := groupModel(t, srv.URL)
			m.Conversations = nil
			m.resetConversation()
			m.bumpLocked()
			screen, click := groupUI(t, m, width)
			click("新建群聊")
			click("全频道")
			if !m.newGroup.Peek().channelWide.Peek() || screen.HasText("Lin") {
				t.Fatalf("channel audience still shows picker: %v", screen.Texts())
			}
			click("取消")
			click("新建群聊")
			g := m.newGroup.Peek()
			if g == nil || g.channelWide.Peek() || !screen.HasText("Lin") || screen.HasText("Foreign") || screen.HasText("Inactive") || screen.HasText("Visitor") {
				t.Fatalf("wrong group audience: %v", screen.Texts())
			}
			click("群聊名称")
			screen.Type("Project")
			click("搜索群成员")
			screen.Type("@lin")
			screen.Advance(time.Second)
			if screen.HasText("Tao") {
				t.Fatal("search left non-matching users")
			}
			click("邀请 Lin")
			click("创建群聊")
			screen.Key(0, ui.KeyEscape)
			screen.Advance(time.Second)
			if g != m.newGroup.Peek() || !g.busy.Peek() {
				t.Fatal("pending request lost its dialog")
			}
			deliver()
			screen.Advance(time.Second)
			if g != m.newGroup.Peek() || g.title.Peek() != "Project" || !g.selected["usr_lin"] || !strings.Contains(g.problem.Peek(), "建群失败") || m.conversation("cnv_bad") != nil {
				t.Fatalf("incomplete receipt lost selection: %v", screen.Texts())
			}
			click("创建群聊")
			deliver()
			screen.Advance(time.Second)
			if m.newGroup.Peek() != nil || m.ActiveConvID != "cnv_created" || m.MobileInChat != (width < 840) || len(m.Conversations) != 1 {
				t.Fatalf("created conversation not selected: %q mobile=%t %v", m.ActiveConvID, m.MobileInChat, screen.Texts())
			}
		})
	}
}

func TestConversationPreferencesAndReadFromOptions(t *testing.T) {
	for _, width := range []int{1220, 360} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/api/v1/inbox" {
					fmt.Fprint(w, `{"items":[],"total_unread":0}`)
					return
				}
				var body struct {
					Pinned     bool   `json:"pinned"`
					Preference string `json:"preference"`
					Read       int    `json:"read_seq"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				switch r.Method + " " + r.URL.Path {
				case "PUT /api/v1/conversations/cnv_eng/pin":
					if !body.Pinned {
						t.Error("did not request pin")
					}
					fmt.Fprint(w, `{"conversation_id":"cnv_eng","pinned":true}`)
				case "PUT /api/v1/conversations/cnv_eng/notification-pref":
					fmt.Fprintf(w, `{"conversation_id":"cnv_eng","preference":%q,"muted":%t}`, body.Preference, body.Preference == "muted")
				case "POST /api/v1/conversations/cnv_eng/read-ack":
					if body.Read != 7 {
						t.Errorf("read cursor=%d", body.Read)
					}
					fmt.Fprint(w, `{"conversation_id":"cnv_eng","read_seq":7}`)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
				}
			}))
			t.Cleanup(srv.Close)
			m, deliver := groupModel(t, srv.URL)
			screen, click := groupUI(t, m, width)
			if m.MobileInChat {
				click("返回会话列表")
			}
			click("会话选项：Team")
			if m.readable("cnv_eng") {
				t.Fatal("covered conversation is not visible")
			}
			step := func(label string) {
				t.Helper()
				click(label)
				deliver()
				if m.inboxBusy {
					deliver()
				}
				screen.Advance(time.Second)
			}
			step("置顶会话")
			if !m.Conversations[0].Pinned || m.Conversations[0].ID != "cnv_eng" {
				t.Fatal("wrong pin order")
			}
			step("仅提及")
			if notificationLevel(*m.ActiveConversation()) != "mentions" {
				t.Fatal("mentions not applied")
			}
			step("免打扰")
			if !m.ActiveConversation().Muted {
				t.Fatal("mute not applied")
			}
			step("标为已读 (5)")
			if m.ActiveConversation().ReadSeq != 7 || !screen.HasText("已全部读完") {
				t.Fatalf("cursor not confirmed: %v", screen.Texts())
			}
			click("完成")
			if m.conversationOptions.Peek() != "" {
				t.Fatal("options remained open")
			}
		})
	}
}

func TestConversationOverlayOnlyReadsRenderedTail(t *testing.T) {
	for _, width := range []int{1220, 360} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Seq int64 `json:"read_seq"`
				}
				if r.URL.Path != "/api/v1/conversations/cnv_eng/read-ack" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Seq != 8 {
					t.Errorf("unexpected read: %s, seq=%d", r.URL, body.Seq)
				}
				fmt.Fprint(w, `{"conversation_id":"cnv_eng","read_seq":8}`)
			}))
			t.Cleanup(srv.Close)
			m, deliver := groupModel(t, srv.URL)
			screen, click := groupUI(t, m, width)
			incoming := func(seq int64) {
				m.handleWireEvent(sdk.WireEvent{Op: protocol.WireOpIMEvent, Data: json.RawMessage(fmt.Sprintf(`{"conversation_id":"cnv_eng","message":{"id":"msg_%d","conversation_id":"cnv_eng","sender_id":"usr_lin","seq":%d,"body_text":"arrived"}}`, seq, seq))})
				screen.Advance(time.Second)
			}
			click("当前会话选项")
			incoming(8)
			if len(m.queuedReads) != 0 || m.ActiveConversation().ReadSeq != 2 {
				t.Fatal("covered message was acknowledged")
			}
			m.ActiveConversation().LastSeq = 12
			click("完成")
			deliver()
			if m.ActiveConversation().ReadSeq != 8 || !screen.HasText("arrived") {
				t.Fatalf("did not confirm only the visible message: %+v", m.ActiveConversation())
			}
			m.contextView = messageContext{target: "msg_4", items: []protocol.MessageDto{{ID: "msg_4", ConversationID: "cnv_eng", Seq: 4, BodyText: "earlier"}}}
			m.bumpLocked()
			screen.Advance(time.Second)
			click("当前会话选项")
			incoming(13)
			click("完成")
			if !screen.HasText("earlier") || m.contextView.target != "msg_4" || len(m.queuedReads) != 0 || m.ActiveConversation().ReadSeq != 8 {
				t.Fatalf("dialog closure disturbed history: %v", screen.Texts())
			}
		})
	}
}

func TestConversationGroupManagement(t *testing.T) {
	for _, owner := range []bool{true, false} {
		t.Run(fmt.Sprint("owner=", owner), func(t *testing.T) {
			role, width, action, confirm := "member", 1220, "退出群聊", "确认退出"
			if owner {
				role, width, action, confirm = "owner", 360, "解散群聊", "确认解散"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/conversations/cnv_eng":
					fmt.Fprintf(w, `{"id":"cnv_eng","channel_id":"chn_one","kind":"group","title":"Team","members":[{"member_kind":"user","member_id":"usr_ada","display_name":"Ada","role":%q},{"member_kind":"user","member_id":"usr_tao","display_name":"Tao"},{"member_kind":"user","member_id":"usr_granted","display_name":"Drew","role":"guest"}]}`, role)
				case "POST /api/v1/conversations/cnv_eng/members":
					var body struct {
						Refs   []protocol.PrincipalRef `json:"member_refs"`
						Notice bool                    `json:"emit_notice"`
					}
					if !owner || json.NewDecoder(r.Body).Decode(&body) != nil || !body.Notice || !slices.Equal(body.Refs, []protocol.PrincipalRef{{Kind: protocol.PrincipalKindUser, ID: "usr_lin"}}) {
						t.Errorf("unexpected invite %+v", body)
					}
					fmt.Fprint(w, `{"conversation_id":"cnv_eng","members":[{"member_kind":"user","member_id":"usr_ada","display_name":"Ada","role":"owner"},{"member_kind":"user","member_id":"usr_tao","display_name":"Tao"},{"member_kind":"user","member_id":"usr_lin","display_name":"Lin"}]}`)
				case "DELETE /api/v1/conversations/cnv_eng/members/usr_ada":
					if owner || r.URL.Query().Get("kind") != "user" {
						t.Error("leave must address the current user")
					}
					fmt.Fprint(w, `{"conversation_id":"cnv_eng","removed":true,"member_kind":"user","member_id":"usr_ada"}`)
				case "DELETE /api/v1/conversations/cnv_eng":
					if !owner {
						t.Error("ordinary member requested dissolution")
					}
					fmt.Fprint(w, `{"conversation_id":"cnv_eng","deleted":true}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
			}))
			t.Cleanup(srv.Close)
			m, deliver := groupModel(t, srv.URL)
			m.localStore.SaveDraft("cnv_eng", "old")
			m.localStore.SaveDraft("cnv_other", "keep")
			m.showConversation("cnv_other")
			m.bumpLocked()
			screen, click := groupUI(t, m, width)
			if m.MobileInChat {
				click("返回会话列表")
			}
			click("会话选项：Team")
			click("群成员与管理")
			deliver()
			screen.Advance(time.Second)
			if _, ok := screen.Find("移除 Drew"); ok || !screen.HasText("访客") {
				t.Fatal("guest access is managed by the visibility policy")
			}
			if _, ok := screen.Find("移除 Tao"); ok != owner || screen.HasText("编辑群资料") != owner || !screen.HasText("Tao") || screen.HasText("邀请成员") != owner || screen.HasText("解散群聊") != owner {
				t.Fatalf("unexpected management permissions: %v", screen.Texts())
			}
			if owner {
				click("邀请成员")
				if screen.HasText("Tao") || screen.HasText("Visitor") {
					t.Fatal("offered an existing member or administrator-managed guest")
				}
				click("邀请 Lin")
				click("确认邀请")
				deliver()
				screen.Advance(time.Second)
				if !screen.HasText("群成员 (3)") || !screen.HasText("Lin") {
					t.Fatalf("missing invite receipt: %v", screen.Texts())
				}
			}
			click(action)
			click("返回")
			if m.conversation("cnv_eng") == nil {
				t.Fatal("cancel removed the group")
			}
			click(action)
			click(confirm)
			deliver()
			screen.Advance(time.Second)
			if m.conversation("cnv_eng") != nil || m.newGroup.Peek() != nil || m.localStore.Draft("cnv_eng") != "" || m.localStore.Draft("cnv_other") != "keep" || m.deletedConversations["cnv_eng"] != owner {
				t.Fatalf("wrong removal scope: %v", screen.Texts())
			}
		})
	}
}

func TestConversationHeaderStaysWithSelection(t *testing.T) {
	m, _ := groupModel(t, "https://chat.example")
	screen, click := groupUI(t, m, 360)
	m.applyPreference("cnv_other", conversationPin, true, "")
	m.handleWireEvent(sdk.WireEvent{Op: "conversation.updated", Data: json.RawMessage(`{"conversation":{"id":"cnv_eng","channel_id":"chn_one","title":"Orchid 私密协作与项目交付工作小组"}}`)})
	screen.Advance(time.Second)
	for _, width := range []float32{360, 320} {
		screen.Resize(width, 640)
		screen.Advance(time.Second)
		for _, label := range []string{"返回会话列表", "全文搜索消息", "当前会话选项", "看板"} {
			box, ok := screen.Find(label)
			if !ok || box.X < 0 || box.W <= 0 || box.X+box.W > width {
				t.Fatalf("%s outside %.0f: %+v", label, width, box)
			}
		}
		click("当前会话选项")
		if m.conversationOptions.Peek() != "cnv_eng" || !screen.HasText("置顶会话") {
			t.Fatalf("options for wrong group: %v", screen.Texts())
		}
		click("完成")
		click("看板")
		if m.boardConversation() != "cnv_eng" || !screen.HasText("新建") {
			t.Fatalf("wrong board: %v", screen.Texts())
		}
		click("对话")
		if m.StageMode != "chat" || m.ActiveConvID != "cnv_eng" {
			t.Fatal("lost selected conversation")
		}
	}
}

func TestConversationRemoveByKindAndRefreshWhileBusy(t *testing.T) {
	for _, width := range []int{1220, 360} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			reads, deletes := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/conversations/cnv_eng":
					reads++
					extra := ""
					if reads > 1 {
						extra = `,{"member_kind":"agent","member_id":"usr_lin","display_name":"Lin","role":"agent"}`
					}
					fmt.Fprintf(w, `{"id":"cnv_eng","channel_id":"chn_one","kind":"group","title":"Team","members":[{"member_kind":"user","member_id":"usr_ada","display_name":"Ada","role":"admin"},{"member_kind":"user","member_id":"usr_tao","display_name":"Tao","role":"owner"},{"member_kind":"user","member_id":"usr_lin","display_name":"Lin","role":"member"}%s]}`, extra)
				case "DELETE /api/v1/conversations/cnv_eng/members/usr_lin":
					if r.URL.Query().Get("kind") != "agent" {
						t.Error("removal did not address the worker")
					}
					deletes++
					kind := "user"
					if deletes == 2 {
						kind = "agent"
					}
					fmt.Fprintf(w, `{"conversation_id":"cnv_eng","member_id":"usr_lin","member_kind":%q,"removed":true}`, kind)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
			}))
			t.Cleanup(srv.Close)
			m, deliver := groupModel(t, srv.URL)
			screen, click := groupUI(t, m, width)
			click("当前会话选项")
			click("群成员与管理")
			for range 2 {
				m.handleWireEvent(sdk.WireEvent{Op: "conversation.members_changed", Data: json.RawMessage(`{"channel_id":"chn_one","conversation_id":"cnv_eng"}`)})
			}
			deliver()
			deliver()
			screen.Advance(time.Second)
			for _, label := range []string{"移除 Ada", "移除 Tao"} {
				if _, ok := screen.Find(label); ok {
					t.Fatalf("unexpected action %s", label)
				}
			}
			click("移除 Lin · Worker")
			click("返回")
			click("移除 Lin · Worker")
			click("确认移除")
			deliver()
			screen.Advance(time.Second)
			if g := m.newGroup.Peek(); g == nil || g.problem.Peek() == "" || g.mode.Peek() != "remove" {
				t.Fatal("accepted a receipt for the same-ID human")
			}
			click("确认移除")
			deliver()
			screen.Advance(time.Second)
			if screen.HasText("Lin · Worker") || !screen.HasText("Lin") || !screen.HasText("群成员 (3)") {
				t.Fatalf("wrong member removed: %v", screen.Texts())
			}
			click("邀请成员")
			if screen.HasText("Lin") {
				t.Fatal("same-ID human offered for reinvitation")
			}
		})
	}
}

func TestConversationLeaveRequiresConfirmedRemoval(t *testing.T) {
	for _, action := range []string{"refresh", "leave", "rejoin"} {
		t.Run(action, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/conversations/cnv_eng":
					fmt.Fprint(w, `{"id":"cnv_eng","channel_id":"chn_one","kind":"group","title":"Team","members":[{"member_kind":"user","member_id":"usr_ada","role":"member"}]}`)
				case "DELETE /api/v1/conversations/cnv_eng/members/usr_ada":
					if action == "refresh" {
						t.Error("leave submitted before confirmation")
					}
					fmt.Fprint(w, `{"removed":true,"conversation_id":"cnv_eng","member_kind":"user","member_id":"usr_ada"}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			}))
			t.Cleanup(srv.Close)
			m, deliver := groupModel(t, srv.URL)
			group := *m.ActiveConversation()
			m.showConversation("cnv_other")
			m.localStore.SaveDraft("cnv_other", "keep")
			if _, err := m.localStore.QueueDraft(group.ID, core.OutboxItem{ConvID: group.ID, SenderID: m.SelfUser.ID, Body: "queued"}); err != nil {
				t.Fatal(err)
			}
			m.localStore.SaveDraft(group.ID, "draft")
			screen, click := groupUI(t, m, 1220)
			click("会话选项：Team")
			click("群成员与管理")
			deliver()
			screen.Advance(time.Second)
			click("退出群聊")
			if action == "refresh" {
				m.handleWireEvent(sdk.WireEvent{Op: "conversation.members_changed", Data: json.RawMessage(`{"channel_id":"chn_one","conversation_id":"cnv_eng"}`)})
				if !m.newGroup.Peek().busy.Peek() {
					t.Fatal("expected an outstanding member refresh")
				}
				m.handleWireEvent(sdk.WireEvent{Op: "conversation.membership_removed", Data: json.RawMessage(`{"channel_id":"chn_one","conversation_id":"cnv_eng","user_id":"usr_ada"}`)})
			} else {
				click("确认退出")
				m.removeConversation(group.ID, false, false)
				if action == "rejoin" {
					m.Conversations = append(m.Conversations, group)
					m.localStore.SaveDraft(group.ID, "new membership")
				}
				deliver()
			}
			cold := core.NewLocalStore(m.cacheDir).SwitchScope(m.scopeKeyLocked())
			if cold.Drafts["cnv_other"] != "keep" || m.newGroup.Peek() != nil {
				t.Fatal("removal affected the wrong conversation")
			}
			switch action {
			case "refresh":
				if m.conversation(group.ID) != nil || cold.Drafts[group.ID] != "draft" || len(cold.Outbox) != 1 || cold.Outbox[0].Body != "queued" {
					t.Fatal("external removal discarded unsent content without confirmation")
				}
			case "leave":
				if cold.Drafts[group.ID] != "" || len(cold.Outbox) != 0 {
					t.Fatal("closing the panel lost the successful leave receipt")
				}
			case "rejoin":
				if m.conversation(group.ID) == nil || cold.Drafts[group.ID] != "new membership" {
					t.Fatal("old leave receipt erased a new membership")
				}
			}
		})
	}
}

func TestConversationRejoinIgnoresOldReceipts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/conversations/cnv_eng/pin":
			fmt.Fprint(w, `{"conversation_id":"cnv_eng","pinned":true}`)
		case "/api/v1/conversations/cnv_eng/read-ack":
			fmt.Fprint(w, `{"conversation_id":"cnv_eng","read_seq":7}`)
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	m, deliver := groupModel(t, srv.URL)
	old := *m.ActiveConversation()
	m.showConversation("cnv_other")
	m.markConversationRead(old.ID)
	m.updatePreference(old.ID, conversationPin, "")
	m.removeConversation(old.ID, false, true)
	m.Conversations = append(m.Conversations, old)
	deliver()
	deliver()
	if group := m.conversation(old.ID); group.Pinned || group.ReadSeq != old.ReadSeq {
		t.Fatalf("late response changed rejoined conversation: %+v", group)
	}
}

func TestConversationProfileEditIsScopedAndRetryable(t *testing.T) {
	for _, width := range []int{1220, 360} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			attempts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/conversations/cnv_eng":
					fmt.Fprint(w, `{"id":"cnv_eng","channel_id":"chn_one","kind":"group","title":"Team","topic":"Old topic","members":[{"member_kind":"user","member_id":"usr_ada","role":"admin"}]}`)
				case "PATCH /api/v1/conversations/cnv_eng":
					var patch map[string]string
					if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
						t.Error(err)
					}
					if topic, ok := patch["topic"]; !ok || topic != "" || len(patch) != 1 {
						t.Errorf("clearing the announcement must not overwrite the rename: %+v", patch)
					}
					attempts++
					if attempts == 1 {
						http.Error(w, "try again", http.StatusConflict)
						return
					}
					fmt.Fprint(w, `{"id":"cnv_eng","channel_id":"chn_one","kind":"group","title":"Remote","topic":"","updated_at":3}`)
				default:
					t.Errorf("unexpected target: %s %s", r.Method, r.URL)
				}
			}))
			t.Cleanup(srv.Close)
			m, deliver := groupModel(t, srv.URL)
			m.showConversation("cnv_other")
			m.bumpLocked()
			screen, click := groupUI(t, m, width)
			if m.MobileInChat {
				click("返回会话列表")
			}
			click("会话选项：Team")
			click("群成员与管理")
			deliver()
			screen.Advance(time.Second)
			click("编辑群资料")
			g := m.newGroup.Peek()
			if g.editTopic.Peek() != "Old topic" {
				t.Fatal("existing announcement missing")
			}
			click("编辑公告")
			screen.Key(ui.Ctrl, ui.KeyA)
			screen.Key(0, ui.KeyBackspace)
			m.handleWireEvent(sdk.WireEvent{Op: "conversation.updated", Data: json.RawMessage(`{"conversation":{"id":"cnv_eng","channel_id":"chn_one","title":"Remote","topic":"Old topic","updated_at":2}}`)})
			screen.Advance(time.Second)
			if g.editTitle.Peek() != "Remote" || g.editTopic.Peek() != "" {
				t.Fatal("live rename lost or draft replaced")
			}
			click("保存群名称与公告")
			deliver()
			screen.Advance(time.Second)
			if g.mode.Peek() != "settings" || g.problem.Peek() == "" || g.editTopic.Peek() != "" || g.topic != "Old topic" {
				t.Fatalf("failed edit was lost: %v", screen.Texts())
			}
			click("保存群名称与公告")
			deliver()
			screen.Advance(time.Second)
			if g.mode.Peek() != "members" || g.topic != "" || m.conversation("cnv_eng").UpdatedAt != 3 || m.ActiveConvID != "cnv_other" || m.ActiveConversation().Title != "Other" {
				t.Fatalf("profile update went to the wrong group: %+v", m.Conversations)
			}
		})
	}
}

func TestConversationWireIsolationAndDissolution(t *testing.T) {
	m, _ := groupModel(t, "https://chat.example")
	m.MobileMode = true
	m.ActiveThreadRoot = &protocol.MessageDto{ConversationID: "cnv_eng", ID: "outside-window"}
	m.localStore.SaveDraft("thread:outside-window", "reply")
	m.localStore.SaveDraft("cnv_other", "preserve")
	wire := func(op, raw string) { m.handleWireEvent(sdk.WireEvent{Op: op, Data: json.RawMessage(raw)}) }
	wire("conversation.preference", `{"channel_id":"chn_one","user_id":"usr_lin","conversation_id":"cnv_eng","pinned":true}`)
	wire("conversation.preference", `{"channel_id":"chn_other","user_id":"usr_ada","conversation_id":"cnv_eng","preference":"muted"}`)
	wire("conversation.updated", `{"conversation":{"id":"cnv_eng","channel_id":"chn_one","title":"Renamed","pinned":true,"muted":true,"read_seq":100,"last_seq":3}}`)
	c := m.ActiveConversation()
	if c.Title != "Renamed" || c.Pinned || c.Muted || c.ReadSeq != 2 || c.LastSeq != 7 {
		t.Fatalf("personal state polluted: %+v", c)
	}
	wire("conversation.preference", `{"channel_id":"chn_one","user_id":"usr_ada","conversation_id":"cnv_eng","pinned":true}`)
	wire("conversation.deleted", `{"channel_id":"chn_other","conversation_id":"cnv_eng"}`)
	if !m.ActiveConversation().Pinned {
		t.Fatal("lost our preference or accepted another channel's deletion")
	}
	wire("conversation.deleted", `{"channel_id":"chn_one","conversation_id":"cnv_eng"}`)
	wire("conversation.updated", `{"id":"cnv_eng","channel_id":"chn_one","title":"Late"}`)
	wire("message.updated", `{"message":{"id":"msg_late","conversation_id":"cnv_eng","body_text":"late"}}`)
	if m.conversation("cnv_eng") != nil || m.MobileInChat || m.ActiveConvID != "cnv_other" || m.ComposerInput.Peek() != "preserve" || m.localStore.Draft("thread:outside-window") != "" || len(m.localStore.GetMessages("cnv_eng")) != 0 {
		t.Fatal("late event restored retired group or deletion damaged another draft")
	}
}
