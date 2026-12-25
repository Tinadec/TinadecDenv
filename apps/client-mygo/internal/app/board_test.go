package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

func TestBoardIgnoresPreviousChannelAndSupersededSnapshots(t *testing.T) {
	first := sdk.NewClient("https://first.example")
	second := sdk.NewClient("https://second.example")
	m := &AppModel{activeClient: first, QuickTaskInput: ui.NewSignal("")}
	oldChannel := m.boardRevision()
	m.QuickTaskInput.Set("pending in first channel")
	m.resetBoardLocked()
	m.activeClient = second
	older := m.boardRevision()
	latest := m.boardRevision()

	view := func(id string) *protocol.WorkViewsQueryResponse {
		return &protocol.WorkViewsQueryResponse{Items: []protocol.WorkItemDto{{ID: id}}}
	}
	m.applyBoardSnapshotLocked(second, latest, view("current"), nil)
	m.applyBoardSnapshotLocked(second, older, view("older"), nil)
	m.applyBoardSnapshotLocked(first, oldChannel, view("first-channel"), nil)
	m.applyBoardSnapshotLocked(first, latest, view("wrong-client"), nil)
	if len(m.WorkItems) != 1 || m.WorkItems[0].ID != "current" {
		t.Fatalf("stale response replaced current tasks: %+v", m.WorkItems)
	}
	if m.QuickTaskInput.Peek() != "" {
		t.Fatal("task draft leaked between channels")
	}
}

func TestBoardFilterKeepsMobileMatchesReachable(t *testing.T) {
	m, _ := newChatTestModel(t, "https://board.example")
	m.SelfUser.DisplayName = "Ada Lovelace"
	m.WorkItems = []protocol.WorkItemDto{
		{ID: "wrk_queue", Title: "Release notes", Status: protocol.WorkItemStatusTodo},
		{ID: "wrk_review", Title: "审核发布", Labels: []string{"Web", "Release"}, AssigneeID: &m.SelfUser.ID, Status: protocol.WorkItemStatusInReview},
		{ID: "wrk_done", DescriptionMD: "迁移完成", Status: protocol.WorkItemStatusDone},
	}
	m.board.query = ui.NewSignal("  RELEASE  ")
	m.board.mine = true
	for _, q := range []string{m.board.query.Peek(), "lovELace", "审核发布", "wrk_review"} {
		cols, active := m.boardColumns(q)
		if active < 0 || cols[active].key != "review" || len(cols[active].items) != 1 || cols[active].items[0].ID != "wrk_review" || len(cols[0].items) != 0 {
			t.Fatalf("search %q did not surface the assigned review task", q)
		}
	}
	m.board.query.Set("迁移")
	if _, active := m.boardColumns(m.board.query.Peek()); active >= 0 {
		t.Fatal("unassigned task escaped the personal filter")
	}
	m.clearBoardFilter()
	cols, active := m.boardColumns(m.board.query.Peek())
	if active < 0 || cols[active].key != "queue" || len(cols[active].items) != 1 || len(cols[3].items) != 1 {
		t.Fatal("clearing an empty search did not restore the original tab and all tasks")
	}
	m.board.query.Set("迁移")
	m.board.mine = true
	m.resetBoardLocked()
	if m.board.mine || (m.board.query != nil && m.board.query.Peek() != "") {
		t.Fatal("board filter leaked into another workspace")
	}
}

func TestBoardStatusCompletionsStayWithTheirTask(t *testing.T) {
	m, _ := newChatTestModel(t, "https://board.example")
	client := m.activeClient
	a, b := m.beginBoardWrite("wrk_a"), m.beginBoardWrite("wrk_b")
	if m.beginBoardWrite("wrk_a") != nil {
		t.Fatal("a repeated click submitted a second status change")
	}
	m.finishBoardWrite(client, a, nil, errors.New("denied"), false)
	if m.board.saving(a.key) || !m.board.saving(b.key) || m.board.writes[a.key].err != "denied" {
		t.Fatal("one task's failure changed another task's pending action")
	}
	a = m.beginBoardWrite(a.key)
	m.finishBoardWrite(client, a, &protocol.WorkItemDto{ID: a.key, Status: protocol.WorkItemStatusInReview}, nil, false)
	m.finishBoardWrite(client, b, &protocol.WorkItemDto{ID: b.key, Status: protocol.WorkItemStatusDone}, nil, false)
	if m.BoardColMobile != "review" || m.board.writes[a.key] != nil || m.boardItem(b.key) == nil {
		t.Fatal("a late success stole the selected column or discarded a confirmed change")
	}
	old := m.beginBoardWrite(a.key)
	m.resetBoardLocked()
	m.beginBoardWrite(a.key)
	m.finishBoardWrite(client, old, &protocol.WorkItemDto{ID: a.key}, nil, false)
	if !m.board.saving(a.key) || m.boardItem(a.key) != nil {
		t.Fatal("old workspace response unlocked the same ID in a new workspace")
	}
}

