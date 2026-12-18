package officebridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestPillar5_ConcurrentDiffApproval_AntiTOCTOU_ExactlyOnceDispatched(t *testing.T) {
	ctx := context.Background()
	svc, _, _, ts, spaceID, convID := setupBridgeTestEnv(t, 5*time.Second)

	p, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "DiffNode", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: p.Code, NodeName: "DiffNode"}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}
	conn := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	defer conn.Close(websocket.StatusNormalClosure, "done")
	_ = readTestFrame(t, conn) // node.welcome

	writeTestFrame(t, conn, FrameTypeRosterSync, "", RosterSyncPayload{
		SpaceID: spaceID,
		Full:    true,
		Companions: []RosterCompanionPayload{
			{CompanionID: "cmp_coder", Name: "CoderBot", Online: true, SyncEnabled: boolPtr(true)},
		},
	})
	for i := 0; i < 30; i++ {
		if list, _ := svc.ListCompanions(ctx, spaceID, paired.NodeID, true, false); len(list) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	sseCh, cancelSSE := svc.SubscribeEvents(spaceID)
	defer cancelSSE()

	disp, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		NodeID:         paired.NodeID,
		ConversationID: convID,
		CompanionID:    "cmp_coder",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "Patch main.go",
	})
	if err != nil {
		t.Fatalf("RouteMessageToCompanion: %v", err)
	}
	dispFrame := readTestFrame(t, conn)
	if dispFrame.Type != FrameTypeChatDispatch {
		t.Fatalf("expected chat.dispatch, got %s", dispFrame.Type)
	}

	unifiedDiff := "--- a/src/main.go\n+++ b/src/main.go\n@@ -1 +1 @@\n-old\n+new\n"
	baseHash := computeSHA256Hex("old\n")
	diffHash := computeSHA256Hex(unifiedDiff)
	expiresAt := time.Now().Add(10 * time.Minute).UnixMilli()

	// Node sends chat.diff_approval (with intentionally spoofed space_id to prove authoritative rebinding!).
	writeTestFrame(t, conn, FrameTypeChatDiffApproval, "", ChatDiffApprovalPayload{
		ApprovalID:     "dap_race_01",
		DispatchID:     disp.DispatchID,
		SpaceID:        "spc_spoofed_other",
		ConversationID: convID,
		CompanionID:    "cmp_coder",
		WorkspaceID:    "ws_main",
		FilePath:       `src\main.go`, // Windows backslash normalized to src/main.go
		UnifiedDiff:    unifiedDiff,
		RiskLevel:      "high",
		Summary:        "Update main.go",
		BaseSHA256:     baseHash,
		DiffSHA256:     diffHash,
		ExpiresAt:      expiresAt,
		Nonce:          "nonce_race_12345678",
	})

	// Wait for SSE office.chat_diff_approval.
	deadline := time.After(3 * time.Second)
	var gotApprovalEvent bool
	for !gotApprovalEvent {
		select {
		case ev := <-sseCh:
			if ev.Event == "office.chat_diff_approval" {
				if ev.SpaceID != spaceID || ev.ConversationID != convID || ev.DispatchID != disp.DispatchID || ev.Sequence <= 0 || ev.EventID == "" {
					t.Fatalf("SSE event missing authoritative tags: %+v", ev)
				}
				dto, ok := ev.Data.(DiffApprovalDto)
				if !ok || dto.FilePath != "src/main.go" || dto.SpaceID != spaceID {
					t.Fatalf("unexpected diff approval DTO: %+v", ev.Data)
				}
				gotApprovalEvent = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for office.chat_diff_approval SSE")
		}
	}

	// Race 16 concurrent callers attempting to decide the same approval_id simultaneously!
	const callers = 16
	startGate := make(chan struct{})
	var appliedCount atomic.Int32
	var alreadyCount atomic.Int32
	var notifiedCount atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, callers)

	for i := 0; i < callers; i++ {
		wg.Add(1)
		action := "approve"
		if i%2 == 1 {
			action = "reject"
		}
		actor := fmt.Sprintf("usr_approver_%d", i)
		go func(act, usr string) {
			defer wg.Done()
			<-startGate
			res, dErr := svc.DecideDiffApproval(ctx, DiffDecisionRequest{
				SpaceID:            spaceID,
				ApprovalID:         "dap_race_01",
				Action:             act,
				ActorUserID:        usr,
				ExpectedBaseSHA256: baseHash,
				ExpectedDiffSHA256: diffHash,
				Nonce:              "nonce_race_12345678",
			})
			if dErr != nil {
				errs <- dErr
				return
			}
			if res.Applied {
				appliedCount.Add(1)
			}
			if res.AlreadyDecided {
				alreadyCount.Add(1)
			}
			if res.NotifiedNode {
				notifiedCount.Add(1)
			}
		}(action, actor)
	}
	close(startGate)
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("unexpected DecideDiffApproval error: %v", e)
	}

	if appliedCount.Load() != 1 {
		t.Fatalf("ANTI-TOCTOU VIOLATION: expected exactly 1 applied decision, got %d", appliedCount.Load())
	}
	if alreadyCount.Load() != callers-1 {
		t.Fatalf("expected %d idempotent already_decided responses, got %d", callers-1, alreadyCount.Load())
	}
	if notifiedCount.Load() != 1 {
		t.Fatalf("ANTI-TOCTOU VIOLATION: expected exactly 1 node notification, got %d", notifiedCount.Load())
	}

	// Verify the Office node receives EXACTLY 1 diff.decision frame: send a ping barrier right
	// after reading the single diff.decision and confirm the very next frame is pong (0 duplicates!).
	firstFrame := readTestFrame(t, conn)
	if firstFrame.Type != FrameTypeDiffDecision {
		t.Fatalf("expected diff.decision frame on node WS, got %s", firstFrame.Type)
	}
	var lastPayload DiffDecisionPayload
	if err := json.Unmarshal(firstFrame.Payload, &lastPayload); err != nil {
		t.Fatalf("unmarshal diff.decision: %v", err)
	}
	if lastPayload.BaseSHA256 != baseHash || lastPayload.DiffSHA256 != diffHash || lastPayload.Nonce != "nonce_race_12345678" || lastPayload.FilePath != "src/main.go" {
		t.Fatalf("diff.decision frame missing integrity bindings: %+v", lastPayload)
	}
	writeTestFrame(t, conn, FrameTypePing, "ping_barrier", nil)
	barrierFrame := readTestFrame(t, conn)
	if barrierFrame.Type != FrameTypePong || barrierFrame.ID != "ping_barrier" {
		t.Fatalf("ANTI-TOCTOU VIOLATION: expected pong barrier immediately after single diff.decision, got %+v", barrierFrame)
	}

	// Node sends diff.decision_result confirming local hash verification succeeded.
	writeTestFrame(t, conn, FrameTypeDiffDecisionResult, "", DiffDecisionResultPayload{
		ApprovalID:  "dap_race_01",
		OK:          true,
		ApplyStatus: "applied",
	})
	deadline2 := time.After(3 * time.Second)
	for {
		select {
		case ev := <-sseCh:
			if ev.Event == "office.diff_decision_result" {
				stored, gErr := svc.GetDiffApproval(ctx, "", spaceID, "dap_race_01")
				if gErr != nil || stored.ApplyStatus != "applied" {
					t.Fatalf("expected persisted apply_status=applied, got %+v err=%v", stored, gErr)
				}
				return
			}
		case <-deadline2:
			t.Fatal("timed out waiting for office.diff_decision_result")
		}
	}
}

