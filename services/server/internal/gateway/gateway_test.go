package gateway_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/gateway"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
	"tinadec.dev/denv/server/internal/work"
)

var (
	_ im.Broadcaster       = (*gateway.Hub)(nil)
	_ work.ExecBroadcaster = (*gateway.Hub)(nil)
)

type gatewayFixture struct {
	t          *testing.T
	st         *sqlitestore.SQLiteStore
	authProv   *auth.BuiltInAuthProvider
	gate       *license.Gate
	offPriv    ed25519.PrivateKey
	imSvc      *im.Service
	workSvc    *work.Service
	hub        *gateway.Hub
	srv        *httptest.Server
	wsURL      string
	channelID  string
	nowMs      *atomic.Int64
	ownerToken string
	nextReqID  atomic.Uint32
	rtcEvents  []protocol.RtcSignalPayload
	rtcMu      sync.Mutex
	presEvents []string
	presMu     sync.Mutex
}

func newGatewayFixture(t *testing.T, authTimeout time.Duration) *gatewayFixture {
	t.Helper()
	ctx := context.Background()
	nowMs := new(atomic.Int64)
	nowMs.Store(time.Now().UnixMilli())

	dbPath := filepath.Join(t.TempDir(), "gw_test.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	gate, err := license.NewGate(ctx, st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}

	signingKey, err := auth.GenerateSigningKey("test_key_1")
	if err != nil {
		t.Fatal(err)
	}
	authProv, err := auth.NewBuiltInAuthProvider(st, st, st, signingKey, auth.BuiltInConfig{
		Issuer:         "https://official.test",
		OfficialIssuer: "https://official.test",
		OfficialJWKS:   []auth.JWK{signingKey.ExtendedJWK()},
		Clock:          func() time.Time { return time.UnixMilli(nowMs.Load()) },
	}, nil)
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
		Name: strPtr("GatewayTestChannel"),
	})
	if err != nil {
		t.Fatal(err)
	}
	chID := actResp.Channel.ID

	workSvc, err := work.NewService(work.ServiceConfig{
		Store: st,
		Gate:  gate,
		IM:    imSvc,
		Clock: nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	imSvc.SetAgentTrigger(workSvc)

	fx := &gatewayFixture{
		t:         t,
		st:        st,
		authProv:  authProv,
		gate:      gate,
		offPriv:   priv,
		imSvc:     imSvc,
		workSvc:   workSvc,
		channelID: chID,
		nowMs:     nowMs,
	}

	hub, err := gateway.NewHub(gateway.Config{
		Store:        st,
		AuthProvider: authProv,
		LicenseGate:  gate,
		IM:           imSvc,
		Exec:         workSvc,
		AuthTimeout:  authTimeout,
		Clock:        nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	hub.SetRtcSignalHandler(rtcHandlerFunc(func(_ context.Context, _ string, _ string, _ string, p protocol.RtcSignalPayload) error {
		fx.rtcMu.Lock()
		fx.rtcEvents = append(fx.rtcEvents, p)
		fx.rtcMu.Unlock()
		return nil
	}))
	hub.SetPresenceHook(gateway.PresenceHookFunc(func(_ context.Context, channelID, userID string, isOnline bool, activeConvID string) {
		fx.presMu.Lock()
		fx.presEvents = append(fx.presEvents, userID+":"+boolStr(isOnline)+":"+activeConvID)
		fx.presMu.Unlock()
	}))
	imSvc.SetBroadcaster(hub)
	workSvc.SetBroadcaster(hub)
	fx.hub = hub

	mux := http.NewServeMux()
	mux.HandleFunc("/ws/v1", hub.ServeWS)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	fx.srv = srv
	fx.wsURL = "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/v1"

	fx.ownerToken = fx.mintTicket("usr_owner", "owner", "Channel Owner", chID)
	return fx
}

type failingBroadcastConversationStore struct {
	store.Store
}

func (s failingBroadcastConversationStore) GetConversation(ctx context.Context, channelID, convID, userID string) (protocol.ConversationDto, error) {
	if userID == "" {
		return protocol.ConversationDto{}, errors.New("injected conversation lookup failure")
	}
	return s.Store.GetConversation(ctx, channelID, convID, userID)
}

type rtcHandlerFunc func(ctx context.Context, channelID, userID, deviceID string, payload protocol.RtcSignalPayload) error

func (f rtcHandlerFunc) HandleRtcSignal(ctx context.Context, channelID, userID, deviceID string, payload protocol.RtcSignalPayload) error {
	return f(ctx, channelID, userID, deviceID, payload)
}

func (f *gatewayFixture) mintTicket(userID, handle, displayName, channelID string) string {
	f.t.Helper()
	resp, err := f.authProv.MintChannelTicket(context.Background(), auth.Principal{
		UserID:      userID,
		Handle:      handle,
		DisplayName: displayName,
	}, protocol.ChannelTicketRequest{ChannelID: channelID})
	if err != nil {
		f.t.Fatal(err)
	}
	return resp.TicketJWT
}

func (f *gatewayFixture) joinMember(userID, handle string, role protocol.InviteRole, visConvs []string) string {
	f.t.Helper()
	ctx := context.Background()
	inv, err := f.imSvc.CreateInvite(ctx, f.channelID, "usr_owner", protocol.CreateInviteRequest{
		BaseRole:               role,
		VisibleConversationIds: visConvs,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	_, err = f.imSvc.JoinChannel(ctx, f.channelID, auth.Principal{
		UserID:      userID,
		Handle:      handle,
		DisplayName: handle,
	}, protocol.JoinChannelRequest{InviteCode: inv.InviteCode})
	if err != nil {
		f.t.Fatal(err)
	}
	return f.mintTicket(userID, handle, handle, f.channelID)
}

type testWSClient struct {
	t      *testing.T
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	fx     *gatewayFixture
}

func (f *gatewayFixture) dialWS() *testWSClient {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	ws, _, err := websocket.Dial(ctx, f.wsURL, nil)
	if err != nil {
		cancel()
		f.t.Fatalf("websocket.Dial failed: %v", err)
	}
	ws.SetReadLimit(int64(protocol.WireProtocolHeaderSize+protocol.WireProtocolMaxPayloadBytes) + 1)
	c := &testWSClient{t: f.t, ws: ws, ctx: ctx, cancel: cancel, fx: f}
	f.t.Cleanup(func() {
		_ = ws.CloseNow()
		cancel()
	})
	return c
}

func (c *testWSClient) sendJSON(ch uint8, flags uint16, op string, data any) uint32 {
	c.t.Helper()
	reqID := c.fx.nextReqID.Add(1)
	raw, err := protocol.EncodeJSONFrame(ch, protocol.WireFrameKindJSONEvent, reqID, flags, op, data, true)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.ws.Write(c.ctx, websocket.MessageBinary, raw); err != nil {
		c.t.Fatal(err)
	}
	return reqID
}

func (c *testWSClient) sendRaw(raw []byte) {
	c.t.Helper()
	if err := c.ws.Write(c.ctx, websocket.MessageBinary, raw); err != nil {
		c.t.Fatal(err)
	}
}

func (c *testWSClient) readFrame(timeout time.Duration) (protocol.Frame, *protocol.WireEnvelope, error) {
	rctx, cancel := context.WithTimeout(c.ctx, timeout)
	defer cancel()
	_, raw, err := c.ws.Read(rctx)
	if err != nil {
		return protocol.Frame{}, nil, err
	}
	f, err := protocol.DecodeFrame(raw)
	if err != nil {
		return protocol.Frame{}, nil, err
	}
	if f.FrameType == protocol.WireFrameKindJSONEvent || f.FrameType == protocol.WireFrameKindACK {
		env, err := protocol.DecodeEnvelope(f.Payload)
		if err == nil {
			return f, &env, nil
		}
	}
	return f, nil, nil
}

func (c *testWSClient) waitOp(op string, timeout time.Duration) (protocol.Frame, protocol.WireEnvelope) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		f, env, err := c.readFrame(time.Until(deadline))
		if err != nil {
			c.t.Fatalf("waitOp(%s) read error: %v", op, err)
		}
		if env != nil && env.Op == op {
			return f, *env
		}
	}
	c.t.Fatalf("waitOp(%s) timed out", op)
	return protocol.Frame{}, protocol.WireEnvelope{}
}

func (c *testWSClient) waitReq(reqID uint32, timeout time.Duration) (protocol.Frame, protocol.WireEnvelope) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		f, env, err := c.readFrame(time.Until(deadline))
		if err != nil {
			c.t.Fatalf("waitReq(%d) read error: %v", reqID, err)
		}
		if f.ReqID == reqID && env != nil {
			return f, *env
		}
	}
	c.t.Fatalf("waitReq(%d) timed out", reqID)
	return protocol.Frame{}, protocol.WireEnvelope{}
}

func (c *testWSClient) hello(token, deviceID string, role protocol.DeviceRole, subs []protocol.ConversationSyncCursor, execCursor int64) (protocol.Frame, protocol.CtrlHelloOkPayload) {
	c.t.Helper()
	if subs == nil {
		subs = []protocol.ConversationSyncCursor{}
	}
	reqID := c.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
		Token:         token,
		ClientKind:    protocol.ClientKindMygoDesktop,
		DeviceID:      deviceID,
		DeviceRole:    role,
		Subscriptions: subs,
		ExecCursor:    execCursor,
	})
	f, env := c.waitReq(reqID, 3*time.Second)
	if f.HasFlag(protocol.WireFlagError) {
		c.t.Fatalf("hello failed with ERROR ACK: %s", string(env.Data))
	}
	var ok protocol.CtrlHelloOkPayload
	if err := protocol.DecodeEnvelopeData(env, &ok); err != nil {
		c.t.Fatal(err)
	}
	return f, ok
}

