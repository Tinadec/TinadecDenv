package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func reviewScreen(t *testing.T, server string, item sdk.InboxItem, width int) (*AppModel, *ui.Tester, func(string), func()) {
	t.Helper()
	m, deliver := groupModel(t, server)
	m.ShellState.SelectSection("inbox")
	m.MobileTab, m.MobileInChat = "inbox", false
	m.inboxFilter = inboxFilter{tab: 4}
	m.InboxItems = []sdk.InboxItem{item}
	m.InboxUnreadCount = 3
	m.inboxCounts = map[string]int{"approvals": 1, "mentions": 2}
	m.bumpLocked()
	screen, click := groupUI(t, m, width)
	return m, screen, click, func() { t.Helper(); deliver(); screen.Advance(300 * time.Millisecond) }
}

func TestInboxReviewQuestionDraftAndReceipt(t *testing.T) {
	const path = "/api/v1/office-bridge/gates"
	item := sdk.InboxItem{ItemID: "interaction_gate:q", SourceType: "interaction_gate", SourceID: "q", ApprovalID: "q", GateKind: "agent_question", ChannelID: "chn_one", SpaceID: "sp1", ConversationID: "cnv_eng", Title: "Review", Category: "approvals"}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g := protocol.InteractionGateDto{GateID: "q", SpaceID: "sp1", ConversationID: "cnv_eng", GateKind: "agent_question", Title: "Select a color", Nonce: "question-version", Decision: "pending", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), PayloadJSON: map[string]json.RawMessage{"choices": json.RawMessage(`["blue","green"]`)}}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == path:
			json.NewEncoder(w).Encode(map[string]any{"items": []protocol.InteractionGateDto{g}})
		case r.Method == http.MethodPost && r.URL.Path == path+"/q/decide":
			var req protocol.DecideInteractionGateRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Decision != "answered" || string(req.DecisionPayload["answer"]) != `"green"` {
				t.Error("wrong answer")
			}
			if posts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			g.Decision = req.Decision
			g.DecisionPayloadJSON = req.DecisionPayload
			g.DecisionIdempotencyKey = &req.IdempotencyKey
			json.NewEncoder(w).Encode(protocol.DecideInteractionGateResponse{Ok: true, Gate: g})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/inbox" && r.URL.Query().Get("filter") == "approvals":
			json.NewEncoder(w).Encode(sdk.InboxResponse{UnreadCount: 2, CountsByCategory: map[string]int{"mentions": 2}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m, s, click, deliver := reviewScreen(t, srv.URL, item, 360)
	m.inboxPaged, m.inboxCursor = true, "next-page"
	click("查看申请")
	deliver()
	if !s.HasText("Select a color") || s.HasText("批准") || m.InboxItems[0].Read {
		t.Fatal("loading a question marked it read or offered approval")
	}
	click("选择第 2 项")
	d := m.review.Peek()
	if d.reply.Peek() != "green" || d.busy.Peek() || posts.Load() != 0 {
		t.Fatal("selecting an option must only fill the editor")
	}
	m.setChannelReadOnly(true)
	m.bumpLocked()
	s.Frame()
	m.requestReview(d, "answered", "green")
	if s.HasText("发送回答") || !s.HasText(readonlyNotice) || d.busy.Peek() {
		t.Fatal("read-only question allowed a submission")
	}
	m.setChannelReadOnly(false)
	m.bumpLocked()
	s.Advance(time.Second)
	click("发送回答")
	m.requestReview(d, "rejected", "")
	s.Key(0, ui.KeyEscape)
	s.Frame()
	if m.review.Peek() != d {
		t.Fatal("closed while submitting")
	}
	deliver()
	if posts.Load() != 1 || !s.HasText("重新加载") || s.HasText("已回复") || m.InboxUnreadCount != 3 {
		t.Fatal("ambiguous response was recorded as success")
	}
	click("重新加载")
	deliver()
	if d.reply.Peek() != "green" {
		t.Fatal("lost answer during retry")
	}
	click("发送回答")
	deliver()
	deliver()
	deliver()
	if posts.Load() != 2 || m.review.Peek() != nil || len(m.InboxItems) != 0 || m.InboxUnreadCount != 2 || m.inboxCounts["mentions"] != 2 || m.inboxCursor != "next-page" || !m.inboxChanged || m.ToastText.Peek() != "已回复" {
		t.Fatal("wrong receipt, counts or pagination after answer")
	}
}

func TestInboxReviewAdmissionCancellationAndRole(t *testing.T) {
	item := sdk.InboxItem{ItemID: "admission:a", SourceType: "admission", SourceID: "a", ApprovalID: "a", ChannelID: "chn_one", SpaceID: "space", Title: "Join", Category: "approvals"}
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/admissions" {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		name := "Current applicant"
		if count.Add(1) == 1 {
			name = "Earlier applicant"
		}
		json.NewEncoder(w).Encode(map[string]any{"items": []sdk.AdmissionReview{{ID: "a", ChannelID: "chn_one", SpaceID: "space", Status: "pending", UserID: "usr_new", Handle: "new", Note: name, RequestedRole: "member"}}})
	}))
	defer srv.Close()
	m, s, click, _ := reviewScreen(t, srv.URL, item, 1220)
	m.openReview(item)
	if m.review.Peek() != nil || s.HasText("查看申请") {
		t.Fatal("member could review join request")
	}
	m.BaseRole = "admin"
	m.bumpLocked()
	s.Advance(time.Second)
	post, calls := testUIQueue(m.bgCtx)
	m.postToUI = post
	take := func() func() {
		t.Helper()
		select {
		case fn := <-calls:
			return fn
		case <-time.After(3 * time.Second):
			t.Fatal("missing review result")
			return nil
		}
	}
	click("查看申请")
	late := take()
	click("关闭详情")
	click("查看申请")
	take()()
	late()
	s.Advance(time.Second)
	if !s.HasText("Current applicant") || s.HasText("Earlier applicant") || !s.HasText("同意加入") {
		t.Fatal("cancelled load overwrote the current applicant")
	}
	m.BaseRole = "member"
	m.bumpLocked()
	s.Advance(time.Second)
	if m.review.Peek() != nil || s.HasText("Current applicant") || s.HasText("同意加入") {
		t.Fatal("role downgrade left the review open")
	}
	m.BaseRole = "owner"
	m.bumpLocked()
	s.Advance(time.Second)
	click("查看申请")
	late = take()
	m.resetWorkspace()
	m.bumpLocked()
	late()
	s.Advance(time.Second)
	if m.review.Peek() != nil || s.HasText("Current applicant") || len(m.InboxItems) != 0 {
		t.Fatal("retired workspace result changed the inbox")
	}
}