func TestPillar5_DiffApproval_RejectsExpiredHashMismatchPathTraversalAndCrossTenant(t *testing.T) {
	ctx := context.Background()
	svc, _, _, ts, spaceID, convID := setupBridgeTestEnv(t, 5*time.Second)

	// 1. Path traversal / absolute / drive / UNC / NUL rejection.
	badPaths := []string{
		"",
		".",
		"..",
		"../secret.env",
		"src/../../etc/passwd",
		"/etc/passwd",
		`\Windows\System32\drivers\etc\hosts`,
		`C:\Users\admin\.ssh\id_rsa`,
		`\\fileserver\share\secret.txt`,
		"~/id_rsa",
		"src/bad\x00file.go",
	}
	for _, bp := range badPaths {
		if norm, err := NormalizeSafeWorkspacePath(bp); err == nil {
			t.Fatalf("expected NormalizeSafeWorkspacePath(%q) to fail, got %q", bp, norm)
		}
	}
	if norm, err := NormalizeSafeWorkspacePath(`pkg\sub\file.go`); err != nil || norm != "pkg/sub/file.go" {
		t.Fatalf("expected normalized pkg/sub/file.go, got %q err=%v", norm, err)
	}

	// 2. PG v3 migration DDL includes office_diff_approvals and all anti-TOCTOU columns.
	pgV3 := strings.Join(BuildPGDiffApprovalsV3MigrationSQL(), "\n")
	for _, want := range []string{"office_diff_approvals", "base_sha256", "diff_sha256", "expires_at", "nonce", "decision", "decision_idempotency_key"} {
		if !strings.Contains(pgV3, want) {
			t.Fatalf("PG v3 migration DDL missing %q", want)
		}
	}

	// Pair node so we can test expired & hash-mismatch decisions.
	p, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "SecNode", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: p.Code, NodeName: "SecNode"}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}
	conn := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	defer conn.Close(websocket.StatusNormalClosure, "done")
	_ = readTestFrame(t, conn)

	diffText := "--- a/a.go\n+++ b/a.go\n+ok\n"
	baseHash := computeSHA256Hex("base")
	diffHash := computeSHA256Hex(diffText)
	nowMs := time.Now().UnixMilli()

	// Insert an active approval and an expired approval directly via store to test decision guards.
	_, err = svc.cfg.Store.InsertDiffApproval(ctx, DiffApprovalRecord{
		ApprovalID:     "dap_hash_check",
		SpaceID:        spaceID,
		ConversationID: convID,
		DispatchID:     "dsp_1",
		NodeID:         paired.NodeID,
		WorkspaceID:    "ws_1",
		FilePath:       "a.go",
		UnifiedDiff:    diffText,
		BaseSHA256:     baseHash,
		DiffSHA256:     diffHash,
		ExpiresAt:      nowMs + 60_000,
		Nonce:          "nonce_exact_1",
		Decision:       "pending",
		CreatedAt:      nowMs,
		UpdatedAt:      nowMs,
	})
	if err != nil {
		t.Fatalf("InsertDiffApproval active: %v", err)
	}

	// Hash mismatch -> 409 ErrDiffHashMismatch.
	if _, err := svc.DecideDiffApproval(ctx, DiffDecisionRequest{
		SpaceID:            spaceID,
		ApprovalID:         "dap_hash_check",
		Action:             "approve",
		ActorUserID:        "usr_owner",
		ExpectedBaseSHA256: computeSHA256Hex("WRONG_BASE"),
	}); !errors.Is(err, ErrDiffHashMismatch) {
		t.Fatalf("expected ErrDiffHashMismatch for wrong base_sha256, got %v", err)
	}
	if _, err := svc.DecideDiffApproval(ctx, DiffDecisionRequest{
		SpaceID:            spaceID,
		ApprovalID:         "dap_hash_check",
		Action:             "approve",
		ActorUserID:        "usr_owner",
		ExpectedDiffSHA256: computeSHA256Hex("WRONG_DIFF"),
	}); !errors.Is(err, ErrDiffHashMismatch) {
		t.Fatalf("expected ErrDiffHashMismatch for wrong diff_sha256, got %v", err)
	}
	// Nonce mismatch -> 409 ErrDiffNonceMismatch.
	if _, err := svc.DecideDiffApproval(ctx, DiffDecisionRequest{
		SpaceID:     spaceID,
		ApprovalID:  "dap_hash_check",
		Action:      "approve",
		ActorUserID: "usr_owner",
		Nonce:       "wrong_nonce",
	}); !errors.Is(err, ErrDiffNonceMismatch) {
		t.Fatalf("expected ErrDiffNonceMismatch, got %v", err)
	}
	// Cross-space access -> 404 ErrDiffApprovalNotFound.
	if _, err := svc.DecideDiffApproval(ctx, DiffDecisionRequest{
		SpaceID:     "spc_other_tenant",
		ApprovalID:  "dap_hash_check",
		Action:      "approve",
		ActorUserID: "usr_owner",
	}); !errors.Is(err, ErrDiffApprovalNotFound) {
		t.Fatalf("expected ErrDiffApprovalNotFound on cross-space decision, got %v", err)
	}

	// Expired approval -> 410 ErrDiffApprovalExpired and NEVER notifies node.
	_, err = svc.cfg.Store.InsertDiffApproval(ctx, DiffApprovalRecord{
		ApprovalID:     "dap_expired",
		SpaceID:        spaceID,
		ConversationID: convID,
		DispatchID:     "dsp_2",
		NodeID:         paired.NodeID,
		WorkspaceID:    "ws_1",
		FilePath:       "b.go",
		UnifiedDiff:    diffText,
		BaseSHA256:     baseHash,
		DiffSHA256:     diffHash,
		ExpiresAt:      nowMs - 5_000, // Already expired!
		Nonce:          "nonce_exp",
		Decision:       "pending",
		CreatedAt:      nowMs - 60_000,
		UpdatedAt:      nowMs - 60_000,
	})
	if err != nil {
		t.Fatalf("InsertDiffApproval expired: %v", err)
	}
	if _, err := svc.DecideDiffApproval(ctx, DiffDecisionRequest{
		SpaceID:     spaceID,
		ApprovalID:  "dap_expired",
		Action:      "approve",
		ActorUserID: "usr_owner",
	}); !errors.Is(err, ErrDiffApprovalExpired) {
		t.Fatalf("expected ErrDiffApprovalExpired, got %v", err)
	}
	expiredStored, err := svc.GetDiffApproval(ctx, "", spaceID, "dap_expired")
	if err != nil || expiredStored.Decision != "expired" || expiredStored.DeliveredToNodeAt != 0 {
		t.Fatalf("expected expired decision with 0 delivery, got %+v err=%v", expiredStored, err)
	}
}