// --- Tests ---

func TestGateway_AuthTimeout_4001_And_PreAuthRejection_4003(t *testing.T) {
	fx := newGatewayFixture(t, 120*time.Millisecond)

	// 1. Silent connection times out with 4001
	ws1 := fx.dialWS()
	_, _, err := ws1.readFrame(1 * time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeAuthTimeout {
		t.Fatalf("expected close code 4001 on auth timeout, got %d (err=%v)", websocket.CloseStatus(err), err)
	}

	// 2. Pre-auth im.send receives ERROR ACK and closes with 4003
	ws2 := fx.dialWS()
	reqID := ws2.sendJSON(protocol.WireChannelIM, protocol.WireFlagExpectACK, protocol.WireOpIMSend, protocol.ImSendPayload{
		ClientMsgID:    "c1",
		ConversationID: "cnv_general",
		Kind:           protocol.MessageKindText,
		Body:           "unauth",
	})
	f, env := ws2.waitReq(reqID, time.Second)
	if !f.HasFlag(protocol.WireFlagError) || env.Op != protocol.WireOpCtrlError {
		t.Fatalf("expected ERROR ACK, got flags=%d op=%s", f.Flags, env.Op)
	}
	_, _, err = ws2.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeUnauthorized {
		t.Fatalf("expected close code 4003 on pre-auth im.send, got %d (err=%v)", websocket.CloseStatus(err), err)
	}

	// 3. Pre-auth ctrl.focus receives ERROR ACK and closes with 4003
	ws3 := fx.dialWS()
	focReqID := ws3.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, "ctrl.focus", map[string]any{
		"conversation_id": "cnv_general",
		"focused":         true,
	})
	f3, env3 := ws3.waitReq(focReqID, time.Second)
	if !f3.HasFlag(protocol.WireFlagError) || env3.Op != protocol.WireOpCtrlError {
		t.Fatalf("expected ERROR ACK on pre-auth ctrl.focus, got flags=%d op=%s", f3.Flags, env3.Op)
	}
	_, _, err = ws3.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeUnauthorized {
		t.Fatalf("expected close code 4003 on pre-auth ctrl.focus, got %d (err=%v)", websocket.CloseStatus(err), err)
	}

	// 4. Negative after_seq in ctrl.hello receives ERROR ACK and closes with 4002
	ws4 := fx.dialWS()
	negReqID := ws4.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
		Token:         fx.ownerToken,
		ClientKind:    protocol.ClientKindMygoDesktop,
		DeviceID:      "dev_neg_seq",
		DeviceRole:    protocol.DeviceRoleViewer,
		Subscriptions: []protocol.ConversationSyncCursor{{ConversationID: "cnv_general", AfterSeq: -1}},
	})
	f4, env4 := ws4.waitReq(negReqID, time.Second)
	if !f4.HasFlag(protocol.WireFlagError) || env4.Op != protocol.WireOpCtrlError {
		t.Fatalf("expected ERROR ACK for negative after_seq, got flags=%d op=%s", f4.Flags, env4.Op)
	}
	_, _, err = ws4.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeBadFrame {
		t.Fatalf("expected close code 4002 on negative after_seq, got %d (err=%v)", websocket.CloseStatus(err), err)
	}
}

func TestGateway_FrameLimits_4002_4MiB_And_Zstd(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)

	// Bad magic (0x45) -> 4002
	badMagic := make([]byte, 16)
	badMagic[0] = 0x45
	badMagic[1] = 0x01
	badMagic[3] = 0x01
	wsBadMagic := fx.dialWS()
	wsBadMagic.sendRaw(badMagic)
	_, _, err := wsBadMagic.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeBadFrame {
		t.Fatalf("expected 4002 for bad magic, got %d (%v)", websocket.CloseStatus(err), err)
	}

	// Short 15-byte header -> 4002
	wsShort := fx.dialWS()
	wsShort.sendRaw(make([]byte, 15))
	_, _, err = wsShort.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeBadFrame {
		t.Fatalf("expected 4002 for 15B short frame, got %d (%v)", websocket.CloseStatus(err), err)
	}

	// PayloadLength = 4_194_305 header-only -> 4002 without OOM
	hdrOver := make([]byte, 16)
	hdrOver[0] = uint8(protocol.WireProtocolMagic)
	hdrOver[1] = uint8(protocol.WireProtocolVersion)
	hdrOver[2] = protocol.WireChannelStream
	hdrOver[3] = protocol.WireFrameKindBinaryChunk
	binary.BigEndian.PutUint32(hdrOver[12:16], protocol.WireProtocolMaxPayloadBytes+1)
	wsOver := fx.dialWS()
	wsOver.sendRaw(hdrOver)
	_, _, err = wsOver.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeBadFrame {
		t.Fatalf("expected 4002 for >4 MiB header, got %d (%v)", websocket.CloseStatus(err), err)
	}

	// 0-byte zstd payload -> 4002
	hdrZstd0 := make([]byte, 16)
	hdrZstd0[0] = uint8(protocol.WireProtocolMagic)
	hdrZstd0[1] = uint8(protocol.WireProtocolVersion)
	hdrZstd0[2] = protocol.WireChannelIM
	hdrZstd0[3] = protocol.WireFrameKindJSONEvent
	binary.BigEndian.PutUint16(hdrZstd0[4:6], protocol.WireFlagCompressedZstd)
	wsZ0 := fx.dialWS()
	wsZ0.sendRaw(hdrZstd0)
	_, _, err = wsZ0.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeBadFrame {
		t.Fatalf("expected 4002 for 0-byte zstd, got %d (%v)", websocket.CloseStatus(err), err)
	}

	// Exact 4 MiB BINARY_CHUNK & >2KB zstd im.send round-trip
	ctx := context.Background()
	_, _ = fx.st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: "dev_w_4m", ChannelID: fx.channelID, OwnerUserID: "usr_owner", DisplayName: "W", OSPlatform: "linux", CreatedAt: fx.nowMs.Load(),
	}, 3)
	_, _ = fx.st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID: "agt_4m", ChannelID: fx.channelID, OwnerUserID: "usr_owner", WorkerDeviceID: "dev_w_4m",
		CoreAgentSlug: "s", Handle: "s4m", DisplayName: "S4M", CreatedAt: fx.nowMs.Load(), UpdatedAt: fx.nowMs.Load(),
	})
	execDto, _ := fx.st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID: "exc_4m", ChannelID: fx.channelID, ConversationID: "cnv_general", AgentID: "agt_4m",
		WorkerDeviceID: "dev_w_4m", RequesterUserID: "usr_owner", LeaseID: "lse_1", LeaseToken: "tok",
		Status: protocol.ExecutionStatusRunning, CreatedAt: fx.nowMs.Load(), UpdatedAt: fx.nowMs.Load(),
	})

	wsWorker := fx.dialWS()
	wsWorker.hello(fx.ownerToken, "dev_w_4m", protocol.DeviceRoleWorker, nil, 0)

	wsViewer := fx.dialWS()
	wsViewer.hello(fx.ownerToken, "dev_v_4m", protocol.DeviceRoleViewer, nil, 0)

	sid := uint32(77)
	subReq := wsViewer.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamSubscribe, protocol.StreamSubscribePayload{
		ExecutionID: execDto.ID,
		StreamID:    &sid,
	})
	wsViewer.waitReq(subReq, time.Second)

	bigChunk := bytes.Repeat([]byte{0xAB}, int(protocol.WireProtocolMaxPayloadBytes))
	raw4M, err := protocol.EncodeFrame(protocol.Frame{
		ChannelID: protocol.WireChannelStream,
		FrameType: protocol.WireFrameKindBinaryChunk,
		ReqID:     sid,
		Payload:   bigChunk,
	})
	if err != nil {
		t.Fatal(err)
	}
	wsWorker.sendRaw(raw4M)

	deadline := time.Now().Add(3 * time.Second)
	got4M := false
	for time.Now().Before(deadline) {
		f, _, err := wsViewer.readFrame(time.Until(deadline))
		if err != nil {
			t.Fatal(err)
		}
		if f.FrameType == protocol.WireFrameKindBinaryChunk && f.ReqID == sid {
			if len(f.Payload) != int(protocol.WireProtocolMaxPayloadBytes) || f.Payload[0] != 0xAB {
				t.Fatalf("4 MiB chunk corrupted: len=%d", len(f.Payload))
			}
			got4M = true
			break
		}
	}
	if !got4M {
		t.Fatal("did not receive 4 MiB BINARY_CHUNK")
	}

	// > 2KB COMPRESSED_ZSTD im.send
	largeBody := strings.Repeat("ZstdPayload-", 300)
	imReq := wsViewer.sendJSON(protocol.WireChannelIM, protocol.WireFlagExpectACK, protocol.WireOpIMSend, protocol.ImSendPayload{
		ClientMsgID:    "c_zstd_1",
		ConversationID: "cnv_general",
		Kind:           protocol.MessageKindText,
		Body:           largeBody,
	})
	ackF, ackEnv := wsViewer.waitReq(imReq, 2*time.Second)
	if ackF.HasFlag(protocol.WireFlagError) {
		t.Fatalf("large zstd im.send failed: %s", string(ackEnv.Data))
	}
}

