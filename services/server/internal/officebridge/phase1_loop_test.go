package officebridge

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

func TestPhase1PersistentChannelBridgeSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "ob_persist.db")

	st1, err := OpenSQLiteStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("open st1: %v", err)
	}
	svc1, err := NewService(Config{Store: st1, PublicBaseURL: "https://denv.lincube.top"})
	if err != nil {
		t.Fatalf("new svc1: %v", err)
	}

	nc := &nodeConn{nodeID: "node-p1", spaceID: "sp-1", sendCh: make(chan []byte, 8)}
	svc1.handleChannelBridgeOpen(ctx, nc, ChannelBridgeOpenPayload{
		BridgeID:            "br-persist-1",
		LocalConversationID: "grp-1",
		SpaceID:             "sp-1",
		DenvChannelID:       "ch-1",
		DenvChannelName:     "release-room",
		HistoryMode:         "recent_summary",
		RecentSummaryText:   "seed summary",
	})
	svc1.handleChannelBridgeMessage(ctx, nc, ChannelBridgeMessagePayload{
		BridgeID:        "br-persist-1",
		SpaceID:         "sp-1",
		DenvChannelID:   "ch-1",
		Body:            "persisted across restart",
		AuthorName:      "Mika",
		ClientMessageID: "cid-1",
	})
	svc1.handleCompanionLive2dSync(ctx, nc, CompanionLive2dSyncPayload{
		SpaceID:         "sp-1",
		CompanionID:     "bot-mika",
		ModelID:         "l2d-mika",
		SyncModelBundle: true,
	})
	_ = svc1.Close()
	_ = st1.Close()

	// Reopen brand new store + service pointing at the same SQLite DB.
	st2, err := OpenSQLiteStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("open st2: %v", err)
	}
	defer st2.Close()
	svc2, err := NewService(Config{Store: st2, PublicBaseURL: "https://denv.lincube.top"})
	if err != nil {
		t.Fatalf("new svc2: %v", err)
	}
	defer svc2.Close()

	bridges := svc2.ListChannelBridges("sp-1")
	if len(bridges) != 1 || bridges[0].BridgeID != "br-persist-1" {
		t.Fatalf("expected persisted bridge after restart, got %+v", bridges)
	}
	// Duplicate replay after restart must still be deduplicated by unique index.
	svc2.handleChannelBridgeMessage(ctx, nc, ChannelBridgeMessagePayload{
		BridgeID:        "br-persist-1",
		SpaceID:         "sp-1",
		DenvChannelID:   "ch-1",
		Body:            "persisted across restart",
		AuthorName:      "Mika",
		ClientMessageID: "cid-1",
	})
	msgs := svc2.ListChannelBridgeMessages("sp-1", "br-persist-1")
	if len(msgs) != 2 {
		t.Fatalf("expected 2 persisted messages (seed + deduped), got %d", len(msgs))
	}
	bundle, ok := svc2.GetCompanionLive2dBundle("sp-1", "bot-mika")
	if !ok || !bundle.SyncModelBundle {
		t.Fatalf("expected persisted live2d bundle, got ok=%v bundle=%+v", ok, bundle)
	}
	if link := svc2.BuildDeepLink("sp-1", "conv-9", "msg-42"); link != "https://denv.lincube.top/s/sp-1/c/conv-9?focus=msg-42" {
		t.Fatalf("unexpected deep link: %s", link)
	}
}

