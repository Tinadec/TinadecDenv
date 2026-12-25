package work_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
	"tinadec.dev/denv/server/internal/work"
)

var (
	_ im.AgentTrigger = (*work.Service)(nil)
	_ work.IMBridge   = (*im.Service)(nil)
)

type mockExecBroadcaster struct {
	mu               sync.Mutex
	workerOnline     bool
	workUpdates      []protocol.ExecWorkUpdatedPayload
	taskAssigns      []protocol.ExecTaskAssignPayload
	approvalReqs     []protocol.ExecApprovalRequestedPayload
	approvalDecideds []protocol.ExecApprovalDecidedPayload
	taskFinisheds    []protocol.ExecTaskFinishedPayload
	closedStreams    []string
}

func (b *mockExecBroadcaster) BroadcastWorkUpdated(_ string, p protocol.ExecWorkUpdatedPayload) {
	b.mu.Lock()
	b.workUpdates = append(b.workUpdates, p)
	b.mu.Unlock()
}

func (b *mockExecBroadcaster) SendTaskAssignToWorker(_, _, _ string, p protocol.ExecTaskAssignPayload) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.workerOnline {
		return false
	}
	b.taskAssigns = append(b.taskAssigns, p)
	return true
}

func (b *mockExecBroadcaster) SendApprovalRequested(_ string, _ []string, p protocol.ExecApprovalRequestedPayload) {
	b.mu.Lock()
	b.approvalReqs = append(b.approvalReqs, p)
	b.mu.Unlock()
}

func (b *mockExecBroadcaster) SendApprovalDecidedToWorker(_, _, _ string, p protocol.ExecApprovalDecidedPayload) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.workerOnline {
		return false
	}
	b.approvalDecideds = append(b.approvalDecideds, p)
	return true
}

func (b *mockExecBroadcaster) BroadcastTaskFinished(_ string, p protocol.ExecTaskFinishedPayload) {
	b.mu.Lock()
	b.taskFinisheds = append(b.taskFinisheds, p)
	b.mu.Unlock()
}

func (b *mockExecBroadcaster) CloseExecutionStreams(execID string) {
	b.mu.Lock()
	b.closedStreams = append(b.closedStreams, execID)
	b.mu.Unlock()
}

type mockWorkHooks struct {
	mu          sync.Mutex
	approvals   []protocol.ApprovalRequestDto
	workChanges []protocol.WorkItemDto
}

func (h *mockWorkHooks) OnApprovalRequested(_ context.Context, apr protocol.ApprovalRequestDto) {
	h.mu.Lock()
	h.approvals = append(h.approvals, apr)
	h.mu.Unlock()
}

func (h *mockWorkHooks) OnWorkItemChanged(_ context.Context, item protocol.WorkItemDto, _ bool, _ *string) {
	h.mu.Lock()
	h.workChanges = append(h.workChanges, item)
	h.mu.Unlock()
}