func TestGateway_JWT_WorkerQuotaDowngrade_CrossUserDevice_GuestWorker(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)
	ctx := context.Background()

	// Wrong audience JWT -> 4003
	wrongTicket := fx.mintTicket("usr_owner", "owner", "Owner", "chn_wrong_channel")
	wsWrongAud := fx.dialWS()
	wsWrongAud.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
		Token: wrongTicket, ClientKind: protocol.ClientKindMygoDesktop, DeviceID: "dev_x", DeviceRole: protocol.DeviceRoleViewer, Subscriptions: []protocol.ConversationSyncCursor{},
	})
	f, _ := wsWrongAud.waitOp(protocol.WireOpCtrlError, time.Second)
	if !f.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected ERROR ACK for wrong aud")
	}
	_, _, err := wsWrongAud.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeUnauthorized {
		t.Fatalf("expected 4003 for wrong aud, got %d", websocket.CloseStatus(err))
	}

	// Seed 3 worker devices (max_worker_devices = 3)
	memberTok := fx.joinMember("usr_m1", "m1", protocol.InviteRoleMember, nil)
	guestTok := fx.joinMember("usr_g1", "g1", protocol.InviteRoleGuest, []string{"cnv_general"})

	for i := 1; i <= 3; i++ {
		owner := "usr_owner"
		if i == 3 {
			owner = "usr_m1"
		}
		if _, err := fx.st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
			ID: "dev_reg_" + string(rune('0'+i)), ChannelID: fx.channelID, OwnerUserID: owner, DisplayName: "D", OSPlatform: "windows", CreatedAt: fx.nowMs.Load(),
		}, 3); err != nil {
			t.Fatal(err)
		}
	}

	// Free self-host has unlimited workers by default (max_worker_devices = 0): 4th unregistered worker retains worker role.
	wsFree4 := fx.dialWS()
	_, okFree4 := wsFree4.hello(fx.ownerToken, "dev_unreg_free_4", protocol.DeviceRoleWorker, nil, 0)
	if okFree4.EffectiveDeviceRole != protocol.DeviceRoleWorker || okFree4.DowngradeReason != nil {
		t.Fatalf("expected free self-host (unlimited) 4th worker to retain worker role, got %+v", okFree4)
	}

	// When an explicit positive worker cap (max_worker_devices = 3) is active, 4th unregistered worker downgrades to viewer with worker_quota_exceeded.
	capExp := fx.nowMs.Load() + 30*license.DayMillis
	capLic, err := license.SignLicensePayload(protocol.LicensePayload{
		ChannelID:         fx.channelID,
		InstancePubkeyHex: fx.gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierProExpanded,
		MaxMembers:        50,
		MaxWorkerDevices:  3,
		RelayEnabled:      false,
		AllowLocalAuth:    false,
		GraceDays:         7,
		IssuedAt:          fx.nowMs.Load(),
		ExpiresAt:         &capExp,
	}, fx.offPriv, "off_test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.gate.ImportOfflineLicense(ctx, capLic); err != nil {
		t.Fatal(err)
	}

	ws4 := fx.dialWS()
	_, ok4 := ws4.hello(fx.ownerToken, "dev_unreg_4", protocol.DeviceRoleWorker, nil, 0)
	if ok4.EffectiveDeviceRole != protocol.DeviceRoleViewer || ok4.DowngradeReason == nil || *ok4.DowngradeReason != "worker_quota_exceeded" {
		t.Fatalf("expected downgrade to viewer/worker_quota_exceeded, got %+v", ok4)
	}

	// Registered worker retains worker role
	wsReg := fx.dialWS()
	_, okReg := wsReg.hello(fx.ownerToken, "dev_reg_1", protocol.DeviceRoleWorker, nil, 0)
	if okReg.EffectiveDeviceRole != protocol.DeviceRoleWorker || okReg.DowngradeReason != nil {
		t.Fatalf("expected registered device to retain worker role, got %+v", okReg)
	}

	// Cross-user registered device_id impersonation -> 4003
	wsSpoof := fx.dialWS()
	wsSpoof.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
		Token: fx.ownerToken, ClientKind: protocol.ClientKindMygoDesktop, DeviceID: "dev_reg_3", DeviceRole: protocol.DeviceRoleWorker, Subscriptions: []protocol.ConversationSyncCursor{},
	})
	wsSpoof.waitOp(protocol.WireOpCtrlError, time.Second)
	_, _, err = wsSpoof.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeUnauthorized {
		t.Fatalf("expected 4003 on cross-user device impersonation, got %d", websocket.CloseStatus(err))
	}

	// Guest claiming device_role="worker" -> 4003
	wsGuestW := fx.dialWS()
	wsGuestW.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
		Token: guestTok, ClientKind: protocol.ClientKindWeb, DeviceID: "dev_guest_1", DeviceRole: protocol.DeviceRoleWorker, Subscriptions: []protocol.ConversationSyncCursor{},
	})
	wsGuestW.waitOp(protocol.WireOpCtrlError, time.Second)
	_, _, err = wsGuestW.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeUnauthorized {
		t.Fatalf("expected 4003 for guest worker, got %d", websocket.CloseStatus(err))
	}
	_ = memberTok

	// EvictDevice closes active worker with 4003
	fx.hub.EvictDevice(fx.channelID, "dev_reg_1", "deleted")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		_, _, err = wsReg.readFrame(time.Until(deadline))
		if err != nil {
			break
		}
	}
	if websocket.CloseStatus(err) != gateway.CloseCodeUnauthorized {
		t.Fatalf("expected 4003 after EvictDevice, got %d (%v)", websocket.CloseStatus(err), err)
	}
}

func TestGateway_DMReadAckReportsPersistedCursor(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)
	ctx := context.Background()
	dm, _, err := fx.st.CreateDmConversationIdempotent(ctx, protocol.DmKindDirect, []string{"usr_owner", "usr_peer"}, "dmc_cursor", fx.nowMs.Load())
	if err != nil {
		t.Fatal(err)
	}
	hub, err := im.NewHubService(im.HubConfig{Store: fx.st, DMBroadcaster: fx.hub})
	if err != nil {
		t.Fatal(err)
	}
	fx.hub.SetDMDispatcher(hub)
	if _, _, err := hub.SendDMMessage(ctx, "usr_peer", dm.ID, im.SendDMMessageRequest{
		ClientMsgID: "first", Kind: protocol.DmMessageKindText, BodyJSON: map[string]json.RawMessage{"text": json.RawMessage(`"first"`)},
	}); err != nil {
		t.Fatal(err)
	}
	ws := fx.dialWS()
	ws.hello(fx.ownerToken, "dev_dm_reader", protocol.DeviceRoleViewer, nil, 0)
	scope, forged := protocol.WireMessageScopeDM, "usr_peer"
	for _, seq := range []int64{99, 0} {
		id := ws.sendJSON(protocol.WireChannelIM, protocol.WireFlagExpectACK, protocol.WireOpIMReadACK, protocol.ImReadAckPayload{
			ConversationID: dm.ID, Scope: &scope, ReadSeq: seq, UserID: &forged,
		})
		_, event := ws.waitOp(protocol.WireOpIMReadACK, 2*time.Second)
		_, response := ws.waitReq(id, 2*time.Second)
		for _, env := range []protocol.WireEnvelope{event, response} {
			var ack protocol.ImReadAckPayload
			if err := protocol.DecodeEnvelopeData(env, &ack); err != nil || ack.ReadSeq != 1 || ack.ConversationID != dm.ID || ack.UserID == nil || *ack.UserID != "usr_owner" || ack.Scope == nil || *ack.Scope != scope {
				t.Fatalf("DM acknowledgement of %d did not match persisted cursor: %+v err=%v", seq, ack, err)
			}
		}
	}
}

