package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

type stubLocalAuthGate struct {
	license.LicenseGate
	channelID string
}

func (g *stubLocalAuthGate) AllowLocalAuth(context.Context) bool { return true }
func (g *stubLocalAuthGate) AllowWrite(context.Context) error    { return nil }
func (g *stubLocalAuthGate) BoundChannelID(context.Context) string {
	return g.channelID
}
func (g *stubLocalAuthGate) EffectivePolicy(context.Context) (protocol.EffectivePolicy, error) {
	return protocol.EffectivePolicy{
		ChannelID:        g.channelID,
		State:            protocol.LicenseStateActive,
		AllowLocalAuth:   true,
		MaxMembers:       100,
		MaxWorkerDevices: 20,
	}, nil
}

func TestHub_SessionRevocation_TargetedEviction_ReadAckSync_AndSafeTyping(t *testing.T) {
	ctx := context.Background()
	st, err := sqlitestore.Open(t.TempDir() + "/hub_sec.sqlite")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}

	nowMs := time.Unix(1_700_000_000, 0).UTC().UnixMilli()
	var clockMu sync.Mutex
	clock := func() int64 {
		clockMu.Lock()
		defer clockMu.Unlock()
		return nowMs
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		nowMs += d.Milliseconds()
		clockMu.Unlock()
	}

	authProv, err := auth.NewBuiltInAuthProvider(st, st, st, nil, auth.BuiltInConfig{
		Issuer: "https://official.tinadec.dev",
		Clock:  func() time.Time { return time.UnixMilli(clock()) },
	}, nil)
	if err != nil {
		t.Fatalf("NewBuiltInAuthProvider: %v", err)
	}

	chID := protocol.NewID(protocol.IdPrefixChannel)
	hub, err := NewHub(Config{
		Store:        st,
		AuthProvider: authProv,
		LicenseGate:  &stubLocalAuthGate{channelID: chID},
		Clock:        clock,
	})
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}

	// Register alice & bob + create channel + general conversation + private conversation (alice only).
	aliceReg, err := authProv.RegisterWithDevice(ctx, protocol.RegisterRequest{
		Handle:   "alice_hub",
		Email:    "alice_hub@example.com",
		Password: "StrongPass!2026",
	}, "dev_alice_1", "Alice Laptop", protocol.ClientKindDesktopAot)
	if err != nil {
		t.Fatalf("register alice: %v", err)
	}
	aliceLogin2, err := authProv.Login(ctx, protocol.LoginRequest{
		Identifier: "alice_hub",
		Password:   ptrStr("StrongPass!2026"),
		DeviceID:   "dev_alice_2",
		DeviceName: "Alice Phone",
		ClientKind: protocol.ClientKindPwaWasm,
	})
	if err != nil {
		t.Fatalf("login alice device 2: %v", err)
	}
	bobReg, err := authProv.RegisterWithDevice(ctx, protocol.RegisterRequest{
		Handle:   "bob_hub",
		Email:    "bob_hub@example.com",
		Password: "StrongPass!2026",
	}, "dev_bob_1", "Bob Web", protocol.ClientKindPwaWasm)
	if err != nil {
		t.Fatalf("register bob: %v", err)
	}

	aliceP1, _ := authProv.AuthenticateAccessToken(ctx, aliceReg.AccessToken)
	aliceP2, _ := authProv.AuthenticateAccessToken(ctx, aliceLogin2.AccessToken)
	bobP1, _ := authProv.AuthenticateAccessToken(ctx, bobReg.AccessToken)

	if _, err := st.CreateChannelSingleton(ctx, store.CreateSingletonChannelParams{
		Channel: store.ChannelRecord{
			ID:          chID,
			Name:        "Security Channel",
			OwnerUserID: aliceP1.UserID,
			CreatedAt:   clock(),
			UpdatedAt:   clock(),
		},
		OwnerMember: store.ChannelMemberRecord{
			ChannelID:   chID,
			UserID:      aliceP1.UserID,
			Handle:      "alice_hub",
			DisplayName: "Alice",
			BaseRole:    protocol.BaseRoleOwner,
			RoleTagIDs:  []string{},
			JoinedAt:    clock(),
			UpdatedAt:   clock(),
		},
		DefaultConversationID: "cnv_pub",
		DefaultConversation:   "Public Topic",
	}); err != nil {
		t.Fatalf("CreateChannelSingleton: %v", err)
	}
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, chID, "", store.ChannelMemberRecord{
		ChannelID:   chID,
		UserID:      bobP1.UserID,
		Handle:      "bob_hub",
		DisplayName: "Bob",
		BaseRole:    protocol.BaseRoleMember,
		RoleTagIDs:  []string{},
		JoinedAt:    clock(),
		UpdatedAt:   clock(),
	}, 50, clock()); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	if _, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID:         "cnv_priv",
		ChannelID:  chID,
		Kind:       protocol.ConversationKindGroup,
		Title:      "Alice Private",
		Visibility: protocol.ConversationVisibilityPrivate,
		CreatedBy:  aliceP1.UserID,
		CreatedAt:  clock(),
		UpdatedAt:  clock(),
	}, []store.ConversationMemberRecord{
		{ConversationID: "cnv_priv", MemberKind: protocol.PrincipalKindUser, MemberID: aliceP1.UserID, Role: "owner", JoinedAt: clock()},
	}); err != nil {
		t.Fatalf("create priv conv: %v", err)
	}

	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http")

	dialHello := func(tok, deviceID, wsTicket string) *hubWSClient {
		t.Helper()
		urlStr := wsBase + "?channel_id=" + chID
		if wsTicket != "" {
			urlStr += "&ws_ticket=" + wsTicket
		}
		dCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(dCtx, urlStr, nil)
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		tc := newHubWSClient(t, conn)
		tc.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
			Token:         tok,
			ClientKind:    protocol.ClientKindPwaWasm,
			DeviceID:      deviceID,
			DeviceRole:    protocol.DeviceRoleViewer,
			Subscriptions: []protocol.ConversationSyncCursor{},
		})
		tc.waitOp(protocol.WireOpCtrlHelloOk, 3*time.Second)
		return tc
	}

	// 1. WS Ticket binds (user_id, device_id, session_id) and rejects consume if session revoked in-between!
	ticketRevokeTest, err := hub.IssueWSTicketWithSession(ctx, chID, aliceP2.UserID, aliceP2.DeviceID, aliceP2.SessionID, aliceP2.SessionVersion, 30*time.Second)
	if err != nil {
		t.Fatalf("IssueWSTicketWithSession: %v", err)
	}
	// Issue a valid ticket for alice device 1 and connect both alice devices + bob.
	ticketA1, err := hub.IssueWSTicketWithSession(ctx, chID, aliceP1.UserID, aliceP1.DeviceID, aliceP1.SessionID, aliceP1.SessionVersion, 30*time.Second)
	if err != nil {
		t.Fatalf("IssueWSTicketWithSession a1: %v", err)
	}

	wsAlice1 := dialHello(aliceReg.AccessToken, "dev_alice_1", ticketA1)
	defer wsAlice1.close()
	wsAlice2 := dialHello(aliceLogin2.AccessToken, "dev_alice_2", "")
	defer wsAlice2.close()
	wsBob := dialHello(bobReg.AccessToken, "dev_bob_1", "")
	defer wsBob.close()

	if hub.ActiveSessionConnCount(aliceP1.SessionID) != 1 || hub.ActiveSessionConnCount(aliceP2.SessionID) != 1 {
		t.Fatalf("expected 1 conn per alice session, got s1=%d s2=%d",
			hub.ActiveSessionConnCount(aliceP1.SessionID), hub.ActiveSessionConnCount(aliceP2.SessionID))
	}

	// 2. BroadcastReadAckSync unicasts ONLY to Alice's other session (wsAlice2), NOT wsAlice1 and NOT wsBob!
	delivered := hub.BroadcastReadAckSync(chID, aliceP1.UserID, aliceP1.SessionID, ReadAckSyncPayload{
		ConversationID: "cnv_pub",
		LastReadSeq:    42,
		SourceDeviceID: "dev_alice_1",
	})
	if delivered != 1 {
		t.Fatalf("expected read_ack.sync delivered to 1 other alice session, got %d", delivered)
	}
	_, syncEnv := wsAlice2.waitOp(WireOpReadAckSync, 2*time.Second)
	var syncOut ReadAckSyncPayload
	if err := protocol.DecodeEnvelopeData(syncEnv, &syncOut); err != nil {
		t.Fatalf("decode read_ack.sync: %v", err)
	}
	if syncOut.ConversationID != "cnv_pub" || syncOut.LastReadSeq != 42 || syncOut.SourceDeviceID != "dev_alice_1" || syncOut.EventID == "" {
		t.Fatalf("unexpected read_ack.sync payload: %+v", syncOut)
	}

	// 3. Safe typing.update: Bob attempting to forge Alice's user_id gets overwritten server-side + 5s TTL max!
	forgedUser := aliceP1.UserID
	hugeTTL := int32(60000)
	wsBob.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpTypingUpdate, protocol.SignalTypingPayload{
		ConversationID: "cnv_pub",
		UserID:         &forgedUser,
		IsTyping:       true,
		TTLMs:          &hugeTTL,
	})
	wsBob.waitOp(protocol.WireOpTypingUpdate, 2*time.Second)
	_, typEnv := wsAlice1.waitOp(protocol.WireOpTypingUpdate, 2*time.Second)
	var typOut protocol.SignalTypingPayload
	if err := protocol.DecodeEnvelopeData(typEnv, &typOut); err != nil {
		t.Fatalf("decode typing.update: %v", err)
	}
	if typOut.UserID == nil || *typOut.UserID != bobP1.UserID {
		t.Fatalf("expected server-side user_id=%s, got %+v", bobP1.UserID, typOut.UserID)
	}
	if typOut.TTLMs == nil || *typOut.TTLMs != 5000 {
		t.Fatalf("expected 5s TTL clamp (5000ms), got %+v", typOut.TTLMs)
	}
	if hub.ActiveTypingCount(chID, "cnv_pub") != 1 {
		t.Fatalf("expected active typing count 1")
	}
	advanceClock(5001 * time.Millisecond)
	if hub.ActiveTypingCount(chID, "cnv_pub") != 0 {
		t.Fatalf("expected typing expired after 5s")
	}

	// Negative typing.update: Bob is NOT a member of cnv_priv -> MUST get ErrForbidden!
	wsBob.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpTypingUpdate, protocol.SignalTypingPayload{
		ConversationID: "cnv_priv",
		IsTyping:       true,
	})
	_, errEnv := wsBob.waitOp(protocol.WireOpCtrlError, 2*time.Second)
	if errEnv.Op != protocol.WireOpCtrlError {
		t.Fatalf("expected ctrl.error for non-member typing.update, got %+v", errEnv)
	}

	// 4. EvictSession closes ONLY aliceP2 (and revokes pending ticketRevokeTest), leaving aliceP1 & bob alive!
	if err := st.RevokeAuthSession(ctx, aliceP2.SessionID, "", clock()); err != nil {
		t.Fatalf("revoke aliceP2: %v", err)
	}
	if _, ok := hub.ConsumeWSTicketWithContext(ctx, ticketRevokeTest); ok {
		t.Fatal("expected WS ticket for revoked session to fail ConsumeWSTicketWithContext")
	}
	if _, err := hub.IssueWSTicketWithSession(ctx, chID, aliceP2.UserID, aliceP2.DeviceID, aliceP2.SessionID, 1, 30*time.Second); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected IssueWSTicketWithSession for revoked session to fail ErrUnauthorized, got %v", err)
	}

	evicted := hub.EvictSession(aliceP2.SessionID, "session_revoked")
	if evicted != 1 {
		t.Fatalf("expected EvictSession to evict 1 conn, got %d", evicted)
	}
	if hub.ActiveSessionConnCount(aliceP2.SessionID) != 0 {
		t.Fatal("expected aliceP2 removed atomically from bySession index")
	}
	if hub.ActiveSessionConnCount(aliceP1.SessionID) != 1 {
		t.Fatal("expected aliceP1 untouched after EvictSession(aliceP2)")
	}
	if err := wsAlice2.waitClose(3 * time.Second); websocket.CloseStatus(err) != CloseCodeUnauthorized {
		t.Fatalf("expected aliceP2 close 4003, got %d (%v)", websocket.CloseStatus(err), err)
	}

	// 5. EvictDevice(userID, deviceID) closes ONLY alice's dev_alice_1, leaving bob untouched!
	evDev := hub.EvictDevice(aliceP1.UserID, "dev_alice_1", "device_revoked")
	if evDev != 1 {
		t.Fatalf("expected EvictDevice(userID, deviceID) to evict 1 conn, got %d", evDev)
	}
	if hub.ActiveUserDeviceConnCount(aliceP1.UserID, "dev_alice_1") != 0 {
		t.Fatal("expected dev_alice_1 removed from byUserDevice index")
	}
	if err := wsAlice1.waitClose(3 * time.Second); websocket.CloseStatus(err) != CloseCodeUnauthorized {
		t.Fatalf("expected aliceP1 close 4003, got %d (%v)", websocket.CloseStatus(err), err)
	}
	if !hub.IsUserOnline(chID, bobP1.UserID) {
		t.Fatal("expected bob still online after evicting alice")
	}

	// 6. EvictUser(bob) closes all of bob's connections and clears indexes!
	if n := hub.EvictUser(bobP1.UserID); n != 1 {
		t.Fatalf("expected EvictUser(bob) to evict 1 conn, got %d", n)
	}
	if err := wsBob.waitClose(3 * time.Second); websocket.CloseStatus(err) != CloseCodeUnauthorized {
		t.Fatalf("expected bob close 4003, got %d (%v)", websocket.CloseStatus(err), err)
	}
	if hub.IsUserOnline(chID, bobP1.UserID) {
		t.Fatal("expected bob offline after EvictUser")
	}
}