func TestBoardCommentAckDuringReopenAndWorkspaceReset(t *testing.T) {
	item := protocol.WorkItemDto{ID: "wrk_a", Title: "A"}
	comment := sdk.WorkItemComment{ID: "c1", WorkItemID: item.ID, Body: "sent", CreatedAt: 10}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/work/items/wrk_a":
			_ = json.NewEncoder(w).Encode(item)
		case "GET /api/v1/work/items/wrk_a/comments":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []sdk.WorkItemComment{{ID: "c2", WorkItemID: item.ID, CreatedAt: 10}}})
		case "POST /api/v1/work/items/wrk_a/comments":
			_ = json.NewEncoder(w).Encode(comment)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	m, deliver := newChatTestModel(t, server.URL)
	m.showBoardItem(item.ID)
	deliver()
	// Capture the real POST completion, then apply it before the older list.
	var ack func()
	post := m.postToUI
	m.postToUI = func(fn func()) { post(func() { ack = fn }) }
	d := m.board.detail
	d.draft.input.Set(comment.Body)
	m.sendBoardComment(d)
	deliver()
	m.postToUI = post
	d.draft.input.Set("next draft")
	m.closeBoardItem()
	m.showBoardItem(item.ID)
	ack()
	deliver()
	d = m.board.detail
	if d.draft.input.Peek() != "next draft" || d.draft.sending || len(d.comments) != 2 || d.comments[0].ID != comment.ID {
		t.Fatal("stale list dropped the confirmed comment or the send cleared the next draft")
	}
	d.draft.input.Set(comment.Body)
	m.sendBoardComment(d)
	m.resetBoardLocked()
	m.board.detail = &boardDetail{id: item.ID, draft: &boardDraft{input: ui.NewSignal("private")}}
	deliver()
	if len(m.board.detail.comments) != 0 || m.board.detail.draft.input.Peek() != "private" {
		t.Fatal("a late comment appeared under the same ID in another workspace")
	}
}

func TestBoardSourceResolvesUncachedMessageWithoutRedirectingAfterClose(t *testing.T) {
	msg := protocol.MessageDto{ID: "msg_old", ConversationID: "cnv_other", Seq: 42}
	item := protocol.WorkItemDto{ID: "wrk_a", SourceConversationID: &msg.ConversationID, SourceMessageIds: []string{msg.ID}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/conversations/cnv_other/threads/msg_old":
			_ = json.NewEncoder(w).Encode(protocol.ThreadResponse{RootMessage: msg})
		case "/api/v1/conversations/cnv_other/messages":
			if r.URL.Query().Get("around_seq") != "42" {
				t.Error("source navigation requested the latest messages instead of the original context")
			}
			_ = json.NewEncoder(w).Encode(protocol.MessagesPageResponse{Items: []protocol.MessageDto{msg}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	m, deliver := newChatTestModel(t, server.URL)
	m.WorkItems = []protocol.WorkItemDto{item}
	locate := func() {
		m.board.detail = &boardDetail{id: item.ID, draft: &boardDraft{input: ui.NewSignal("")}}
		m.locateBoardSource(m.board.detail, *item.SourceConversationID, item.SourceMessageIds[0])
	}
	locate()
	m.closeBoardItem()
	deliver()
	if m.ActiveConvID != "cnv_eng" {
		t.Fatal("a stale source lookup redirected the user after closing the task")
	}
	locate()
	deliver()
	deliver()
	if m.ActiveConvID != msg.ConversationID || m.contextView.target != msg.ID || len(m.visibleMessages()) != 1 || m.visibleMessages()[0].Seq != msg.Seq {
		t.Fatal("source did not open the exact historical message")
	}
}
