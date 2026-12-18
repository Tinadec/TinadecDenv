package officebridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

type captureBroadcaster struct {
	mu     sync.Mutex
	events []protocol.ImEventPayload
}

func (b *captureBroadcaster) BroadcastIMEvent(_ string, _ string, ev protocol.ImEventPayload) {
	b.mu.Lock()
	b.events = append(b.events, ev)
	b.mu.Unlock()
}

func (b *captureBroadcaster) snapshot() []protocol.ImEventPayload {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]protocol.ImEventPayload, len(b.events))
	copy(out, b.events)
	return out
}

func boolPtr(v bool) *bool { return &v }

func setupBridgeTestEnv(t *testing.T, heartbeatTimeout time.Duration) (*Service, *sqlitestore.SQLiteStore, *captureBroadcaster, *httptest.Server, string, string) {
	t.Helper()
	ctx := context.Background()
	appStore, err := sqlitestore.Open(t.TempDir() + "/denv.db")
	if err != nil {
		t.Fatalf("open sqlitestore: %v", err)
	}
	t.Cleanup(func() { _ = appStore.Close() })
	if err := appStore.Migrate(ctx); err != nil {
		t.Fatalf("migrate appStore: %v", err)
	}

	nowMs := time.Now().UnixMilli()
	spaceID := "chn_testspace"
	convID := "cnv_general"
	_, err = appStore.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID:               spaceID,
			SingletonLock:    1,
			Name:             "Acme Workspace",
			DefaultChatStyle: protocol.ChatStyleBubble,
			OwnerUserID:      "usr_owner",
			CreatedAt:        nowMs,
			UpdatedAt:        nowMs,
		},
		OwnerMember: store.ChannelMemberRecord{
			ChannelID:   spaceID,
			UserID:      "usr_owner",
			Handle:      "owner",
			DisplayName: "Owner",
			BaseRole:    protocol.BaseRoleOwner,
			JoinedAt:    nowMs,
			UpdatedAt:   nowMs,
		},
		DefaultConversationID: convID,
		DefaultConversation:   "General",
	})
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}

	bStore, err := NewStoreFromDB(ctx, appStore.DB())
	if err != nil {
		t.Fatalf("NewStoreFromDB: %v", err)
	}
	bcast := &captureBroadcaster{}
	svc, err := NewService(Config{
		Store:             bStore,
		AppStore:          appStore,
		Broadcaster:       bcast,
		HeartbeatInterval: 200 * time.Millisecond,
		HeartbeatTimeout:  heartbeatTimeout,
		RPCTimeout:        3 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	mux := http.NewServeMux()
	mux.HandleFunc("/ws/v1/office-bridge", svc.ServeNodeWS)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	return svc, appStore, bcast, ts, spaceID, convID
}

func dialTestOfficeNode(t *testing.T, ts *httptest.Server, nodeID, token string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1/office-bridge?node_id=" + nodeID
	conn, _, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
	})
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "test done") })
	return conn
}

func writeTestFrame(t *testing.T, conn *websocket.Conn, typ, id string, payload any) {
	t.Helper()
	var rawPayload json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		rawPayload = b
	}
	raw, err := json.Marshal(WireEnvelope{Type: typ, ID: id, TS: time.Now().UnixMilli(), Payload: rawPayload})
	if err != nil {
		t.Fatalf("marshal env: %v", err)
	}
	if err := conn.Write(context.Background(), websocket.MessageText, raw); err != nil {
		t.Fatalf("ws write %s: %v", typ, err)
	}
}

func readTestFrame(t *testing.T, conn *websocket.Conn) WireEnvelope {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("ws read: %v", err)
	}
	var env WireEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("unmarshal env: %v", err)
	}
	return env
}