func ptrStr(s string) *string { return &s }

type hubWSClient struct {
	t      *testing.T
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	reqSeq atomic.Uint32
}

func newHubWSClient(t *testing.T, ws *websocket.Conn) *hubWSClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ws.SetReadLimit(int64(protocol.WireProtocolHeaderSize+protocol.WireProtocolMaxPayloadBytes) + 1)
	return &hubWSClient{t: t, ws: ws, ctx: ctx, cancel: cancel}
}

func (c *hubWSClient) close() {
	_ = c.ws.CloseNow()
	c.cancel()
}

func (c *hubWSClient) sendJSON(ch uint8, flags uint16, op string, data any) uint32 {
	c.t.Helper()
	reqID := c.reqSeq.Add(1)
	raw, err := protocol.EncodeJSONFrame(ch, protocol.WireFrameKindJSONEvent, reqID, flags, op, data, true)
	if err != nil {
		c.t.Fatalf("encode frame: %v", err)
	}
	wctx, cancel := context.WithTimeout(c.ctx, 3*time.Second)
	defer cancel()
	if err := c.ws.Write(wctx, websocket.MessageBinary, raw); err != nil {
		c.t.Fatalf("ws write: %v", err)
	}
	return reqID
}

func (c *hubWSClient) waitOp(op string, timeout time.Duration) (protocol.Frame, protocol.WireEnvelope) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rctx, cancel := context.WithTimeout(c.ctx, time.Until(deadline))
		_, raw, err := c.ws.Read(rctx)
		cancel()
		if err != nil {
			c.t.Fatalf("waitOp(%s) read error: %v", op, err)
		}
		f, err := protocol.DecodeFrame(raw)
		if err != nil {
			continue
		}
		if f.FrameType == protocol.WireFrameKindJSONEvent || f.FrameType == protocol.WireFrameKindACK {
			if env, err := protocol.DecodeEnvelope(f.Payload); err == nil && env.Op == op {
				return f, env
			}
		}
	}
	c.t.Fatalf("waitOp(%s) timed out", op)
	return protocol.Frame{}, protocol.WireEnvelope{}
}

func (c *hubWSClient) waitClose(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rctx, cancel := context.WithTimeout(c.ctx, time.Until(deadline))
		_, _, err := c.ws.Read(rctx)
		cancel()
		if err != nil {
			return err
		}
	}
	return errors.New("timed out waiting for ws close")
}