func TestPillar5_ToolEvents_StrictCaps_FoldedIntoPayload_And_CancelDropsStaleDeltas(t *testing.T) {
	ctx := context.Background()
	svc, appStore, _, ts, spaceID, convID := setupBridgeTestEnv(t, 5*time.Second)

	p, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "ToolNode", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: p.Code, NodeName: "ToolNode"}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}
	conn := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	defer conn.Close(websocket.StatusNormalClosure, "done")
	_ = readTestFrame(t, conn)

	writeTestFrame(t, conn, FrameTypeRosterSync, "", RosterSyncPayload{
		SpaceID: spaceID,
		Full:    true,
		Companions: []RosterCompanionPayload{
			{CompanionID: "cmp_tool", Name: "ToolBot", Online: true, SyncEnabled: boolPtr(true)},
		},
	})
	for i := 0; i < 30; i++ {
		if list, _ := svc.ListCompanions(ctx, spaceID, paired.NodeID, true, false); len(list) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	sseCh, cancelSSE := svc.SubscribeEvents(spaceID)
	defer cancelSSE()

	// --- Part A: Tool events with strict caps folded into persisted payload_json.tool_trace ---
	disp1, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		NodeID:         paired.NodeID,
		ConversationID: convID,
		CompanionID:    "cmp_tool",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "Inspect repo",
	})
	if err != nil {
		t.Fatalf("RouteMessageToCompanion 1: %v", err)
	}
	_ = readTestFrame(t, conn) // chat.dispatch

	hugeArgs := strings.Repeat("line\n", 50) + strings.Repeat("A", 3000) + "\x00\x07"
	hugeOut := strings.Repeat("out\n", 80) + strings.Repeat("B", 5000)
	writeTestFrame(t, conn, FrameTypeChatToolEvent, "", ChatToolEventPayload{
		DispatchID:     disp1.DispatchID,
		SpaceID:        "spc_spoofed",
		ConversationID: convID,
		CompanionID:    "cmp_tool",
		ToolCallID:     "tc_1",
		ToolName:       "read_file",
		Phase:          "start",
		Status:         "running",
		ArgsPreview:    hugeArgs,
		Seq:            1,
	})
	writeTestFrame(t, conn, FrameTypeChatToolEvent, "", ChatToolEventPayload{
		DispatchID:     disp1.DispatchID,
		ConversationID: convID,
		CompanionID:    "cmp_tool",
		ToolCallID:     "tc_1",
		ToolName:       "read_file",
		Phase:          "completed",
		Status:         "ok",
		OutputPreview:  hugeOut,
		DurationMs:     142,
		Seq:            2,
	})
	writeTestFrame(t, conn, FrameTypeChatComplete, "", ChatCompletePayload{
		DispatchID:     disp1.DispatchID,
		ConversationID: convID,
		CompanionID:    "cmp_tool",
		Text:           "Inspected cleanly.",
	})

	var persistedMsgID string
	deadline := time.After(3 * time.Second)
	for persistedMsgID == "" {
		select {
		case ev := <-sseCh:
			if ev.Event == "office.chat_tool_event" {
				tp, ok := ev.Data.(ChatToolEventPayload)
				if !ok || tp.SpaceID != spaceID || tp.NodeID != paired.NodeID {
					t.Fatalf("tool_event not authoritatively rebound: %+v", ev.Data)
				}
				if len(tp.ArgsPreview) > MaxToolArgsPreviewLen || strings.ContainsRune(tp.ArgsPreview, 0) {
					t.Fatalf("args_preview exceeded cap or kept NUL: len=%d", len(tp.ArgsPreview))
				}
				if len(tp.OutputPreview) > MaxToolOutputPreviewLen {
					t.Fatalf("output_preview exceeded cap: len=%d", len(tp.OutputPreview))
				}
			}
			if ev.Event == "office.chat_complete" {
				m, _ := ev.Data.(map[string]any)
				persistedMsgID, _ = m["message_id"].(string)
			}
		case <-deadline:
			t.Fatal("timed out waiting for office.chat_complete")
		}
	}

	msg, err := appStore.GetMessageByID(ctx, spaceID, persistedMsgID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	rawTrace, ok := msg.PayloadJSON["tool_trace"]
	if !ok || len(rawTrace) == 0 {
		t.Fatalf("expected persisted payload_json.tool_trace, got %+v", msg.PayloadJSON)
	}
	var trace []ToolTraceEntry
	if err := json.Unmarshal(rawTrace, &trace); err != nil || len(trace) != 1 {
		t.Fatalf("expected 1 folded tool trace entry, got %d (err=%v)", len(trace), err)
	}
	if trace[0].Status != "completed" || trace[0].DurationMs != 142 || !strings.Contains(trace[0].OutputPreview, "[truncated]") {
		t.Fatalf("unexpected folded tool trace entry: %+v", trace[0])
	}

	// --- Part B: Cancel authorization, chat.cancel frame, and strict drop of stale deltas/complete ---
	disp2, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		NodeID:         paired.NodeID,
		ConversationID: convID,
		CompanionID:    "cmp_tool",
		SenderUserID:   "usr_initiator",
		SenderName:     "Initiator",
		Text:           "Long running task",
	})
	if err != nil {
		t.Fatalf("RouteMessageToCompanion 2: %v", err)
	}
	_ = readTestFrame(t, conn) // chat.dispatch

	// Non-initiator non-admin MUST be rejected with 403 ErrForbidden.
	if _, err := svc.CancelDispatch(ctx, "", spaceID, disp2.DispatchID, "usr_random_member", false, "nope"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-initiator non-admin cancel, got %v", err)
	}

	// Initiator cancels -> sends chat.cancel to node & emits office.chat_cancelled.
	cancelRes, err := svc.CancelDispatch(ctx, "", spaceID, disp2.DispatchID, "usr_initiator", false, "stop now")
	if err != nil || !cancelRes.OK || cancelRes.AlreadyCancelled || !cancelRes.NotifiedNode {
		t.Fatalf("unexpected CancelDispatch result: %+v err=%v", cancelRes, err)
	}
	cancelFrame := readTestFrame(t, conn)
	if cancelFrame.Type != FrameTypeChatCancel {
		t.Fatalf("expected chat.cancel frame on node WS, got %s", cancelFrame.Type)
	}

	// Idempotent second cancel returns AlreadyCancelled=true without sending duplicate frame.
	cancelRes2, err := svc.CancelDispatch(ctx, "", spaceID, disp2.DispatchID, "usr_initiator", false, "stop again")
	if err != nil || !cancelRes2.OK || !cancelRes2.AlreadyCancelled || cancelRes2.NotifiedNode {
		t.Fatalf("expected idempotent already_cancelled result, got %+v err=%v", cancelRes2, err)
	}

	// Drain office.chat_cancelled SSE first.
	drainDeadline := time.After(2 * time.Second)
	gotCancelledSSE := false
	for !gotCancelledSSE {
		select {
		case ev := <-sseCh:
			if ev.Event == "office.chat_cancelled" && ev.DispatchID == disp2.DispatchID {
				gotCancelledSSE = true
			}
		case <-drainDeadline:
			t.Fatal("timed out waiting for office.chat_cancelled SSE")
		}
	}

	// Node sends late/stale delta, tool_event, and complete AFTER cancel -> ALL MUST BE DROPPED!
	writeTestFrame(t, conn, FrameTypeChatDelta, "", ChatDeltaPayload{
		DispatchID:     disp2.DispatchID,
		ConversationID: convID,
		CompanionID:    "cmp_tool",
		Delta:          "stale delta that must be dropped",
		Seq:            1,
	})
	writeTestFrame(t, conn, FrameTypeChatToolEvent, "", ChatToolEventPayload{
		DispatchID:     disp2.DispatchID,
		ConversationID: convID,
		CompanionID:    "cmp_tool",
		ToolCallID:     "tc_stale",
		ToolName:       "bash",
		Phase:          "start",
		Status:         "running",
	})
	writeTestFrame(t, conn, FrameTypeChatComplete, "", ChatCompletePayload{
		DispatchID:     disp2.DispatchID,
		ConversationID: convID,
		CompanionID:    "cmp_tool",
		Text:           "stale completion that must NEVER persist",
	})

	// Wait briefly and assert ZERO stale SSE events for disp2 arrive.
	select {
	case ev := <-sseCh:
		if ev.DispatchID == disp2.DispatchID {
			t.Fatalf("STALE FRAME LEAKED AFTER CANCEL: %+v", ev)
		}
	case <-time.After(200 * time.Millisecond):
		// Clean: nothing leaked!
	}

	// Verify stale completion did NOT persist any message to AppStore!
	page, err := appStore.ListMessages(ctx, spaceID, convID, nil, nil, 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	for _, m := range page.Items {
		if strings.Contains(m.BodyText, "stale completion") {
			t.Fatalf("STALE COMPLETION PERSISTED AFTER CANCEL: %+v", m)
		}
	}
}