func TestGateway_PingPong_GapCatchUp_OutboxReplay_Stream_Signal_Focus(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)
	ctx := context.Background()

	memberTok := fx.joinMember("usr_m1", "m1", protocol.InviteRoleMember, nil)
	guestTok := fx.joinMember("usr_g1", "g1", protocol.InviteRoleGuest, []string{"cnv_general"})

	privConv, err := fx.imSvc.CreateConversation(ctx, fx.channelID, "usr_owner", protocol.CreateConversationRequest{
		Kind: protocol.ConversationKindGroup, Title: "Private", Visibility: visPtr(protocol.ConversationVisibilityPrivate),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed 4 messages in cnv_general
	for i := 1; i <= 4; i++ {
		if _, _, err := fx.imSvc.SendMessage(ctx, fx.channelID, "cnv_general", "usr_owner", protocol.MessageSenderKindUser, im.SendMessageInput{
			ClientMsgID: "c_gap_" + string(rune('0'+i)),
			BodyText:    "gap msg",
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Seed work item & offline task_assign for dev_w1
	_, _ = fx.st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: "dev_w1", ChannelID: fx.channelID, OwnerUserID: "usr_owner", DisplayName: "W1", OSPlatform: "windows", CreatedAt: fx.nowMs.Load(),
	}, 3)
	ag, _ := fx.st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID: "agt_w1", ChannelID: fx.channelID, OwnerUserID: "usr_owner", WorkerDeviceID: "dev_w1",
		CoreAgentSlug: "coder", Handle: "coder", DisplayName: "Coder", CreatedAt: fx.nowMs.Load(), UpdatedAt: fx.nowMs.Load(),
	})
	agKind := protocol.PrincipalKindAgent
	_, err = fx.workSvc.CreateWorkItem(ctx, fx.channelID, "usr_owner", protocol.CreateWorkItemRequest{
		Title:        "Outbox Work",
		AssigneeKind: &agKind,
		AssigneeID:   &ag.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Reconnect with after_seq=1 and exec_cursor=0 -> gap metadata + exec replay.
	wsWorker := fx.dialWS()
	_, okW := wsWorker.hello(fx.ownerToken, "dev_w1", protocol.DeviceRoleWorker, []protocol.ConversationSyncCursor{
		{ConversationID: "cnv_general", AfterSeq: 1},
	}, 0)
	if len(okW.Gaps) != 1 || !okW.Gaps[0].HasGap || okW.Gaps[0].ServerLastSeq != 4 || okW.PendingExecEvents < 2 {
		t.Fatalf("unexpected hello_ok gaps/pending: %+v", okW)
	}
	// IM catch-up is fetched from the HTTP gap plan after hello_ok, not buffered
	// into the authentication replay queue. The worker still receives durable exec replay.
	wsWorker.waitOp(protocol.WireOpExecWorkUpdated, 2*time.Second)
	_, assignEnv := wsWorker.waitOp(protocol.WireOpExecTaskAssign, 2*time.Second)
	var assignP protocol.ExecTaskAssignPayload
	_ = protocol.DecodeEnvelopeData(assignEnv, &assignP)

	// Guest subscribing to unwhitelisted privConv receives has_gap=false, server_last_seq=0
	wsGuest := fx.dialWS()
	_, okG := wsGuest.hello(guestTok, "dev_g1", protocol.DeviceRoleViewer, []protocol.ConversationSyncCursor{
		{ConversationID: privConv.ID, AfterSeq: 0},
	}, 0)
	if len(okG.Gaps) != 1 || okG.Gaps[0].HasGap || okG.Gaps[0].ServerLastSeq != 0 {
		t.Fatalf("guest gap leak detected: %+v", okG.Gaps)
	}

	// 2. PING / PONG exact ReqID & 8B payload
	pingPayload := make([]byte, 8)
	binary.BigEndian.PutUint64(pingPayload, 123456789)
	pingRaw, _ := protocol.EncodeFrame(protocol.Frame{
		ChannelID: protocol.WireChannelCtrl,
		FrameType: protocol.WireFrameKindPing,
		ReqID:     4242,
		Payload:   pingPayload,
	})
	wsWorker.sendRaw(pingRaw)
	deadline := time.Now().Add(time.Second)
	gotPong := false
	for time.Now().Before(deadline) {
		f, _, err := wsWorker.readFrame(time.Until(deadline))
		if err != nil {
			t.Fatal(err)
		}
		if f.FrameType == protocol.WireFrameKindPong && f.ReqID == 4242 {
			if !bytes.Equal(f.Payload, pingPayload) || f.ChannelID != protocol.WireChannelCtrl {
				t.Fatalf("PONG mismatch: ch=%d payload=%x", f.ChannelID, f.Payload)
			}
			gotPong = true
			break
		}
	}
	if !gotPong {
		t.Fatal("missing PONG")
	}

	// 3. Exec over WS: lease_renew -> approval_requested -> approval_decided -> task_finished
	wsMember := fx.dialWS()
	wsMember.hello(memberTok, "dev_m1", protocol.DeviceRoleViewer, nil, 0)

	lrReq := wsWorker.sendJSON(protocol.WireChannelExec, protocol.WireFlagExpectACK, protocol.WireOpExecLeaseRenew, protocol.ExecLeaseRenewPayload{
		ExecutionID: assignP.ExecutionID,
		LeaseID:     assignP.LeaseID,
		LeaseToken:  assignP.LeaseToken,
		Phase:       protocol.ExecutionPhaseExecuting,
	})
	lrF, _ := wsWorker.waitReq(lrReq, time.Second)
	if lrF.HasFlag(protocol.WireFlagError) {
		t.Fatal("exec.lease_renew failed")
	}

	// Stream isolation: create sibling active execution on same worker, verify unsubscribe doesn't clobber sibling
	execSib, _ := fx.st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID: "exc_sib", ChannelID: fx.channelID, ConversationID: "cnv_general", AgentID: "agt_w1",
		WorkerDeviceID: "dev_w1", RequesterUserID: "usr_owner", LeaseID: "lse_s", LeaseToken: "tok_s",
		Status: protocol.ExecutionStatusRunning, CreatedAt: fx.nowMs.Load(), UpdatedAt: fx.nowMs.Load(),
	})

	// stream_id = 0 rejected
	sidZero := uint32(0)
	zReq := wsMember.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamSubscribe, protocol.StreamSubscribePayload{
		ExecutionID: assignP.ExecutionID, StreamID: &sidZero,
	})
	zF, _ := wsMember.waitReq(zReq, time.Second)
	if !zF.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected stream_id=0 to be rejected")
	}

	sid1 := uint32(101)
	sid2 := uint32(102)
	sReq1 := wsMember.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamSubscribe, protocol.StreamSubscribePayload{
		ExecutionID: assignP.ExecutionID, StreamID: &sid1,
	})
	wsMember.waitReq(sReq1, time.Second)
	sReq2 := wsMember.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamSubscribe, protocol.StreamSubscribePayload{
		ExecutionID: execSib.ID, StreamID: &sid2,
	})
	wsMember.waitReq(sReq2, time.Second)

	// Unsubscribe assignP, verify sid2 sibling still receives binary chunk
	unsubReq := wsMember.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamUnsubscribe, protocol.StreamUnsubscribePayload{
		ExecutionID: assignP.ExecutionID,
	})
	wsMember.waitReq(unsubReq, time.Second)

	chunkSib, _ := protocol.EncodeFrame(protocol.Frame{
		ChannelID: protocol.WireChannelStream,
		FrameType: protocol.WireFrameKindBinaryChunk,
		ReqID:     sid2,
		Payload:   []byte("sibling-ok"),
	})
	wsWorker.sendRaw(chunkSib)
	gotSib := false
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		f, _, err := wsMember.readFrame(time.Until(deadline))
		if err != nil {
			t.Fatal(err)
		}
		if f.FrameType == protocol.WireFrameKindBinaryChunk && f.ReqID == sid2 && string(f.Payload) == "sibling-ok" {
			gotSib = true
			break
		}
	}
	if !gotSib {
		t.Fatal("sibling stream should remain active after unsubscribing first execution")
	}

	// Approval flow over WS
	aprReq := wsWorker.sendJSON(protocol.WireChannelExec, protocol.WireFlagExpectACK, protocol.WireOpExecApprovalRequested, protocol.ExecApprovalRequestedPayload{
		ExecutionID: assignP.ExecutionID, CorePermissionReqID: "cpr_ws", ToolName: "fs.write", RiskLevel: protocol.ApprovalRiskLevelHigh,
	})
	_, aprAck := wsWorker.waitReq(aprReq, time.Second)
	var aprPayload protocol.ExecApprovalRequestedPayload
	_ = protocol.DecodeEnvelopeData(aprAck, &aprPayload)

	decReq := wsWorker.sendJSON(protocol.WireChannelExec, protocol.WireFlagExpectACK, protocol.WireOpExecApprovalDecided, protocol.ExecApprovalDecidedPayload{
		ApprovalID: *aprPayload.ApprovalID, ExecutionID: assignP.ExecutionID, Decision: protocol.ApprovalDecisionValueApproved, IdempotencyKey: "ws_idem_1",
	})
	decF, _ := wsWorker.waitReq(decReq, time.Second)
	if decF.HasFlag(protocol.WireFlagError) {
		t.Fatal("exec.approval_decided failed")
	}

	finReq := wsWorker.sendJSON(protocol.WireChannelExec, protocol.WireFlagExpectACK, protocol.WireOpExecTaskFinished, protocol.ExecTaskFinishedPayload{
		ExecutionID: assignP.ExecutionID, Status: protocol.ExecutionTerminalStatusCompleted, ResultSummaryMD: "Done via WS",
	})
	finF, _ := wsWorker.waitReq(finReq, time.Second)
	if finF.HasFlag(protocol.WireFlagError) {
		t.Fatal("exec.task_finished failed")
	}

	// 4. Signal: typing (server-stamped user_id + 5s TTL), presence (anti-spoof + guest filter), rtc.signal (P2P + NEW-A5 guest block + SFU hook)
	wsMember.sendJSON(protocol.WireChannelSignal, protocol.WireFlagNone, protocol.WireOpSignalTyping, protocol.SignalTypingPayload{
		ConversationID: "cnv_general",
		UserID:         strPtr("usr_spoof"),
		IsTyping:       true,
	})
	_, typEnv := wsWorker.waitOp(protocol.WireOpSignalTyping, time.Second)
	var typOut protocol.SignalTypingPayload
	_ = protocol.DecodeEnvelopeData(typEnv, &typOut)
	if typOut.UserID == nil || *typOut.UserID != "usr_m1" || typOut.TTLMs == nil || *typOut.TTLMs != 5000 {
		t.Fatalf("typing server stamp/TTL mismatch: %+v", typOut)
	}
	if fx.hub.ActiveTypingCount(fx.channelID, "cnv_general") != 1 {
		t.Fatal("expected active typing count = 1")
	}
	fx.nowMs.Add(5001)
	if fx.hub.ActiveTypingCount(fx.channelID, "cnv_general") != 0 {
		t.Fatal("expected typing to expire after 5001ms")
	}

	// Presence anti-spoof
	spoofPresReq := wsMember.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpSignalPresence, protocol.SignalPresencePayload{
		SubjectKind: protocol.PresenceSubjectKindUser,
		SubjectID:   "usr_owner",
		Status:      protocol.PresenceStatusOffline,
	})
	spF, _ := wsMember.waitReq(spoofPresReq, time.Second)
	if !spF.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected presence spoofing to fail with ERROR ACK")
	}

	// RTC 1v1 P2P relay + NEW-A5 guest block + SFU hook
	wsMember.sendJSON(protocol.WireChannelSignal, protocol.WireFlagNone, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: "rtc_1",
		ToUserID:   strPtr("usr_owner"),
		SDP:        strPtr("v=0"),
	})
	_, rtcEnv := wsWorker.waitOp(protocol.WireOpRTCSignal, time.Second)
	var rtcOut protocol.RtcSignalPayload
	_ = protocol.DecodeEnvelopeData(rtcEnv, &rtcOut)
	if rtcOut.FromUserID == nil || *rtcOut.FromUserID != "usr_m1" {
		t.Fatalf("expected server-stamped from_user_id=usr_m1, got %+v", rtcOut)
	}

	// Guest without conversation_id blocked from P2P rtc.signal (NEW-A5)
	gRtcReq := wsGuest.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: "rtc_guest_bad",
		ToUserID:   strPtr("usr_owner"),
	})
	gRtcF, _ := wsGuest.waitReq(gRtcReq, time.Second)
	if !gRtcF.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected guest rtc.signal without conversation_id to be blocked")
	}

	// SFU join delegated to RtcSignalHandler
	sfuReq := wsMember.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: "sfu_1",
		RoomID:     strPtr("rtc_room_1"),
	})
	sfuF, _ := wsMember.waitReq(sfuReq, time.Second)
	if sfuF.HasFlag(protocol.WireFlagError) {
		t.Fatal("sfu_join delegation failed")
	}
	fx.rtcMu.Lock()
	rtcLen := len(fx.rtcEvents)
	fx.rtcMu.Unlock()
	if rtcLen != 1 {
		t.Fatalf("expected 1 SFU handler event, got %d", rtcLen)
	}

	// 5. ctrl.focus & IsUserFocused
	focReq := wsMember.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, "ctrl.focus", map[string]any{
		"conversation_id": "cnv_general",
		"focused":         true,
	})
	wsMember.waitReq(focReq, time.Second)
	if !fx.hub.IsUserFocused(fx.channelID, "usr_m1", "cnv_general") {
		t.Fatal("expected IsUserFocused=true after ctrl.focus")
	}
	unfocReq := wsMember.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, "ctrl.focus", map[string]any{
		"conversation_id": "cnv_general",
		"focused":         false,
	})
	wsMember.waitReq(unfocReq, time.Second)
	if fx.hub.IsUserFocused(fx.channelID, "usr_m1", "cnv_general") {
		t.Fatal("expected IsUserFocused=false after unfocus")
	}

	// 6. im.read_ack cross-device sync & READONLY_EXPIRED im.send rejection
	wsMember2 := fx.dialWS()
	wsMember2.hello(memberTok, "dev_m2", protocol.DeviceRoleViewer, nil, 0)
	ackReq := wsMember.sendJSON(protocol.WireChannelIM, protocol.WireFlagExpectACK, protocol.WireOpIMReadACK, protocol.ImReadAckPayload{
		ConversationID: "cnv_general",
		ReadSeq:        3,
	})
	wsMember.waitReq(ackReq, time.Second)
	_, syncEnv := wsMember2.waitOp(protocol.WireOpIMReadACK, time.Second)
	var syncAck protocol.ImReadAckPayload
	_ = protocol.DecodeEnvelopeData(syncEnv, &syncAck)
	if syncAck.ReadSeq != 3 {
		t.Fatalf("expected cross-device read_ack sync 3, got %+v", syncAck)
	}

	// Advance clock past 7d grace -> WS im.send returns readonly_expired ERROR ACK
	fx.nowMs.Add(8 * license.DayMillis)
	roReq := wsMember.sendJSON(protocol.WireChannelIM, protocol.WireFlagExpectACK, protocol.WireOpIMSend, protocol.ImSendPayload{
		ClientMsgID:    "c_ro_ws",
		ConversationID: "cnv_general",
		Kind:           protocol.MessageKindText,
		Body:           "blocked",
	})
	roF, roEnv := wsMember.waitReq(roReq, time.Second)
	if !roF.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected ERROR ACK in readonly_expired")
	}
	var pd protocol.ProblemDetails
	_ = protocol.DecodeEnvelopeData(roEnv, &pd)
	if pd.Code != "readonly_expired" {
		t.Fatalf("expected readonly_expired code, got %+v", pd)
	}
}

