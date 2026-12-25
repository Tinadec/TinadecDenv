package shared

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
	"tinadec.dev/denv/server/internal/work"
)

type unsupportedDummyStore struct{ store.Store }

func TestOfficeBridgeHandlers_P1_7UnsupportedStoreFailsLoudly(t *testing.T) {
	srv := &Server{
		store:   unsupportedDummyStore{},
		dataDir: t.TempDir(),
	}
	_, err := initOfficeBridge(context.Background(), srv)
	if !errors.Is(err, officebridge.ErrUnsupportedStoreDriver) {
		t.Fatalf("expected ErrUnsupportedStoreDriver on non-SQLite/non-PG store, got %v", err)
	}
}

func TestOfficeBridgeHandlers_P1_1SpaceScope_P1_6RateLimit_P2_11SSETicketAndNoQueryToken(t *testing.T) {
	ts, _, tok, chID, dbStore := newSelfhostOfficeBridgeTestEnv(t)

	// Insert a cross-channel space directly into SQLite to verify HTTP 403 space_access_denied!
	nowMs := time.Now().UnixMilli()
	_, err := dbStore.DB().ExecContext(context.Background(), `
		INSERT INTO spaces (id, channel_id, name, owner_user_id, created_at, updated_at)
		VALUES ('spc_foreign', 'chn_other_tenant', 'Foreign Space', 'usr_other', ?, ?)
	`, nowMs, nowMs)
	if err != nil {
		t.Fatalf("insert foreign space: %v", err)
	}

	// P1-1: Cross-channel space_id -> 403 space_access_denied!
	crossReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/office-bridge/nodes?space_id=spc_foreign", nil)
	crossReq.Header.Set("Authorization", "Bearer "+tok)
	crossResp, err := http.DefaultClient.Do(crossReq)
	if err != nil {
		t.Fatalf("GET nodes foreign space: %v", err)
	}
	crossResp.Body.Close()
	if crossResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-channel space_id, got %d", crossResp.StatusCode)
	}

	// Missing space_id -> 404 space_not_found!
	missingReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/office-bridge/nodes?space_id=spc_does_not_exist", nil)
	missingReq.Header.Set("Authorization", "Bearer "+tok)
	missingResp, err := http.DefaultClient.Do(missingReq)
	if err != nil {
		t.Fatalf("GET nodes missing space: %v", err)
	}
	missingResp.Body.Close()
	if missingResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown space_id, got %d", missingResp.StatusCode)
	}

	// P2-11: Passing `?token=<jwt>` on SSE MUST be rejected with 400 token_query_forbidden!
	tokReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/office-bridge/events?token="+tok, nil)
	tokResp, err := http.DefaultClient.Do(tokReq)
	if err != nil {
		t.Fatalf("GET events?token=: %v", err)
	}
	tokResp.Body.Close()
	if tokResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 token_query_forbidden when ?token= is passed, got %d", tokResp.StatusCode)
	}

	// P2-11: Issue single-use SSE ticket via POST /api/v1/office-bridge/events/ticket -> 201!
	ticketReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/office-bridge/events/ticket", bytes.NewBufferString(`{"space_id":"`+chID+`"}`))
	ticketReq.Header.Set("Authorization", "Bearer "+tok)
	ticketReq.Header.Set("Content-Type", "application/json")
	ticketResp, err := http.DefaultClient.Do(ticketReq)
	if err != nil {
		t.Fatalf("POST events/ticket: %v", err)
	}
	if ticketResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for events/ticket, got %d", ticketResp.StatusCode)
	}
	var ticketDto officebridge.SSETicketDto
	if err := json.NewDecoder(ticketResp.Body).Decode(&ticketDto); err != nil {
		t.Fatalf("decode ticket: %v", err)
	}
	ticketResp.Body.Close()
	if ticketDto.Ticket == "" || !strings.Contains(ticketDto.EventsURL, "ticket=") {
		t.Fatalf("unexpected ticket dto: %+v", ticketDto)
	}

	// Connect once with ?ticket= -> 200 text/event-stream!
	sseCtx, sseCancel := context.WithCancel(context.Background())
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+ticketDto.EventsURL, nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET events with ticket: %v", err)
	}
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected 200 text/event-stream for valid single-use ticket, got %d %s", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}
	sseCancel()
	sseResp.Body.Close()

	// Replay same ticket -> 401 invalid_sse_ticket!
	replayResp, err := http.Get(ts.URL + ticketDto.EventsURL)
	if err != nil {
		t.Fatalf("replay ticket: %v", err)
	}
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on SSE ticket replay, got %d", replayResp.StatusCode)
	}

	// P1-6: Repeated failed /pair attempts from same IP trigger 429 + Retry-After!
	for i := 0; i < officebridge.DefaultPairMaxFailures; i++ {
		pReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/office-bridge/pair", bytes.NewBufferString(`{"code":"TND-BAD00-BAD00-BAD00-BAD00","node_name":"BadBox"}`))
		pReq.Header.Set("Content-Type", "application/json")
		pReq.Header.Set("X-Forwarded-For", "198.51.100.42")
		pResp, err := http.DefaultClient.Do(pReq)
		if err != nil {
			t.Fatalf("pair attempt %d: %v", i, err)
		}
		pResp.Body.Close()
	}
	lockReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/office-bridge/pair", bytes.NewBufferString(`{"code":"TND-BAD00-BAD00-BAD00-BAD00","node_name":"BadBox"}`))
	lockReq.Header.Set("Content-Type", "application/json")
	lockReq.Header.Set("X-Forwarded-For", "198.51.100.42")
	lockResp, err := http.DefaultClient.Do(lockReq)
	if err != nil {
		t.Fatalf("locked pair attempt: %v", err)
	}
	lockResp.Body.Close()
	if lockResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on locked-out IP, got %d", lockResp.StatusCode)
	}
}