func TestPhase1OfflineQueueAndDrainAndFailover(t *testing.T) {
	svc, _, _, _, spaceID, convID := setupBridgeTestEnv(t, 5*time.Second)
	var pairAID, pairBID string
	t.Cleanup(func() {
		svc.connsMu.Lock()
		if pairAID != "" {
			delete(svc.conns, pairAID)
		}
		if pairBID != "" {
			delete(svc.conns, pairBID)
		}
		svc.connsMu.Unlock()
	})
	svc.SetConversationSpaceChecker(func(context.Context, string, string, string) error { return nil })
	ctx := context.Background()

	// Pair node A (offline) and register companion "bot-shared".
	pcA, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "node-a", 300, "https://denv.lincube.top")
	if err != nil {
		t.Fatalf("pair code A: %v", err)
	}
	pairA, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: pcA.Code, NodeName: "laptop-a"}, "https://denv.lincube.top")
	if err != nil {
		t.Fatalf("redeem A: %v", err)
	}
	pairAID = pairA.NodeID
	now := time.Now().UnixMilli()
	if err := svc.cfg.Store.SyncCompanions(ctx, pairA.NodeID, spaceID, true, []CompanionRecord{{
		CompanionID: "bot-shared",
		NodeID:      pairA.NodeID,
		SpaceID:     spaceID,
		Name:        "Sora",
		Online:      true,
		SyncEnabled: true,
		UpdatedAt:   now,
	}}, now); err != nil {
		t.Fatalf("sync A: %v", err)
	}

	// Node A is offline -> direct dispatch with QueueIfOffline=true queues durably.
	res, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		ConversationID: convID,
		CompanionID:    "bot-shared",
		SenderUserID:   "usr_owner",
		SenderName:     "Alice",
		Text:           "Run tests while laptop sleeps",
		QueueIfOffline: true,
	})
	if err != nil {
		t.Fatalf("expected queued instead of err, got %v", err)
	}
	if res.Status != "queued" || res.NodeID != pairA.NodeID {
		t.Fatalf("unexpected queued result: %+v", res)
	}
	queued, err := svc.ListQueuedDispatches(ctx, spaceID, 20)
	if err != nil || len(queued) != 1 {
		t.Fatalf("expected 1 queued dispatch, got %d err=%v", len(queued), err)
	}

	// Bring node A online and drain queue.
	sendChA := make(chan []byte, 8)
	ncA := &nodeConn{nodeID: pairA.NodeID, spaceID: spaceID, sendCh: sendChA, lastPong: now}
	svc.connsMu.Lock()
	svc.conns[pairA.NodeID] = ncA
	svc.connsMu.Unlock()

	drained := svc.DrainQueuedDispatches(ctx, pairA.NodeID)
	if drained != 1 {
		t.Fatalf("expected 1 drained dispatch, got %d", drained)
	}
	select {
	case raw := <-sendChA:
		var env WireEnvelope
		if err := json.Unmarshal(raw, &env); err != nil || env.Type != FrameTypeChatDispatch {
			t.Fatalf("expected chat.dispatch frame, got type=%q err=%v", env.Type, err)
		}
	default:
		t.Fatalf("expected drained chat.dispatch frame on node A")
	}

	// Multi-node failover: take node A offline, bring node B online with same companion.
	svc.connsMu.Lock()
	delete(svc.conns, pairA.NodeID)
	svc.connsMu.Unlock()

	pcB, _ := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "node-b", 300, "https://denv.lincube.top")
	pairB, _ := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: pcB.Code, NodeName: "desktop-b"}, "https://denv.lincube.top")
	pairBID = pairB.NodeID
	_ = svc.cfg.Store.SyncCompanions(ctx, pairB.NodeID, spaceID, true, []CompanionRecord{{
		CompanionID: "bot-shared",
		NodeID:      pairB.NodeID,
		SpaceID:     spaceID,
		Name:        "Sora",
		Online:      true,
		SyncEnabled: true,
		UpdatedAt:   now + 1,
	}}, now+1)

	sendChB := make(chan []byte, 8)
	ncB := &nodeConn{nodeID: pairB.NodeID, spaceID: spaceID, sendCh: sendChB, lastPong: now + 1}
	svc.connsMu.Lock()
	svc.conns[pairB.NodeID] = ncB
	svc.connsMu.Unlock()

	// Unpinned dispatch resolves uniquely to the single online node (desktop-b) via safe failover.
	failoverRes, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		ConversationID: convID,
		CompanionID:    "bot-shared",
		SenderUserID:   "usr_owner",
		SenderName:     "Alice",
		Text:           "Failover to desktop B",
	})
	if err != nil || failoverRes.NodeID != pairB.NodeID || failoverRes.Status != "dispatched" {
		t.Fatalf("expected failover to desktop B, got res=%+v err=%v", failoverRes, err)
	}

	// Verify ApprovalEventHook fires on diff approval request.
	var mu sync.Mutex
	var gotApproval *ApprovalNotification
	svc.SetApprovalEventHook(func(_ context.Context, evt ApprovalNotification) {
		mu.Lock()
		cp := evt
		gotApproval = &cp
		mu.Unlock()
	})
	svc.dispMu.Lock()
	svc.dispatches["dsp-apr-1"] = &activeDispatch{
		dispatchID:     "dsp-apr-1",
		nodeID:         pairB.NodeID,
		spaceID:        spaceID,
		channelID:      spaceID,
		conversationID: convID,
		companionID:    "bot-shared",
		createdAt:      now,
	}
	svc.dispMu.Unlock()
	diff := "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n"
	svc.handleChatDiffApproval(ctx, ncB, ChatDiffApprovalPayload{
		DispatchID:     "dsp-apr-1",
		ConversationID: convID,
		CompanionID:    "bot-shared",
		ApprovalID:     "apr-1",
		FilePath:       "a.go",
		UnifiedDiff:    diff,
		BaseSHA256:     computeSHA256Hex("old"),
		DiffSHA256:     computeSHA256Hex(diff),
		RiskLevel:      "high",
		Summary:        "Update config",
	})
	mu.Lock()
	apr := gotApproval
	mu.Unlock()
	if apr == nil || apr.Kind != "diff_approval" || apr.DeepLink == "" {
		t.Fatalf("expected approval hook notification with deep link, got %+v", apr)
	}
	_ = protocol.MessageDto{}
}