func TestGateway_BroadcastIMEventFailsClosedOnConversationLookupError(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)

	hub, err := gateway.NewHub(gateway.Config{
		Store:        failingBroadcastConversationStore{Store: fx.st},
		AuthProvider: fx.authProv,
		LicenseGate:  fx.gate,
		AuthTimeout:  2 * time.Second,
		Clock:        fx.nowMs.Load,
	})
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/v1", hub.ServeWS)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	fx.wsURL = "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/v1"

	ws := fx.dialWS()
	ws.hello(fx.ownerToken, "dev_fail_closed", protocol.DeviceRoleViewer, nil, 0)
	ws.waitOp(protocol.WireOpSignalPresence, time.Second)

	hub.BroadcastConversationSignal(fx.channelID, "cnv_general", "conversation.updated", map[string]string{"title": "private"})
	hub.BroadcastConversationSignal(fx.channelID, "", "rtc.transcript_added", map[string]string{"text": "private"})
	notify := hub.PrepareConversationDeletion(fx.channelID, "cnv_general")
	if notify == nil {
		t.Fatal("expected online connection")
	}
	notify(nil)
	notify(map[string]struct{}{"another_reader": {}})
	hub.BroadcastIMEvent(fx.channelID, "cnv_general", protocol.ImEventPayload{
		EventKind:      protocol.ImEventKindMessageCreated,
		ConversationID: "cnv_general",
	})
	if _, _, err := ws.readFrame(150 * time.Millisecond); err == nil {
		t.Fatal("conversation lookup failure must not broadcast the IM event")
	}
}