func TestBridgeFullLifecycle_PairingSyncToggleRemoteCreateDispatchAndErrors(t *testing.T) {
	ctx := context.Background()
	svc, appStore, bcast, ts, spaceID, convID := setupBridgeTestEnv(t, 5*time.Second)

	// 0. Unbound space returns honest ErrNodeUnbound (NEVER fake reply).
	_, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		ConversationID: convID,
		CompanionID:    "cmp_missing",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "hello?",
	})
	if !errors.Is(err, ErrNodeUnbound) {
		t.Fatalf("expected ErrNodeUnbound when no node bound, got %v", err)
	}

	// 1. Pairing code generation & single-use redemption.
	pairing, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "Dev Laptop", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	if pairing.Code == "" || !strings.Contains(pairing.WSURL, "/ws/v1/office-bridge") {
		t.Fatalf("unexpected pairing dto: %+v", pairing)
	}

	paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{
		Code:       pairing.Code,
		NodeName:   "Alice MacBook",
		HostLabel:  "alice-mbp",
		GatewayURL: "http://127.0.0.1:48730",
		Version:    "0.5.0",
	}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}
	if paired.NodeID == "" || paired.NodeToken == "" || paired.SpaceName != "Acme Workspace" {
		t.Fatalf("unexpected PairNodeResponse: %+v", paired)
	}
	// Reusing the same pairing code must fail.
	if _, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: pairing.Code, NodeName: "Dup"}, ts.URL); !errors.Is(err, ErrInvalidPairingCode) {
		t.Fatalf("expected ErrInvalidPairingCode on reuse, got %v", err)
	}

	// Subscribe to SSE events for this space.
	sseCh, sseCancel := svc.SubscribeEvents(spaceID)
	defer sseCancel()

	// 2. Connect persistent Office WS & receive node.welcome.
	conn := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	welcome := readTestFrame(t, conn)
	if welcome.Type != FrameTypeNodeWelcome {
		t.Fatalf("expected node.welcome, got %s", welcome.Type)
	}

	// Ping -> Pong.
	writeTestFrame(t, conn, FrameTypePing, "p1", map[string]any{})
	pong := readTestFrame(t, conn)
	if pong.Type != FrameTypePong || pong.ID != "p1" {
		t.Fatalf("expected pong p1, got %+v", pong)
	}

	// 3. Roster sync (2 companions) -> verify both appear online in Denv.
	writeTestFrame(t, conn, FrameTypeRosterSync, "", RosterSyncPayload{
		SpaceID: spaceID,
		Full:    true,
		Companions: []RosterCompanionPayload{
			{CompanionID: "cmp_tina", Name: "Tina", Avatar: "vector:orbit:zinc", RoleSummary: "Chief Companion", Capabilities: []string{"code", "search"}, Online: true, RecruitmentMode: "auto_notify", SyncEnabled: boolPtr(true)},
			{CompanionID: "cmp_nova", Name: "Nova", Avatar: "vector:prism:slate", RoleSummary: "Researcher", Capabilities: []string{"research"}, Online: true, RecruitmentMode: "require_approval", SyncEnabled: boolPtr(true)},
		},
	})

	// Wait briefly for roster.sync to commit.
	var comps []SyncedCompanionDto
	for i := 0; i < 30; i++ {
		comps, _ = svc.ListCompanions(ctx, spaceID, "", true, false)
		if len(comps) == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(comps) != 2 {
		t.Fatalf("expected 2 synced companions, got %d", len(comps))
	}

	// 4. Per-space sync toggle OFF for Nova -> immediately hidden from Denv directory & routing!
	writeTestFrame(t, conn, FrameTypeRosterSync, "", RosterSyncPayload{
		SpaceID: spaceID,
		Full:    true,
		Companions: []RosterCompanionPayload{
			{CompanionID: "cmp_tina", Name: "Tina", Avatar: "vector:orbit:zinc", RoleSummary: "Chief Companion", Capabilities: []string{"code", "search"}, Online: true, RecruitmentMode: "auto_notify", SyncEnabled: boolPtr(true)},
			{CompanionID: "cmp_nova", Name: "Nova", Avatar: "vector:prism:slate", RoleSummary: "Researcher", Capabilities: []string{"research"}, Online: false, RecruitmentMode: "require_approval", SyncEnabled: boolPtr(false)},
		},
	})
	for i := 0; i < 30; i++ {
		comps, _ = svc.ListCompanions(ctx, spaceID, "", true, false)
		if len(comps) == 1 && comps[0].CompanionID == "cmp_tina" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(comps) != 1 || comps[0].CompanionID != "cmp_tina" {
		t.Fatalf("expected only cmp_tina visible after Nova toggle OFF, got %+v", comps)
	}
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID: spaceID, ConversationID: convID, CompanionID: "cmp_nova", SenderUserID: "usr_owner", SenderName: "Owner", Text: "hi",
	}); !errors.Is(err, ErrCompanionNotSynced) {
		t.Fatalf("expected ErrCompanionNotSynced for hidden companion, got %v", err)
	}

	// 5. Remote delegated companion creation RPC over WS.
	createDone := make(chan SyncedCompanionDto, 1)
	createErr := make(chan error, 1)
	go func() {
		dto, err := svc.CreateCompanionRemote(ctx, paired.NodeID, "usr_owner", RemoteCreateCompanionRequest{
			Name:            "Atlas",
			RoleSummary:     "DevOps Specialist",
			Avatar:          "vector:hex:zinc",
			RecruitmentMode: "auto_notify",
		})
		if err != nil {
			createErr <- err
			return
		}
		createDone <- dto
	}()

	reqFrame := readTestFrame(t, conn)
	if reqFrame.Type != FrameTypeCompanionCreate {
		t.Fatalf("expected companion.create frame, got %s", reqFrame.Type)
	}
	writeTestFrame(t, conn, FrameTypeCompanionCreated, reqFrame.ID, CompanionCreatedPayload{
		OK: true,
		Companion: &RosterCompanionPayload{
			CompanionID:     "cmp_atlas",
			Name:            "Atlas",
			Avatar:          "vector:hex:zinc",
			RoleSummary:     "DevOps Specialist",
			Online:          true,
			RecruitmentMode: "auto_notify",
			SyncEnabled:     boolPtr(true),
		},
	})
	select {
	case err := <-createErr:
		t.Fatalf("CreateCompanionRemote failed: %v", err)
	case created := <-createDone:
		if created.CompanionID != "cmp_atlas" || created.Name != "Atlas" || !created.Online {
			t.Fatalf("unexpected remote created companion: %+v", created)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for CreateCompanionRemote")
	}

	// 6. Streaming chat dispatch -> thinking -> delta -> recruitment -> group.add_companion -> complete -> persisted in SQLite!
	var addedToGroup []string
	svc.SetGroupCompanionAdder(func(_ context.Context, _ string, cID, compID string) error {
		addedToGroup = append(addedToGroup, cID+":"+compID)
		return nil
	})

	dispRes, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:          spaceID,
		ConversationID:   convID,
		ConversationKind: "channel",
		CompanionID:      "cmp_tina",
		SenderUserID:     "usr_owner",
		SenderName:       "Owner",
		Text:             "@Tina please analyze deployment",
	})
	if err != nil {
		t.Fatalf("RouteMessageToCompanion: %v", err)
	}

	dispFrame := readTestFrame(t, conn)
	if dispFrame.Type != FrameTypeChatDispatch || dispFrame.ID != dispRes.DispatchID {
		t.Fatalf("expected chat.dispatch %s, got %+v", dispRes.DispatchID, dispFrame)
	}

	writeTestFrame(t, conn, FrameTypeChatThinking, "", ChatThinkingPayload{
		DispatchID: dispRes.DispatchID, ConversationID: convID, CompanionID: "cmp_tina", Status: "thinking", Summary: "Inspecting deploy config",
	})
	writeTestFrame(t, conn, FrameTypeChatDelta, "", ChatDeltaPayload{
		DispatchID: dispRes.DispatchID, ConversationID: convID, CompanionID: "cmp_tina", Delta: "Deployment looks ", Seq: 1,
	})
	writeTestFrame(t, conn, FrameTypeChatDelta, "", ChatDeltaPayload{
		DispatchID: dispRes.DispatchID, ConversationID: convID, CompanionID: "cmp_tina", Delta: "healthy!", Seq: 2,
	})
	writeTestFrame(t, conn, FrameTypeGroupAddCompanion, "", GroupAddCompanionPayload{
		DispatchID: dispRes.DispatchID, ConversationID: convID, CompanionID: "cmp_atlas", CompanionName: "Atlas",
	})
	writeTestFrame(t, conn, FrameTypeChatRecruitment, "", ChatRecruitmentPayload{
		DispatchID: dispRes.DispatchID, ConversationID: convID, CompanionID: "cmp_tina",
		Event: RecruitmentCardDto{
			EventID: "rec_1", Kind: "pull", Status: "applied", ActorCompanionID: "cmp_tina", TargetCompanionID: "cmp_atlas", TargetName: "Atlas", CanUndo: true,
		},
	})
	writeTestFrame(t, conn, FrameTypeChatComplete, "", ChatCompletePayload{
		DispatchID: dispRes.DispatchID, ConversationID: convID, CompanionID: "cmp_tina", Text: "Deployment looks healthy!",
	})

	// Wait for persisted message in real SQLite store!
	var page protocol.MessagesPageResponse
	for i := 0; i < 40; i++ {
		page, _ = appStore.ListMessages(ctx, spaceID, convID, nil, nil, 10)
		if len(page.Items) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(page.Items) != 1 || page.Items[0].BodyText != "Deployment looks healthy!" || page.Items[0].SenderID != "cmp_tina" {
		t.Fatalf("expected persisted assistant message in SQLite, got %+v", page.Items)
	}
	if len(bcast.snapshot()) == 0 {
		t.Fatalf("expected BroadcastIMEvent to fire for persisted message")
	}
	if len(addedToGroup) != 1 || addedToGroup[0] != convID+":cmp_atlas" {
		t.Fatalf("expected GroupCompanionAdder hook to run, got %+v", addedToGroup)
	}

	// Verify SSE channel received live streaming events.
	gotComplete := false
	drainDeadline := time.After(500 * time.Millisecond)
	for !gotComplete {
		select {
		case ev := <-sseCh:
			if ev.Event == "office.chat_complete" {
				gotComplete = true
			}
		case <-drainDeadline:
			t.Fatal("did not receive office.chat_complete over SSE")
		}
	}

	// 7. Admin Pause node -> pushes node.paused, IMMEDIATELY closes active WS, rejects reconnect while paused,
	// and routing MUST return ErrNodePaused honestly!
	if _, err := svc.SetNodePaused(ctx, paired.NodeID, true); err != nil {
		t.Fatalf("SetNodePaused: %v", err)
	}
	pausedFrame := readTestFrame(t, conn)
	if pausedFrame.Type != FrameTypeNodePaused {
		t.Fatalf("expected node.paused push to Office, got %s", pausedFrame.Type)
	}
	// Active socket must be closed immediately after node.paused!
	readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
	_, _, closeErr := conn.Read(readCtx)
	readCancel()
	if closeErr == nil {
		t.Fatal("expected active WS to close immediately on SetNodePaused(true)")
	}
	// Reconnect while paused MUST be rejected (403)!
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1/office-bridge?node_id=" + paired.NodeID
	_, respPaused, dialPausedErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + paired.NodeToken}},
	})
	if dialPausedErr == nil {
		t.Fatal("expected WS reconnect while paused to fail")
	}
	if respPaused == nil || respPaused.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden when reconnecting paused node, got resp=%v err=%v", respPaused, dialPausedErr)
	}
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID: spaceID, ConversationID: convID, CompanionID: "cmp_tina", SenderUserID: "usr_owner", SenderName: "Owner", Text: "paused?",
	}); !errors.Is(err, ErrNodePaused) {
		t.Fatalf("expected ErrNodePaused when node paused, got %v", err)
	}

	// Resume node -> reconnect succeeds -> then Unbind node pushes node.unbind, closes WS & removes node + companions.
	if _, err := svc.SetNodePaused(ctx, paired.NodeID, false); err != nil {
		t.Fatalf("SetNodePaused(false): %v", err)
	}
	conn2 := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	welcome2 := readTestFrame(t, conn2)
	if welcome2.Type != FrameTypeNodeWelcome {
		t.Fatalf("expected node.welcome after unpause reconnect, got %s", welcome2.Type)
	}

	if err := svc.UnbindNode(ctx, paired.NodeID); err != nil {
		t.Fatalf("UnbindNode: %v", err)
	}
	unbindFrame := readTestFrame(t, conn2)
	if unbindFrame.Type != FrameTypeNodeUnbind {
		t.Fatalf("expected node.unbind, got %s", unbindFrame.Type)
	}
	unbindReadCtx, unbindReadCancel := context.WithTimeout(ctx, 2*time.Second)
	_, _, unbindCloseErr := conn2.Read(unbindReadCtx)
	unbindReadCancel()
	if unbindCloseErr == nil {
		t.Fatal("expected active WS to close immediately on UnbindNode")
	}
	nodes, _ := svc.ListNodes(ctx, spaceID, true)
	if len(nodes) != 0 {
		t.Fatalf("expected 0 nodes after unbind, got %d", len(nodes))
	}
}

