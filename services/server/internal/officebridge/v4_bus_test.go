package officebridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/netbridge"
	"tinadec.dev/denv/server/internal/protocol"
)

func stringPtr(v string) *string { return &v }
func dialTestNodeWS(t *testing.T, svc *Service, spaceID, nodeName string) (ts *httptest.Server, ws *websocket.Conn, nodeID string) {
	t.Helper()
	ctx := context.Background()
	ts = httptest.NewServer(http.HandlerFunc(svc.ServeNodeWS))
	t.Cleanup(ts.Close)

	pc, err := svc.GeneratePairingCode(ctx, spaceID, "usr_owner", "test-node", 300, ts.URL)
	if err != nil {
		t.Fatalf("GeneratePairingCode: %v", err)
	}
	pairResp, err := svc.RedeemPairingCode(ctx, PairNodeRequest{
		Code:     pc.Code,
		NodeName: nodeName,
		Version:  "1.0.0",
	}, ts.URL)
	if err != nil {
		t.Fatalf("RedeemPairingCode: %v", err)
	}

	wsURL := strings.Replace(ts.URL, "http://", "ws://", 1) + "?node_id=" + pairResp.NodeID
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+pairResp.NodeToken)
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "test done") })

	// Read initial node.welcome frame
	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, data, err := conn.Read(readCtx)
	if err != nil {
		t.Fatalf("read node.welcome: %v", err)
	}
	var env WireEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Type != FrameTypeNodeWelcome {
		t.Fatalf("expected node.welcome, got type=%q err=%v", env.Type, err)
	}
	return ts, conn, pairResp.NodeID
}

func sendTestWSFrame(t *testing.T, conn *websocket.Conn, frameType, id string, payload any) {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	raw, err := json.Marshal(WireEnvelope{
		Type:    frameType,
		ID:      id,
		TS:      time.Now().UnixMilli(),
		Payload: b,
	})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("ws.Write(%s): %v", frameType, err)
	}
}

func readTestWSFrame(t *testing.T, conn *websocket.Conn, wantType string) WireEnvelope {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Until(deadline))
		_, data, err := conn.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("ws.Read waiting for %s: %v", wantType, err)
		}
		var env WireEnvelope
		if json.Unmarshal(data, &env) == nil && env.Type == wantType {
			return env
		}
	}
	t.Fatalf("timed out waiting for WS frame %s", wantType)
	return WireEnvelope{}
}