func TestGateway_SlowConsumerEviction_1008(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)

	wsSlow := fx.dialWS()
	wsSlow.hello(fx.ownerToken, "dev_slow", protocol.DeviceRoleViewer, nil, 0)

	wsFast := fx.dialWS()
	wsFast.hello(fx.ownerToken, "dev_fast", protocol.DeviceRoleViewer, nil, 0)

	// Drain initial online presence broadcast on wsSlow, then intentionally stop reading wsSlow.
	wsSlow.waitOp(protocol.WireOpSignalPresence, time.Second)

	// Continuously drain wsFast in the background so it never hits outboundQueueCap.
	pongCh := make(chan uint32, 4)
	fastErrCh := make(chan error, 1)
	fastDone := make(chan struct{})
	go func() {
		defer close(fastDone)
		for {
			f, _, err := wsFast.readFrame(5 * time.Second)
			if err != nil {
				fastErrCh <- err
				return
			}
			if f.FrameType == protocol.WireFrameKindPong {
				select {
				case pongCh <- f.ReqID:
				default:
				}
			}
		}
	}()

	// Burst 450 frames with incompressible ~32 KiB payloads > outboundQueueCap (256); broadcast loop must not stall.
	cidCopy := fx.channelID
	randBuf := make([]byte, 16*1024)
	if _, err := rand.Read(randBuf); err != nil {
		t.Fatal(err)
	}
	bigBody := hex.EncodeToString(randBuf)
	start := time.Now()
	for i := 1; i <= 450; i++ {
		msg := protocol.MessageDto{
			ID:             fmt.Sprintf("msg_burst_%d", i),
			ChannelID:      fx.channelID,
			ConversationID: "cnv_general",
			Seq:            int64(i),
			SenderKind:     protocol.MessageSenderKindUser,
			SenderID:       "usr_owner",
			ClientMsgID:    fmt.Sprintf("cb_%d", i),
			Kind:           protocol.MessageKindText,
			BodyText:       bigBody,
			CreatedAt:      fx.nowMs.Load(),
		}
		fx.hub.BroadcastIMEvent(fx.channelID, "cnv_general", protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindMessageCreated,
			ChannelID:      &cidCopy,
			ConversationID: "cnv_general",
			Seq:            int64(i),
			Message:        &msg,
		})
	}
	// Allow headroom for 450x zstd+SQLite encodes under `go test -race` on 2-vCPU CI runners,
	// while still catching any real slow-consumer blocking (defaultWriteTimeout is 10s per write).
	if elapsed := time.Since(start); elapsed >= 15*time.Second {
		t.Fatalf("broadcast burst stalled for %v (slow consumer blocked hub)", elapsed)
	}

	// wsSlow must drain buffered frames and terminate with close code 1008 (StatusPolicyViolation).
	// Match the burst headroom under `go test -race` on 2-vCPU CI runners so draining ~8 MiB never times out falsely.
	deadline := time.Now().Add(15 * time.Second)
	var slowCloseErr error
	for time.Now().Before(deadline) {
		_, _, err := wsSlow.readFrame(time.Until(deadline))
		if err != nil {
			slowCloseErr = err
			break
		}
	}
	if websocket.CloseStatus(slowCloseErr) != websocket.StatusPolicyViolation {
		t.Fatalf("expected close code 1008 on slow consumer, got %d (err=%v)", websocket.CloseStatus(slowCloseErr), slowCloseErr)
	}

	// wsFast remains healthy and responsive to PING/PONG.
	pingRaw, _ := protocol.EncodeFrame(protocol.Frame{
		ChannelID: protocol.WireChannelCtrl,
		FrameType: protocol.WireFrameKindPing,
		ReqID:     9001,
		Payload:   []byte("fast-ok!"),
	})
	wsFast.sendRaw(pingRaw)
	select {
	case reqID := <-pongCh:
		if reqID != 9001 {
			t.Fatalf("expected PONG reqID=9001, got %d", reqID)
		}
	case err := <-fastErrCh:
		t.Fatalf("wsFast closed unexpectedly: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("wsFast PING/PONG timed out")
	}

	_ = wsFast.ws.CloseNow()
	<-fastDone
}

func TestGateway_StreamRebind_Conflict_And_Delta(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)
	ctx := context.Background()

	_, _ = fx.st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: "dev_w_str", ChannelID: fx.channelID, OwnerUserID: "usr_owner", DisplayName: "WStr", OSPlatform: "linux", CreatedAt: fx.nowMs.Load(),
	}, 3)
	_, _ = fx.st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID: "agt_str", ChannelID: fx.channelID, OwnerUserID: "usr_owner", WorkerDeviceID: "dev_w_str",
		CoreAgentSlug: "coder", Handle: "coder_str", DisplayName: "CoderStr", CreatedAt: fx.nowMs.Load(), UpdatedAt: fx.nowMs.Load(),
	})

	exec1, err := fx.st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID: "exc_str_1", ChannelID: fx.channelID, ConversationID: "cnv_general", AgentID: "agt_str",
		WorkerDeviceID: "dev_w_str", RequesterUserID: "usr_owner", LeaseID: "lse_s1", LeaseToken: "tok_s1",
		Status: protocol.ExecutionStatusRunning, CreatedAt: fx.nowMs.Load(), UpdatedAt: fx.nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}
	exec2, err := fx.st.CreateTaskExecution(ctx, store.TaskExecutionRecord{
		ID: "exc_str_2", ChannelID: fx.channelID, ConversationID: "cnv_general", AgentID: "agt_str",
		WorkerDeviceID: "dev_w_str", RequesterUserID: "usr_owner", LeaseID: "lse_s2", LeaseToken: "tok_s2",
		Status: protocol.ExecutionStatusRunning, CreatedAt: fx.nowMs.Load(), UpdatedAt: fx.nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}

	wsWorker := fx.dialWS()
	wsWorker.hello(fx.ownerToken, "dev_w_str", protocol.DeviceRoleWorker, nil, 0)

	wsViewer := fx.dialWS()
	wsViewer.hello(fx.ownerToken, "dev_v_str", protocol.DeviceRoleViewer, nil, 0)

	sid := uint32(55)
	sub1 := wsViewer.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamSubscribe, protocol.StreamSubscribePayload{
		ExecutionID: exec1.ID,
		StreamID:    &sid,
	})
	f1, _ := wsViewer.waitReq(sub1, time.Second)
	if f1.HasFlag(protocol.WireFlagError) {
		t.Fatal("initial stream subscribe failed")
	}

	// Subscribing exec2 on same stream_id while exec1 is active -> 409 conflict
	subConflict := wsViewer.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamSubscribe, protocol.StreamSubscribePayload{
		ExecutionID: exec2.ID,
		StreamID:    &sid,
	})
	fConf, _ := wsViewer.waitReq(subConflict, time.Second)
	if !fConf.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected 409 conflict when rebinding stream_id of active execution")
	}

	// Mark exec1 terminal -> rebinding stream_id to exec2 succeeds
	if _, err := fx.workSvc.FinishTask(ctx, fx.channelID, "dev_w_str", protocol.ExecTaskFinishedPayload{
		ExecutionID:     exec1.ID,
		Status:          protocol.ExecutionTerminalStatusCompleted,
		ResultSummaryMD: "done",
	}); err != nil {
		t.Fatal(err)
	}

	sub2 := wsViewer.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamSubscribe, protocol.StreamSubscribePayload{
		ExecutionID: exec2.ID,
		StreamID:    &sid,
	})
	f2, _ := wsViewer.waitReq(sub2, time.Second)
	if f2.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected stream_id rebind to succeed after exec1 completed")
	}

	// Worker stream.delta forwards to subscribed viewer
	deltaReq := wsWorker.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamDelta, protocol.StreamDeltaPayload{
		ExecutionID: exec2.ID,
		Kind:        protocol.StreamDeltaKindDelta,
		Delta:       strPtr("hello-delta"),
		Seq:         1,
		OccurredAt:  fx.nowMs.Load(),
	})
	dAck, _ := wsWorker.waitReq(deltaReq, time.Second)
	if dAck.HasFlag(protocol.WireFlagError) {
		t.Fatal("worker stream.delta failed")
	}
	_, dEnv := wsViewer.waitOp(protocol.WireOpStreamDelta, time.Second)
	var dOut protocol.StreamDeltaPayload
	_ = protocol.DecodeEnvelopeData(dEnv, &dOut)
	if dOut.Delta == nil || *dOut.Delta != "hello-delta" {
		t.Fatalf("expected delta 'hello-delta', got %+v", dOut)
	}

	// Viewer (non-worker) sending stream.delta is rejected 403
	badDelta := wsViewer.sendJSON(protocol.WireChannelStream, protocol.WireFlagExpectACK, protocol.WireOpStreamDelta, protocol.StreamDeltaPayload{
		ExecutionID: exec2.ID,
		Kind:        protocol.StreamDeltaKindDelta,
		Delta:       strPtr("spoof"),
		Seq:         2,
		OccurredAt:  fx.nowMs.Load(),
	})
	badF, _ := wsViewer.waitReq(badDelta, time.Second)
	if !badF.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected viewer stream.delta to be rejected")
	}
}