func TestInboxReviewLongDiffAndLateDecision(t *testing.T) {
	item := sdk.InboxItem{ItemID: "diff_approval:d", SourceType: "diff_approval", SourceID: "d", ApprovalID: "d", ChannelID: "chn_one", SpaceID: "space", ConversationID: "cnv_other", Title: "Change", Category: "approvals"}
	const path = "/api/v1/spaces/space/diff-approvals/d"
	var decisions atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := sdk.DiffReview{ApprovalID: "d", SpaceID: "space", ConversationID: "cnv_other", Decision: "pending", Nonce: "v1", FilePath: "app.go", UnifiedDiff: strings.Repeat("+ one line\n", 90) + "+ final change", BaseSHA256: strings.Repeat("1", 64), DiffSHA256: strings.Repeat("2", 64), RiskLevel: "high", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == path:
			json.NewEncoder(w).Encode(map[string]any{"approval": d})
		case r.Method == http.MethodPost && r.URL.Path == path+"/decision":
			decisions.Add(1)
			d.Decision = "approved"
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "applied": true, "approval": d})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m, s, click, deliver := reviewScreen(t, srv.URL, item, 320)
	click("查看申请")
	deliver()
	if !s.HasText("app.go") || !s.HasText("风险级别：high") {
		t.Fatal("missing file or risk")
	}
	before, ok := s.Find("批准变更")
	if !ok || before.Y < 640 {
		t.Fatalf("decision covers long diff: %+v", before)
	}
	s.Scroll(ui.Point{X: 160, Y: 320}, 0, 5000)
	s.Advance(time.Second)
	r, ok := s.Find("批准变更")
	if !ok || r.Y < 0 || r.Y+r.H > 640 || r.X < 0 || r.X+r.W > 320 {
		t.Fatalf("decision unreachable: %+v", r)
	}
	post, calls := testUIQueue(m.bgCtx)
	m.postToUI = post
	click("批准变更")
	select {
	case receipt := <-calls:
		m.clearConversationSession(item.ConversationID)
		receipt()
		s.Advance(time.Second)
	case <-time.After(3 * time.Second):
		t.Fatal("missing decision receipt")
	}
	if decisions.Load() != 1 || m.review.Peek() != nil || m.ToastText.Peek() != "" || m.InboxUnreadCount != 3 || m.inboxBusy {
		t.Fatal("detached decision changed the current inbox")
	}
}