func TestBridgeHeartbeatTimeoutTransitionsNodeOffline(t *testing.T) {
	ctx := context.Background()
	svc, _, _, ts, spaceID, convID := setupBridgeTestEnv(t, 120*time.Millisecond)
	svc.Start(ctx)

	pairing, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: pairing.Code, NodeName: "TimeoutBox"}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}

	conn := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	_ = readTestFrame(t, conn) // node.welcome
	writeTestFrame(t, conn, FrameTypeRosterSync, "", RosterSyncPayload{
		SpaceID: spaceID,
		Full:    true,
		Companions: []RosterCompanionPayload{
			{CompanionID: "cmp_1", Name: "Echo", Online: true, SyncEnabled: boolPtr(true)},
		},
	})
	time.Sleep(40 * time.Millisecond)

	// Stop sending pings and wait past 120ms heartbeat timeout.
	time.Sleep(260 * time.Millisecond)

	nodes, err := svc.ListNodes(ctx, spaceID, true)
	if err != nil || len(nodes) != 1 || nodes[0].Online {
		t.Fatalf("expected node offline after heartbeat timeout, got %+v err=%v", nodes, err)
	}
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID: spaceID, ConversationID: convID, CompanionID: "cmp_1", SenderUserID: "usr_owner", SenderName: "Owner", Text: "ping",
	}); !errors.Is(err, ErrNodeOffline) {
		t.Fatalf("expected ErrNodeOffline after heartbeat timeout, got %v", err)
	}
}