func TestGateway_HelloEdgeCases_And_ConcurrentWiring(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)

	// 1. Double ctrl.hello on authenticated conn returns 409 conflict without disconnecting
	ws1 := fx.dialWS()
	ws1.hello(fx.ownerToken, "dev_double_hello", protocol.DeviceRoleViewer, nil, 0)
	dupReq := ws1.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
		Token:         fx.ownerToken,
		ClientKind:    protocol.ClientKindMygoDesktop,
		DeviceID:      "dev_double_hello",
		DeviceRole:    protocol.DeviceRoleViewer,
		Subscriptions: []protocol.ConversationSyncCursor{},
	})
	dupF, dupEnv := ws1.waitReq(dupReq, time.Second)
	if !dupF.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected 409 ERROR ACK on double ctrl.hello")
	}
	var pd protocol.ProblemDetails
	_ = protocol.DecodeEnvelopeData(dupEnv, &pd)
	if pd.Code != "conflict" {
		t.Fatalf("expected conflict code on double ctrl.hello, got %+v", pd)
	}

	// Connection remains alive after 409 ACK
	pingRaw, _ := protocol.EncodeFrame(protocol.Frame{
		ChannelID: protocol.WireChannelCtrl,
		FrameType: protocol.WireFrameKindPing,
		ReqID:     777,
		Payload:   []byte("still-up"),
	})
	ws1.sendRaw(pingRaw)
	fPong, _, err := ws1.readFrame(time.Second)
	if err != nil || fPong.FrameType != protocol.WireFrameKindPong || fPong.ReqID != 777 {
		t.Fatalf("expected PONG after double hello 409, got %+v err=%v", fPong, err)
	}

	// 2. Valid token for non-member user closes 4003
	outsiderTok := fx.mintTicket("usr_non_member", "outsider", "Outsider", fx.channelID)
	wsOut := fx.dialWS()
	wsOut.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, protocol.WireOpCtrlHello, protocol.CtrlHelloPayload{
		Token:         outsiderTok,
		ClientKind:    protocol.ClientKindMygoDesktop,
		DeviceID:      "dev_outsider",
		DeviceRole:    protocol.DeviceRoleViewer,
		Subscriptions: []protocol.ConversationSyncCursor{},
	})
	outF, _ := wsOut.waitOp(protocol.WireOpCtrlError, time.Second)
	if !outF.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected ERROR ACK for non-member")
	}
	_, _, err = wsOut.readFrame(time.Second)
	if websocket.CloseStatus(err) != gateway.CloseCodeUnauthorized {
		t.Fatalf("expected 4003 for non-member, got %d (%v)", websocket.CloseStatus(err), err)
	}

	// 3. Concurrent Set* wiring setters alongside active WS traffic
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				fx.hub.SetPresenceHook(gateway.PresenceHookFunc(func(_ context.Context, _, _ string, _ bool, _ string) {}))
				fx.hub.SetRtcSignalHandler(rtcHandlerFunc(func(_ context.Context, _, _, _ string, _ protocol.RtcSignalPayload) error { return nil }))
				fx.hub.SetIMDispatcher(fx.imSvc)
			}
		}
	}()

	for i := 0; i < 20; i++ {
		reqID := ws1.sendJSON(protocol.WireChannelCtrl, protocol.WireFlagExpectACK, "ctrl.focus", map[string]any{
			"conversation_id": "cnv_general",
			"focused":         i%2 == 0,
		})
		f, _ := ws1.waitReq(reqID, time.Second)
		if f.HasFlag(protocol.WireFlagError) {
			close(stop)
			wg.Wait()
			t.Fatalf("ctrl.focus failed under concurrent wiring: %d", i)
		}
	}
	close(stop)
	wg.Wait()
}

func TestGateway_OfflineWorkerReconnect_Over45s_FreshLease(t *testing.T) {
	fx := newGatewayFixture(t, 2*time.Second)
	ctx := context.Background()

	_, err := fx.st.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID: "dev_w_45", ChannelID: fx.channelID, OwnerUserID: "usr_owner", DisplayName: "W45", OSPlatform: "windows", CreatedAt: fx.nowMs.Load(),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	ag, err := fx.st.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID: "agt_45", ChannelID: fx.channelID, OwnerUserID: "usr_owner", WorkerDeviceID: "dev_w_45",
		CoreAgentSlug: "coder", Handle: "coder_45", DisplayName: "Coder45", CreatedAt: fx.nowMs.Load(), UpdatedAt: fx.nowMs.Load(),
	})
	if err != nil {
		t.Fatal(err)
	}

	execDto, err := fx.workSvc.CreateAndAssignExecution(ctx, fx.channelID, work.CreateExecutionParams{
		ConversationID:  "cnv_general",
		Agent:           ag,
		RequesterUserID: "usr_owner",
		Prompt:          "long offline job",
	})
	if err != nil || execDto.Status != protocol.ExecutionStatusQueued {
		t.Fatalf("expected queued execution, got %+v err=%v", execDto, err)
	}

	// Worker offline for 60s (> 45s default lease)
	fx.nowMs.Add(60_000)
	sweptBefore, err := fx.workSvc.SweepExpiredLeases(ctx)
	if err != nil || len(sweptBefore) != 0 {
		t.Fatalf("queued execution should not be swept while offline, got %+v err=%v", sweptBefore, err)
	}

	// Worker reconnects via /ws/v1 -> receives exec.task_assign, DB lease is refreshed to now+45s
	wsWorker := fx.dialWS()
	_, helloOk := wsWorker.hello(fx.ownerToken, "dev_w_45", protocol.DeviceRoleWorker, nil, 0)
	if helloOk.PendingExecEvents < 1 {
		t.Fatalf("expected pending exec replay on reconnect, got %+v", helloOk)
	}
	_, assignEnv := wsWorker.waitOp(protocol.WireOpExecTaskAssign, 2*time.Second)
	var assignP protocol.ExecTaskAssignPayload
	_ = protocol.DecodeEnvelopeData(assignEnv, &assignP)

	// Sweeper immediately after reconnect must NOT kill the execution
	sweptAfter, err := fx.workSvc.SweepExpiredLeases(ctx)
	if err != nil || len(sweptAfter) != 0 {
		t.Fatalf("freshly replayed execution must not be swept, got %+v err=%v", sweptAfter, err)
	}

	// Advance 15s and renew lease over WS -> succeeds
	fx.nowMs.Add(15_000)
	lrReq := wsWorker.sendJSON(protocol.WireChannelExec, protocol.WireFlagExpectACK, protocol.WireOpExecLeaseRenew, protocol.ExecLeaseRenewPayload{
		ExecutionID: assignP.ExecutionID,
		LeaseID:     assignP.LeaseID,
		LeaseToken:  assignP.LeaseToken,
		Phase:       protocol.ExecutionPhaseExecuting,
	})
	lrF, lrEnv := wsWorker.waitReq(lrReq, time.Second)
	if lrF.HasFlag(protocol.WireFlagError) {
		t.Fatalf("exec.lease_renew after >45s offline reconnect failed: %s", string(lrEnv.Data))
	}
}