func newSelfhostOfficeBridgeTestEnv(t *testing.T) (*httptest.Server, *Server, string, string, *sqlitestore.SQLiteStore) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmp, "denv.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	licPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: licPub,
		Clock:                 func() int64 { return time.Now().UnixMilli() },
	})
	if err != nil {
		t.Fatalf("license.NewGate: %v", err)
	}
	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost-test",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1",
		DataDir:     tmp,
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	initBody := `{"workspace_name":"Test Org","admin_handle":"owner","admin_email":"owner@example.com","admin_password":"Password123!","admin_display_name":"Owner"}`
	resp, err := http.Post(ts.URL+"/api/v1/setup/init", "application/json", strings.NewReader(initBody))
	if err != nil {
		t.Fatalf("setup/init: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 from setup/init, got %d", resp.StatusCode)
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
		Channel     struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&initResp); err != nil {
		t.Fatalf("decode setup/init: %v", err)
	}
	return ts, srv, initResp.AccessToken, initResp.Channel.ID, st
}

func TestOfficeBridgeDispatchRestartRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, _, _, cid, db := newSelfhostOfficeBridgeTestEnv(t)
	channel, err := db.GetChannel(ctx, cid)
	if err != nil {
		t.Fatal(err)
	}
	var conv string
	if err := db.DB().QueryRowContext(ctx, `SELECT id FROM conversations WHERE channel_id = ? LIMIT 1`, cid).Scan(&conv); err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	clock.Store(time.Now().UnixMilli())
	instance := func() (*work.Service, *officebridge.Service) {
		t.Helper()
		st, err := officebridge.NewStoreFromDB(ctx, db.DB())
		if err != nil {
			t.Fatal(err)
		}
		ob, err := officebridge.NewService(officebridge.Config{Store: st, Clock: clock.Load})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ob.Close() })
		w, err := work.NewService(work.ServiceConfig{Store: db, Clock: clock.Load, RuntimeNodes: officeRuntimeAdapter{ob: ob}})
		if err != nil {
			t.Fatal(err)
		}
		w.SetNodeSessionDispatcher(officeNodeDispatcherAdapter{ob: ob})
		ob.SetWorkSessionHooks(officebridge.WorkSessionHooks{OnSessionFailed: w.OnNodeSessionFailed})
		return w, ob
	}
	first, owner := instance()
	pair, err := owner.PairAuthorizedNode(ctx, cid, channel.OwnerUserID, officebridge.PairNodeRequest{NodeName: "restart"}, "")
	if err != nil {
		t.Fatal(err)
	}
	connect := func(ob *officebridge.Service) *websocket.Conn {
		t.Helper()
		ts := httptest.NewServer(http.HandlerFunc(ob.ServeNodeWS))
		t.Cleanup(ts.Close)
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"?node_id="+pair.NodeID, &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": []string{"Bearer " + pair.NodeToken}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ws.Close(websocket.StatusNormalClosure, "done") })
		if _, _, err := ws.Read(ctx); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	readRun := func(ws *websocket.Conn) protocol.SessionDispatchPayload {
		t.Helper()
		_, raw, err := ws.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var env officebridge.WireEnvelope
		var run protocol.SessionDispatchPayload
		if json.Unmarshal(raw, &env) != nil || env.Type != officebridge.FrameTypeSessionDispatch || json.Unmarshal(env.Payload, &run) != nil || run.DispatchID == "" {
			t.Fatalf("expected session.dispatch, got %s", raw)
		}
		return run
	}
	ws := connect(owner)
	p, err := first.CreateProject(ctx, cid, channel.OwnerUserID, protocol.CreateProjectRequest{SpaceID: cid, Slug: "restart", Name: "Restart"})
	if err != nil {
		t.Fatal(err)
	}
	job, err := first.BootstrapProjectRepoWiki(ctx, cid, channel.OwnerUserID, p.ID, protocol.BootstrapRepoWikiRequest{ConversationID: &conv})
	if err != nil || !job.DispatchedLive {
		t.Fatalf("initial dispatch: %+v %v", job, err)
	}
	old := readRun(ws)
	restarted, peer := instance()
	clock.Add(work.DefaultLeaseDurationMs)
	if live, err := owner.IsWorkSessionActive(ctx, old.ThreadID, old.DispatchID); err != nil || !live {
		t.Fatalf("owner did not renew: %v %v", live, err)
	}
	if changed, err := restarted.SweepExpiredDispatches(ctx, cid); err != nil || len(changed) != 0 {
		t.Fatalf("peer stole live lease: %+v %v", changed, err)
	}
	// Stop advancing the old owner. Its late shutdown must not affect the retry.
	clock.Add(work.DefaultLeaseDurationMs + 1)
	restarted.RunSchedulerTick(ctx)
	queued, err := restarted.GetDispatch(ctx, cid, job.DispatchID)
	if err != nil || queued.Status != protocol.DispatchLifecycleStatusQueued || queued.Attempts != 1 {
		t.Fatalf("offline retry: %+v %v", queued, err)
	}
	newWS := connect(peer)
	sent, err := restarted.PumpDispatchQueue(ctx, cid)
	if err != nil || len(sent) != 1 || sent[0].DispatchID != job.DispatchID || sent[0].Attempts != 2 {
		t.Fatalf("restart failed to dispatch: %+v %v", sent, err)
	}
	next := readRun(newWS)
	if next.ThreadID != old.ThreadID || next.DispatchID == old.DispatchID || next.Text != old.Text {
		t.Fatalf("retry lost its binding: %+v vs %+v", next, old)
	}
	if err := ws.Close(websocket.StatusNormalClosure, "late disconnect"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if live, err := peer.IsWorkSessionActive(ctx, next.ThreadID, next.DispatchID); err != nil || !live {
		t.Fatalf("old shutdown cleared new run: %v %v", live, err)
	}
	if err := peer.CancelWorkThread(ctx, cid, conv, next.ThreadID, channel.OwnerUserID, false, false, "stop"); err != nil {
		t.Fatal(err)
	}
	ended, err := restarted.GetDispatch(ctx, cid, job.DispatchID)
	if err != nil || ended.Status != protocol.DispatchLifecycleStatusFailed || ended.LastError != "cancelled" {
		t.Fatalf("new run callback lost: %+v %v", ended, err)
	}
}

func TestOfficeBridgeHandlers_OriginPatterns_And_AdminRevokeDisconnect(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmp, "denv.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	licPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: licPub,
		Clock:                 func() int64 { return time.Now().UnixMilli() },
	})
	if err != nil {
		t.Fatalf("license.NewGate: %v", err)
	}
	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName:    "denv-selfhost-origin-test",
		Mode:           protocol.HostModeSelfhost,
		Store:          st,
		Gate:           gate,
		IssuerURL:      "http://127.0.0.1",
		DataDir:        tmp,
		OriginPatterns: []string{"http://127.0.0.1:*"},
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	initBody := `{"workspace_name":"Origin Org","admin_handle":"owner","admin_email":"owner@example.com","admin_password":"Password123!","admin_display_name":"Owner"}`
	resp, err := http.Post(ts.URL+"/api/v1/setup/init", "application/json", strings.NewReader(initBody))
	if err != nil {
		t.Fatalf("setup/init: %v", err)
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
		Channel     struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&initResp); err != nil {
		t.Fatalf("decode setup/init: %v", err)
	}
	resp.Body.Close()

	// Create pairing code & redeem.
	pairCodeReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/office-bridge/pairing-codes", bytes.NewBufferString(`{"space_id":"`+initResp.Channel.ID+`"}`))
	pairCodeReq.Header.Set("Authorization", "Bearer "+initResp.AccessToken)
	pairCodeReq.Header.Set("Content-Type", "application/json")
	pairCodeResp, err := http.DefaultClient.Do(pairCodeReq)
	if err != nil || pairCodeResp.StatusCode != http.StatusCreated {
		t.Fatalf("create pairing code: resp=%v err=%v", pairCodeResp, err)
	}
	var pairingDto officebridge.PairingCodeDto
	_ = json.NewDecoder(pairCodeResp.Body).Decode(&pairingDto)
	pairCodeResp.Body.Close()

	redeemResp, err := http.Post(ts.URL+"/api/v1/office-bridge/pair", "application/json", strings.NewReader(`{"code":"`+pairingDto.Code+`","node_name":"OriginNode"}`))
	if err != nil || redeemResp.StatusCode != http.StatusOK {
		t.Fatalf("redeem pairing code: resp=%v err=%v", redeemResp, err)
	}
	var paired officebridge.PairNodeResponse
	_ = json.NewDecoder(redeemResp.Body).Decode(&paired)
	redeemResp.Body.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1/office-bridge?node_id=" + paired.NodeID

	// 1. Disallowed browser Origin -> 403 Forbidden.
	_, badResp, badErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + paired.NodeToken},
			"Origin":        []string{"https://evil.example.com"},
		},
	})
	if badErr == nil || badResp == nil || badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed browser Origin, got resp=%v err=%v", badResp, badErr)
	}

	// 2. Configured loopback Origin ("http://127.0.0.1:*") -> allowed!
	loopbackConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + paired.NodeToken},
			"Origin":        []string{"http://127.0.0.1:54321"},
		},
	})
	if err != nil {
		t.Fatalf("expected configured OriginPattern http://127.0.0.1:* to connect, got %v", err)
	}
	_ = loopbackConn.Close(websocket.StatusNormalClosure, "done")

	// 3. Native Office Core (empty Origin) -> allowed!
	nativeConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + paired.NodeToken},
		},
	})
	if err != nil {
		t.Fatalf("expected native empty-Origin WS to connect, got %v", err)
	}
	t.Cleanup(func() { _ = nativeConn.Close(websocket.StatusNormalClosure, "cleanup") })
	// Drain node.welcome.
	wCtx, wCancel := context.WithTimeout(ctx, 2*time.Second)
	if _, _, err := nativeConn.Read(wCtx); err != nil {
		t.Fatalf("read node.welcome: %v", err)
	}
	wCancel()

	// 4. Admin POST /api/v1/admin/office-bridge/nodes/{nodeId}/revoke -> 200, revokes & disconnects active WS immediately!
	revReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/office-bridge/nodes/"+paired.NodeID+"/revoke", nil)
	revReq.Header.Set("Authorization", "Bearer "+initResp.AccessToken)
	revResp, err := http.DefaultClient.Do(revReq)
	if err != nil || revResp.StatusCode != http.StatusOK {
		t.Fatalf("admin revoke: resp=%v err=%v", revResp, err)
	}
	var revPayload struct {
		Node officebridge.OfficeNodeDto `json:"node"`
	}
	_ = json.NewDecoder(revResp.Body).Decode(&revPayload)
	revResp.Body.Close()
	if revPayload.Node.RevokedAt <= 0 || revPayload.Node.TokenGeneration != 2 || revPayload.Node.OwnerUserID == "" {
		t.Fatalf("unexpected revoke payload: %+v", revPayload.Node)
	}

	// Read node.revoked frame, then verify socket closes immediately.
	fCtx, fCancel := context.WithTimeout(ctx, 2*time.Second)
	_, frameData, fErr := nativeConn.Read(fCtx)
	fCancel()
	if fErr != nil || !strings.Contains(string(frameData), `"node.revoked"`) {
		t.Fatalf("expected node.revoked frame before close, got data=%q err=%v", string(frameData), fErr)
	}
	cCtx, cCancel := context.WithTimeout(ctx, 2*time.Second)
	_, _, cErr := nativeConn.Read(cCtx)
	cCancel()
	if cErr == nil {
		t.Fatal("expected WS to close immediately after admin revoke")
	}

	// Reconnect after revoke -> 401 Unauthorized.
	_, reResp, reErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + paired.NodeToken}},
	})
	if reErr == nil || reResp == nil || reResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on reconnect after admin revoke, got resp=%v err=%v", reResp, reErr)
	}
}