func TestCodexSecurityHardening_ScopingSpoofGuardRateLimitTicketsOriginAndAsyncRecruitment(t *testing.T) {
	ctx := context.Background()
	svc, appStore, bcast, ts, spaceID, convID := setupBridgeTestEnv(t, 5*time.Second)

	// Insert owned & cross-channel rows into real `spaces` table so P1-1 space ownership SQL is tested for real.
	nowMs := time.Now().UnixMilli()
	_, err := appStore.DB().ExecContext(ctx, `
		INSERT INTO spaces (id, channel_id, name, owner_user_id, created_at, updated_at) VALUES
			('spc_owned', ?, 'Owned Space', 'usr_owner', ?, ?),
			('spc_other', 'chn_other', 'Other Channel Space', 'usr_other', ?, ?);
	`, spaceID, nowMs, nowMs, nowMs, nowMs)
	if err != nil {
		t.Fatalf("create spaces table: %v", err)
	}

	// P1-1: Channel/Space ownership validation.
	if err := svc.ValidateSpaceBelongsToChannel(ctx, spaceID, "spc_owned"); err != nil {
		t.Fatalf("expected spc_owned to belong to %s, got %v", spaceID, err)
	}
	if err := svc.ValidateSpaceBelongsToChannel(ctx, spaceID, "spc_other"); !errors.Is(err, ErrSpaceAccessDenied) {
		t.Fatalf("expected ErrSpaceAccessDenied for cross-channel space, got %v", err)
	}
	if err := svc.ValidateSpaceBelongsToChannel(ctx, spaceID, "spc_missing"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("expected ErrSpaceNotFound for missing space, got %v", err)
	}

	// P1-6: Pairing code high entropy (>=100 bits) + failure lockout (429).
	pairing, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "Hardened", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	if !strings.HasPrefix(pairing.Code, "TND-") || len(strings.ReplaceAll(strings.TrimPrefix(pairing.Code, "TND-"), "-", "")) < 20 {
		t.Fatalf("expected >=100-bit high-entropy pairing code, got %q", pairing.Code)
	}
	for i := 0; i < DefaultPairMaxFailures; i++ {
		_, pErr := svc.RedeemPairingCodeWithIP(ctx, "198.51.100.7:1234", PairNodeRequest{Code: "TND-WRONG-WRONG-WRONG-WRONG", NodeName: "Attacker"}, ts.URL)
		if !errors.Is(pErr, ErrInvalidPairingCode) {
			t.Fatalf("attempt %d: expected ErrInvalidPairingCode, got %v", i, pErr)
		}
	}
	if _, lockErr := svc.RedeemPairingCodeWithIP(ctx, "198.51.100.7:5678", PairNodeRequest{Code: pairing.Code, NodeName: "Locked"}, ts.URL); !errors.Is(lockErr, ErrPairingLockedOut) {
		t.Fatalf("expected ErrPairingLockedOut after %d failures, got %v", DefaultPairMaxFailures, lockErr)
	}

	// Legitimate IP succeeds.
	paired, err := svc.RedeemPairingCodeWithIP(ctx, "203.0.113.9:4321", PairNodeRequest{Code: pairing.Code, NodeName: "TrustedBox"}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCodeWithIP legitimate: %v", err)
	}

	// P1-4: Cross-channel node access denied.
	if _, err := svc.VerifyNodeBelongsToChannel(ctx, "chn_other", paired.NodeID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for cross-channel node access, got %v", err)
	}

	// P2-12: Cross-site browser Origin MUST be rejected with 403 on WS upgrade!
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1/office-bridge?node_id=" + paired.NodeID
	_, resp, dialErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + paired.NodeToken},
			"Origin":        []string{"https://evil.attacker.example"},
		},
	})
	if dialErr == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin WS upgrade, got err=%v resp=%v", dialErr, resp)
	}

	// Native client (no Origin) connects cleanly.
	conn := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	_ = readTestFrame(t, conn) // node.welcome

	writeTestFrame(t, conn, FrameTypeRosterSync, "", RosterSyncPayload{
		SpaceID: spaceID,
		Full:    true,
		Companions: []RosterCompanionPayload{
			{CompanionID: "cmp_tina", Name: "Tina", Online: true, RecruitmentMode: "auto_notify", SyncEnabled: boolPtr(true)},
		},
	})
	for i := 0; i < 30; i++ {
		if list, _ := svc.ListCompanionsForChannel(ctx, spaceID, "", "", true, false); len(list) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// P1-1: Another channel sees 0 nodes and 0 companions.
	otherNodes, err := svc.ListNodesForChannel(ctx, "chn_other", "", true)
	if err != nil || len(otherNodes) != 0 {
		t.Fatalf("expected 0 nodes for chn_other, got %+v err=%v", otherNodes, err)
	}

	// P1-2: Dispatch rejects invalid/inaccessible conversation_id.
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		ChannelID:      spaceID,
		SpaceID:        spaceID,
		ConversationID: "cnv_nonexistent",
		CompanionID:    "cmp_tina",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "hijack?",
	}); !errors.Is(err, ErrConversationAccess) {
		t.Fatalf("expected ErrConversationAccess for unknown conversation, got %v", err)
	}

	// Real dispatch succeeds; test frozen 5-tuple rejects spoofed conversation_id/companion_id!
	sseCh, sseCancel := svc.SubscribeEventsForSpaces([]string{spaceID})
	defer sseCancel()

	dispRes, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		ChannelID:      spaceID,
		SpaceID:        spaceID,
		ConversationID: convID,
		CompanionID:    "cmp_tina",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "hello real",
	})
	if err != nil {
		t.Fatalf("RouteMessageToCompanion: %v", err)
	}
	_ = readTestFrame(t, conn) // chat.dispatch

	// Spoofed chat.complete targeting wrong conversation_id MUST be dropped!
	writeTestFrame(t, conn, FrameTypeChatComplete, "", ChatCompletePayload{
		DispatchID:     dispRes.DispatchID,
		ConversationID: "cnv_other_spoof",
		CompanionID:    "cmp_tina",
		Text:           "SPOOFED",
	})
	time.Sleep(50 * time.Millisecond)

	// Legitimate chat.complete with matching 5-tuple + recruitment event persists cleanly!
	writeTestFrame(t, conn, FrameTypeChatComplete, "", ChatCompletePayload{
		DispatchID:     dispRes.DispatchID,
		ConversationID: convID,
		CompanionID:    "cmp_tina",
		Text:           "Real verified reply",
		RecruitmentEvents: []RecruitmentCardDto{
			{EventID: "rec_async_1", Kind: "recruit", Status: "pending_approval", ActorCompanionID: "cmp_tina", TargetName: "Scout", CanUndo: false},
		},
	})

	var page protocol.MessagesPageResponse
	for i := 0; i < 40; i++ {
		page, _ = appStore.ListMessages(ctx, spaceID, convID, nil, nil, 10)
		if len(page.Items) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(page.Items) != 1 || page.Items[0].BodyText != "Real verified reply" {
		t.Fatalf("expected only real verified reply persisted, got %+v", page.Items)
	}

	// Office P2-1 (Denv side): Async chat.recruitment with empty dispatch_id updates persisted message!
	beforeBroadcasts := len(bcast.snapshot())
	writeTestFrame(t, conn, FrameTypeChatRecruitment, "", ChatRecruitmentPayload{
		DispatchID:     "",
		ConversationID: convID,
		CompanionID:    "cmp_tina",
		Event: RecruitmentCardDto{
			EventID: "rec_async_1", Kind: "recruit", Status: "approved", ActorCompanionID: "cmp_tina", TargetName: "Scout", CanUndo: true,
		},
	})
	updated := false
	for i := 0; i < 40; i++ {
		p2, _ := appStore.ListMessages(ctx, spaceID, convID, nil, nil, 10)
		if len(p2.Items) == 1 && strings.Contains(string(p2.Items[0].PayloadJSON["recruitment_events"]), `"approved"`) {
			updated = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !updated || len(bcast.snapshot()) <= beforeBroadcasts {
		t.Fatalf("expected async chat.recruitment with empty dispatch_id to update persisted message & broadcast")
	}

	// P1-3: Cross-channel recruitment decision rejected with 403!
	if _, err := svc.SendRecruitmentDecision(ctx, RecruitmentDecisionRequest{
		ChannelID:      "chn_other",
		EventID:        "rec_async_1",
		NodeID:         paired.NodeID,
		ConversationID: convID,
		Action:         "undo",
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on cross-channel recruitment decision, got %v", err)
	}
	// Wrong companion_id on same node also rejected with 403!
	if _, err := svc.SendRecruitmentDecision(ctx, RecruitmentDecisionRequest{
		ChannelID:      spaceID,
		EventID:        "rec_async_1",
		NodeID:         paired.NodeID,
		CompanionID:    "cmp_not_on_this_node",
		ConversationID: convID,
		Action:         "undo",
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on mismatched companion_id, got %v", err)
	}

	// P2-11: Single-use SSE ticket works once and rejects second use!
	ticket := svc.IssueSSETicket(spaceID, "usr_owner", spaceID)
	chID, uid, spID, err := svc.ConsumeSSETicket(ticket.Ticket)
	if err != nil || chID != spaceID || uid != "usr_owner" || spID != spaceID {
		t.Fatalf("ConsumeSSETicket first use failed: %v", err)
	}
	if _, _, _, err := svc.ConsumeSSETicket(ticket.Ticket); !errors.Is(err, ErrInvalidSSETicket) {
		t.Fatalf("expected ErrInvalidSSETicket on ticket replay, got %v", err)
	}

	// Drain at least one SSE event to confirm scoped delivery worked.
	select {
	case <-sseCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected SSE events on scoped space subscriber")
	}
}

func TestCodexRound2_CrossSpaceDispatchGroupAddAndAsyncRecruitmentRejected(t *testing.T) {
	ctx := context.Background()
	svc, appStore, _, ts, chID, defaultConvID := setupBridgeTestEnv(t, 5*time.Second)

	nowMs := time.Now().UnixMilli()
	// Create Space A (`spc_alpha`) and Space B (`spc_beta`) inside the SAME channel `chID`,
	// plus Space C (`spc_foreign`) in ANOTHER channel `chn_other`.
	_, err := appStore.DB().ExecContext(ctx, `
		INSERT INTO spaces (id, channel_id, name, owner_user_id, created_at, updated_at) VALUES
			('spc_alpha', ?, 'Alpha Space', 'usr_owner', ?, ?),
			('spc_beta', ?, 'Beta Space', 'usr_owner', ?, ?),
			('spc_foreign', 'chn_other', 'Foreign Space', 'usr_other', ?, ?);
	`, chID, nowMs, nowMs, chID, nowMs, nowMs, nowMs, nowMs)
	if err != nil {
		t.Fatalf("insert spaces: %v", err)
	}

	// Create conversation in Space Alpha (`cnv_alpha`), Space Beta (`cnv_beta`), and Foreign Channel (`cnv_foreign`).
	_, err = appStore.CreateConversation(ctx, store.ConversationRecord{
		ID:         "cnv_alpha",
		ChannelID:  chID,
		Kind:       protocol.ConversationKindGroup,
		Title:      "Alpha Chat",
		Visibility: protocol.ConversationVisibilityMembers,
		CreatedBy:  "usr_owner",
		CreatedAt:  nowMs,
	}, []store.ConversationMemberRecord{{ConversationID: "cnv_alpha", MemberKind: protocol.PrincipalKindUser, MemberID: "usr_owner", Role: "owner", JoinedAt: nowMs}})
	if err != nil {
		t.Fatalf("create cnv_alpha: %v", err)
	}
	_, err = appStore.CreateConversation(ctx, store.ConversationRecord{
		ID:         "cnv_beta",
		ChannelID:  chID,
		Kind:       protocol.ConversationKindGroup,
		Title:      "Beta Chat",
		Visibility: protocol.ConversationVisibilityMembers,
		CreatedBy:  "usr_owner",
		CreatedAt:  nowMs,
	}, []store.ConversationMemberRecord{{ConversationID: "cnv_beta", MemberKind: protocol.PrincipalKindUser, MemberID: "usr_owner", Role: "owner", JoinedAt: nowMs}})
	if err != nil {
		t.Fatalf("create cnv_beta: %v", err)
	}
	_, err = appStore.DB().ExecContext(ctx, `
		UPDATE conversations SET space_id = 'spc_alpha' WHERE id = 'cnv_alpha';
		UPDATE conversations SET space_id = 'spc_beta' WHERE id = 'cnv_beta';
		INSERT INTO conversations (id, channel_id, kind, title, visibility, space_id, created_by, created_at, updated_at)
		VALUES ('cnv_foreign', 'chn_other', 'group', 'Foreign Chat', 'members', 'spc_foreign', 'usr_other', ?, ?);
	`, nowMs, nowMs)
	if err != nil {
		t.Fatalf("assign conversation spaces: %v", err)
	}

	// Pair & connect an Office node bound strictly to `spc_alpha`.
	pairing, err := svc.GeneratePairingCode(ctx, "spc_alpha", "usr_owner", "Alpha Node", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: pairing.Code, NodeName: "AlphaBox"}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}
	conn := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	_ = readTestFrame(t, conn) // node.welcome

	writeTestFrame(t, conn, FrameTypeRosterSync, "", RosterSyncPayload{
		SpaceID: "spc_alpha",
		Full:    true,
		Companions: []RosterCompanionPayload{
			{CompanionID: "cmp_alpha", Name: "AlphaBot", Online: true, RecruitmentMode: "auto_notify", SyncEnabled: boolPtr(true)},
		},
	})
	for i := 0; i < 30; i++ {
		if list, _ := svc.ListCompanions(ctx, "spc_alpha", "", true, false); len(list) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 1. P1-2 PARTIAL: Same-channel cross-space dispatch (`spc_alpha` companion -> `cnv_beta` or `defaultConvID`) MUST be rejected!
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		ChannelID:      chID,
		SpaceID:        "spc_alpha",
		ConversationID: "cnv_beta",
		CompanionID:    "cmp_alpha",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "cross-space hijack!",
	}); !errors.Is(err, ErrConversationAccess) {
		t.Fatalf("expected ErrConversationAccess for same-channel cross-space dispatch to cnv_beta, got %v", err)
	}
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		ChannelID:      chID,
		SpaceID:        "spc_alpha",
		ConversationID: defaultConvID,
		CompanionID:    "cmp_alpha",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "cross-space hijack to default space!",
	}); !errors.Is(err, ErrConversationAccess) {
		t.Fatalf("expected ErrConversationAccess for same-channel cross-space dispatch to default space, got %v", err)
	}
	// Same-space dispatch (`spc_alpha` -> `cnv_alpha`) MUST succeed!
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		ChannelID:      chID,
		SpaceID:        "spc_alpha",
		ConversationID: "cnv_alpha",
		CompanionID:    "cmp_alpha",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "valid same-space dispatch",
	}); err != nil {
		t.Fatalf("expected valid same-space dispatch to succeed, got %v", err)
	}
	_ = readTestFrame(t, conn) // chat.dispatch

	// 2. Round 2 P1: `group.add_companion` targeting `cnv_beta` (cross-space) or `cnv_foreign` (cross-channel) MUST be rejected!
	var adderCalls []string
	var adderMu sync.Mutex
	svc.SetGroupCompanionAdder(func(_ context.Context, spID, cID, compID string) error {
		adderMu.Lock()
		adderCalls = append(adderCalls, spID+":"+cID+":"+compID)
		adderMu.Unlock()
		return nil
	})
	sseCh, sseCancel := svc.SubscribeEventsForSpaces([]string{"spc_alpha", "spc_beta", "spc_foreign"})
	defer sseCancel()

	writeTestFrame(t, conn, FrameTypeGroupAddCompanion, "", GroupAddCompanionPayload{
		ConversationID: "cnv_beta",
		CompanionID:    "cmp_alpha",
		CompanionName:  "AlphaBot",
	})
	writeTestFrame(t, conn, FrameTypeGroupAddCompanion, "", GroupAddCompanionPayload{
		ConversationID: "cnv_foreign",
		CompanionID:    "cmp_alpha",
		CompanionName:  "AlphaBot",
	})
	// 3. Round 2 P1: Async `chat.recruitment` (empty dispatch_id) targeting `cnv_beta` or `cnv_foreign` MUST be dropped!
	writeTestFrame(t, conn, FrameTypeChatRecruitment, "", ChatRecruitmentPayload{
		DispatchID:     "",
		ConversationID: "cnv_beta",
		CompanionID:    "cmp_alpha",
		Event:          RecruitmentCardDto{EventID: "rec_cross_space", Kind: "pull", Status: "applied", ActorCompanionID: "cmp_alpha", TargetName: "X"},
	})
	writeTestFrame(t, conn, FrameTypeChatRecruitment, "", ChatRecruitmentPayload{
		DispatchID:     "",
		ConversationID: "cnv_foreign",
		CompanionID:    "cmp_alpha",
		Event:          RecruitmentCardDto{EventID: "rec_cross_channel", Kind: "pull", Status: "applied", ActorCompanionID: "cmp_alpha", TargetName: "Y"},
	})

	// Now send a valid same-space `group.add_companion` and async `chat.recruitment` for `cnv_alpha`!
	writeTestFrame(t, conn, FrameTypeGroupAddCompanion, "", GroupAddCompanionPayload{
		ConversationID: "cnv_alpha",
		CompanionID:    "cmp_alpha",
		CompanionName:  "AlphaBot",
	})
	writeTestFrame(t, conn, FrameTypeChatRecruitment, "", ChatRecruitmentPayload{
		DispatchID:     "",
		ConversationID: "cnv_alpha",
		CompanionID:    "cmp_alpha",
		Event:          RecruitmentCardDto{EventID: "rec_valid_alpha", Kind: "pull", Status: "applied", ActorCompanionID: "cmp_alpha", TargetName: "AlphaHelper"},
	})

	// Wait until valid `office.chat_recruitment` arrives on SSE; verify NO rejected events slipped through!
	gotValidRec := false
	deadline := time.After(2 * time.Second)
	for !gotValidRec {
		select {
		case ev := <-sseCh:
			raw, _ := json.Marshal(ev.Data)
			s := string(raw)
			if strings.Contains(s, "cnv_beta") || strings.Contains(s, "cnv_foreign") || strings.Contains(s, "rec_cross_space") || strings.Contains(s, "rec_cross_channel") {
				t.Fatalf("cross-space/cross-channel frame leaked to SSE: event=%s data=%s", ev.Event, s)
			}
			if ev.Event == "office.chat_recruitment" && strings.Contains(s, "rec_valid_alpha") {
				gotValidRec = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for valid same-space office.chat_recruitment")
		}
	}

	adderMu.Lock()
	defer adderMu.Unlock()
	if len(adderCalls) != 1 || adderCalls[0] != "spc_alpha:cnv_alpha:cmp_alpha" {
		t.Fatalf("expected GroupCompanionAdder called ONLY for spc_alpha:cnv_alpha:cmp_alpha, got %+v", adderCalls)
	}
}