func TestPillar5_SSE_SessionTicketBinding_RevocationEviction_LastEventIDReplay_And_Backpressure(t *testing.T) {
	ctx := context.Background()
	svc, _, _, _, spaceID, _ := setupBridgeTestEnv(t, 5*time.Second)

	// 1. Session-bound ticket issuance, consumption, and revocation validation.
	revokedSessions := map[string]bool{}
	svc.SetSessionValidator(func(_ context.Context, _ string, sid string, _ int) error {
		if revokedSessions[sid] {
			return errors.New("revoked")
		}
		return nil
	})

	ticketDto := svc.IssueSSETicketWithSession(spaceID, "usr_alice", spaceID, "ses_alice_1", 2, "office_bridge:events")
	if ticketDto.JTI == "" || ticketDto.UserID != "usr_alice" || ticketDto.SessionID != "ses_alice_1" || ticketDto.Scope != "office_bridge:events" {
		t.Fatalf("ticket missing session/jti/scope bindings: %+v", ticketDto)
	}
	info, err := svc.ConsumeSSETicketRecord(ticketDto.Ticket)
	if err != nil || info.SessionID != "ses_alice_1" || info.SessionVersion != 2 || info.UserID != "usr_alice" {
		t.Fatalf("ConsumeSSETicketRecord failed: %+v err=%v", info, err)
	}
	// Single-use: second consume MUST fail!
	if _, err := svc.ConsumeSSETicketRecord(ticketDto.Ticket); !errors.Is(err, ErrInvalidSSETicket) {
		t.Fatalf("expected ErrInvalidSSETicket on replay, got %v", err)
	}
	// Revoking session fails ValidateActiveSession immediately!
	revokedSessions["ses_alice_1"] = true
	if err := svc.ValidateActiveSession(ctx, info.UserID, info.SessionID, info.SessionVersion); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("expected ErrSessionRevoked after session revocation, got %v", err)
	}

	// 2. EvictSSESession immediately closes live SSE stream AND burns pending tickets!
	pendingTicket := svc.IssueSSETicketWithSession(spaceID, "usr_alice", spaceID, "ses_live_1", 1, "office_bridge:events")
	liveCh, liveCancel := svc.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{
		SpaceIDs:  []string{spaceID},
		UserID:    "usr_alice",
		SessionID: "ses_live_1",
	})
	defer liveCancel()

	evicted := svc.EvictSSESession("ses_live_1")
	if evicted != 1 {
		t.Fatalf("expected 1 evicted SSE subscriber, got %d", evicted)
	}
	if _, open := <-liveCh; open {
		t.Fatalf("expected evicted SSE channel to be closed immediately")
	}
	if _, err := svc.ConsumeSSETicketRecord(pendingTicket.Ticket); !errors.Is(err, ErrInvalidSSETicket) {
		t.Fatalf("expected pending SSE ticket for revoked session to be invalidated, got %v", err)
	}

	// 3. Last-Event-ID bounded replay + strict cross-tenant space isolation + MarshalSSEEventData tags.
	svc.publishSSETagged(spaceID, "conv_1", "dsp_1", "office.chat_delta", map[string]any{"delta": "one"})
	svc.publishSSETagged("spc_other_tenant", "conv_other", "dsp_other", "office.chat_delta", map[string]any{"delta": "secret_other"})
	svc.publishSSETagged(spaceID, "conv_1", "dsp_1", "office.chat_delta", map[string]any{"delta": "two"})
	svc.publishSSETagged(spaceID, "conv_1", "dsp_1", "office.chat_delta", map[string]any{"delta": "three"})

	// Subscribe to spaceID with Last-Event-ID = evt_<spaceID>_1 -> MUST receive ONLY seq 2 and 3 of spaceID!
	replayCh, replayCancel := svc.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{
		SpaceIDs:    []string{spaceID},
		UserID:      "usr_bob",
		SessionID:   "ses_bob",
		LastEventID: formatSSEEventID(spaceID, 1),
	})
	defer replayCancel()

	var replayed []SSEEvent
	for i := 0; i < 2; i++ {
		select {
		case ev := <-replayCh:
			replayed = append(replayed, ev)
		case <-time.After(1 * time.Second):
			t.Fatalf("timed out waiting for replayed event %d", i)
		}
	}
	if len(replayed) != 2 || replayed[0].Sequence != 2 || replayed[1].Sequence != 3 {
		t.Fatalf("unexpected replayed sequence: %+v", replayed)
	}
	for _, ev := range replayed {
		if ev.SpaceID != spaceID {
			t.Fatalf("CROSS-TENANT REPLAY LEAK: got space %s", ev.SpaceID)
		}
		raw, err := MarshalSSEEventData(ev)
		if err != nil {
			t.Fatalf("MarshalSSEEventData: %v", err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("unmarshal marshaled SSE data: %v", err)
		}
		for _, reqKey := range []string{"space_id", "conversation_id", "dispatch_id", "event_id", "sequence", "ts"} {
			if _, ok := obj[reqKey]; !ok {
				t.Fatalf("marshaled SSE payload missing required tag %q: %s", reqKey, string(raw))
			}
		}
	}

	// Cross-tenant Last-Event-ID from another space MUST NOT leak events from that other space!
	crossCh, crossCancel := svc.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{
		SpaceIDs:    []string{spaceID},
		UserID:      "usr_bob",
		SessionID:   "ses_bob2",
		LastEventID: formatSSEEventID("spc_other_tenant", 0),
	})
	defer crossCancel()
	select {
	case ev := <-crossCh:
		t.Fatalf("CROSS-TENANT LEAK: received %+v when replaying another space's Last-Event-ID", ev)
	case <-time.After(80 * time.Millisecond):
	}

	// 4. Slow-client backpressure: stalled subscriber does NOT block publisher and gets disconnected on overflow.
	svc.cfg.SSESubscriberBuffer = 2
	svc.cfg.SSESlowDropLimit = 3
	slowCh, slowCancel := svc.SubscribeEventsForSpacesWithOptions(SSESubscribeOptions{
		SpaceIDs:  []string{spaceID},
		UserID:    "usr_slow",
		SessionID: "ses_slow",
	})
	defer slowCancel()

	// Push 10 deltas without reading -> buffer fills (2), drops hit slowLimit (3) -> subscriber closed cleanly!
	for i := 0; i < 10; i++ {
		svc.publishSSETagged(spaceID, "conv_1", "dsp_bp", "office.chat_delta", map[string]any{"i": i})
	}
	drained := 0
	closed := false
	for !closed {
		select {
		case _, open := <-slowCh:
			if !open {
				closed = true
			} else {
				drained++
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("expected stalled slow subscriber to be disconnected cleanly after overflow (drained=%d)", drained)
		}
	}
}