func TestOfficeBridgeHandlers_Pillar5_CancelDiffApprovalAndSessionRevokedSSE(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := sqlitestore.Open(filepath.Join(tmp, "pillar5_http.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("keygen: %v", err)
	}
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 func() int64 { return time.Now().UnixMilli() },
	})
	if err != nil {
		t.Fatalf("license gate: %v", err)
	}

	srv, err := BuildServer(ctx, ServerConfig{
		ServiceName: "denv-selfhost-pillar5-test",
		Mode:        protocol.HostModeSelfhost,
		Store:       st,
		Gate:        gate,
		IssuerURL:   "http://127.0.0.1",
		DataDir:     tmp,
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	initBody := `{"workspace_name":"Pillar5 Org","admin_handle":"owner","admin_email":"owner@example.com","admin_password":"Password123!","admin_display_name":"Owner"}`
	resp, err := http.Post(ts.URL+"/api/v1/setup/init", "application/json", strings.NewReader(initBody))
	if err != nil {
		t.Fatalf("setup/init: %v", err)
	}
	var initResp struct {
		AccessToken string `json:"access_token"`
		Channel     struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&initResp)
	resp.Body.Close()

	spaceID := initResp.Channel.ID
	token := initResp.AccessToken

	// Create a conversation in the space.
	convReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/conversations", bytes.NewBufferString(`{"title":"general","kind":"group","space_id":"`+spaceID+`"}`))
	convReq.Header.Set("Authorization", "Bearer "+token)
	convReq.Header.Set("Content-Type", "application/json")
	convResp, err := http.DefaultClient.Do(convReq)
	if err != nil || convResp.StatusCode != http.StatusCreated {
		t.Fatalf("create conversation: resp=%v err=%v", convResp, err)
	}
	var convDto struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(convResp.Body).Decode(&convDto)
	convResp.Body.Close()

	// 1. Session-bound SSE ticket carries jti/user_id/space_id/scope & rejects revoked session on subscribe!
	tktReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/office-bridge/events/ticket", bytes.NewBufferString(`{"space_id":"`+spaceID+`"}`))
	tktReq.Header.Set("Authorization", "Bearer "+token)
	tktReq.Header.Set("Content-Type", "application/json")
	tktResp, err := http.DefaultClient.Do(tktReq)
	if err != nil || tktResp.StatusCode != http.StatusCreated {
		t.Fatalf("issue sse ticket: resp=%v err=%v", tktResp, err)
	}
	var tktDto officebridge.SSETicketDto
	_ = json.NewDecoder(tktResp.Body).Decode(&tktDto)
	tktResp.Body.Close()
	if tktDto.JTI == "" || tktDto.UserID == "" || tktDto.SpaceID != spaceID || tktDto.Scope == "" {
		t.Fatalf("expected session/jti/user/scope bound SSE ticket, got %+v", tktDto)
	}

	// Simulate session revocation hook rejecting this session before SSE subscribe.
	srv.OfficeBridge().SetSessionValidator(func(_ context.Context, _ string, _ string, _ int) error {
		return errors.New("revoked_test")
	})
	revSSEResp, err := http.Get(ts.URL + tktDto.EventsURL)
	if err != nil {
		t.Fatalf("sse revoked get: %v", err)
	}
	revSSEResp.Body.Close()
	if revSSEResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 session_revoked on SSE subscribe after revocation, got %d", revSSEResp.StatusCode)
	}
	// Restore validator for rest of test.
	srv.OfficeBridge().SetSessionValidator(nil)

	// 2. Pair node, connect WS, sync companion, dispatch -> HTTP cancel & HTTP diff-approval flow.
	pairReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/office-bridge/pairing-codes", bytes.NewBufferString(`{"space_id":"`+spaceID+`"}`))
	pairReq.Header.Set("Authorization", "Bearer "+token)
	pairReq.Header.Set("Content-Type", "application/json")
	pairResp, _ := http.DefaultClient.Do(pairReq)
	var pDto officebridge.PairingCodeDto
	_ = json.NewDecoder(pairResp.Body).Decode(&pDto)
	pairResp.Body.Close()

	redeemResp, _ := http.Post(ts.URL+"/api/v1/office-bridge/pair", "application/json", strings.NewReader(`{"code":"`+pDto.Code+`","node_name":"P5Node"}`))
	var paired officebridge.PairNodeResponse
	_ = json.NewDecoder(redeemResp.Body).Decode(&paired)
	redeemResp.Body.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1/office-bridge?node_id=" + paired.NodeID
	wsConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + paired.NodeToken}},
	})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	t.Cleanup(func() { _ = wsConn.Close(websocket.StatusNormalClosure, "done") })
	rCtx, rCancel := context.WithTimeout(ctx, 2*time.Second)
	_, _, _ = wsConn.Read(rCtx) // node.welcome
	rCancel()

	syncFrame, _ := json.Marshal(officebridge.WireEnvelope{
		Type: officebridge.FrameTypeRosterSync,
		TS:   time.Now().UnixMilli(),
		Payload: json.RawMessage(`{"space_id":"` + spaceID + `","full":true,"companions":[{"companion_id":"cmp_p5","name":"P5Bot","online":true,"sync_enabled":true}]}`),
	})
	_ = wsConn.Write(ctx, websocket.MessageText, syncFrame)
	for i := 0; i < 30; i++ {
		if list, _ := srv.OfficeBridge().ListCompanions(ctx, spaceID, paired.NodeID, true, false); len(list) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Dispatch via HTTP POST /api/v1/office-bridge/dispatch.
	dispReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/office-bridge/dispatch", bytes.NewBufferString(
		`{"space_id":"`+spaceID+`","node_id":"`+paired.NodeID+`","conversation_id":"`+convDto.ID+`","companion_id":"cmp_p5","text":"edit app.go"}`,
	))
	dispReq.Header.Set("Authorization", "Bearer "+token)
	dispReq.Header.Set("Content-Type", "application/json")
	dispResp, err := http.DefaultClient.Do(dispReq)
	if err != nil || dispResp.StatusCode != http.StatusAccepted {
		t.Fatalf("dispatch http: resp=%v err=%v", dispResp, err)
	}
	var dispRes officebridge.DispatchResult
	_ = json.NewDecoder(dispResp.Body).Decode(&dispRes)
	dispResp.Body.Close()

	// Drain chat.dispatch on WS.
	dCtx, dCancel := context.WithTimeout(ctx, 2*time.Second)
	_, _, _ = wsConn.Read(dCtx)
	dCancel()

	// Node sends chat.diff_approval.
	diffStr := "--- a/app.go\n+++ b/app.go\n-old\n+new\n"
	baseSum := sha256.Sum256([]byte("old"))
	diffSum := sha256.Sum256([]byte(diffStr))
	baseHex := hex.EncodeToString(baseSum[:])
	diffHex := hex.EncodeToString(diffSum[:])
	daPayload, _ := json.Marshal(officebridge.ChatDiffApprovalPayload{
		ApprovalID:     "dap_http_1",
		DispatchID:     dispRes.DispatchID,
		ConversationID: convDto.ID,
		CompanionID:    "cmp_p5",
		WorkspaceID:    "ws_http",
		FilePath:       "app.go",
		UnifiedDiff:    diffStr,
		RiskLevel:      "medium",
		BaseSHA256:     baseHex,
		DiffSHA256:     diffHex,
		ExpiresAt:      time.Now().Add(5 * time.Minute).UnixMilli(),
		Nonce:          "nonce_http_12345",
	})
	daFrame, _ := json.Marshal(officebridge.WireEnvelope{Type: officebridge.FrameTypeChatDiffApproval, TS: time.Now().UnixMilli(), Payload: daPayload})
	_ = wsConn.Write(ctx, websocket.MessageText, daFrame)

	// Wait until GET /api/v1/spaces/{spaceId}/diff-approvals surfaces dap_http_1.
	var found bool
	for i := 0; i < 30 && !found; i++ {
		lReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/spaces/"+spaceID+"/diff-approvals?status=pending", nil)
		lReq.Header.Set("Authorization", "Bearer "+token)
		lResp, lErr := http.DefaultClient.Do(lReq)
		if lErr == nil && lResp.StatusCode == http.StatusOK {
			var body struct {
				Items []officebridge.DiffApprovalDto `json:"items"`
			}
			_ = json.NewDecoder(lResp.Body).Decode(&body)
			lResp.Body.Close()
			if len(body.Items) == 1 && body.Items[0].ApprovalID == "dap_http_1" {
				found = true
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !found {
		t.Fatal("timed out waiting for GET /api/v1/spaces/{spaceId}/diff-approvals")
	}

	// Wrong diff hash -> 409 Conflict.
	badDecReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/spaces/"+spaceID+"/diff-approvals/dap_http_1/decision",
		bytes.NewBufferString(`{"action":"approve","expected_diff_sha256":"`+baseHex+`"}`))
	badDecReq.Header.Set("Authorization", "Bearer "+token)
	badDecReq.Header.Set("Content-Type", "application/json")
	badDecResp, _ := http.DefaultClient.Do(badDecReq)
	badDecResp.Body.Close()
	if badDecResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for mismatched diff_sha256, got %d", badDecResp.StatusCode)
	}

	// Valid approve -> 200 OK (applied=true), second approve -> 200 OK (applied=false, already_decided=true).
	okDecReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/spaces/"+spaceID+"/diff-approvals/dap_http_1/decision",
		bytes.NewBufferString(`{"action":"approve","expected_base_sha256":"`+baseHex+`","expected_diff_sha256":"`+diffHex+`","nonce":"nonce_http_12345"}`))
	okDecReq.Header.Set("Authorization", "Bearer "+token)
	okDecReq.Header.Set("Content-Type", "application/json")
	okDecResp, err := http.DefaultClient.Do(okDecReq)
	if err != nil || okDecResp.StatusCode != http.StatusOK {
		t.Fatalf("approve decision: resp=%v err=%v", okDecResp, err)
	}
	var dec1 officebridge.DiffDecisionResult
	_ = json.NewDecoder(okDecResp.Body).Decode(&dec1)
	okDecResp.Body.Close()
	if !dec1.Applied || dec1.AlreadyDecided || !dec1.NotifiedNode {
		t.Fatalf("unexpected first decision result: %+v", dec1)
	}

	dupDecReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/spaces/"+spaceID+"/diff-approvals/dap_http_1/decision",
		bytes.NewBufferString(`{"action":"reject"}`))
	dupDecReq.Header.Set("Authorization", "Bearer "+token)
	dupDecReq.Header.Set("Content-Type", "application/json")
	dupDecResp, _ := http.DefaultClient.Do(dupDecReq)
	var dec2 officebridge.DiffDecisionResult
	_ = json.NewDecoder(dupDecResp.Body).Decode(&dec2)
	dupDecResp.Body.Close()
	if dec2.Applied || !dec2.AlreadyDecided || dec2.Approval.Decision != "approved" {
		t.Fatalf("expected idempotent already_decided=true preserving approved, got %+v", dec2)
	}

	// HTTP POST /api/v1/spaces/{spaceId}/companions/dispatches/{dispatchId}/cancel -> 200 OK!
	cancelReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/spaces/"+spaceID+"/companions/dispatches/"+dispRes.DispatchID+"/cancel",
		bytes.NewBufferString(`{"reason":"user_stopped"}`))
	cancelReq.Header.Set("Authorization", "Bearer "+token)
	cancelReq.Header.Set("Content-Type", "application/json")
	cancelResp, err := http.DefaultClient.Do(cancelReq)
	if err != nil || cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel dispatch http: resp=%v err=%v", cancelResp, err)
	}
	var cRes officebridge.CancelDispatchResult
	_ = json.NewDecoder(cancelResp.Body).Decode(&cRes)
	cancelResp.Body.Close()
	if !cRes.OK || cRes.Status != "cancelled" || !cRes.NotifiedNode {
		t.Fatalf("unexpected cancel result: %+v", cRes)
	}
}