func TestCodexRound3_P1_4_NonDMDispatchFailsClosedWhenAppStoreNil(t *testing.T) {
	ctx := context.Background()
	bStore, err := OpenSQLiteStore(ctx, t.TempDir()+"/bridge_only.db")
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	svc, err := NewService(Config{
		Store:             bStore,
		AppStore:          nil, // Explicitly nil — non-DM dispatch MUST fail closed!
		HeartbeatInterval: 200 * time.Millisecond,
		HeartbeatTimeout:  5 * time.Second,
		RPCTimeout:        3 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	mux := http.NewServeMux()
	mux.HandleFunc("/ws/v1/office-bridge", svc.ServeNodeWS)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	spaceID := "chn_standalone"
	pairing, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "Node", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: pairing.Code, NodeName: "StandaloneBox"}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}
	conn := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	_ = readTestFrame(t, conn) // node.welcome

	writeTestFrame(t, conn, FrameTypeRosterSync, "", RosterSyncPayload{
		SpaceID: spaceID,
		Full:    true,
		Companions: []RosterCompanionPayload{
			{CompanionID: "cmp_solo", Name: "Solo", Online: true, RecruitmentMode: "auto_notify", SyncEnabled: boolPtr(true)},
		},
	})
	for i := 0; i < 30; i++ {
		if list, _ := svc.ListCompanions(ctx, spaceID, "", true, false); len(list) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Without AppStore and without ConversationSpaceChecker, non-DM dispatch MUST fail closed!
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		ChannelID:      spaceID,
		SpaceID:        spaceID,
		ConversationID: "cnv_unverified",
		CompanionID:    "cmp_solo",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "must fail closed",
	}); !errors.Is(err, ErrConversationAccess) {
		t.Fatalf("expected ErrConversationAccess when AppStore is nil and no checker is set, got %v", err)
	}

	// Codex Round 4 P1-1: DM dispatch MUST ALSO fail closed when AppStore is nil!
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		ChannelID:      spaceID,
		SpaceID:        spaceID,
		ConversationID: "dm_unverified",
		CompanionID:    "cmp_solo",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "dm must fail closed when AppStore is nil",
	}); !errors.Is(err, ErrConversationAccess) {
		t.Fatalf("expected ErrConversationAccess for DM dispatch when AppStore is nil, got %v", err)
	}

	// Even with a checker set, Store.ValidateConversationInSpace still fails closed when no `conversations` table/row exists!
	svc.SetConversationSpaceChecker(func(context.Context, string, string, string) error { return nil })
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		ChannelID:      spaceID,
		SpaceID:        spaceID,
		ConversationID: "cnv_unverified",
		CompanionID:    "cmp_solo",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "must still fail closed without conversation row",
	}); !errors.Is(err, ErrConversationAccess) {
		t.Fatalf("expected ErrConversationAccess without verified conversation row, got %v", err)
	}
}