func TestV4SchemaMigrationAndPGSQL(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLiteStore(ctx, filepath.Join(t.TempDir(), "v4.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	defer st.Close()

	ver, err := st.SchemaVersion(ctx)
	if err != nil || ver < 4 || ver != latestBridgeSchemaVersion {
		t.Fatalf("expected schema version %d (>= 4), got %d (err=%v)", latestBridgeSchemaVersion, ver, err)
	}
	pgSQL := BuildPGNodeBusV4MigrationSQL()
	joined := strings.Join(pgSQL, "\n")
	for _, want := range []string{
		"ADD COLUMN IF NOT EXISTS ring",
		"ADD COLUMN IF NOT EXISTS probe_json",
		"ADD COLUMN IF NOT EXISTS provider_proxy_enabled",
		"ADD COLUMN IF NOT EXISTS run_id",
		"ADD COLUMN IF NOT EXISTS run_lease_expires_at",
		"office_bridge_node_workspaces",
		"office_bridge_node_modes",
		"office_bridge_node_external_agents",
		"office_bridge_work_threads",
		"office_interaction_gates",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("BuildPGNodeBusV4MigrationSQL missing %q", want)
		}
	}
}

func TestV4RecoverPreLeaseThread(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLiteStore(ctx, "file:"+t.Name()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.ExecContext(ctx, `DROP INDEX idx_ob_thread_lease;
		ALTER TABLE office_bridge_work_threads DROP COLUMN run_lease_expires_at;
		ALTER TABLE office_bridge_work_threads DROP COLUMN run_id;
		INSERT INTO office_bridge_work_threads (thread_id, space_id, parent_conversation_id, title, node_id, project_id,
			status, created_by_user_id, created_at, updated_at, archived, office_session_id)
		VALUES ('legacy', 'ch', 'conv', 'job', 'node', 'proj', 'running', 'user', 100, 100, 1, 'saved')`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.expireWorkRuns(ctx, 100+workRunLeaseMs-1); err != nil {
		t.Fatal(err)
	}
	if rec, err := st.GetWorkThread(ctx, "legacy"); err != nil || rec.Status != "running" {
		t.Fatalf("recent legacy run was reset: %+v %v", rec, err)
	}
	if err := st.expireWorkRuns(ctx, 100+workRunLeaseMs); err != nil {
		t.Fatal(err)
	}
	rec, err := st.GetWorkThread(ctx, "legacy")
	if err != nil || rec.Status != "failed" || !rec.Archived || rec.OfficeSessionID != "saved" {
		t.Fatalf("legacy recovery lost thread: %+v %v", rec, err)
	}
	if err := st.beginWorkThreadRun(ctx, rec, rec.UpdatedAt); err == nil {
		t.Fatal("recovery allowed a run on an archived thread")
	}
}

func TestV4WorkRunLeaseFencesOldOwner(t *testing.T) {
	ctx := context.Background()
	var clock atomic.Int64
	clock.Store(1795762800000)
	path := "file:" + t.Name() + "?mode=memory&cache=shared"
	st, err := OpenSQLiteStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `CREATE TABLE conversations (id TEXT PRIMARY KEY, channel_id TEXT, space_id TEXT);
		INSERT INTO conversations VALUES ('conv', 'ch', 'ch')`); err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(Config{Store: st, Clock: clock.Load})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	_, ws, node := dialTestNodeWS(t, svc, "ch", "lease-owner")
	defer ws.Close(websocket.StatusNormalClosure, "done")
	nc, _ := svc.getNodeConn(node)
	req := protocol.CreateWorkThreadRequest{NodeID: node, ProjectID: "proj", Text: "resume"}
	first, err := svc.CreateWorkThreadAndDispatch(ctx, "ch", "conv", "usr_owner", false, req)
	if err != nil {
		t.Fatal(err)
	}
	_ = readTestWSFrame(t, ws, FrameTypeSessionDispatch)
	tid := first.Thread.ThreadID
	gate := protocol.InteractionGateRequestedPayload{GateID: "old-gate", ThreadID: &tid, DispatchID: first.DispatchID,
		GateKind: protocol.InteractionGateKindPlanConfirm, Nonce: "old-nonce", ExpiresAt: clock.Load() + 10*workRunLeaseMs}
	svc.handleInteractionGateRequested(ctx, nc, gate)
	peer, err := OpenSQLiteStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := NewService(Config{Store: peer, Clock: clock.Load})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	clock.Add(workRunLeaseMs * 2 / 3)
	if err := svc.sweepWorkSessions(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Add(workRunLeaseMs / 2)
	if err := peer.expireWorkRuns(ctx, clock.Load()); err != nil {
		t.Fatal(err)
	}
	if got, err := peer.GetWorkThread(ctx, tid); err != nil || got.Status != "awaiting_gate" || got.runID != first.DispatchID {
		t.Fatalf("peer stole an active gate: %+v %v", got, err)
	}
	decision := protocol.DecideInteractionGateRequest{Nonce: gate.Nonce, IdempotencyKey: "old-key", Decision: protocol.InteractionGateDecisionApproved}
	if _, err := restarted.DecideInteractionGate(ctx, "ch", gate.GateID, "usr_owner", false, decision); !errors.Is(err, ErrNodeOffline) {
		t.Fatalf("another instance consumed the live owner's gate: %v", err)
	}
	// Simulate an owner that stopped renewing but can still deliver late callbacks.
	clock.Add(workRunLeaseMs)
	if _, err := restarted.DecideInteractionGate(ctx, "ch", gate.GateID, "usr_owner", false, decision); !errors.Is(err, ErrGateExpired) {
		t.Fatalf("approved expired run before the sweep: %v", err)
	}
	second, err := svc.DispatchWorkThreadSession(ctx, "ch", "conv", "usr_owner", tid, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = readTestWSFrame(t, ws, FrameTypeSessionDispatch)
	_, err = svc.DecideInteractionGate(ctx, "ch", gate.GateID, "usr_owner", false, decision)
	if !errors.Is(err, ErrGateExpired) {
		t.Fatalf("abandoned gate could still be approved: %v", err)
	}
	svc.handleSessionComplete(ctx, nc, protocol.SessionCompletePayload{ThreadID: tid, DispatchID: first.DispatchID, OfficeSessionID: "wrong"})
	if err := peer.finishWorkRun(ctx, tid, first.DispatchID, protocol.WorkThreadStatusFailed, "wrong", clock.Load(), false); !errors.Is(err, ErrDispatchNotFound) {
		t.Fatalf("stale disconnect accepted: %v", err)
	}
	if _, err := peer.InsertInteractionGate(ctx, InteractionGateRecord{GateID: "late", ThreadID: tid, DispatchID: first.DispatchID}); !errors.Is(err, ErrDispatchNotFound) {
		t.Fatalf("late gate accepted: %v", err)
	}
	if got, err := peer.GetWorkThread(ctx, tid); err != nil || got.Status != "running" || got.runID != second.DispatchID || got.OfficeSessionID != "" {
		t.Fatalf("stale owner changed the replacement: %+v %v", got, err)
	}

	// A gate can time out independently of the replacement run's lease.
	gate.DispatchID, gate.GateID, gate.ExpiresAt = second.DispatchID, "short-gate", clock.Load()+1
	svc.handleInteractionGateRequested(ctx, nc, gate)
	clock.Add(1)
	if _, err := svc.DecideInteractionGate(ctx, "ch", gate.GateID, "usr_owner", false, decision); !errors.Is(err, ErrGateExpired) {
		t.Fatalf("approved a timed-out gate on a live run: %v", err)
	}

	// Losing the original socket must expire pending gates even before their TTL.
	gate.GateID, gate.ExpiresAt = "disconnected-gate", clock.Load()+workRunLeaseMs
	svc.handleInteractionGateRequested(ctx, nc, gate)
	stopped := make(chan string, 1)
	svc.SetWorkSessionHooks(WorkSessionHooks{OnSessionFailed: func(_ context.Context, _, _, runID, _ string) {
		stopped <- runID
	}})
	if err := ws.Close(websocket.StatusNormalClosure, "disconnect during approval"); err != nil {
		t.Fatal(err)
	}
	select {
	case runID := <-stopped:
		if runID != second.DispatchID {
			t.Fatalf("disconnect stopped the wrong run: %s", runID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("disconnect did not terminate the waiting run")
	}
	if got, err := peer.GetInteractionGate(ctx, gate.GateID); err != nil || got.Decision != "expired" {
		t.Fatalf("disconnect did not expire the pending gate: %+v %v", got, err)
	}
	if _, err := svc.DecideInteractionGate(ctx, "ch", gate.GateID, "usr_owner", false, decision); !errors.Is(err, ErrGateExpired) {
		t.Fatalf("approved a disconnected run's gate: %v", err)
	}
}

func TestV4ManifestSync_WorkThreads_Gates_RemoteTools_P2P_TrustFirst(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLiteStore(ctx, filepath.Join(t.TempDir(), "bus_v4.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	defer st.Close()

	// Seed a conversations table so ValidateConversationInSpace succeeds cleanly.
	_, err = st.db.ExecContext(ctx, `
		CREATE TABLE conversations (id TEXT PRIMARY KEY, channel_id TEXT NOT NULL, space_id TEXT NOT NULL DEFAULT '');
		INSERT INTO conversations (id, channel_id, space_id) VALUES ('cnv_dev', 'chn_1', 'chn_1');
	`)
	if err != nil {
		t.Fatalf("seed conversations: %v", err)
	}

	broker := netbridge.NewP2pSignalingBroker([]byte("test-p2p-secret-32-bytes-minimum!"), nil)
	svc, err := NewService(Config{
		Store:     st,
		P2PBroker: broker,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	_, ws1, nodeID1 := dialTestNodeWS(t, svc, "chn_1", "MacStudio-Office")
	_, ws2, nodeID2 := dialTestNodeWS(t, svc, "chn_1", "Linux-Hand")

	// 1. node.manifest_sync (ring, probe, workspaces, modes, external_agents, companions, provider_proxy)
	cores := int32(16)
	mem := int64(65536)
	sendTestWSFrame(t, ws1, FrameTypeNodeManifestSync, "ms_1", protocol.NodeManifestSyncPayload{
		NodeID:        nodeID1,
		Full:          true,
		Ring:          protocol.NodeRingOffice,
		ProviderProxy: true,
		Probe: &protocol.NodeProbeDto{
			OS:         "darwin",
			Arch:       "arm64",
			CpuCores:   &cores,
			MemoryMb:   &mem,
			Toolchains: []string{"go", "dotnet", "bun"},
		},
		ToolsHand: []string{"fs.read", "fs.write", "shell.exec"},
		Workspaces: []protocol.NodeWorkspaceDto{
			{NodeID: nodeID1, ProjectID: "prj_core", SpaceID: "chn_1", Name: "TinadecCore", SyncEnabled: true},
		},
		Modes: []protocol.NodeModeDto{
			{NodeID: nodeID1, ModeVersionID: "mv_team_v1", SpaceID: "chn_1", Slug: "team", DisplayName: "Team Mode", Capabilities: []string{"plan", "code"}},
		},
		ExternalAgents: []protocol.NodeExternalAgentDto{
			{NodeID: nodeID1, AgentID: "claude_code", SpaceID: "chn_1", AdapterKind: protocol.ExternalAgentAdapterKindCliStdio, DisplayName: "Claude Code", Version: "1.2.0", Available: true},
		},
		Companions: []protocol.NodeCompanionSummaryDto{
			{CompanionID: "cmp_xiaoya", NodeID: nodeID1, Name: "Xiaoya", Online: true, SyncEnabled: true},
		},
	})

	// Wait for manifest persistence
	var cat protocol.SpaceCatalogResponse
	for i := 0; i < 40; i++ {
		cat, err = svc.GetSpaceCatalog(ctx, "chn_1", "chn_1", false)
		if err == nil && len(cat.Workspaces) == 1 && len(cat.Modes) == 1 && len(cat.ExternalAgents) == 1 && len(cat.Companions) == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(cat.Workspaces) != 1 || len(cat.Modes) != 1 || len(cat.ExternalAgents) != 1 || len(cat.Companions) != 1 {
		t.Fatalf("unexpected space catalog: %+v", cat)
	}

	// Trust-First invariant: Guest MUST have zero visibility!
	if _, err := svc.GetSpaceCatalog(ctx, "chn_1", "chn_1", true); !errors.Is(err, ErrGuestAccessDenied) {
		t.Fatalf("expected ErrGuestAccessDenied for guest catalog, got %v", err)
	}
	if mode, err := ResolveTrustFirstPermissionMode("", false); err != nil || mode != PermissionModeAutoApprove {
		t.Fatalf("expected Trust-First default auto_approve, got %q err=%v", mode, err)
	}
	if mode, err := ResolveTrustFirstPermissionMode("opt_in_strict", false); err != nil || mode != PermissionModeOptInStrict {
		t.Fatalf("expected opt_in_strict, got %q err=%v", mode, err)
	}

	// 2. Create collapsible Work Thread & dispatch (external_cli + default Trust-First auto_approve)
	execKind := protocol.SessionExecutorKindExternalCli
	extAgentID := "claude_code"
	createResp, err := svc.CreateWorkThreadAndDispatch(ctx, "chn_1", "cnv_dev", "usr_owner", false, protocol.CreateWorkThreadRequest{
		NodeID:          nodeID1,
		ProjectID:       "prj_core",
		ExecutorKind:    &execKind,
		ExternalAgentID: &extAgentID,
		Text:            "Fix race condition in LWW coordinator",
	})
	if err != nil {
		t.Fatalf("CreateWorkThreadAndDispatch: %v", err)
	}
	dispEnv := readTestWSFrame(t, ws1, FrameTypeSessionDispatch)
	var dispPayload protocol.SessionDispatchPayload
	if err := json.Unmarshal(dispEnv.Payload, &dispPayload); err != nil {
		t.Fatalf("unmarshal session.dispatch: %v", err)
	}
	if dispPayload.ExecutorKind != protocol.SessionExecutorKindExternalCli || dispPayload.PermissionMode != PermissionModeAutoApprove || derefStrPtr(dispPayload.CallerRole) != "owner" {
		t.Fatalf("unexpected dispatch payload: %+v", dispPayload)
	}

	followup := protocol.CreateWorkThreadRequest{NodeID: nodeID1, ProjectID: "prj_core", Text: "Run again"}
	if _, err := svc.DispatchWorkThreadSession(ctx, "chn_1", "cnv_dev", "usr_owner", createResp.Thread.ThreadID, followup, nil); err == nil {
		t.Fatal("concurrent run accepted for the same Office session")
	}

	// Stream delta + progress + artifact
	sendTestWSFrame(t, ws1, FrameTypeSessionDelta, "d1", protocol.SessionDeltaPayload{
		DispatchID:      createResp.DispatchID,
		ThreadID:        createResp.Thread.ThreadID,
		OfficeSessionID: "osess_1",
		RunID:           "run_1",
		Delta:           "Investigating lock ordering...",
		Seq:             1,
	})
	sendTestWSFrame(t, ws1, FrameTypeSessionProgress, "p1", protocol.SessionProgressPayload{
		DispatchID: createResp.DispatchID,
		ThreadID:   createResp.Thread.ThreadID,
		Kind:       protocol.SessionProgressKindTaskGraph,
		Payload:    map[string]json.RawMessage{"nodes": json.RawMessage(`3`)},
	})

	// 3. Unified Interaction Gate (anti-TOCTOU nonce + concurrent decide + path traversal check)
	// First verify path traversal in gate payload is silently dropped!
	sendTestWSFrame(t, ws1, FrameTypeInteractionGateRequested, "g_bad", protocol.InteractionGateRequestedPayload{
		GateID:     "gat_traversal",
		DispatchID: createResp.DispatchID,
		ThreadID:   &createResp.Thread.ThreadID,
		GateKind:   protocol.InteractionGateKindDiffApproval,
		Title:      "Bad path",
		Nonce:      "nonce_bad",
		ExpiresAt:  time.Now().Add(5 * time.Minute).UnixMilli(),
		Payload:    map[string]json.RawMessage{"file_path": json.RawMessage(`"../../etc/passwd"`)},
	})
	// Now send a valid plan_confirm gate
	sendTestWSFrame(t, ws1, FrameTypeInteractionGateRequested, "g1", protocol.InteractionGateRequestedPayload{
		GateID:     "gat_plan_1",
		DispatchID: createResp.DispatchID,
		ThreadID:   &createResp.Thread.ThreadID,
		GateKind:   protocol.InteractionGateKindPlanConfirm,
		Title:      "Confirm refactor plan",
		Nonce:      "nonce_secret_123",
		ExpiresAt:  time.Now().Add(5 * time.Minute).UnixMilli(),
		Payload:    map[string]json.RawMessage{"file_path": json.RawMessage(`"internal/canvas/lww.go"`)},
	})
	var gates []protocol.InteractionGateDto
	for i := 0; i < 40; i++ {
		gates, err = svc.ListInteractionGates(ctx, "chn_1", "chn_1", "pending", "", 20, false)
		if err == nil && len(gates) == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(gates) != 1 || gates[0].GateID != "gat_plan_1" {
		t.Fatalf("expected exactly 1 valid gate (traversal rejected), got %+v", gates)
	}

	// Wrong nonce MUST fail
	if _, err := svc.DecideInteractionGate(ctx, "chn_1", "gat_plan_1", "usr_owner", false, protocol.DecideInteractionGateRequest{
		Decision:       protocol.InteractionGateDecisionApproved,
		Nonce:          "wrong_nonce",
		IdempotencyKey: "idem_1",
	}); !errors.Is(err, ErrGateNonceMismatch) {
		t.Fatalf("expected ErrGateNonceMismatch, got %v", err)
	}

	// Concurrent race: 8 goroutines attempt to decide simultaneously -> ONLY 1 wins Applied (AlreadyDecided=false)!
	var wg sync.WaitGroup
	var winners, replays int
	var mu sync.Mutex
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, dErr := svc.DecideInteractionGate(ctx, "chn_1", "gat_plan_1", "usr_owner", false, protocol.DecideInteractionGateRequest{
				Decision:       protocol.InteractionGateDecisionApproved,
				Nonce:          "nonce_secret_123",
				IdempotencyKey: "idem_same",
			})
			if dErr != nil {
				t.Errorf("unexpected decide error: %v", dErr)
				return
			}
			mu.Lock()
			if !res.AlreadyDecided && res.NotifiedNode {
				winners++
			} else if res.AlreadyDecided && !res.NotifiedNode {
				replays++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if winners != 1 || replays != 7 {
		t.Fatalf("expected exactly 1 winner and 7 idempotent replays, got winners=%d replays=%d", winners, replays)
	}
	// Node receives interaction.gate_decided
	_ = readTestWSFrame(t, ws1, FrameTypeInteractionGateDecided)

	// Conflicting decision with different idempotency key MUST return ErrGateAlreadyDecided
	if _, err := svc.DecideInteractionGate(ctx, "chn_1", "gat_plan_1", "usr_owner", false, protocol.DecideInteractionGateRequest{
		Decision:       protocol.InteractionGateDecisionRejected,
		Nonce:          "nonce_secret_123",
		IdempotencyKey: "idem_other",
	}); !errors.Is(err, ErrGateAlreadyDecided) {
		t.Fatalf("expected ErrGateAlreadyDecided, got %v", err)
	}

	// 4. Steer, Complete, Archive & Unarchive work thread
	if err := svc.SteerWorkThread(ctx, "chn_1", "cnv_dev", createResp.Thread.ThreadID, "usr_owner", false, "Also add regression test"); err != nil {
		t.Fatalf("SteerWorkThread: %v", err)
	}
	_ = readTestWSFrame(t, ws1, FrameTypeSessionSteer)

	completed := make(chan struct{})
	svc.SetWorkSessionHooks(WorkSessionHooks{OnSessionComplete: func(_ context.Context, _, _, _, _, _ string, _ []protocol.SessionArtifactPayload) {
		close(completed)
	}})
	sendTestWSFrame(t, ws1, FrameTypeSessionComplete, "c1", protocol.SessionCompletePayload{
		DispatchID:      createResp.DispatchID,
		ThreadID:        createResp.Thread.ThreadID,
		OfficeSessionID: "osess_1",
		Summary:         "Fixed and tested.",
	})
	select {
	case <-completed:
	case <-time.After(3 * time.Second):
		t.Fatal("Office completion not persisted")
	}

	archResp, err := svc.ArchiveWorkThread(ctx, "chn_1", "cnv_dev", createResp.Thread.ThreadID, "usr_owner", false, true)
	if err != nil || !archResp.Thread.Archived {
		t.Fatalf("ArchiveWorkThread(true): err=%v archived=%v", err, archResp.Thread.Archived)
	}
	_ = readTestWSFrame(t, ws1, FrameTypeSessionArchive)

	onlyArchived := true
	onlyActive := false
	archivedList, _ := svc.ListWorkThreads(ctx, "chn_1", "cnv_dev", &onlyArchived, false)
	activeList, _ := svc.ListWorkThreads(ctx, "chn_1", "cnv_dev", &onlyActive, false)
	if len(archivedList.Items) != 1 || len(activeList.Items) != 0 {
		t.Fatalf("expected 1 archived & 0 active, got archived=%d active=%d", len(archivedList.Items), len(activeList.Items))
	}

	unarchResp, err := svc.ArchiveWorkThread(ctx, "chn_1", "cnv_dev", createResp.Thread.ThreadID, "usr_owner", false, false)
	if err != nil || unarchResp.Thread.Archived {
		t.Fatalf("ArchiveWorkThread(false): err=%v archived=%v", err, unarchResp.Thread.Archived)
	}

	tid := createResp.Thread.ThreadID
	if err := svc.CancelWorkThread(ctx, "chn_1", "cnv_dev", tid, "usr_owner", false, false, "late"); !errors.Is(err, ErrDispatchNotFound) {
		t.Fatalf("late cancel: %v", err)
	}
	if err := svc.SteerWorkThread(ctx, "chn_1", "cnv_dev", tid, "usr_owner", false, "late"); !errors.Is(err, ErrDispatchNotFound) {
		t.Fatalf("late steer: %v", err)
	}
	invalid := protocol.SessionExecutorKind("unsupported")
	bad := followup
	bad.ExecutorKind = &invalid
	if _, err := svc.DispatchWorkThreadSession(ctx, "chn_1", "cnv_dev", "usr_owner", tid, bad, nil); err == nil {
		t.Fatal("invalid executor silently resumed the previous agent")
	}
	stops := make(chan string, 8)
	svc.SetWorkSessionHooks(WorkSessionHooks{OnSessionFailed: func(_ context.Context, _, threadID, runID, reason string) {
		if threadID == tid {
			stops <- runID + ":" + reason
		}
	}})
	var bound string
	retry, err := svc.DispatchWorkThreadSession(ctx, "chn_1", "cnv_dev", "usr_owner", tid, followup, func(threadID, runID string) error {
		if threadID != tid {
			return errors.New("bound wrong thread")
		}
		bound = runID
		return nil
	})
	if err != nil || retry.DispatchID == createResp.DispatchID {
		t.Fatalf("restart completed session: %+v %v", retry, err)
	}
	if active, err := svc.IsWorkSessionActive(ctx, tid, bound); err != nil || !active || bound != retry.DispatchID {
		t.Fatalf("missing run binding: %s", bound)
	}
	restart := readTestWSFrame(t, ws1, FrameTypeSessionDispatch)
	var resumed protocol.SessionDispatchPayload
	if err := json.Unmarshal(restart.Payload, &resumed); err != nil || resumed.ExternalAgentID == nil || *resumed.ExternalAgentID != extAgentID || resumed.OfficeSessionID == nil || *resumed.OfficeSessionID != "osess_1" {
		t.Fatalf("restart lost its executor or session: %+v %v", resumed, err)
	}
	if err := svc.CancelWorkThread(ctx, "chn_1", "cnv_dev", tid, "usr_owner", false, false, "stop"); err != nil {
		t.Fatal(err)
	}
	_ = readTestWSFrame(t, ws1, FrameTypeSessionCancel)
	select {
	case stop := <-stops:
		if active, err := svc.IsWorkSessionActive(ctx, tid, bound); err != nil || active || stop != bound+":cancelled" {
			t.Fatalf("unexpected stopped run: %q", stop)
		}
	case <-time.After(time.Second):
		t.Fatal("no cancellation hook")
	}
	if err := st.updateLiveThreadStatus(ctx, tid, bound, protocol.WorkThreadStatusRunning, "stale", time.Now().UnixMilli()); !errors.Is(err, ErrDispatchNotFound) {
		t.Fatal(err)
	}
	ended, err := st.GetWorkThread(ctx, tid)
	if err != nil || ended.Status != "completed" || ended.OfficeSessionID != "osess_1" {
		t.Fatalf("late progress changed the stopped session: %+v %v", ended, err)
	}

	// 5. Remote tool invoke RPC + path traversal guard
	if _, err := svc.InvokeRemoteTool(ctx, "chn_1", "chn_1", nodeID2, false, protocol.ToolRemoteInvokePayload{
		CallID:            "call_bad",
		LeaseToken:        "lease_1",
		TargetWorkspaceID: "ws_1",
		ToolID:            "fs.read",
		Args:              map[string]json.RawMessage{"file_path": json.RawMessage(`"../secret.env"`)},
	}); !errors.Is(err, ErrInvalidFilePath) {
		t.Fatalf("expected ErrInvalidFilePath for traversal in remote tool args, got %v", err)
	}

	go func() {
		invEnv := readTestWSFrame(t, ws2, FrameTypeToolRemoteInvoke)
		var inv protocol.ToolRemoteInvokePayload
		_ = json.Unmarshal(invEnv.Payload, &inv)
		if derefStrPtr(inv.CallerRole) != "member" {
			t.Errorf("unverified tool caller role: %v", inv.CallerRole)
		}
		preview := "ok: 42 lines"
		sendTestWSFrame(t, ws2, FrameTypeToolRemoteResult, inv.CallID, protocol.ToolRemoteResultPayload{
			CallID:  inv.CallID,
			Ok:      true,
			Preview: &preview,
		})
	}()
	toolRes, err := svc.InvokeRemoteTool(ctx, "chn_1", "chn_1", nodeID2, false, protocol.ToolRemoteInvokePayload{
		CallerRole:        stringPtr("owner"),
		CallID:            "call_ok_1",
		LeaseToken:        "lease_1",
		TargetWorkspaceID: "ws_1",
		ToolID:            "fs.read",
		Args:              map[string]json.RawMessage{"file_path": json.RawMessage(`"README.md"`)},
	})
	if err != nil || !toolRes.Ok || toolRes.Preview == nil || *toolRes.Preview != "ok: 42 lines" {
		t.Fatalf("InvokeRemoteTool failed: err=%v res=%+v", err, toolRes)
	}

	// A mode chosen by slug must survive a retry, but the role belongs to the current actor.
	modeThread, err := svc.CreateWorkThreadAndDispatch(ctx, "chn_1", "cnv_dev", "usr_member", false, protocol.CreateWorkThreadRequest{
		NodeID: nodeID1, ProjectID: "prj_core", Text: "Plan a release", ModeSlug: stringPtr(" team "),
	})
	if err != nil {
		t.Fatal(err)
	}
	modeThreadID := modeThread.Thread.ThreadID
	for i, expect := range []struct{ role, slug string }{{"member", "team"}, {"owner", "team"}, {"owner", "review"}, {"owner", "review"}} {
		if i > 0 {
			req := followup
			if i == 2 {
				req.ModeSlug = stringPtr("review")
			}
			res, err := svc.DispatchWorkThreadSession(ctx, "chn_1", "cnv_dev", "usr_owner", modeThreadID, req, nil)
			if err != nil || derefStrPtr(res.Thread.ModeSlug) != expect.slug {
				t.Fatalf("resume %d: %+v, %v", i, res.Thread, err)
			}
		}
		var run protocol.SessionDispatchPayload
		if err := json.Unmarshal(readTestWSFrame(t, ws1, FrameTypeSessionDispatch).Payload, &run); err != nil {
			t.Fatal(err)
		}
		if derefStrPtr(run.ModeSlug) != expect.slug || run.ModeVersionID != nil || derefStrPtr(run.CallerRole) != expect.role {
			t.Fatalf("dispatch %d: got slug %q role %q", i, derefStrPtr(run.ModeSlug), derefStrPtr(run.CallerRole))
		}
		if err := svc.CancelWorkThread(ctx, "chn_1", "cnv_dev", modeThreadID, "usr_owner", true, false, "stop"); err != nil {
			t.Fatal(err)
		}
		_ = readTestWSFrame(t, ws1, FrameTypeSessionCancel)
	}

	// 6. P2P offer/answer/ice signaling bridged through netbridge.P2pSignalingBroker
	sendTestWSFrame(t, ws1, FrameTypeP2POffer, "p2p_1", protocol.P2pOfferPayload{
		TargetNodeID:  nodeID2,
		TransportHint: protocol.P2pTransportHintLan,
		SDPOrEndpoint: "192.168.1.10:49100",
	})
	offerEnv := readTestWSFrame(t, ws2, FrameTypeP2POffer)
	var forwardedOffer protocol.P2pOfferPayload
	if err := json.Unmarshal(offerEnv.Payload, &forwardedOffer); err != nil {
		t.Fatalf("unmarshal forwarded offer: %v", err)
	}
	if forwardedOffer.Ticket == "" || forwardedOffer.SessionID == "" {
		t.Fatalf("expected P2pSignalingBroker to mint ticket and session_id, got %+v", forwardedOffer)
	}
	sendTestWSFrame(t, ws2, FrameTypeP2PAnswer, forwardedOffer.SessionID, protocol.P2pAnswerPayload{
		SessionID:     forwardedOffer.SessionID,
		TargetNodeID:  nodeID1,
		TransportHint: protocol.P2pTransportHintLan,
		Ticket:        forwardedOffer.Ticket,
		SDPOrEndpoint: "192.168.1.20:49200",
	})
	_ = readTestWSFrame(t, ws1, FrameTypeP2PAnswer)

	lost, err := svc.DispatchWorkThreadSession(ctx, "chn_1", "cnv_dev", "usr_owner", tid, followup, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = readTestWSFrame(t, ws1, FrameTypeSessionDispatch)
	if _, err := svc.SetNodePaused(ctx, nodeID1, true); err != nil {
		t.Fatal(err)
	}
	select {
	case stop := <-stops:
		if stop != lost.DispatchID+":office node disconnected" {
			t.Fatalf("wrong interrupted run: %q", stop)
		}
	case <-time.After(time.Second):
		t.Fatal("no disconnect hook")
	}
	interrupted, err := st.GetWorkThread(ctx, tid)
	if err != nil || interrupted.Status != "failed" || interrupted.runID != "" {
		t.Fatalf("paused worker left a running dispatch: %+v, %v", interrupted, err)
	}
}