func setupWorkFixture(t *testing.T) (*sqlitestore.SQLiteStore, *im.Service, *work.Service, *mockExecBroadcaster, *mockWorkHooks, *atomic.Int64, string) {
	t.Helper()
	ctx := context.Background()
	nowMs := new(atomic.Int64)
	nowMs.Store(1795762800000)

	dbPath := filepath.Join(t.TempDir(), "work_test.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}

	imSvc, err := im.NewService(im.ServiceConfig{
		Store:   st,
		Gate:    gate,
		DataDir: t.TempDir(),
		Clock:   nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	actResp, err := imSvc.ActivateChannel(ctx, "usr_owner", protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfficialBind,
		Name: strPtr("WorkChannel"),
	})
	if err != nil {
		t.Fatal(err)
	}
	chID := actResp.Channel.ID

	bcast := &mockExecBroadcaster{workerOnline: true}
	hooks := &mockWorkHooks{}
	workSvc, err := work.NewService(work.ServiceConfig{
		Store:       st,
		Gate:        gate,
		IM:          imSvc,
		Hooks:       hooks,
		Broadcaster: bcast,
		Clock:       nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	imSvc.SetAgentTrigger(workSvc)

	return st, imSvc, workSvc, bcast, hooks, nowMs, chID
}

func TestWork_StrictDecoders_Views_Milestones_DAGCycle(t *testing.T) {
	ctx := context.Background()
	st, imSvc, workSvc, bcast, hooks, _, chID := setupWorkFixture(t)

	// Reject legacy start_date / due_date aliases
	if _, err := work.DecodeCreateWorkItemRequest([]byte(`{"title":"bad","start_date":123}`)); !errors.Is(err, work.ErrValidation) {
		t.Fatalf("expected ErrValidation for legacy start_date, got %v", err)
	}
	if _, err := work.DecodePatchWorkItemRequest([]byte(`{"due_date":456}`)); !errors.Is(err, work.ErrValidation) {
		t.Fatalf("expected ErrValidation for legacy due_date, got %v", err)
	}

	// Create milestone
	mls, err := workSvc.CreateMilestone(ctx, chID, "usr_owner", protocol.CreateWorkMilestoneRequest{
		Title:      "M2.3 Release",
		TargetDate: 1796000000000,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create 3 work items -> verify sequential #1, #2, #3 in DB and start_at <= due_at guard
	start := int64(1795800000000)
	due := int64(1795900000000)
	if _, err := workSvc.CreateWorkItem(ctx, chID, "usr_owner", protocol.CreateWorkItemRequest{
		Title:   "Bad Dates",
		StartAt: &due,
		DueAt:   &start,
	}); !errors.Is(err, work.ErrValidation) {
		t.Fatalf("expected ErrValidation when start_at > due_at, got %v", err)
	}

	wA, err := workSvc.CreateWorkItem(ctx, chID, "usr_owner", protocol.CreateWorkItemRequest{
		Title:       "Item A",
		MilestoneID: &mls.ID,
		StartAt:     &start,
		DueAt:       &due,
		Labels:      []string{"backend"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wB, err := workSvc.CreateWorkItem(ctx, chID, "usr_owner", protocol.CreateWorkItemRequest{
		Title:  "Item B",
		Labels: []string{"frontend"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wC, err := workSvc.CreateWorkItem(ctx, chID, "usr_owner", protocol.CreateWorkItemRequest{
		Title: "Item C",
	})
	if err != nil {
		t.Fatal(err)
	}

	var maxNum int32
	if err := st.DB().QueryRowContext(ctx, `SELECT MAX(number) FROM work_items WHERE channel_id = ?`, chID).Scan(&maxNum); err != nil || maxNum != 3 {
		t.Fatalf("expected sequential max number 3, got %d err=%v", maxNum, err)
	}

	// Patch work item
	inProg := protocol.WorkItemStatusInProgress
	pct := int32(50)
	patched, err := workSvc.PatchWorkItem(ctx, chID, "usr_owner", wA.ID, protocol.PatchWorkItemRequest{
		Status:      &inProg,
		ProgressPct: &pct,
	})
	if err != nil || patched.Status != protocol.WorkItemStatusInProgress || patched.ProgressPct != 50 {
		t.Fatalf("PatchWorkItem failed: %+v err=%v", patched, err)
	}
	if len(hooks.workChanges) < 4 || len(bcast.workUpdates) < 5 {
		t.Fatalf("expected hooks and work_updated broadcasts, got hooks=%d bcast=%d", len(hooks.workChanges), len(bcast.workUpdates))
	}

	// Gantt DAG cycle guard: A -> B, B -> C, attempt C -> A (cycle), attempt A -> A (self-loop)
	depAB, err := workSvc.CreateDependency(ctx, chID, "usr_owner", protocol.CreateWorkDependencyRequest{
		PredecessorID: wA.ID,
		SuccessorID:   wB.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workSvc.CreateDependency(ctx, chID, "usr_owner", protocol.CreateWorkDependencyRequest{
		PredecessorID: wB.ID,
		SuccessorID:   wC.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := workSvc.CreateDependency(ctx, chID, "usr_owner", protocol.CreateWorkDependencyRequest{
		PredecessorID: wC.ID,
		SuccessorID:   wA.ID,
	}); !errors.Is(err, work.ErrDependencyCycle) {
		t.Fatalf("expected ErrDependencyCycle on C->A, got %v", err)
	}
	if _, err := workSvc.CreateDependency(ctx, chID, "usr_owner", protocol.CreateWorkDependencyRequest{
		PredecessorID: wA.ID,
		SuccessorID:   wA.ID,
	}); !errors.Is(err, work.ErrDependencyCycle) {
		t.Fatalf("expected ErrDependencyCycle on A->A, got %v", err)
	}
	// Duplicate edge A->B rejected as conflict
	if _, err := workSvc.CreateDependency(ctx, chID, "usr_owner", protocol.CreateWorkDependencyRequest{
		PredecessorID: wA.ID,
		SuccessorID:   wB.ID,
	}); !errors.Is(err, work.ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate edge, got %v", err)
	}

	// Guest whitelist filtering in QueryViews
	guestInv, err := imSvc.CreateInvite(ctx, chID, "usr_owner", protocol.CreateInviteRequest{
		BaseRole:           protocol.InviteRoleGuest,
		VisibleWorkItemIds: []string{wA.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := imSvc.JoinChannel(ctx, chID, auth.Principal{UserID: "usr_guest", Handle: "g", DisplayName: "Guest"}, protocol.JoinChannelRequest{InviteCode: guestInv.InviteCode}); err != nil {
		t.Fatal(err)
	}
	guestViews, err := workSvc.QueryViews(ctx, chID, "usr_guest", work.QueryViewsParams{})
	if err != nil || len(guestViews.Items) != 1 || guestViews.Items[0].ID != wA.ID || len(guestViews.Dependencies) != 0 || len(guestViews.Milestones) != 0 {
		t.Fatalf("guest QueryViews leak detected: %+v err=%v", guestViews, err)
	}

	// Delete dependency A->B frees C->A
	if _, err := workSvc.DeleteDependency(ctx, chID, "usr_owner", depAB.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := workSvc.CreateDependency(ctx, chID, "usr_owner", protocol.CreateWorkDependencyRequest{
		PredecessorID: wC.ID,
		SuccessorID:   wA.ID,
	}); err != nil {
		t.Fatalf("C->A should succeed after A->B deleted: %v", err)
	}
}

func TestWorkItemFromThreadReply(t *testing.T) {
	ctx := context.Background()
	_, chat, svc, _, _, _, cid := setupWorkFixture(t)
	const conv, user = "cnv_general", "usr_owner"
	send := func(text string, root *string) protocol.MessageDto {
		t.Helper()
		msg, _, err := chat.SendMessage(ctx, cid, conv, user, protocol.MessageSenderKindUser, im.SendMessageInput{
			ClientMsgID: text, BodyText: text, ThreadRootID: root,
		})
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	root := send("root", nil)
	other := send("other", nil)
	reply := send("reply", &root.ID)
	item, err := svc.CreateWorkItem(ctx, cid, user, protocol.CreateWorkItemRequest{
		Title: "Follow up", SourceConversationID: strPtr(conv), SourceMessageIds: []string{reply.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Fetch only the card. The source reply is on an earlier page.
	thread, err := chat.GetThread(ctx, cid, user, conv, root.ID, &reply.Seq, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(thread.Replies) != 1 || thread.Replies[0].Kind != protocol.MessageKindWorkCard ||
		thread.Replies[0].ReplyToID == nil || *thread.Replies[0].ReplyToID != reply.ID {
		t.Fatalf("missing work card replying to the selected message: %+v", thread.Replies)
	}
	if len(thread.LinkedWorkItems) != 1 || thread.LinkedWorkItems[0].ID != item.ID {
		t.Fatalf("missing linked item: %+v", thread.LinkedWorkItems)
	}
	unrelated, err := chat.GetThread(ctx, cid, user, conv, other.ID, nil, 10)
	if err != nil || len(unrelated.LinkedWorkItems) != 0 {
		t.Fatalf("unrelated thread: %+v, err=%v", unrelated.LinkedWorkItems, err)
	}
}

func TestWork_3ChatToTaskPaths_And_A2ALeaseApprovalsOutboxSweeper(t *testing.T) {
	ctx := context.Background()
	st, imSvc, workSvc, bcast, hooks, nowMs, chID := setupWorkFixture(t)

	// Seed member + worker device + 2 agents (mention_only & autonomous_observe)
	memInv, _ := imSvc.CreateInvite(ctx, chID, "usr_owner", protocol.CreateInviteRequest{BaseRole: protocol.InviteRoleMember})
	_, _ = imSvc.JoinChannel(ctx, chID, auth.Principal{UserID: "usr_req", Handle: "req", DisplayName: "Requester"}, protocol.JoinChannelRequest{InviteCode: memInv.InviteCode})

	_, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID:          "dev_worker_1",
		ChannelID:   chID,
		OwnerUserID: "usr_owner",
		DisplayName: "CoreDev",
		OSPlatform:  "windows",
		CreatedAt:   nowMs.Load(),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	agCoder, err := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID:               "agt_coder",
		ChannelID:        chID,
		OwnerUserID:      "usr_owner",
		WorkerDeviceID:   "dev_worker_1",
		CoreAgentSlug:    "coder",
		Handle:           "coder",
		DisplayName:      "Coder",
		DefaultReplyMode: protocol.AgentReplyModeMentionOnly,
		ApprovalTarget:   protocol.ApprovalTargetOwner,
		State:            protocol.AgentStateActive,
		CreatedAt:        nowMs.Load(),
		UpdatedAt:        nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}
	agObserver, err := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID:               "agt_obs",
		ChannelID:        chID,
		OwnerUserID:      "usr_owner",
		WorkerDeviceID:   "dev_worker_1",
		CoreAgentSlug:    "observer",
		Handle:           "observer",
		DisplayName:      "Observer",
		DefaultReplyMode: protocol.AgentReplyModeAutonomousObserve,
		ApprovalTarget:   protocol.ApprovalTargetOwner,
		State:            protocol.AgentStateActive,
		CreatedAt:        nowMs.Load(),
		UpdatedAt:        nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Path 3: Create conversation with autonomous_observe agent -> human message produces is_autonomous_output agent_report
	obsConv, err := imSvc.CreateConversation(ctx, chID, "usr_owner", protocol.CreateConversationRequest{
		Kind:               protocol.ConversationKindGroup,
		Title:              "Observe Ops",
		AutonomousAgentIds: []string{agObserver.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := imSvc.SendMessage(ctx, chID, obsConv.ID, "usr_req", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_obs_human",
		BodyText:    "Build failed on release branch",
	}); err != nil {
		t.Fatal(err)
	}
	obsPage, _ := imSvc.ListMessages(ctx, chID, "usr_owner", obsConv.ID, nil, nil, 10)
	if len(obsPage.Items) != 2 || obsPage.Items[1].Kind != protocol.MessageKindAgentReport || !im.IsAutonomousOutput(obsPage.Items[1]) {
		t.Fatalf("Path 3 expected agent_report with is_autonomous_output=true, got %+v", obsPage.Items)
	}

	// Path 1: Direct @Agent mention -> task_execution + exec.task_assign
	msg1, _, err := imSvc.SendMessage(ctx, chID, "cnv_general", "usr_req", protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: "c_path1",
		BodyText:    "@coder please fix unit test",
		Mentions:    []protocol.MessageMentionDto{{Kind: protocol.PrincipalKindAgent, ID: agCoder.ID}},
	})
	if err != nil {
		t.Fatalf("Path 1 SendMessage failed: %v", err)
	}
	if len(bcast.taskAssigns) != 1 || bcast.taskAssigns[0].TriggerMessageID == nil || *bcast.taskAssigns[0].TriggerMessageID != msg1.ID {
		t.Fatalf("expected 1 task_assign from Path 1, got %+v", bcast.taskAssigns)
	}
	if err := workSvc.AckExecutionDelivered(ctx, bcast.taskAssigns[0].ExecutionID); err != nil {
		t.Fatal(err)
	}

	// Path 2: Message-to-Task with offline worker (tests outbox replay + work_card + approval + G3/G4/G5)
	bcast.mu.Lock()
	bcast.workerOnline = false
	bcast.mu.Unlock()

	agentKind := protocol.PrincipalKindAgent
	wrk2, err := workSvc.CreateWorkItem(ctx, chID, "usr_req", protocol.CreateWorkItemRequest{
		Title:                "Fix bug from message",
		AssigneeKind:         &agentKind,
		AssigneeID:           &agCoder.ID,
		SourceConversationID: strPtr("cnv_general"),
		SourceMessageIds:     []string{msg1.ID},
	})
	if err != nil {
		t.Fatalf("Path 2 CreateWorkItem failed: %v", err)
	}
	genMsgs, _ := imSvc.ListMessages(ctx, chID, "usr_owner", "cnv_general", nil, nil, 10)
	hasWorkCard := false
	for _, gm := range genMsgs.Items {
		if gm.Kind == protocol.MessageKindWorkCard {
			hasWorkCard = true
		}
	}
	if !hasWorkCard {
		t.Fatalf("Path 2 expected work_card message in conversation")
	}

	// Worker reconnect outbox should contain the queued Path 2 task_assign
	assigns, decisions, err := workSvc.PendingWorkerOutbox(ctx, chID, "dev_worker_1")
	if err != nil || len(assigns) != 1 || len(decisions) != 0 {
		t.Fatalf("expected 1 pending task_assign in outbox, got assigns=%d decisions=%d err=%v", len(assigns), len(decisions), err)
	}
	p2Assign := assigns[0]
	if p2Assign.WorkItemID == nil || *p2Assign.WorkItemID != wrk2.ID {
		t.Fatalf("expected outbox assign linked to %s, got %+v", wrk2.ID, p2Assign)
	}
	if err := workSvc.AckExecutionDelivered(ctx, p2Assign.ExecutionID); err != nil {
		t.Fatal(err)
	}

	// G3 Lease Renew validation checks
	// Wrong device -> 403
	if _, err := workSvc.RenewLease(ctx, chID, "dev_other", protocol.ExecLeaseRenewPayload{
		ExecutionID: p2Assign.ExecutionID,
		LeaseID:     p2Assign.LeaseID,
		LeaseToken:  p2Assign.LeaseToken,
		Phase:       protocol.ExecutionPhaseExecuting,
	}); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for wrong device, got %v", err)
	}
	// Wrong token -> invalid_lease
	if _, err := workSvc.RenewLease(ctx, chID, "dev_worker_1", protocol.ExecLeaseRenewPayload{
		ExecutionID: p2Assign.ExecutionID,
		LeaseID:     p2Assign.LeaseID,
		LeaseToken:  "bad_token",
		Phase:       protocol.ExecutionPhaseExecuting,
	}); !errors.Is(err, work.ErrInvalidLease) {
		t.Fatalf("expected ErrInvalidLease for wrong token, got %v", err)
	}
	// Valid renew advances lease +45s
	nowMs.Add(15_000)
	renewed, err := workSvc.RenewLease(ctx, chID, "dev_worker_1", protocol.ExecLeaseRenewPayload{
		ExecutionID: p2Assign.ExecutionID,
		LeaseID:     p2Assign.LeaseID,
		LeaseToken:  p2Assign.LeaseToken,
		Phase:       protocol.ExecutionPhaseExecuting,
	})
	if err != nil || renewed.LeaseExpiresAt != nowMs.Load()+work.DefaultLeaseDurationMs {
		t.Fatalf("RenewLease failed: %+v err=%v", renewed, err)
	}

	// RequestApproval -> approval_card + awaiting_approval + OnApprovalRequested
	aprReq, err := workSvc.RequestApproval(ctx, chID, "dev_worker_1", protocol.ExecApprovalRequestedPayload{
		ExecutionID:         p2Assign.ExecutionID,
		CorePermissionReqID: "cperm_1",
		ToolName:            "fs.write_file",
		RiskLevel:           protocol.ApprovalRiskLevelHigh,
	})
	if err != nil || aprReq.ApprovalID == nil || len(hooks.approvals) != 1 {
		t.Fatalf("RequestApproval failed: %+v err=%v hooks=%d", aprReq, err, len(hooks.approvals))
	}
	approvalID := *aprReq.ApprovalID

	// G4: FinishTask(completed) blocked while approval is pending!
	if _, err := workSvc.FinishTask(ctx, chID, "dev_worker_1", protocol.ExecTaskFinishedPayload{
		ExecutionID:     p2Assign.ExecutionID,
		Status:          protocol.ExecutionTerminalStatusCompleted,
		ResultSummaryMD: "premature",
	}); !errors.Is(err, work.ErrApprovalPending) {
		t.Fatalf("expected ErrApprovalPending, got %v", err)
	}

	// Non-eligible requester cannot approve when approval_target="owner"
	if _, _, err := workSvc.DecideApproval(ctx, chID, "usr_req", protocol.ExecApprovalDecidedPayload{
		ApprovalID:     approvalID,
		ExecutionID:    p2Assign.ExecutionID,
		Decision:       protocol.ApprovalDecisionValueApproved,
		IdempotencyKey: "idem_req",
	}); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-eligible approver, got %v", err)
	}

	// Owner approves (worker offline -> queued in DB undelivered approvals)
	scopeOnce := protocol.ApprovalScopeValueOnce
	decOut, dedup, err := workSvc.DecideApproval(ctx, chID, "usr_owner", protocol.ExecApprovalDecidedPayload{
		ApprovalID:     approvalID,
		ExecutionID:    p2Assign.ExecutionID,
		Decision:       protocol.ApprovalDecisionValueApproved,
		Scope:          &scopeOnce,
		IdempotencyKey: "idem_1",
	})
	if err != nil || dedup || decOut.Decision != protocol.ApprovalDecisionValueApproved {
		t.Fatalf("DecideApproval failed: %+v dedup=%v err=%v", decOut, dedup, err)
	}

	// Idempotent replay with same key & decision/scope succeeds
	_, dedupReplay, err := workSvc.DecideApproval(ctx, chID, "usr_owner", protocol.ExecApprovalDecidedPayload{
		ApprovalID:     approvalID,
		ExecutionID:    p2Assign.ExecutionID,
		Decision:       protocol.ApprovalDecisionValueApproved,
		Scope:          &scopeOnce,
		IdempotencyKey: "idem_1",
	})
	if err != nil || !dedupReplay {
		t.Fatalf("expected idempotent approval replay, got dedup=%v err=%v", dedupReplay, err)
	}

	// G5: Same idempotency_key with conflicting decision -> 409 approval_already_decided
	if _, _, err := workSvc.DecideApproval(ctx, chID, "usr_owner", protocol.ExecApprovalDecidedPayload{
		ApprovalID:     approvalID,
		ExecutionID:    p2Assign.ExecutionID,
		Decision:       protocol.ApprovalDecisionValueRejected,
		Scope:          &scopeOnce,
		IdempotencyKey: "idem_1",
	}); !errors.Is(err, work.ErrApprovalAlreadyDecided) {
		t.Fatalf("expected ErrApprovalAlreadyDecided on conflicting key replay, got %v", err)
	}

	// Undelivered approval is in worker outbox until ACKed
	_, undelivAprs, err := workSvc.PendingWorkerOutbox(ctx, chID, "dev_worker_1")
	if err != nil || len(undelivAprs) != 1 || undelivAprs[0].ApprovalID != approvalID {
		t.Fatalf("expected 1 undelivered approval in outbox, got %+v err=%v", undelivAprs, err)
	}
	if err := workSvc.AckApprovalDelivered(ctx, approvalID); err != nil {
		t.Fatal(err)
	}

	// FinishTask(completed) succeeds, updates work item to in_review + 100%, posts agent_report, closes streams
	fin, err := workSvc.FinishTask(ctx, chID, "dev_worker_1", protocol.ExecTaskFinishedPayload{
		ExecutionID:     p2Assign.ExecutionID,
		Status:          protocol.ExecutionTerminalStatusCompleted,
		ResultSummaryMD: "Fixed and verified.",
	})
	if err != nil || fin.Status != protocol.ExecutionTerminalStatusCompleted {
		t.Fatalf("FinishTask failed: %+v err=%v", fin, err)
	}
	updatedWrk2, _ := workSvc.GetWorkItem(ctx, chID, "usr_owner", wrk2.ID)
	if updatedWrk2.Status != protocol.WorkItemStatusInReview || updatedWrk2.ProgressPct != 100 {
		t.Fatalf("expected work item in_review 100%%, got %+v", updatedWrk2)
	}

	// G3/G4: Post-terminal RenewLease & FinishTask return 409 conflict
	if _, err := workSvc.RenewLease(ctx, chID, "dev_worker_1", protocol.ExecLeaseRenewPayload{
		ExecutionID: p2Assign.ExecutionID,
		LeaseID:     p2Assign.LeaseID,
		LeaseToken:  p2Assign.LeaseToken,
		Phase:       protocol.ExecutionPhaseExecuting,
	}); !errors.Is(err, work.ErrConflict) {
		t.Fatalf("expected ErrConflict on post-terminal RenewLease, got %v", err)
	}
	if _, err := workSvc.FinishTask(ctx, chID, "dev_worker_1", protocol.ExecTaskFinishedPayload{
		ExecutionID:     p2Assign.ExecutionID,
		Status:          protocol.ExecutionTerminalStatusCompleted,
		ResultSummaryMD: "dup",
	}); !errors.Is(err, work.ErrConflict) {
		t.Fatalf("expected ErrConflict on post-terminal FinishTask, got %v", err)
	}

	// Test G4 approval_rejected guard + G6 SweepExpiredLeases on Path 1 execution
	p1ExecID := bcast.taskAssigns[0].ExecutionID
	p1LeaseID := bcast.taskAssigns[0].LeaseID
	p1LeaseTok := bcast.taskAssigns[0].LeaseToken
	apr2, err := workSvc.RequestApproval(ctx, chID, "dev_worker_1", protocol.ExecApprovalRequestedPayload{
		ExecutionID:         p1ExecID,
		CorePermissionReqID: "cperm_2",
		ToolName:            "git_push",
		RiskLevel:           protocol.ApprovalRiskLevelCritical,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := workSvc.DecideApproval(ctx, chID, "usr_owner", protocol.ExecApprovalDecidedPayload{
		ApprovalID:     *apr2.ApprovalID,
		ExecutionID:    p1ExecID,
		Decision:       protocol.ApprovalDecisionValueRejected,
		IdempotencyKey: "idem_rej",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := workSvc.FinishTask(ctx, chID, "dev_worker_1", protocol.ExecTaskFinishedPayload{
		ExecutionID:     p1ExecID,
		Status:          protocol.ExecutionTerminalStatusCompleted,
		ResultSummaryMD: "should fail",
	}); !errors.Is(err, work.ErrApprovalRejected) {
		t.Fatalf("expected ErrApprovalRejected, got %v", err)
	}

	// Advance clock past 45s lease expiry -> RenewLease returns ErrLeaseExpired; Sweeper transitions to failed/lease_expired
	nowMs.Add(60_000)
	if _, err := workSvc.RenewLease(ctx, chID, "dev_worker_1", protocol.ExecLeaseRenewPayload{
		ExecutionID: p1ExecID,
		LeaseID:     p1LeaseID,
		LeaseToken:  p1LeaseTok,
		Phase:       protocol.ExecutionPhaseExecuting,
	}); !errors.Is(err, work.ErrLeaseExpired) {
		t.Fatalf("expected ErrLeaseExpired, got %v", err)
	}

	expired, err := workSvc.SweepExpiredLeases(ctx)
	if err != nil || len(expired) != 1 || expired[0].ID != p1ExecID {
		t.Fatalf("expected 1 swept execution %s, got %+v err=%v", p1ExecID, expired, err)
	}
	sweptRec, _ := st.GetTaskExecution(ctx, chID, p1ExecID)
	if sweptRec.Status != protocol.ExecutionStatusFailed || sweptRec.ErrorCode == nil || *sweptRec.ErrorCode != "lease_expired" {
		t.Fatalf("expected failed/lease_expired after sweep, got %+v", sweptRec)
	}
}

func TestWork_DiamondDAG_And_DecideApprovalExecutionIDMismatch(t *testing.T) {
	ctx := context.Background()
	st, _, workSvc, _, _, nowMs, chID := setupWorkFixture(t)

	wA, err := workSvc.CreateWorkItem(ctx, chID, "usr_owner", protocol.CreateWorkItemRequest{Title: "Diamond A"})
	if err != nil {
		t.Fatal(err)
	}
	wB, err := workSvc.CreateWorkItem(ctx, chID, "usr_owner", protocol.CreateWorkItemRequest{Title: "Diamond B"})
	if err != nil {
		t.Fatal(err)
	}
	wC, err := workSvc.CreateWorkItem(ctx, chID, "usr_owner", protocol.CreateWorkItemRequest{Title: "Diamond C"})
	if err != nil {
		t.Fatal(err)
	}
	wD, err := workSvc.CreateWorkItem(ctx, chID, "usr_owner", protocol.CreateWorkItemRequest{Title: "Diamond D"})
	if err != nil {
		t.Fatal(err)
	}

	// Diamond DAG: A->B, A->C, B->D, C->D must all succeed
	for _, edge := range [][2]string{{wA.ID, wB.ID}, {wA.ID, wC.ID}, {wB.ID, wD.ID}, {wC.ID, wD.ID}} {
		if _, err := workSvc.CreateDependency(ctx, chID, "usr_owner", protocol.CreateWorkDependencyRequest{
			PredecessorID: edge[0],
			SuccessorID:   edge[1],
		}); err != nil {
			t.Fatalf("diamond edge %s->%s should succeed, got %v", edge[0], edge[1], err)
		}
	}
	// Closing D->A creates a cycle
	if _, err := workSvc.CreateDependency(ctx, chID, "usr_owner", protocol.CreateWorkDependencyRequest{
		PredecessorID: wD.ID,
		SuccessorID:   wA.ID,
	}); !errors.Is(err, work.ErrDependencyCycle) {
		t.Fatalf("expected ErrDependencyCycle on D->A, got %v", err)
	}

	// DecideApproval with mismatched non-empty ExecutionID -> ErrValidation (400 validation_error)
	_, _ = st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: "dev_w_mismatch", ChannelID: chID, OwnerUserID: "usr_owner", DisplayName: "W", OSPlatform: "linux", CreatedAt: nowMs.Load(),
	}, 3)
	ag, _ := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID: "agt_mismatch", ChannelID: chID, OwnerUserID: "usr_owner", WorkerDeviceID: "dev_w_mismatch",
		CoreAgentSlug: "coder", Handle: "mismatch_coder", DisplayName: "Coder", ApprovalTarget: protocol.ApprovalTargetOwner,
		State: protocol.AgentStateActive, CreatedAt: nowMs.Load(), UpdatedAt: nowMs.Load(),
	})
	execDto, err := workSvc.CreateAndAssignExecution(ctx, chID, work.CreateExecutionParams{
		ConversationID:  "cnv_general",
		Agent:           ag,
		RequesterUserID: "usr_owner",
		Prompt:          "check approval mismatch",
	})
	if err != nil {
		t.Fatal(err)
	}
	apr, err := workSvc.RequestApproval(ctx, chID, "dev_w_mismatch", protocol.ExecApprovalRequestedPayload{
		ExecutionID:         execDto.ID,
		CorePermissionReqID: "cpr_mismatch",
		ToolName:            "fs.write",
		RiskLevel:           protocol.ApprovalRiskLevelHigh,
	})
	if err != nil || apr.ApprovalID == nil {
		t.Fatalf("RequestApproval failed: %v", err)
	}

	if _, _, err := workSvc.DecideApproval(ctx, chID, "usr_owner", protocol.ExecApprovalDecidedPayload{
		ApprovalID:     *apr.ApprovalID,
		ExecutionID:    "exc_wrong_id",
		Decision:       protocol.ApprovalDecisionValueApproved,
		IdempotencyKey: "idem_mismatch",
	}); !errors.Is(err, work.ErrValidation) {
		t.Fatalf("expected ErrValidation on ExecutionID mismatch, got %v", err)
	}
}

func TestWork_OfflineWorkerReconnect_Over45s_RefreshesLease(t *testing.T) {
	ctx := context.Background()
	st, _, workSvc, bcast, _, nowMs, chID := setupWorkFixture(t)

	bcast.mu.Lock()
	bcast.workerOnline = false
	bcast.mu.Unlock()

	_, err := st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: "dev_w_offline", ChannelID: chID, OwnerUserID: "usr_owner", DisplayName: "OfflineW", OSPlatform: "windows", CreatedAt: nowMs.Load(),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	ag, err := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID: "agt_offline", ChannelID: chID, OwnerUserID: "usr_owner", WorkerDeviceID: "dev_w_offline",
		CoreAgentSlug: "coder", Handle: "offline_coder", DisplayName: "OfflineCoder", ApprovalTarget: protocol.ApprovalTargetOwner,
		State: protocol.AgentStateActive, CreatedAt: nowMs.Load(), UpdatedAt: nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}

	execDto, err := workSvc.CreateAndAssignExecution(ctx, chID, work.CreateExecutionParams{
		ConversationID:  "cnv_general",
		Agent:           ag,
		RequesterUserID: "usr_owner",
		Prompt:          "run when worker reconnects",
	})
	if err != nil {
		t.Fatal(err)
	}
	if execDto.Status != protocol.ExecutionStatusQueued {
		t.Fatalf("expected queued status while worker offline, got %s", execDto.Status)
	}

	// Advance >45s while worker is offline
	nowMs.Add(60_000)
	swept, err := workSvc.SweepExpiredLeases(ctx)
	if err != nil || len(swept) != 0 {
		t.Fatalf("queued execution must survive >45s offline before delivery, swept=%+v err=%v", swept, err)
	}

	assigns, _, err := workSvc.PendingWorkerOutbox(ctx, chID, "dev_w_offline")
	if err != nil || len(assigns) != 1 {
		t.Fatalf("expected 1 outbox task_assign, got %d err=%v", len(assigns), err)
	}

	reconnectAt := nowMs.Load()
	if err := workSvc.AckExecutionDelivered(ctx, assigns[0].ExecutionID); err != nil {
		t.Fatalf("AckExecutionDelivered failed: %v", err)
	}
	rec, err := st.GetTaskExecution(ctx, chID, assigns[0].ExecutionID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != protocol.ExecutionStatusRunning || rec.LeaseExpiresAt != reconnectAt+work.DefaultLeaseDurationMs {
		t.Fatalf("expected running with refreshed lease %d, got status=%s lease=%d", reconnectAt+work.DefaultLeaseDurationMs, rec.Status, rec.LeaseExpiresAt)
	}

	// Sweeper immediately after reconnect must NOT expire the freshly-leased execution
	sweptAfter, err := workSvc.SweepExpiredLeases(ctx)
	if err != nil || len(sweptAfter) != 0 {
		t.Fatalf("freshly delivered execution must not be swept, got %+v err=%v", sweptAfter, err)
	}

	// RenewLease 15s later succeeds
	nowMs.Add(15_000)
	renewed, err := workSvc.RenewLease(ctx, chID, "dev_w_offline", protocol.ExecLeaseRenewPayload{
		ExecutionID: assigns[0].ExecutionID,
		LeaseID:     assigns[0].LeaseID,
		LeaseToken:  assigns[0].LeaseToken,
		Phase:       protocol.ExecutionPhaseExecuting,
	})
	if err != nil || renewed.LeaseExpiresAt != nowMs.Load()+work.DefaultLeaseDurationMs {
		t.Fatalf("RenewLease after >45s reconnect failed: %+v err=%v", renewed, err)
	}
}

func TestReclaimedDeviceByAnotherUserRejectedWithDeviceNotRegistered(t *testing.T) {
	ctx := context.Background()
	st, _, workSvc, _, _, nowMs, chID := setupWorkFixture(t)

	_, _, err := st.JoinChannelWithQuotaCheck(ctx, chID, "", store.ChannelMemberRecord{
		ChannelID: chID, UserID: "usr_other", Handle: "other", DisplayName: "Other",
		BaseRole: protocol.BaseRoleMember, JoinedAt: nowMs.Load(), UpdatedAt: nowMs.Load(),
	}, 10, nowMs.Load())
	if err != nil {
		t.Fatal(err)
	}

	const devID = "dev_reclaim_work_1"
	_, err = st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: devID, ChannelID: chID, OwnerUserID: "usr_owner", DisplayName: "OwnerDev",
		OSPlatform: "windows", CreatedAt: nowMs.Load(),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	ag, err := st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID: "agt_reclaim_work", ChannelID: chID, OwnerUserID: "usr_owner", WorkerDeviceID: devID,
		CoreAgentSlug: "coder", Handle: "reclaim_coder", DisplayName: "ReclaimCoder",
		ApprovalTarget: protocol.ApprovalTargetOwner, State: protocol.AgentStateActive,
		CreatedAt: nowMs.Load(), UpdatedAt: nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Owner deletes device; another user re-registers the exact same device ID.
	if err := st.DeleteWorkerDevice(ctx, chID, devID); err != nil {
		t.Fatal(err)
	}
	_, err = st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: devID, ChannelID: chID, OwnerUserID: "usr_other", DisplayName: "OtherReclaimed",
		OSPlatform: "linux", CreatedAt: nowMs.Load(),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}

	// 1. CreateWorkItem assigned to owner's agent must reject with ErrDeviceNotRegistered (409 device_not_registered).
	agentKind := protocol.PrincipalKindAgent
	_, err = workSvc.CreateWorkItem(ctx, chID, "usr_owner", protocol.CreateWorkItemRequest{
		Title:        "Should fail on reclaimed device",
		AssigneeKind: &agentKind,
		AssigneeID:   &ag.ID,
	})
	if !errors.Is(err, work.ErrDeviceNotRegistered) {
		t.Fatalf("expected ErrDeviceNotRegistered on CreateWorkItem, got %v", err)
	}

	// 2. CreateAndAssignExecution directly must also reject with ErrDeviceNotRegistered.
	_, err = workSvc.CreateAndAssignExecution(ctx, chID, work.CreateExecutionParams{
		ConversationID:  "cnv_general",
		Agent:           ag,
		RequesterUserID: "usr_owner",
		Prompt:          "should fail",
	})
	if !errors.Is(err, work.ErrDeviceNotRegistered) {
		t.Fatalf("expected ErrDeviceNotRegistered on CreateAndAssignExecution, got %v", err)
	}
}

func strPtr(s string) *string { return &s }