func TestBridgeVersionedMigration_LegacySQLiteUpgradeAndPGDDL(t *testing.T) {
	ctx := context.Background()
	dbPath := t.TempDir() + "/legacy_bridge.db"
	rawDB, err := sql.Open("sqlite", buildSQLiteDSN(dbPath))
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	rawDB.SetMaxIdleConns(0)
	t.Cleanup(func() { _ = rawDB.Close() })

	// Create legacy v1 office_bridge_nodes table WITHOUT the 10 new v2 columns.
	_, err = rawDB.ExecContext(ctx, `
		CREATE TABLE office_bridge_nodes (
			node_id TEXT PRIMARY KEY,
			node_name TEXT NOT NULL,
			host_label TEXT NOT NULL DEFAULT '',
			gateway_url TEXT NOT NULL DEFAULT '',
			token_hash TEXT NOT NULL,
			space_id TEXT NOT NULL,
			paused INTEGER NOT NULL DEFAULT 0,
			version TEXT NOT NULL DEFAULT '',
			last_seen_at BIGINT NOT NULL DEFAULT 0,
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		);
		INSERT INTO office_bridge_nodes (node_id, node_name, host_label, gateway_url, token_hash, space_id, paused, version, last_seen_at, created_at, updated_at)
		VALUES ('ofn_legacy1', 'Legacy Mac', 'legacy-host', 'http://127.0.0.1:48730', 'deadbeef', 'chn_legacy', 0, '0.5.0', 1000, 1000, 1000);
	`)
	if err != nil {
		t.Fatalf("seed legacy schema: %v", err)
	}

	// Run migration via NewStoreFromDB -> upgrades legacy table cleanly!
	st, err := NewStoreFromDB(ctx, rawDB)
	if err != nil {
		t.Fatalf("NewStoreFromDB on legacy schema: %v", err)
	}
	// Run Migrate a second time to verify strict idempotency.
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate call failed: %v", err)
	}
	ver, err := st.SchemaVersion(ctx)
	if err != nil || ver != latestBridgeSchemaVersion {
		t.Fatalf("expected schema version %d, got %d (err=%v)", latestBridgeSchemaVersion, ver, err)
	}

	legacyNode, err := st.GetNode(ctx, "ofn_legacy1")
	if err != nil {
		t.Fatalf("GetNode legacy row after migration: %v", err)
	}
	if legacyNode.NodeName != "Legacy Mac" || legacyNode.TokenGeneration != 1 || legacyNode.OwnerUserID != "" {
		t.Fatalf("unexpected migrated legacy node: %+v", legacyNode)
	}

	// Verify PostgreSQL v2 migration DDL includes idempotent ADD COLUMN IF NOT EXISTS for all 10 columns.
	pgDDL := strings.Join(BuildPGNodeV2MigrationSQL(), "\n")
	for _, col := range []string{
		"owner_user_id", "node_kind", "os", "arch", "protocol_version",
		"capabilities_json", "token_created_at", "token_expires_at", "revoked_at", "token_generation",
	} {
		expected := "ADD COLUMN IF NOT EXISTS " + col + " "
		if !strings.Contains(pgDDL, expected) {
			t.Fatalf("PostgreSQL v2 migration SQL missing %q:\n%s", expected, pgDDL)
		}
	}
}

