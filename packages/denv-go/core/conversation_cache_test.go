package core

import (
	"slices"
	"testing"

	"tinadec.dev/denv/go-sdk/protocol"
)

func TestUnlistedConversationIDsIncludesLocalOnlyGroupsInCurrentScope(t *testing.T) {
	dir := t.TempDir()
	s := NewLocalStore(dir)
	s.SwitchScope("server|one|me")
	s.SaveConversations([]protocol.ConversationDto{{ID: "listed"}, {ID: "overlap"}, {ID: "dmc_direct"}, {}})
	s.MergeMessages("history", []protocol.MessageDto{{ID: "cached", Seq: 1}}, false)
	s.MergeMessages("dm_legacy", []protocol.MessageDto{{ID: "private", Seq: 1}}, false)
	for _, id := range []string{"sending", "overlap", "dmc_private"} {
		if _, err := s.QueueDraft(id, OutboxItem{ConvID: id, SenderID: "me"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"draft", "overlap", ThreadDraftKey("topic", "root"), ThreadDraftKey("topic", "second"),
		"dm_legacy", ThreadDraftKey("dmc_direct", "root"), "thread:orphan", "thread//root", "thread/incomplete", "thread/empty/"} {
		s.SaveDraft(key, "keep")
	}
	check := func() {
		t.Helper()
		got := s.UnlistedConversationIDs()
		slices.Sort(got)
		if !slices.Equal(got, []string{"draft", "history", "sending", "topic"}) || s.Draft("thread:orphan") != "keep" {
			t.Fatalf("wrong groups or consumed legacy draft: %v", got)
		}
	}
	check()
	s.SwitchScope("server|two|me")
	s.SaveDraft("other", "text")
	if got := s.UnlistedConversationIDs(); !slices.Equal(got, []string{"other"}) {
		t.Fatalf("groups leaked across scopes: %v", got)
	}
	s = NewLocalStore(dir)
	s.SwitchScope("server|one|me")
	check()
}

func TestHiddenSendRequiresMatchingReceipt(t *testing.T) {
	dir := t.TempDir()
	s := NewLocalStore(dir)
	s.SwitchScope("me")
	send, err := s.QueueDraft(ThreadDraftKey("a", "root"), OutboxItem{ConvID: "a", SenderID: "me", ThreadRootID: "root", Body: "draft"})
	if err != nil {
		t.Fatal(err)
	}
	msg := send.ToOptimisticMessage()
	msg.ID = "accepted"
	for _, change := range []func(*protocol.MessageDto){
		func(m *protocol.MessageDto) { m.SenderID = "peer" },
		func(m *protocol.MessageDto) { m.ConversationID = "b" },
		func(m *protocol.MessageDto) { m.ClientMsgID = "other" },
		func(m *protocol.MessageDto) { m.ThreadRootID = nil },
	} {
		other := msg
		change(&other)
		s.ConfirmHiddenSend(&other)
		if _, ok := s.FindOutbox("a", send.LocalID); !ok {
			t.Fatalf("unrelated receipt consumed the send: %+v", other)
		}
	}
	s.ConfirmHiddenSend(&msg)
	s.ConfirmHiddenSend(&msg)
	cold := NewLocalStore(dir).SwitchScope("me")
	if len(cold.Outbox) != 0 || len(cold.MessagesByConv) != 0 {
		t.Fatal("hidden acknowledgment must retire only the pending send")
	}
}

func TestClosedThreadDraftOutsideWindowSurvivesOnlyWhileJoined(t *testing.T) {
	dir := t.TempDir()
	s := NewLocalStore(dir)
	s.SwitchScope("one")
	s.SaveDraft("thread:old", "before upgrade")
	s.SaveDraft("thread:unidentified", "unknown group")
	if s.LoadThreadDraft("cnv_a", "old") != "before upgrade" {
		t.Fatal("verified root lost its legacy draft")
	}
	s.SaveDraft(ThreadDraftKey("cnv_a", "offscreen"), "first")
	s.SaveDraft(ThreadDraftKey("cnv_ab", "offscreen"), "second")
	s = NewLocalStore(dir)
	s.SwitchScope("one")
	if s.Draft("thread:old") != "" || s.LoadThreadDraft("cnv_a", "old") != "before upgrade" || s.LoadThreadDraft("cnv_a", "offscreen") != "first" {
		t.Fatal("closed thread drafts did not survive restart")
	}
	if err := s.ForgetConversation("cnv_a", ""); err != nil {
		t.Fatal(err)
	}
	snap := NewLocalStore(dir).SwitchScope("one")
	if len(snap.Drafts) != 2 || snap.Drafts[ThreadDraftKey("cnv_ab", "offscreen")] != "second" || snap.Drafts["thread:unidentified"] != "unknown group" {
		t.Fatalf("wrong drafts after leave: %+v", snap.Drafts)
	}
}

func TestForgetConversationClearsTargetAndKeepsOthersAcrossRestartAndAccounts(t *testing.T) {
	dir := t.TempDir()
	const (
		scopeA    = "https://denv.example|chn_1|usr_1"
		scopeB    = "https://denv.example|chn_1|usr_2"
		targetID  = "conv_target"
		keepID    = "conv_keep"
		rootMsgID = "msg_root"
		replyID   = "msg_reply"
	)
	activeRoot := "search_root"
	cachedRoot := "root_outside_window"
	sendingRoot := "outbox_sending_root"
	failedRoot := "outbox_failed_root"

	store := NewLocalStore(dir)

	// Account A starts with the target conversation, an unrelated conversation,
	// messages for both, drafts keyed by conversation/thread/message, and both
	// sending and failed outbox entries.
	store.SwitchScope(scopeA)
	store.SaveConversations([]protocol.ConversationDto{
		{ID: targetID, Title: "target"},
		{ID: keepID, Title: "keep"},
	})
	store.MergeMessages(targetID, []protocol.MessageDto{
		{ID: rootMsgID, ConversationID: targetID, Seq: 1, SenderID: "peer", ClientMsgID: "peer-1", BodyText: "root"},
		{ID: replyID, ConversationID: targetID, Seq: 2, SenderID: "peer", ClientMsgID: "peer-2", BodyText: "reply", ThreadRootID: &cachedRoot},
	}, false)
	store.MergeMessages(keepID, []protocol.MessageDto{
		{ID: "keep_msg", ConversationID: keepID, Seq: 1, SenderID: "peer", ClientMsgID: "keep-1", BodyText: "keep"},
	}, false)

	store.SaveDraft(targetID, "target main draft")
	store.SaveDraft("thread:"+activeRoot, "active thread draft")
	store.SaveDraft("thread:"+rootMsgID, "cached root draft")
	store.SaveDraft("thread:"+replyID, "cached reply draft")
	store.SaveDraft("thread:"+cachedRoot, "cached thread root draft")
	store.SaveDraft("thread:"+sendingRoot, "sending thread draft")
	store.SaveDraft("thread:"+failedRoot, "failed thread draft")
	store.SaveDraft(keepID, "keep main draft")
	store.SaveDraft("thread:keep_msg", "keep thread draft")

	sending, err := store.QueueDraft("composer:sending", OutboxItem{ConvID: targetID, SenderID: "me", ThreadRootID: sendingRoot, Body: "still sending"})
	if err != nil {
		t.Fatal(err)
	}
	failed, err := store.QueueDraft("composer:failed", OutboxItem{ConvID: targetID, SenderID: "me", ThreadRootID: failedRoot, Body: "failed send"})
	if err != nil {
		t.Fatal(err)
	}
	if !store.MarkOutboxFailed(targetID, failed.LocalID, "network down") {
		t.Fatal("failed to mark target outbox item failed")
	}
	keepOutbox, err := store.QueueDraft("composer:keep", OutboxItem{ConvID: keepID, SenderID: "me", Body: "keep outbox"})
	if err != nil {
		t.Fatal(err)
	}
	if !store.MarkOutboxFailed(keepID, keepOutbox.LocalID, "network down") {
		t.Fatal("failed to mark keep outbox item failed")
	}

	// Account B has a same-named conversation with the exact same ID and its own
	// local state; forgetting in account A must not touch it.
	store.SwitchScope(scopeB)
	store.SaveConversations([]protocol.ConversationDto{{ID: targetID, Title: "other account target"}})
	store.MergeMessages(targetID, []protocol.MessageDto{
		{ID: "b_msg", ConversationID: targetID, Seq: 1, SenderID: "peer-b", ClientMsgID: "b-1", BodyText: "account b message"},
	}, false)
	store.SaveDraft(targetID, "account b main draft")
	store.SaveDraft("thread:b_root", "account b thread draft")
	bOutbox, err := store.QueueDraft("composer:b", OutboxItem{ConvID: targetID, SenderID: "me-b", Body: "account b outbox"})
	if err != nil {
		t.Fatal(err)
	}
	if !store.MarkOutboxFailed(targetID, bOutbox.LocalID, "network down") {
		t.Fatal("failed to mark account B outbox item failed")
	}

	// Forget only the target conversation in account A.
	store.SwitchScope(scopeA)
	if err := store.ForgetConversation(targetID, activeRoot); err != nil {
		t.Fatal(err)
	}

	// In-memory state of account A.
	if msgs := store.GetMessages(targetID); len(msgs) != 0 {
		t.Fatalf("target messages survived forget: %+v", msgs)
	}
	if msgs := store.GetMessages(keepID); len(msgs) != 2 || msgs[0].ID != "keep_msg" || msgs[1].BodyText != "keep outbox" {
		t.Fatalf("unrelated messages changed: %+v", msgs)
	}
	if got := store.Draft(targetID); got != "" {
		t.Fatalf("target main draft survived forget: %q", got)
	}
	goneDrafts := []string{
		"thread:" + activeRoot,
		"thread:" + rootMsgID,
		"thread:" + replyID,
		"thread:" + cachedRoot,
		"thread:" + sendingRoot,
		"thread:" + failedRoot,
	}
	for _, key := range goneDrafts {
		if got := store.Draft(key); got != "" {
			t.Fatalf("target draft %q survived forget: %q", key, got)
		}
	}
	if got := store.Draft(keepID); got != "keep main draft" {
		t.Fatalf("unrelated main draft changed: %q", got)
	}
	if got := store.Draft("thread:keep_msg"); got != "keep thread draft" {
		t.Fatalf("unrelated thread draft changed: %q", got)
	}
	if _, ok := store.FindOutbox(targetID, sending.LocalID); ok {
		t.Fatal("sending outbox item survived forget")
	}
	if _, ok := store.FindOutbox(targetID, failed.LocalID); ok {
		t.Fatal("failed outbox item survived forget")
	}
	if got := store.OutboxMapForConv(targetID); len(got) != 0 {
		t.Fatalf("target outbox not empty after forget: %+v", got)
	}
	if got := store.OutboxMapForConv(keepID); len(got) != 1 || got[keepOutbox.LocalID].Body != "keep outbox" {
		t.Fatalf("unrelated outbox changed: %+v", got)
	}

	// Restart: a fresh store reloads account A from the same cache directory.
	cold := NewLocalStore(dir)
	snapA := cold.SwitchScope(scopeA)
	if len(snapA.Conversations) != 1 || snapA.Conversations[0].ID != keepID {
		t.Fatalf("persisted conversations after forget: %+v", snapA.Conversations)
	}
	if got := cold.GetMessages(targetID); len(got) != 0 {
		t.Fatalf("persisted target messages survived forget: %+v", got)
	}
	if got := cold.GetMessages(keepID); len(got) != 2 || got[0].ID != "keep_msg" || got[1].BodyText != "keep outbox" {
		t.Fatalf("persisted unrelated messages changed: %+v", got)
	}
	if len(snapA.Drafts) != 2 || snapA.Drafts[keepID] != "keep main draft" || snapA.Drafts["thread:keep_msg"] != "keep thread draft" {
		t.Fatalf("persisted drafts changed: %+v", snapA.Drafts)
	}
	for _, key := range append([]string{targetID}, goneDrafts...) {
		if got, ok := snapA.Drafts[key]; ok {
			t.Fatalf("persisted draft %q survived forget: %q", key, got)
		}
	}
	if len(snapA.Outbox) != 1 || snapA.Outbox[0].ConvID != keepID || snapA.Outbox[0].LocalID != keepOutbox.LocalID {
		t.Fatalf("persisted outbox changed: %+v", snapA.Outbox)
	}
	if previews := cold.FailedOutboxPreviews(); len(previews) != 1 || previews[keepID] != "keep outbox" {
		t.Fatalf("persisted failed previews changed: %+v", previews)
	}

	// Switching to account B still finds its same-named conversation complete.
	snapB := cold.SwitchScope(scopeB)
	if len(snapB.Conversations) != 1 || snapB.Conversations[0].ID != targetID || snapB.Conversations[0].Title != "other account target" {
		t.Fatalf("account B conversations changed: %+v", snapB.Conversations)
	}
	if got := cold.GetMessages(targetID); len(got) != 2 || got[0].ID != "b_msg" || got[1].BodyText != "account b outbox" {
		t.Fatalf("account B messages changed: %+v", got)
	}
	if len(snapB.Drafts) != 2 || snapB.Drafts[targetID] != "account b main draft" || snapB.Drafts["thread:b_root"] != "account b thread draft" {
		t.Fatalf("account B drafts changed: %+v", snapB.Drafts)
	}
	if len(snapB.Outbox) != 1 || snapB.Outbox[0].LocalID != bOutbox.LocalID || snapB.Outbox[0].Body != "account b outbox" || snapB.Outbox[0].Status != OutboxFailed {
		t.Fatalf("account B outbox changed: %+v", snapB.Outbox)
	}
	if previews := cold.FailedOutboxPreviews(); len(previews) != 1 || previews[targetID] != "account b outbox" {
		t.Fatalf("account B failed previews changed: %+v", previews)
	}
}