func TestGateway_RtcSignal_ChannelAndOfficialHub_Guards(t *testing.T) {
	// Part A: Channel Hub cross-user, non-member, and guest isolation guards
	fx := newGatewayFixture(t, 2*time.Second)
	ctx := context.Background()

	m1Tok := fx.joinMember("usr_m1", "m1", protocol.InviteRoleMember, nil)
	m2Tok := fx.joinMember("usr_m2", "m2", protocol.InviteRoleMember, nil)
	guestTok := fx.joinMember("usr_g1", "g1", protocol.InviteRoleGuest, []string{"cnv_general"})

	privConv, err := fx.imSvc.CreateConversation(ctx, fx.channelID, "usr_owner", protocol.CreateConversationRequest{
		Kind: protocol.ConversationKindGroup, Title: "PrivateRTC", Visibility: visPtr(protocol.ConversationVisibilityPrivate),
	})
	if err != nil {
		t.Fatal(err)
	}

	wsOwner := fx.dialWS()
	wsOwner.hello(fx.ownerToken, "dev_own", protocol.DeviceRoleViewer, nil, 0)
	wsM1 := fx.dialWS()
	wsM1.hello(m1Tok, "dev_m1", protocol.DeviceRoleViewer, nil, 0)
	wsM2 := fx.dialWS()
	wsM2.hello(m2Tok, "dev_m2", protocol.DeviceRoleViewer, nil, 0)
	wsGuest := fx.dialWS()
	wsGuest.hello(guestTok, "dev_g1", protocol.DeviceRoleViewer, nil, 0)

	// 1. Non-member target rejected
	r1 := wsM1.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "rtc_nonmem", ToUserID: strPtr("usr_stranger"),
	})
	if f, _ := wsM1.waitReq(r1, time.Second); !f.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected non-member target to be rejected")
	}

	// 2. Guest targeting non-whitelisted conversation rejected
	r2 := wsGuest.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "rtc_guest_priv", ConversationID: &privConv.ID, ToUserID: strPtr("usr_owner"),
	})
	if f, _ := wsGuest.waitReq(r2, time.Second); !f.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected guest targeting unwhitelisted conversation to be rejected")
	}

	// 3. Member targeting guest without conversation_id rejected
	r3 := wsM1.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "rtc_mem_guest", ToUserID: strPtr("usr_g1"),
	})
	if f, _ := wsM1.waitReq(r3, time.Second); !f.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected member->guest without conversation_id to be rejected")
	}

	// 4. Member -> Owner delivers only to wsOwner and NOT wsM2
	r4 := wsM1.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "rtc_valid_p2p", ToUserID: strPtr("usr_owner"),
	})
	if f, _ := wsM1.waitReq(r4, time.Second); f.HasFlag(protocol.WireFlagError) {
		t.Fatal("expected valid P2P rtc.signal to succeed")
	}
	wsOwner.waitOp(protocol.WireOpRTCSignal, time.Second)

	// Send PING on wsM2 and verify no rtc.signal arrived before PONG
	pingM2, _ := protocol.EncodeFrame(protocol.Frame{
		ChannelID: protocol.WireChannelCtrl, FrameType: protocol.WireFrameKindPing, ReqID: 3030, Payload: []byte("fence"),
	})
	wsM2.sendRaw(pingM2)
	for {
		f, env, err := wsM2.readFrame(time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if env != nil && env.Op == protocol.WireOpRTCSignal {
			t.Fatal("third-party wsM2 must not receive P2P rtc.signal intended for usr_owner")
		}
		if f.FrameType == protocol.WireFrameKindPong && f.ReqID == 3030 {
			break
		}
	}

	// Part B: Official Hub (channelID == "") stranger, blocked friend, DM membership guards
	hubStore := newOfficialHubGatewayTestStore(t)
	signingKey, err := auth.GenerateSigningKey("hub_key_1")
	if err != nil {
		t.Fatal(err)
	}
	nowMs := new(atomic.Int64)
	nowMs.Store(time.Now().UnixMilli())
	hubAuth, err := auth.NewBuiltInAuthProvider(hubStore, hubStore, hubStore, signingKey, auth.BuiltInConfig{
		Issuer:         "https://official.test",
		OfficialIssuer: "https://official.test",
		OfficialJWKS:   []auth.JWK{signingKey.ExtendedJWK()},
		Clock:          func() time.Time { return time.UnixMilli(nowMs.Load()) },
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	regUser := func(handle string) (string, string) {
		resp, err := hubAuth.Register(ctx, protocol.RegisterRequest{
			Handle:      handle,
			Email:       handle + "@example.com",
			Password:    "StrongPass123!",
			DisplayName: handle,
		})
		if err != nil {
			t.Fatalf("Register(%s) failed: %v", handle, err)
		}
		hubStore.SeedUser(store.UserRecord{
			ID: resp.User.ID, Handle: resp.User.Handle, Email: resp.User.Email, DisplayName: resp.User.DisplayName, State: protocol.UserStateActive,
		})
		return resp.User.ID, resp.AccessToken
	}

	aliceID, aliceTok := regUser("alice")
	bobID, bobTok := regUser("bob")
	carolID, carolTok := regUser("carol")
	blockedID, blockedTok := regUser("blocked")

	hubStore.AddFriend(aliceID, bobID)
	hubStore.AddBlocked(blockedID, aliceID) // blockedID blocked aliceID
	dmAB := hubStore.AddDM("dm_alice_bob", aliceID, bobID)

	officialHub, err := gateway.NewHub(gateway.Config{
		Store:        hubStore,
		AuthProvider: hubAuth,
		AuthTimeout:  2 * time.Second,
		Clock:        nowMs.Load,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/v1", officialHub.ServeWS)
	hubSrv := httptest.NewServer(mux)
	t.Cleanup(hubSrv.Close)
	hubWSURL := "ws" + strings.TrimPrefix(hubSrv.URL, "http") + "/ws/v1"

	dialOfficial := func(tok, devID string) *testWSClient {
		dCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ws, _, err := websocket.Dial(dCtx, hubWSURL, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		ws.SetReadLimit(int64(protocol.WireProtocolHeaderSize+protocol.WireProtocolMaxPayloadBytes) + 1)
		t.Cleanup(func() { _ = ws.CloseNow(); cancel() })
		c := &testWSClient{t: t, ws: ws, ctx: dCtx, cancel: cancel, fx: fx}
		c.hello(tok, devID, protocol.DeviceRoleViewer, nil, 0)
		return c
	}

	wsAlice := dialOfficial(aliceTok, "dev_alice")
	wsBob := dialOfficial(bobTok, "dev_bob")
	wsCarol := dialOfficial(carolTok, "dev_carol")
	wsBlocked := dialOfficial(blockedTok, "dev_blocked")
	_ = carolID

	// 1. Stranger (carol -> alice) rejected
	cReq := wsCarol.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "hub_stranger", ToUserID: &aliceID,
	})
	if f, _ := wsCarol.waitReq(cReq, time.Second); !f.HasFlag(protocol.WireFlagError) {
		t.Fatal("Official Hub must reject rtc.signal from stranger")
	}

	// 2. Blocked pair rejected in both directions
	bReq1 := wsAlice.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "hub_blk_1", ToUserID: &blockedID,
	})
	if f, _ := wsAlice.waitReq(bReq1, time.Second); !f.HasFlag(protocol.WireFlagError) {
		t.Fatal("Official Hub must reject rtc.signal to user who blocked sender")
	}
	bReq2 := wsBlocked.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "hub_blk_2", ToUserID: &aliceID,
	})
	if f, _ := wsBlocked.waitReq(bReq2, time.Second); !f.HasFlag(protocol.WireFlagError) {
		t.Fatal("Official Hub must reject rtc.signal from blocker to blocked user")
	}

	// 3. Non-DM-member conversation_id rejected
	cDmReq := wsCarol.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "hub_dm_nonmem", ConversationID: &dmAB, ToUserID: &aliceID,
	})
	if f, _ := wsCarol.waitReq(cDmReq, time.Second); !f.HasFlag(protocol.WireFlagError) {
		t.Fatal("Official Hub must reject rtc.signal with non-member DM conversation_id")
	}

	// 4. Valid friend / DM peer succeeds and delivers
	okReq := wsAlice.sendJSON(protocol.WireChannelSignal, protocol.WireFlagExpectACK, protocol.WireOpRTCSignal, protocol.RtcSignalPayload{
		Kind: protocol.RtcSignalKindOffer, SessionRef: "hub_ok", ConversationID: &dmAB, ToUserID: &bobID, SDP: strPtr("v=0"),
	})
	if f, _ := wsAlice.waitReq(okReq, time.Second); f.HasFlag(protocol.WireFlagError) {
		t.Fatal("Official Hub valid friend/DM rtc.signal failed")
	}
	wsBob.waitOp(protocol.WireOpRTCSignal, time.Second)
}

type officialHubGatewayTestStore struct {
	*sqlitestore.SQLiteStore
	mu        sync.Mutex
	users     map[string]store.UserRecord
	friends   map[string][]protocol.FriendItemDto
	blocked   map[string][]protocol.UserSummaryDto
	dmMembers map[string]map[string]bool
	dmConvs   map[string]protocol.DmConversationDto
}

func newOfficialHubGatewayTestStore(t *testing.T) *officialHubGatewayTestStore {
	t.Helper()
	st, err := sqlitestore.Open(filepath.Join(t.TempDir(), "hub_gw_test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return &officialHubGatewayTestStore{
		SQLiteStore: st,
		users:       make(map[string]store.UserRecord),
		friends:     make(map[string][]protocol.FriendItemDto),
		blocked:     make(map[string][]protocol.UserSummaryDto),
		dmMembers:   make(map[string]map[string]bool),
		dmConvs:     make(map[string]protocol.DmConversationDto),
	}
}

func (o *officialHubGatewayTestStore) Mode() protocol.HostMode { return protocol.HostModeOfficialCloud }

func (o *officialHubGatewayTestStore) SeedUser(u store.UserRecord) {
	o.mu.Lock()
	o.users[u.ID] = u
	o.mu.Unlock()
}

func (o *officialHubGatewayTestStore) AddFriend(u1, u2 string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.friends[u1] = append(o.friends[u1], protocol.FriendItemDto{User: o.users[u2].ToSummary()})
	o.friends[u2] = append(o.friends[u2], protocol.FriendItemDto{User: o.users[u1].ToSummary()})
}

func (o *officialHubGatewayTestStore) AddBlocked(blocker, target string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.blocked[blocker] = append(o.blocked[blocker], o.users[target].ToSummary())
}

func (o *officialHubGatewayTestStore) AddDM(dmID, u1, u2 string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.dmMembers[dmID] = map[string]bool{u1: true, u2: true}
	o.dmConvs[dmID] = protocol.DmConversationDto{
		ID:      dmID,
		Kind:    protocol.DmKindDirect,
		Members: []protocol.DmMemberDto{{UserID: u1}, {UserID: u2}},
	}
	return dmID
}

func (o *officialHubGatewayTestStore) ListFriends(_ context.Context, userID string) (store.FriendsListData, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return store.FriendsListData{
		Friends:          append([]protocol.FriendItemDto(nil), o.friends[userID]...),
		IncomingRequests: []protocol.FriendRequestDto{},
		OutgoingRequests: []protocol.FriendRequestDto{},
		Blocked:          append([]protocol.UserSummaryDto(nil), o.blocked[userID]...),
	}, nil
}

func (o *officialHubGatewayTestStore) ListDmConversations(_ context.Context, userID string) ([]protocol.DmConversationDto, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []protocol.DmConversationDto
	for id, mems := range o.dmMembers {
		if mems[userID] {
			out = append(out, o.dmConvs[id])
		}
	}
	return out, nil
}

func (o *officialHubGatewayTestStore) IsDmMember(_ context.Context, dmID, userID string) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.dmMembers[dmID][userID], nil
}

func strPtr(s string) *string                                                   { return &s }
func visPtr(v protocol.ConversationVisibility) *protocol.ConversationVisibility { return &v }
func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