func TestBridgeNodeIdentity_HelloMetadata_RevokeDisconnect_And_TokenExpiry(t *testing.T) {
	ctx := context.Background()
	svc, _, _, ts, spaceID, convID := setupBridgeTestEnv(t, 5*time.Second)

	// 1. Pairing atomically carries pairing.CreatedBy -> node.OwnerUserID!
	pairing, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "Owner Laptop", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{
		Code:      pairing.Code,
		NodeName:  "Alice Desktop",
		HostLabel: "alice-win",
		Version:   "0.6.1",
	}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}

	conn := dialTestOfficeNode(t, ts, paired.NodeID, paired.NodeToken)
	_ = readTestFrame(t, conn) // node.welcome

	// 2. node.hello persists protocol_version, node_kind, os, arch, capabilities!
	writeTestFrame(t, conn, FrameTypeNodeHello, "", NodeHelloPayload{
		NodeID:          paired.NodeID,
		NodeName:        "Alice Desktop",
		HostLabel:       "alice-win",
		GatewayURL:      "http://127.0.0.1:48730",
		Version:         "0.6.1",
		ProtocolVersion: 1,
		NodeKind:        "office_desktop",
		OS:              "windows",
		Arch:            "amd64",
		Capabilities:    []string{"chat", "companion_sync"},
	})

	var nodeDto OfficeNodeDto
	for i := 0; i < 30; i++ {
		nodes, _ := svc.ListNodes(ctx, spaceID, false)
		if len(nodes) == 1 && nodes[0].NodeKind == "office_desktop" {
			nodeDto = nodes[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if nodeDto.OwnerUserID != "usr_owner" {
		t.Fatalf("expected owner_user_id=usr_owner carried from pairing code, got %q", nodeDto.OwnerUserID)
	}
	if nodeDto.NodeKind != "office_desktop" || nodeDto.OS != "windows" || nodeDto.Arch != "amd64" || nodeDto.ProtocolVersion != 1 {
		t.Fatalf("expected persisted node.hello metadata, got %+v", nodeDto)
	}
	if len(nodeDto.Capabilities) != 2 || nodeDto.Capabilities[0] != "chat" || nodeDto.Capabilities[1] != "companion_sync" {
		t.Fatalf("expected capabilities [chat companion_sync], got %+v", nodeDto.Capabilities)
	}
	if nodeDto.TokenCreatedAt <= 0 || nodeDto.TokenGeneration != 1 || nodeDto.RevokedAt != 0 {
		t.Fatalf("unexpected token lifecycle fields: %+v", nodeDto)
	}

	// 3. RevokeNode delivers node.revoked, IMMEDIATELY closes active WS, increments token_generation, and rejects reconnect (401)!
	revokedDto, err := svc.RevokeNode(ctx, paired.NodeID)
	if err != nil {
		t.Fatalf("RevokeNode: %v", err)
	}
	if revokedDto.RevokedAt <= 0 || revokedDto.TokenGeneration != 2 || revokedDto.Online {
		t.Fatalf("unexpected revoked node dto: %+v", revokedDto)
	}
	revokedFrame := readTestFrame(t, conn)
	if revokedFrame.Type != FrameTypeNodeRevoked {
		t.Fatalf("expected node.revoked frame, got %s", revokedFrame.Type)
	}
	rCtx, rCancel := context.WithTimeout(ctx, 2*time.Second)
	_, _, closeErr := conn.Read(rCtx)
	rCancel()
	if closeErr == nil {
		t.Fatal("expected active WS to close immediately on RevokeNode")
	}

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1/office-bridge?node_id=" + paired.NodeID
	_, revResp, revDialErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + paired.NodeToken}},
	})
	if revDialErr == nil || revResp == nil || revResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized reconnecting revoked node, got resp=%v err=%v", revResp, revDialErr)
	}

	// 4. Expired node token is strictly rejected on WS connect (401) and dispatch (ErrTokenExpired)!
	p2, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "Expiring Node", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode 2: %v", err)
	}
	paired2, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: p2.Code, NodeName: "ExpiringBox"}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode 2: %v", err)
	}
	connExp := dialTestOfficeNode(t, ts, paired2.NodeID, paired2.NodeToken)
	_ = readTestFrame(t, connExp)
	writeTestFrame(t, connExp, FrameTypeRosterSync, "", RosterSyncPayload{
		SpaceID: spaceID,
		Full:    true,
		Companions: []RosterCompanionPayload{
			{CompanionID: "cmp_exp", Name: "ExpBot", Online: true, SyncEnabled: boolPtr(true)},
		},
	})
	for i := 0; i < 30; i++ {
		if list, _ := svc.ListCompanions(ctx, spaceID, paired2.NodeID, true, false); len(list) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = connExp.Close(websocket.StatusNormalClosure, "test expire")

	// Set token_expires_at in the past.
	pastMs := time.Now().Add(-1 * time.Minute).UnixMilli()
	if err := svc.cfg.Store.SetNodeTokenExpiry(ctx, paired2.NodeID, pastMs, time.Now().UnixMilli()); err != nil {
		t.Fatalf("SetNodeTokenExpiry: %v", err)
	}
	wsURL2 := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1/office-bridge?node_id=" + paired2.NodeID
	_, expResp, expDialErr := websocket.Dial(ctx, wsURL2, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + paired2.NodeToken}},
	})
	if expDialErr == nil || expResp == nil || expResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for expired node token, got resp=%v err=%v", expResp, expDialErr)
	}
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		NodeID:         paired2.NodeID,
		ConversationID: convID,
		CompanionID:    "cmp_exp",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "hello expired",
	}); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expected ErrTokenExpired when routing to expired node, got %v", err)
	}
}

func TestBridgeAddressing_MultiNodeAmbiguityRejectedAndDisambiguatedByNodeID(t *testing.T) {
	ctx := context.Background()
	svc, _, _, ts, spaceID, convID := setupBridgeTestEnv(t, 5*time.Second)

	pairNode := func(name string) (PairNodeResponse, *websocket.Conn) {
		p, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", name, 300, ts.URL)
		if err != nil {
			t.Fatalf("GeneratePairingCode %s: %v", name, err)
		}
		r, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: p.Code, NodeName: name}, ts.URL)
		if err != nil {
			t.Fatalf("RedeemPairingCode %s: %v", name, err)
		}
		c := dialTestOfficeNode(t, ts, r.NodeID, r.NodeToken)
		_ = readTestFrame(t, c) // node.welcome
		writeTestFrame(t, c, FrameTypeRosterSync, "", RosterSyncPayload{
			SpaceID: spaceID,
			Full:    true,
			Companions: []RosterCompanionPayload{
				{CompanionID: "cmp_shared", Name: "SharedBot", Online: true, SyncEnabled: boolPtr(true)},
			},
		})
		writeTestFrame(t, c, FrameTypePing, "synced", struct{}{})
		if frame := readTestFrame(t, c); frame.Type != FrameTypePong {
			t.Fatalf("roster sync on %s: %s", name, frame.Type)
		}
		return r, c
	}

	nodeA, connA := pairNode("Office-A")
	nodeB, connB := pairNode("Office-B")

	// Store-level lookup without node_id MUST return ErrAmbiguousCompanion (no LIMIT 1 fallback!).
	if _, err := svc.cfg.Store.GetCompanion(ctx, "", "cmp_shared"); !errors.Is(err, ErrAmbiguousCompanion) {
		t.Fatalf("expected ErrAmbiguousCompanion from GetCompanion without node_id, got %v", err)
	}

	// Dispatch by companion_id WITHOUT node_id MUST return ErrAmbiguousCompanion (409)!
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		ConversationID: convID,
		CompanionID:    "cmp_shared",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "ambiguous by id",
	}); !errors.Is(err, ErrAmbiguousCompanion) {
		t.Fatalf("expected ErrAmbiguousCompanion for multi-node companion_id without node_id, got %v", err)
	}

	// Dispatch by companion name WITHOUT node_id MUST ALSO return ErrAmbiguousCompanion!
	if _, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		ConversationID: convID,
		CompanionID:    "SharedBot",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "ambiguous by name",
	}); !errors.Is(err, ErrAmbiguousCompanion) {
		t.Fatalf("expected ErrAmbiguousCompanion for multi-node companion name without node_id, got %v", err)
	}

	// Explicit (node_id, companion_id, space_id) addressing routes cleanly to nodeA and nodeB respectively!
	resA, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		NodeID:         nodeA.NodeID,
		ConversationID: convID,
		CompanionID:    "cmp_shared",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "for node A",
	})
	if err != nil || resA.NodeID != nodeA.NodeID {
		t.Fatalf("expected dispatch to nodeA (%s), got res=%+v err=%v", nodeA.NodeID, resA, err)
	}
	frameA := readTestFrame(t, connA)
	if frameA.Type != FrameTypeChatDispatch || frameA.ID != resA.DispatchID {
		t.Fatalf("expected chat.dispatch on nodeA, got %+v", frameA)
	}

	resB, err := svc.RouteMessageToCompanion(ctx, DispatchInput{
		SpaceID:        spaceID,
		NodeID:         nodeB.NodeID,
		ConversationID: convID,
		CompanionID:    "cmp_shared",
		SenderUserID:   "usr_owner",
		SenderName:     "Owner",
		Text:           "for node B",
	})
	if err != nil || resB.NodeID != nodeB.NodeID {
		t.Fatalf("expected dispatch to nodeB (%s), got res=%+v err=%v", nodeB.NodeID, resB, err)
	}
	frameB := readTestFrame(t, connB)
	if frameB.Type != FrameTypeChatDispatch || frameB.ID != resB.DispatchID {
		t.Fatalf("expected chat.dispatch on nodeB, got %+v", frameB)
	}
}

func TestBridgeConcurrency_UnbindVsServeNodeWS_ZeroZombieConnections(t *testing.T) {
	ctx := context.Background()
	svc, _, _, ts, spaceID, _ := setupBridgeTestEnv(t, 5*time.Second)

	const iterations = 20
	for i := 0; i < iterations; i++ {
		nodeName := fmt.Sprintf("RaceOffice-%d", i)
		p, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", nodeName, 300, ts.URL)
		if err != nil {
			t.Fatalf("iter %d GeneratePairingCode: %v", i, err)
		}
		paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: p.Code, NodeName: nodeName}, ts.URL)
		if err != nil {
			t.Fatalf("iter %d RedeemPairingCode: %v", i, err)
		}

		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1/office-bridge?node_id=" + paired.NodeID
		startGate := make(chan struct{})

		var wg sync.WaitGroup
		var dialErr error
		var readClosedAfterDial bool
		var unbindErr error

		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startGate
			dialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": []string{"Bearer " + paired.NodeToken}},
			})
			dialErr = err
			if err == nil && conn != nil {
				// Immediately drain reads so the WebSocket close handshake completes promptly
				// when UnbindNode tears down the socket; assert it closes within 2s (no zombie socket).
				readCtx, rCancel := context.WithTimeout(ctx, 2*time.Second)
				for {
					_, _, rErr := conn.Read(readCtx)
					if rErr != nil {
						readClosedAfterDial = true
						break
					}
				}
				rCancel()
				_ = conn.Close(websocket.StatusNormalClosure, "cleanup")
			}
		}()
		go func() {
			defer wg.Done()
			<-startGate
			if i%3 == 1 {
				time.Sleep(time.Duration(i%3) * time.Millisecond)
			}
			unbindErr = svc.UnbindNode(ctx, paired.NodeID)
		}()

		close(startGate)
		wg.Wait()

		if unbindErr != nil {
			t.Fatalf("iter %d UnbindNode failed: %v", i, unbindErr)
		}

		// After UnbindNode returns, node MUST NOT be online and MUST NOT remain in svc.conns.
		if svc.isNodeOnline(paired.NodeID) {
			t.Fatalf("iter %d zombie connection detected: node %s still online after UnbindNode", i, paired.NodeID)
		}
		svc.connsMu.RLock()
		_, exists := svc.conns[paired.NodeID]
		svc.connsMu.RUnlock()
		if exists {
			t.Fatalf("iter %d zombie connection detected: node %s still present in s.conns after UnbindNode", i, paired.NodeID)
		}

		// If WS upgrade completed concurrently with UnbindNode, the server MUST actively close it (no lingering open socket).
		if dialErr == nil && !readClosedAfterDial {
			t.Fatalf("iter %d accepted WS stayed open after UnbindNode (zombie socket)", i)
		}

		// Subsequent dial after UnbindNode MUST be rejected with 401 Unauthorized.
		_, resp, postDialErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": []string{"Bearer " + paired.NodeToken}},
		})
		if postDialErr == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("iter %d expected 401 after UnbindNode, got resp=%v err=%v", i, resp, postDialErr)
		}
	}
}

func TestBridgeWSOriginValidation_RejectsNonHTTPUserinfoQueryAndFragment(t *testing.T) {
	ctx := context.Background()
	svc, _, _, ts, spaceID, _ := setupBridgeTestEnv(t, 5*time.Second)

	// Configure explicit OriginPatterns to verify strict scheme/userinfo/query/fragment/path
	// validation applies even when host/origin patterns would otherwise match.
	tsHost := strings.TrimPrefix(ts.URL, "http://")
	svc.cfg.OriginPatterns = []string{
		ts.URL,
		"http://127.0.0.1:*",
		"https://app.tinadec.test",
		"127.0.0.1:*",
	}

	makeReq := func(origin, host string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "http://"+host+"/ws/v1/office-bridge", nil)
		req.Host = host
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		return req
	}

	allowed := []string{
		"",                          // native Office Core ClientWebSocket (no Origin header)
		ts.URL,                      // exact allowed http origin
		"http://127.0.0.1:54321",    // wildcard port http origin
		"https://app.tinadec.test",  // exact allowed https origin
		"HTTP://127.0.0.1:54321",    // case-insensitive http scheme
	}
	for _, origin := range allowed {
		if !svc.isWSOriginAllowed(makeReq(origin, tsHost)) {
			t.Fatalf("expected Origin %q to be ALLOWED", origin)
		}
	}

	rejected := []string{
		// Non-http(s) schemes
		"ws://" + tsHost,
		"wss://app.tinadec.test",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"chrome-extension://abcdefghijklmnop",
		"ftp://127.0.0.1:21",
		// Userinfo in Origin
		"http://user:pass@" + tsHost,
		"http://attacker@127.0.0.1:54321",
		"https://user@app.tinadec.test",
		// Query strings (including bare trailing '?')
		"http://127.0.0.1:54321?foo=bar",
		"http://127.0.0.1:54321?",
		"https://app.tinadec.test?next=evil",
		// Fragments (including bare trailing '#')
		"http://127.0.0.1:54321#frag",
		"http://127.0.0.1:54321#",
		"https://app.tinadec.test#section",
		// Non-empty paths
		"http://127.0.0.1:54321/evil",
		"https://app.tinadec.test/ws",
		// CRLF / malformed
		"http://127.0.0.1:54321\r\nX-Injected: 1",
		"not-a-valid-origin",
		// Unlisted cross-site origin
		"https://evil.example.com",
	}
	for _, origin := range rejected {
		if svc.isWSOriginAllowed(makeReq(origin, tsHost)) {
			t.Fatalf("expected Origin %q to be REJECTED", origin)
		}
	}

	// Verify default same-host mode (empty OriginPatterns) ALSO enforces http/https + no userinfo/query/fragment.
	svcSameHost := &Service{cfg: Config{}}
	if !svcSameHost.isWSOriginAllowed(makeReq("http://"+tsHost, tsHost)) {
		t.Fatalf("expected same-host http origin to be allowed in default mode")
	}
	if !svcSameHost.isWSOriginAllowed(makeReq("https://"+tsHost, tsHost)) {
		t.Fatalf("expected same-host https origin to be allowed in default mode")
	}
	for _, badSameHost := range []string{
		"ws://" + tsHost,
		"http://user:pass@" + tsHost,
		"http://" + tsHost + "?x=1",
		"http://" + tsHost + "#frag",
		"http://" + tsHost + "/path",
	} {
		if svcSameHost.isWSOriginAllowed(makeReq(badSameHost, tsHost)) {
			t.Fatalf("expected malformed same-host Origin %q to be REJECTED in default mode", badSameHost)
		}
	}

	// End-to-end live ServeNodeWS handshake check: rejected origins return 403 Forbidden.
	p, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "OriginOffice", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	paired, err := svc.RedeemPairingCode(ctx, PairNodeRequest{Code: p.Code, NodeName: "OriginOffice"}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1/office-bridge?node_id=" + paired.NodeID
	for _, badOrigin := range []string{
		"ws://" + tsHost,
		"http://user:pass@" + tsHost,
		"http://" + tsHost + "?q=1",
		"http://" + tsHost + "#h",
	} {
		_, resp, dialErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPHeader: http.Header{
				"Authorization": []string{"Bearer " + paired.NodeToken},
				"Origin":        []string{badOrigin},
			},
		})
		if dialErr == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for live WS Origin %q, got resp=%v err=%v", badOrigin, resp, dialErr)
		}
	}
}



