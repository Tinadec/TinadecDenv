package rtc

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

func newTestSQLiteStore(t *testing.T) *sqlitestore.SQLiteStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "rtc_test.db")
	st, err := sqlitestore.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func setupActivatedSelfhost(t *testing.T, st store.Store, nowMs int64) (*license.Gate, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	gate, err := license.NewGate(context.Background(), st, st, st, license.GateConfig{
		OfficialLicensePubkey: pub,
		Clock:                 func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("new gate: %v", err)
	}

	_, err = st.CreateUser(context.Background(), store.UserRecord{
		ID:           "usr_alice",
		Handle:       "alice",
		Email:        "alice@example.com",
		PasswordHash: "x",
		DisplayName:  "Alice",
		State:        protocol.UserStateActive,
		CreatedAt:    nowMs,
		UpdatedAt:    nowMs,
	})
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	_, err = st.CreateUser(context.Background(), store.UserRecord{
		ID:           "usr_bob",
		Handle:       "bob",
		Email:        "bob@example.com",
		PasswordHash: "x",
		DisplayName:  "Bob",
		State:        protocol.UserStateActive,
		CreatedAt:    nowMs,
		UpdatedAt:    nowMs,
	})
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}

	name := "RTC Test Channel"
	actResp, err := gate.SetupActivate(context.Background(), "usr_alice", protocol.SetupActivateRequest{
		Mode: protocol.SetupActivateModeOfficialBind,
		Name: &name,
	})
	if err != nil {
		t.Fatalf("activate selfhost: %v", err)
	}
	chID := actResp.Channel.ID

	inv, err := st.CreateInvite(context.Background(), store.ChannelInviteRecord{
		ID:        protocol.NewID(protocol.IdPrefixInvite),
		ChannelID: chID,
		Code:      "JOINBOB",
		BaseRole:  protocol.InviteRoleMember,
		CreatedBy: "usr_alice",
		MaxUses:   ptr(int32(10)),
		CreatedAt: nowMs,
	})
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	_, _, err = st.JoinChannelWithQuotaCheck(context.Background(), chID, inv.Code, store.ChannelMemberRecord{
		ChannelID:   chID,
		UserID:      "usr_bob",
		Handle:      "bob",
		DisplayName: "Bob",
		BaseRole:    protocol.BaseRoleMember,
		JoinedAt:    nowMs,
		UpdatedAt:   nowMs,
	}, 10, nowMs)
	if err != nil {
		t.Fatalf("join bob: %v", err)
	}

	return gate, priv, chID
}

type officialMockStore struct {
	store.Store
	regChannels map[string]store.RegisteredChannelRecord
}

func (m *officialMockStore) Mode() protocol.HostMode { return protocol.HostModeOfficialCloud }

func (m *officialMockStore) GetRegisteredChannel(_ context.Context, channelID string) (store.RegisteredChannelRecord, error) {
	rec, ok := m.regChannels[channelID]
	if !ok {
		return store.RegisteredChannelRecord{}, store.ErrNotFound
	}
	return rec, nil
}

func TestRTC_TurnCredentials_EntitlementAndHMAC(t *testing.T) {
	ctx := context.Background()
	nowMs := int64(1_760_000_000_000)
	st := newTestSQLiteStore(t)
	gate, priv, chID := setupActivatedSelfhost(t, st, nowMs)

	secret := "super-secret-coturn-key"
	svc, err := NewService(Config{
		Store:              st,
		LicenseGate:        gate,
		DisableDefaultSTUN: true,
		LoopbackOnly:       true,
		STUNServers:        []string{"stun:stun.example.org:3478"},
		TURNURLs:           []string{"turn:turn.example.org:3478?transport=udp", "turns:turn.example.org:5349?transport=tcp"},
		TURNSharedSecret:   secret,
		TURNCredentialTTL:  30 * time.Minute,
		Clock:              func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	// 1. Free SelfHost default (RelayEnabled == false) -> 403 turn_not_entitled
	_, err = svc.GetTurnCredentials(ctx, chID, "usr_alice")
	if !errors.Is(err, ErrTurnNotEntitled) {
		t.Fatalf("expected ErrTurnNotEntitled, got %v", err)
	}
	re, ok := AsError(err)
	if !ok || re.HTTPStatus != http.StatusForbidden || re.Code != "turn_not_entitled" {
		t.Fatalf("unexpected error shape: %+v", re)
	}
	pd := re.ToProblemDetails("req_test_1")
	if pd.Code != "turn_not_entitled" || pd.Status == nil || *pd.Status != 403 || pd.RequestID != "req_test_1" {
		t.Fatalf("unexpected ProblemDetails: %+v", pd)
	}

	// Verify HTTP handler also returns 403 problem+json
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/rtc/turn-credentials", nil)
	req.Header.Set("X-Request-Id", "req_http_403")
	svc.ServeTurnCredentials(rec, req, chID, "usr_alice")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected HTTP 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	var httpPD protocol.ProblemDetails
	if err := json.Unmarshal(rec.Body.Bytes(), &httpPD); err != nil {
		t.Fatalf("decode problem details: %v", err)
	}
	if httpPD.Code != "turn_not_entitled" || httpPD.RequestID != "req_http_403" {
		t.Fatalf("unexpected HTTP problem details: %+v", httpPD)
	}

	// 2. Import signed .denv-license with RelayEnabled = true -> returns valid HMAC-SHA1 creds
	expAt := nowMs + 7*24*3600*1000
	licPayload := protocol.LicensePayload{
		ChannelID:         chID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierProExpanded,
		MaxMembers:        50,
		MaxWorkerDevices:  10,
		RelayEnabled:      true,
		AllowLocalAuth:    true,
		GraceDays:         7,
		IssuedAt:          nowMs,
		ExpiresAt:         &expAt,
	}
	lic, err := license.SignLicensePayload(licPayload, priv, "k1")
	if err != nil {
		t.Fatalf("sign license payload: %v", err)
	}
	if _, err := gate.ImportOfflineLicense(ctx, lic); err != nil {
		t.Fatalf("import offline license: %v", err)
	}

	turnResp, err := svc.GetTurnCredentials(ctx, chID, "usr_alice")
	if err != nil {
		t.Fatalf("GetTurnCredentials after license: %v", err)
	}
	expectedExpSec := nowMs/1000 + 1800
	if turnResp.ExpiresAt != expectedExpSec*1000 {
		t.Fatalf("unexpected ExpiresAt: got %d want %d", turnResp.ExpiresAt, expectedExpSec*1000)
	}
	if len(turnResp.ICEServers) != 2 {
		t.Fatalf("expected 2 ICE server entries (STUN + TURN), got %d", len(turnResp.ICEServers))
	}
	turnEntry := turnResp.ICEServers[1]
	if turnEntry.Username == nil || turnEntry.Credential == nil {
		t.Fatalf("expected TURN username and credential")
	}
	expectedUser := fmt.Sprintf("%d:usr_alice", expectedExpSec)
	if *turnEntry.Username != expectedUser {
		t.Fatalf("unexpected TURN username: got %q want %q", *turnEntry.Username, expectedUser)
	}
	mac := hmac.New(sha1.New, []byte(secret))
	_, _ = mac.Write([]byte(expectedUser))
	expectedCred := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if *turnEntry.Credential != expectedCred {
		t.Fatalf("unexpected TURN credential: got %q want %q", *turnEntry.Credential, expectedCred)
	}

	// 3. Official mode (LicenseGate == nil) checks Store.GetRegisteredChannel
	offStore := &officialMockStore{
		Store: st,
		regChannels: map[string]store.RegisteredChannelRecord{
			chID: {ID: chID, RelayEnabled: false},
		},
	}
	offSvc, err := NewService(Config{
		Store:              offStore,
		LicenseGate:        nil,
		DisableDefaultSTUN: true,
		LoopbackOnly:       true,
		TURNURLs:           []string{"turn:turn.official.org:3478"},
		TURNSharedSecret:   secret,
		Clock:              func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewService official: %v", err)
	}
	defer offSvc.Close()

	if _, err := offSvc.GetTurnCredentials(ctx, chID, "usr_alice"); !errors.Is(err, ErrTurnNotEntitled) {
		t.Fatalf("expected ErrTurnNotEntitled on official free channel, got %v", err)
	}
	if err := offSvc.HandleRtcSignal(ctx, chID, "usr_alice", "dev1", protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: "s1",
		RoomID:     ptr("rtc_any"),
	}); !errors.Is(err, ErrUnsupportedMode) {
		t.Fatalf("expected ErrUnsupportedMode on official SFU, got %v", err)
	}

	offStore.regChannels[chID] = store.RegisteredChannelRecord{ID: chID, RelayEnabled: true}
	offCreds, err := offSvc.GetTurnCredentials(ctx, chID, "usr_alice")
	if err != nil {
		t.Fatalf("expected official entitled TURN creds, got %v", err)
	}
	if len(offCreds.ICEServers) != 1 || offCreds.ICEServers[0].Username == nil {
		t.Fatalf("unexpected official TURN response: %+v", offCreds)
	}
}

func TestRTC_CreateRoom_ZeroVisGuestIsolation(t *testing.T) {
	ctx := context.Background()
	nowMs := int64(1_760_000_000_000)
	st := newTestSQLiteStore(t)
	gate, _, chID := setupActivatedSelfhost(t, st, nowMs)

	// Create secret conversation and a guest user whitelisted ONLY for cnv_general.
	_, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID:         "cnv_secret",
		ChannelID:  chID,
		Kind:       protocol.ConversationKindGroup,
		Title:      "Secret",
		Visibility: protocol.ConversationVisibilityPrivate,
		CreatedBy:  "usr_alice",
		CreatedAt:  nowMs,
		UpdatedAt:  nowMs,
	}, []store.ConversationMemberRecord{
		{ConversationID: "cnv_secret", MemberKind: protocol.PrincipalKindUser, MemberID: "usr_alice", JoinedAt: nowMs},
	})
	if err != nil {
		t.Fatalf("create secret conv: %v", err)
	}
	_, err = st.CreateUser(ctx, store.UserRecord{
		ID:           "usr_guest",
		Handle:       "guest1",
		Email:        "guest1@example.com",
		PasswordHash: "x",
		DisplayName:  "Guest 1",
		State:        protocol.UserStateActive,
		CreatedAt:    nowMs,
		UpdatedAt:    nowMs,
	})
	if err != nil {
		t.Fatalf("create guest: %v", err)
	}
	inv, err := st.CreateInvite(ctx, store.ChannelInviteRecord{
		ID:        protocol.NewID(protocol.IdPrefixInvite),
		ChannelID: chID,
		Code:      "GUESTINV",
		BaseRole:  protocol.InviteRoleGuest,
		CreatedBy: "usr_alice",
		MaxUses:   ptr(int32(5)),
		CreatedAt: nowMs,
	})
	if err != nil {
		t.Fatalf("create guest invite: %v", err)
	}
	_, _, err = st.JoinChannelWithQuotaCheck(ctx, chID, inv.Code, store.ChannelMemberRecord{
		ChannelID:   chID,
		UserID:      "usr_guest",
		Handle:      "guest1",
		DisplayName: "Guest 1",
		BaseRole:    protocol.BaseRoleGuest,
		JoinedAt:    nowMs,
		UpdatedAt:   nowMs,
	}, 10, nowMs)
	if err != nil {
		t.Fatalf("join guest: %v", err)
	}
	if _, err := st.ReplaceGuestVisibility(ctx, chID, "usr_guest", []string{"cnv_general"}, nil, nil, "usr_alice", nowMs); err != nil {
		t.Fatalf("replace guest visibility: %v", err)
	}

	svc, err := NewService(Config{
		Store:              st,
		LicenseGate:        gate,
		DisableDefaultSTUN: true,
		LoopbackOnly:       true,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	// Guest denied on non-whitelisted conversation
	_, err = svc.CreateRoom(ctx, chID, "usr_guest", protocol.CreateRtcRoomRequest{
		ConversationID: "cnv_secret",
		MediaKind:      protocol.RtcMediaKindAudio,
	})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for guest on non-whitelisted conv, got %v", err)
	}

	// Guest allowed on whitelisted cnv_general
	room, err := svc.CreateRoom(ctx, chID, "usr_guest", protocol.CreateRtcRoomRequest{
		ConversationID: "cnv_general",
		MediaKind:      protocol.RtcMediaKindAudio,
	})
	if err != nil {
		t.Fatalf("expected guest allowed on cnv_general, got %v", err)
	}
	if !strings.HasPrefix(room.RoomID, protocol.IdPrefixRTCRoom) {
		t.Fatalf("unexpected room_id prefix: %q", room.RoomID)
	}

	// Bob (member) cannot join room in cnv_secret if alice creates one there
	secretRoom, err := svc.CreateRoom(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
		ConversationID: "cnv_secret",
		MediaKind:      protocol.RtcMediaKindAudioScreen,
	})
	if err != nil {
		t.Fatalf("alice create secret room: %v", err)
	}
	err = svc.HandleRtcSignal(ctx, chID, "usr_guest", "dev_g", protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: "ref_g",
		RoomID:     &secretRoom.RoomID,
	})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for guest joining secret SFU room, got %v", err)
	}

	// ServeCreateRoom HTTP smoke test
	body, _ := json.Marshal(protocol.CreateRtcRoomRequest{
		ConversationID: "cnv_general",
		MediaKind:      protocol.RtcMediaKindAudioScreen,
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/rtc/rooms", bytes.NewReader(body))
	svc.ServeCreateRoom(rec, req, chID, "usr_alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var gotRoom protocol.RtcRoomResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &gotRoom); err != nil {
		t.Fatalf("decode ServeCreateRoom response: %v", err)
	}
	if gotRoom.RoomID != room.RoomID || gotRoom.Participants == nil {
		t.Fatalf("unexpected room response: %+v", gotRoom)
	}
}

type funcSignalSender struct {
	fn func(channelID, targetUserID, targetDeviceID string, payload protocol.RtcSignalPayload) error
}

func (f funcSignalSender) SendRtcSignal(channelID, targetUserID, targetDeviceID string, payload protocol.RtcSignalPayload) error {
	return f.fn(channelID, targetUserID, targetDeviceID, payload)
}

func newTestPeerAPI(t *testing.T) *webrtc.API {
	t.Helper()
	se := LoopbackSettingEngine()
	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatalf("peer RegisterDefaultCodecs: %v", err)
	}
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
		t.Fatalf("peer RegisterDefaultInterceptors: %v", err)
	}
	return webrtc.NewAPI(
		webrtc.WithSettingEngine(se),
		webrtc.WithMediaEngine(me),
		webrtc.WithInterceptorRegistry(ir),
	)
}

func TestRTC_SFU_PreSDPICEBuffering(t *testing.T) {
	ctx := context.Background()
	nowMs := int64(1_760_000_000_000)
	st := newTestSQLiteStore(t)
	gate, _, chID := setupActivatedSelfhost(t, st, nowMs)

	svc, err := NewService(Config{
		Store:              st,
		LicenseGate:        gate,
		DisableDefaultSTUN: true,
		LoopbackOnly:       true,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	room, err := svc.CreateRoom(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
		ConversationID: "cnv_general",
		MediaKind:      protocol.RtcMediaKindAudio,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	if err := svc.HandleRtcSignal(ctx, chID, "usr_alice", "dev_a", protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: "sess_a",
		RoomID:     &room.RoomID,
	}); err != nil {
		t.Fatalf("sfu_join: %v", err)
	}

	// Send ICE candidate BEFORE offer -> should buffer without ErrNoRemoteDescription!
	mid := "0"
	idx := int32(0)
	if err := svc.HandleRtcSignal(ctx, chID, "usr_alice", "dev_a", protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindICECandidate,
		SessionRef: "sess_a",
		RoomID:     &room.RoomID,
		Candidate: &protocol.RtcIceCandidateDto{
			Candidate:     "candidate:1 1 UDP 2122260223 127.0.0.1 55555 typ host",
			SDPMid:        &mid,
			SDPMlineIndex: &idx,
		},
	}); err != nil {
		t.Fatalf("expected pre-SDP ICE candidate to buffer cleanly, got: %v", err)
	}

	s := svc.rooms[room.RoomID].peers[peerKey{UserID: "usr_alice", DeviceID: "dev_a"}]
	s.signalingMu.Lock()
	bufLen := len(s.pendingCandidates)
	s.signalingMu.Unlock()
	if bufLen != 1 {
		t.Fatalf("expected 1 buffered ICE candidate, got %d", bufLen)
	}
}

func TestRTC_SFU_LivePeerToPeerMediaForwarding(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	nowMs := int64(1_760_000_000_000)
	st := newTestSQLiteStore(t)
	gate, _, chID := setupActivatedSelfhost(t, st, nowMs)

	svc, err := NewService(Config{
		Store:              st,
		LicenseGate:        gate,
		DisableDefaultSTUN: true,
		LoopbackOnly:       true,
		ICEUDPMuxListenIP:  "127.0.0.1",
		UDPPortMin:         40000,
		UDPPortMax:         40100,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	room, err := svc.CreateRoom(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
		ConversationID: "cnv_general",
		MediaKind:      protocol.RtcMediaKindAudioScreen,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	peerAPI := newTestPeerAPI(t)
	peerA, err := peerAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("new peerA: %v", err)
	}
	defer peerA.Close()

	peerB, err := peerAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("new peerB: %v", err)
	}
	defer peerB.Close()

	// Helper to marshal SDP/ICE signaling per peer safely.
	type peerEndpoint struct {
		userID     string
		deviceID   string
		sessionRef string
		pc         *webrtc.PeerConnection
		mu         sync.Mutex
		pendingICE []webrtc.ICECandidateInit
	}
	epA := &peerEndpoint{userID: "usr_alice", deviceID: "dev_a", sessionRef: "ref_a", pc: peerA}
	epB := &peerEndpoint{userID: "usr_bob", deviceID: "dev_b", sessionRef: "ref_b", pc: peerB}

	var peerLeaveNotified atomic.Bool
	var peerBSignalingErrs sync.Map

	handleOutboundSignal := func(ep *peerEndpoint, payload protocol.RtcSignalPayload) {
		switch payload.Kind {
		case protocol.RtcSignalKindOffer:
			if payload.SDP == nil {
				return
			}
			ep.mu.Lock()
			defer ep.mu.Unlock()
			if err := ep.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: *payload.SDP}); err != nil {
				peerBSignalingErrs.Store("offer_srd", err)
				return
			}
			for _, c := range ep.pendingICE {
				_ = ep.pc.AddICECandidate(c)
			}
			ep.pendingICE = nil
			ans, err := ep.pc.CreateAnswer(nil)
			if err != nil {
				peerBSignalingErrs.Store("create_answer", err)
				return
			}
			if err := ep.pc.SetLocalDescription(ans); err != nil {
				peerBSignalingErrs.Store("set_local_answer", err)
				return
			}
			sdpStr := ans.SDP
			go func() {
				_ = svc.HandleRtcSignal(ctx, chID, ep.userID, ep.deviceID, protocol.RtcSignalPayload{
					Kind:       protocol.RtcSignalKindAnswer,
					SessionRef: ep.sessionRef,
					RoomID:     &room.RoomID,
					SDP:        &sdpStr,
				})
			}()
		case protocol.RtcSignalKindAnswer:
			if payload.SDP == nil {
				return
			}
			ep.mu.Lock()
			defer ep.mu.Unlock()
			if err := ep.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: *payload.SDP}); err != nil {
				peerBSignalingErrs.Store("answer_srd", err)
				return
			}
			for _, c := range ep.pendingICE {
				_ = ep.pc.AddICECandidate(c)
			}
			ep.pendingICE = nil
		case protocol.RtcSignalKindICECandidate:
			if payload.Candidate == nil {
				return
			}
			cand := webrtc.ICECandidateInit{
				Candidate: payload.Candidate.Candidate,
				SDPMid:    payload.Candidate.SDPMid,
			}
			if payload.Candidate.SDPMlineIndex != nil {
				u := uint16(*payload.Candidate.SDPMlineIndex)
				cand.SDPMLineIndex = &u
			}
			ep.mu.Lock()
			defer ep.mu.Unlock()
			if ep.pc.RemoteDescription() == nil {
				ep.pendingICE = append(ep.pendingICE, cand)
				return
			}
			_ = ep.pc.AddICECandidate(cand)
		case protocol.RtcSignalKindSFULeave:
			if payload.FromUserID != nil && *payload.FromUserID == "usr_alice" {
				peerLeaveNotified.Store(true)
			}
		}
	}

	svc.SetSignalSender(funcSignalSender{
		fn: func(cID, targetUserID, targetDeviceID string, payload protocol.RtcSignalPayload) error {
			switch targetUserID {
			case epA.userID:
				go handleOutboundSignal(epA, payload)
			case epB.userID:
				go handleOutboundSignal(epB, payload)
			}
			return nil
		},
	})

	wirePeerICECandidates := func(ep *peerEndpoint) {
		ep.pc.OnICECandidate(func(c *webrtc.ICECandidate) {
			if c == nil {
				return
			}
			j := c.ToJSON()
			var idx *int32
			if j.SDPMLineIndex != nil {
				v := int32(*j.SDPMLineIndex)
				idx = &v
			}
			go func() {
				_ = svc.HandleRtcSignal(ctx, chID, ep.userID, ep.deviceID, protocol.RtcSignalPayload{
					Kind:       protocol.RtcSignalKindICECandidate,
					SessionRef: ep.sessionRef,
					RoomID:     &room.RoomID,
					Candidate: &protocol.RtcIceCandidateDto{
						Candidate:     j.Candidate,
						SDPMid:        j.SDPMid,
						SDPMlineIndex: idx,
					},
				})
			}()
		})
	}
	wirePeerICECandidates(epA)
	wirePeerICECandidates(epB)

	var audioPackets atomic.Int64
	var videoPackets atomic.Int64
	var audioMime atomic.Value
	var videoMime atomic.Value

	peerB.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		mime := strings.ToLower(remote.Codec().MimeType)
		switch remote.Kind() {
		case webrtc.RTPCodecTypeAudio:
			audioMime.Store(mime)
		case webrtc.RTPCodecTypeVideo:
			videoMime.Store(mime)
		}
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			if len(pkt.Payload) == 0 {
				continue
			}
			switch remote.Kind() {
			case webrtc.RTPCodecTypeAudio:
				audioPackets.Add(1)
			case webrtc.RTPCodecTypeVideo:
				videoPackets.Add(1)
			}
		}
	})

	// Peer A publishes Opus audio + VP8 screen-share video tracks.
	audioTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"mic-a",
		"stream-a",
	)
	if err != nil {
		t.Fatalf("new audio track: %v", err)
	}
	if _, err := peerA.AddTrack(audioTrack); err != nil {
		t.Fatalf("peerA AddTrack audio: %v", err)
	}
	videoTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		"screen-a",
		"stream-a",
	)
	if err != nil {
		t.Fatalf("new video track: %v", err)
	}
	if _, err := peerA.AddTrack(videoTrack); err != nil {
		t.Fatalf("peerA AddTrack video: %v", err)
	}

	// Both peers join SFU room.
	if err := svc.HandleRtcSignal(ctx, chID, epA.userID, epA.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: epA.sessionRef,
		RoomID:     &room.RoomID,
	}); err != nil {
		t.Fatalf("peerA sfu_join: %v", err)
	}
	if err := svc.HandleRtcSignal(ctx, chID, epB.userID, epB.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: epB.sessionRef,
		RoomID:     &room.RoomID,
	}); err != nil {
		t.Fatalf("peerB sfu_join: %v", err)
	}

	// Peer A initiates SDP offer to publish audio + screen-share tracks to SFU.
	offer, err := peerA.CreateOffer(nil)
	if err != nil {
		t.Fatalf("peerA CreateOffer: %v", err)
	}
	if err := peerA.SetLocalDescription(offer); err != nil {
		t.Fatalf("peerA SetLocalDescription: %v", err)
	}
	offerSDP := offer.SDP
	if err := svc.HandleRtcSignal(ctx, chID, epA.userID, epA.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: epA.sessionRef,
		RoomID:     &room.RoomID,
		SDP:        &offerSDP,
	}); err != nil {
		t.Fatalf("peerA HandleRtcSignal offer: %v", err)
	}

	// Pump real Opus & VP8 samples until Peer B receives >= 5 RTP packets of each!
	opusSample := []byte{0xF8, 0xFF, 0xFE, 0x01, 0x02, 0x03, 0x04}
	// Minimal VP8 keyframe payload (frame_tag=0x10 keyframe, start code 0x9d 0x01 0x2a, 64x64)
	vp8Keyframe := []byte{0x10, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x40, 0x00, 0x40, 0x00, 0x00}

	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	deadline := time.After(12 * time.Second)
	for {
		if audioPackets.Load() >= 5 && videoPackets.Load() >= 5 {
			break
		}
		select {
		case <-deadline:
			peerBSignalingErrs.Range(func(k, v any) bool {
				t.Logf("signaling err %v: %v", k, v)
				return true
			})
			t.Fatalf("timed out waiting for forwarded RTP media: audio=%d video=%d peerA=%s peerB=%s",
				audioPackets.Load(), videoPackets.Load(), peerA.ConnectionState(), peerB.ConnectionState())
		case <-ticker.C:
			_ = audioTrack.WriteSample(media.Sample{Data: opusSample, Duration: 20 * time.Millisecond})
			_ = videoTrack.WriteSample(media.Sample{Data: vp8Keyframe, Duration: 33 * time.Millisecond})
		}
	}

	if gotAudioMime, _ := audioMime.Load().(string); gotAudioMime != strings.ToLower(webrtc.MimeTypeOpus) {
		t.Fatalf("expected Peer B audio track mime %q, got %q", webrtc.MimeTypeOpus, gotAudioMime)
	}
	if gotVideoMime, _ := videoMime.Load().(string); gotVideoMime != strings.ToLower(webrtc.MimeTypeVP8) {
		t.Fatalf("expected Peer B video track mime %q, got %q", webrtc.MimeTypeVP8, gotVideoMime)
	}

	// Verify GetRoom shows both participants.
	snap, err := svc.GetRoom(ctx, chID, epB.userID, room.RoomID)
	if err != nil {
		t.Fatalf("GetRoom: %v", err)
	}
	if len(snap.Participants) != 2 {
		t.Fatalf("expected 2 participants in room, got %v", snap.Participants)
	}

	// Peer A leaves; Peer B should receive sfu_leave notification.
	if err := svc.HandleRtcSignal(ctx, chID, epA.userID, epA.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFULeave,
		SessionRef: epA.sessionRef,
		RoomID:     &room.RoomID,
	}); err != nil {
		t.Fatalf("peerA sfu_leave: %v", err)
	}

	leaveDeadline := time.After(2 * time.Second)
	for !peerLeaveNotified.Load() {
		select {
		case <-leaveDeadline:
			t.Fatalf("expected Peer B to receive sfu_leave notification when Peer A left")
		case <-time.After(10 * time.Millisecond):
		}
	}

	// Peer B leaves -> room cleaned up.
	if err := svc.HandleRtcSignal(ctx, chID, epB.userID, epB.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFULeave,
		SessionRef: epB.sessionRef,
		RoomID:     &room.RoomID,
	}); err != nil {
		t.Fatalf("peerB sfu_leave: %v", err)
	}
	if _, err := svc.GetRoom(ctx, chID, epB.userID, room.RoomID); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("expected empty room to be removed, got %v", err)
	}
}

func TestRTC_SFU_GlareResolution_LateJoinSimultaneousOffer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	nowMs := int64(1_760_000_000_000)
	st := newTestSQLiteStore(t)
	gate, priv, chID := setupActivatedSelfhost(t, st, nowMs)
	_ = priv

	// Create Charlie user and add to channel as Peer C.
	_, err := st.CreateUser(ctx, store.UserRecord{
		ID:           "usr_charlie",
		Handle:       "charlie",
		Email:        "charlie@example.com",
		PasswordHash: "x",
		DisplayName:  "Charlie",
		State:        protocol.UserStateActive,
		CreatedAt:    nowMs,
		UpdatedAt:    nowMs,
	})
	if err != nil {
		t.Fatalf("create charlie: %v", err)
	}
	inv, err := st.CreateInvite(ctx, store.ChannelInviteRecord{
		ID:        protocol.NewID(protocol.IdPrefixInvite),
		ChannelID: chID,
		Code:      "JOINCHARLIE",
		BaseRole:  protocol.InviteRoleMember,
		CreatedBy: "usr_alice",
		MaxUses:   ptr(int32(5)),
		CreatedAt: nowMs,
	})
	if err != nil {
		t.Fatalf("create charlie invite: %v", err)
	}
	if _, _, err := st.JoinChannelWithQuotaCheck(ctx, chID, inv.Code, store.ChannelMemberRecord{
		ChannelID:   chID,
		UserID:      "usr_charlie",
		Handle:      "charlie",
		DisplayName: "Charlie",
		BaseRole:    protocol.BaseRoleMember,
		JoinedAt:    nowMs,
		UpdatedAt:   nowMs,
	}, 10, nowMs); err != nil {
		t.Fatalf("join charlie: %v", err)
	}

	svc, err := NewService(Config{
		Store:              st,
		LicenseGate:        gate,
		DisableDefaultSTUN: true,
		LoopbackOnly:       true,
		ICEUDPMuxListenIP:  "127.0.0.1",
		UDPPortMin:         40200,
		UDPPortMax:         40300,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	room, err := svc.CreateRoom(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
		ConversationID: "cnv_general",
		MediaKind:      protocol.RtcMediaKindAudio,
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	peerAPI := newTestPeerAPI(t)
	peerA, err := peerAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("new peerA: %v", err)
	}
	defer peerA.Close()

	peerC, err := peerAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("new peerC: %v", err)
	}
	defer peerC.Close()

	type peerEndpoint struct {
		userID     string
		deviceID   string
		sessionRef string
		pc         *webrtc.PeerConnection
		mu         sync.Mutex
		pendingICE []webrtc.ICECandidateInit
		sigCh      chan protocol.RtcSignalPayload
	}
	epA := &peerEndpoint{userID: "usr_alice", deviceID: "dev_a", sessionRef: "ref_a", pc: peerA, sigCh: make(chan protocol.RtcSignalPayload, 64)}
	epC := &peerEndpoint{userID: "usr_charlie", deviceID: "dev_c", sessionRef: "ref_c", pc: peerC, sigCh: make(chan protocol.RtcSignalPayload, 64)}

	var holdPeerCOffer atomic.Bool
	var heldPeerCOffersMu sync.Mutex
	var heldPeerCOffers []protocol.RtcSignalPayload
	var peerCSignalingErrs sync.Map

	handleOutboundSignal := func(ep *peerEndpoint, payload protocol.RtcSignalPayload) {
		switch payload.Kind {
		case protocol.RtcSignalKindOffer:
			if payload.SDP == nil {
				return
			}
			ep.mu.Lock()
			// Impolite client: ignore colliding offer while waiting for answer to local offer.
			if ep.pc.SignalingState() == webrtc.SignalingStateHaveLocalOffer {
				ep.mu.Unlock()
				return
			}
			if err := ep.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: *payload.SDP}); err != nil {
				ep.mu.Unlock()
				peerCSignalingErrs.Store(ep.userID+"_offer_srd", err)
				return
			}
			for _, c := range ep.pendingICE {
				_ = ep.pc.AddICECandidate(c)
			}
			ep.pendingICE = nil
			ans, err := ep.pc.CreateAnswer(nil)
			if err != nil {
				ep.mu.Unlock()
				peerCSignalingErrs.Store(ep.userID+"_create_answer", err)
				return
			}
			if err := ep.pc.SetLocalDescription(ans); err != nil {
				ep.mu.Unlock()
				peerCSignalingErrs.Store(ep.userID+"_set_local_answer", err)
				return
			}
			ep.mu.Unlock()
			sdpStr := ans.SDP
			_ = svc.HandleRtcSignal(ctx, chID, ep.userID, ep.deviceID, protocol.RtcSignalPayload{
				Kind:       protocol.RtcSignalKindAnswer,
				SessionRef: ep.sessionRef,
				RoomID:     &room.RoomID,
				SDP:        &sdpStr,
			})
		case protocol.RtcSignalKindAnswer:
			if payload.SDP == nil {
				return
			}
			ep.mu.Lock()
			if err := ep.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: *payload.SDP}); err != nil {
				ep.mu.Unlock()
				peerCSignalingErrs.Store(ep.userID+"_answer_srd", err)
				return
			}
			for _, c := range ep.pendingICE {
				_ = ep.pc.AddICECandidate(c)
			}
			ep.pendingICE = nil
			ep.mu.Unlock()
		case protocol.RtcSignalKindICECandidate:
			if payload.Candidate == nil {
				return
			}
			cand := webrtc.ICECandidateInit{
				Candidate: payload.Candidate.Candidate,
				SDPMid:    payload.Candidate.SDPMid,
			}
			if payload.Candidate.SDPMlineIndex != nil {
				u := uint16(*payload.Candidate.SDPMlineIndex)
				cand.SDPMLineIndex = &u
			}
			ep.mu.Lock()
			if ep.pc.RemoteDescription() == nil {
				ep.pendingICE = append(ep.pendingICE, cand)
				ep.mu.Unlock()
				return
			}
			_ = ep.pc.AddICECandidate(cand)
			ep.mu.Unlock()
		}
	}

	// Process outbound signals per peer in strict FIFO order (matching WebSocket framing).
	startSignalLoop := func(ep *peerEndpoint) {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case p := <-ep.sigCh:
					handleOutboundSignal(ep, p)
				}
			}
		}()
	}
	startSignalLoop(epA)
	startSignalLoop(epC)

	svc.SetSignalSender(funcSignalSender{
		fn: func(cID, targetUserID, targetDeviceID string, payload protocol.RtcSignalPayload) error {
			switch targetUserID {
			case epA.userID:
				epA.sigCh <- payload
			case epC.userID:
				if holdPeerCOffer.Load() && payload.Kind == protocol.RtcSignalKindOffer {
					heldPeerCOffersMu.Lock()
					heldPeerCOffers = append(heldPeerCOffers, payload)
					heldPeerCOffersMu.Unlock()
					return nil
				}
				epC.sigCh <- payload
			}
			return nil
		},
	})

	wireICE := func(ep *peerEndpoint) {
		ep.pc.OnICECandidate(func(c *webrtc.ICECandidate) {
			if c == nil {
				return
			}
			j := c.ToJSON()
			var idx *int32
			if j.SDPMLineIndex != nil {
				v := int32(*j.SDPMLineIndex)
				idx = &v
			}
			go func() {
				_ = svc.HandleRtcSignal(ctx, chID, ep.userID, ep.deviceID, protocol.RtcSignalPayload{
					Kind:       protocol.RtcSignalKindICECandidate,
					SessionRef: ep.sessionRef,
					RoomID:     &room.RoomID,
					Candidate: &protocol.RtcIceCandidateDto{
						Candidate:     j.Candidate,
						SDPMid:        j.SDPMid,
						SDPMlineIndex: idx,
					},
				})
			}()
		})
	}
	wireICE(epA)
	wireICE(epC)

	var aToCPackets atomic.Int64
	var cToAPackets atomic.Int64

	peerC.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			if len(pkt.Payload) > 0 && remote.Kind() == webrtc.RTPCodecTypeAudio {
				aToCPackets.Add(1)
			}
		}
	})
	peerA.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			if len(pkt.Payload) > 0 && remote.Kind() == webrtc.RTPCodecTypeAudio {
				cToAPackets.Add(1)
			}
		}
	})

	// 1. Peer A joins and publishes Opus audio first.
	audioTrackA, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"mic-a",
		"stream-a",
	)
	if err != nil {
		t.Fatalf("new audio track A: %v", err)
	}
	if _, err := peerA.AddTrack(audioTrackA); err != nil {
		t.Fatalf("peerA AddTrack: %v", err)
	}
	if err := svc.HandleRtcSignal(ctx, chID, epA.userID, epA.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: epA.sessionRef,
		RoomID:     &room.RoomID,
	}); err != nil {
		t.Fatalf("peerA sfu_join: %v", err)
	}
	offerA, err := peerA.CreateOffer(nil)
	if err != nil {
		t.Fatalf("peerA CreateOffer: %v", err)
	}
	if err := peerA.SetLocalDescription(offerA); err != nil {
		t.Fatalf("peerA SetLocalDescription: %v", err)
	}
	offerASDP := offerA.SDP
	if err := svc.HandleRtcSignal(ctx, chID, epA.userID, epA.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: epA.sessionRef,
		RoomID:     &room.RoomID,
		SDP:        &offerASDP,
	}); err != nil {
		t.Fatalf("peerA offer: %v", err)
	}

	// Wait for Peer A's published track to register in room before Peer C joins
	// (pion fires OnTrack once ICE/DTLS connects and the first RTP packet arrives).
	opusSample := []byte{0xF8, 0xFF, 0xFE, 0x01, 0x02, 0x03, 0x04}
	trackWait := time.After(8 * time.Second)
	trackTicker := time.NewTicker(25 * time.Millisecond)
	for {
		svc.roomsMu.RLock()
		rm := svc.rooms[room.RoomID]
		svc.roomsMu.RUnlock()
		rm.mu.RLock()
		nTracks := len(rm.tracks)
		rm.mu.RUnlock()
		if nTracks > 0 {
			break
		}
		select {
		case <-trackWait:
			trackTicker.Stop()
			t.Fatalf("timed out waiting for Peer A track registration")
		case <-trackTicker.C:
			_ = audioTrackA.WriteSample(media.Sample{Data: opusSample, Duration: 20 * time.Millisecond})
		}
	}
	trackTicker.Stop()

	// 2. Peer C joins while outbound SFU offer is held so SFU enters HaveLocalOffer,
	// AND Peer C simultaneously prepares and sends its own local offer (mic-c) -> glare!
	holdPeerCOffer.Store(true)
	if err := svc.HandleRtcSignal(ctx, chID, epC.userID, epC.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFUJoin,
		SessionRef: epC.sessionRef,
		RoomID:     &room.RoomID,
	}); err != nil {
		t.Fatalf("peerC sfu_join: %v", err)
	}

	// Confirm SFU's Peer C session is indeed in SignalingStateHaveLocalOffer.
	svc.roomsMu.RLock()
	rm := svc.rooms[room.RoomID]
	svc.roomsMu.RUnlock()
	rm.mu.RLock()
	sfuPeerC := rm.peers[peerKey{UserID: epC.userID, DeviceID: epC.deviceID}]
	rm.mu.RUnlock()
	if sfuPeerC == nil {
		t.Fatalf("expected sfuPeerC in room")
	}
	sfuPeerC.signalingMu.Lock()
	sfuState := sfuPeerC.pc.SignalingState()
	sfuPeerC.signalingMu.Unlock()
	if sfuState != webrtc.SignalingStateHaveLocalOffer {
		t.Fatalf("expected SFU Peer C state HaveLocalOffer before glare offer, got %s", sfuState)
	}

	audioTrackC, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"mic-c",
		"stream-c",
	)
	if err != nil {
		t.Fatalf("new audio track C: %v", err)
	}
	if _, err := peerC.AddTrack(audioTrackC); err != nil {
		t.Fatalf("peerC AddTrack: %v", err)
	}
	offerC, err := peerC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("peerC CreateOffer: %v", err)
	}
	if err := peerC.SetLocalDescription(offerC); err != nil {
		t.Fatalf("peerC SetLocalDescription: %v", err)
	}

	// Release outbound offers going forward, and deliver any held offer before Peer C's offer answer arrives.
	holdPeerCOffer.Store(false)
	heldPeerCOffersMu.Lock()
	held := append([]protocol.RtcSignalPayload(nil), heldPeerCOffers...)
	heldPeerCOffers = nil
	heldPeerCOffersMu.Unlock()
	for _, p := range held {
		epC.sigCh <- p
	}

	// 3. Peer C sends its simultaneous offer while SFU is in HaveLocalOffer -> MUST succeed cleanly!
	offerCSDP := offerC.SDP
	if err := svc.HandleRtcSignal(ctx, chID, epC.userID, epC.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: epC.sessionRef,
		RoomID:     &room.RoomID,
		SDP:        &offerCSDP,
	}); err != nil {
		t.Fatalf("glare HandleRtcSignal Offer failed: %v", err)
	}

	// 4. Pump real Opus samples in BOTH directions and assert bidirectional media delivery!
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(15 * time.Second)
	for {
		if aToCPackets.Load() >= 5 && cToAPackets.Load() >= 5 {
			break
		}
		select {
		case <-deadline:
			peerCSignalingErrs.Range(func(k, v any) bool {
				t.Logf("signaling err %v: %v", k, v)
				return true
			})
			t.Fatalf("timed out waiting for bidirectional glare media: A->C=%d C->A=%d peerA=%s peerC=%s",
				aToCPackets.Load(), cToAPackets.Load(), peerA.ConnectionState(), peerC.ConnectionState())
		case <-ticker.C:
			_ = audioTrackA.WriteSample(media.Sample{Data: opusSample, Duration: 20 * time.Millisecond})
			_ = audioTrackC.WriteSample(media.Sample{Data: opusSample, Duration: 20 * time.Millisecond})
		}
	}

	// 5. Also verify mid-call glare (CurrentRemoteDescription != nil && HaveLocalOffer):
	// Force SFU into HaveLocalOffer via renegotiatePeer while holding outbound offer,
	// send a peer offer (queued without error), then deliver answer and confirm queued offer resolves cleanly.
	var midCallAnswers atomic.Int32
	svc.SetSignalSender(funcSignalSender{
		fn: func(cID, targetUserID, targetDeviceID string, payload protocol.RtcSignalPayload) error {
			if targetUserID == epC.userID && payload.Kind == protocol.RtcSignalKindAnswer {
				midCallAnswers.Add(1)
			}
			if targetUserID == epC.userID && payload.Kind == protocol.RtcSignalKindOffer {
				heldPeerCOffersMu.Lock()
				heldPeerCOffers = append(heldPeerCOffers, payload)
				heldPeerCOffersMu.Unlock()
				return nil
			}
			return nil
		},
	})

	// Wait until sfuPeerC reaches SignalingStateStable before triggering mid-call glare.
	stableDeadline := time.After(3 * time.Second)
	for {
		sfuPeerC.signalingMu.Lock()
		stNow := sfuPeerC.pc.SignalingState()
		hasRemote := sfuPeerC.pc.CurrentRemoteDescription() != nil
		sfuPeerC.signalingMu.Unlock()
		if stNow == webrtc.SignalingStateStable && hasRemote {
			break
		}
		select {
		case <-stableDeadline:
			t.Fatalf("timed out waiting for sfuPeerC Stable state")
		case <-time.After(10 * time.Millisecond):
		}
	}

	heldPeerCOffersMu.Lock()
	heldPeerCOffers = nil
	heldPeerCOffersMu.Unlock()
	svc.renegotiatePeer(sfuPeerC)
	heldPeerCOffersMu.Lock()
	if len(heldPeerCOffers) != 1 || heldPeerCOffers[0].SDP == nil {
		heldPeerCOffersMu.Unlock()
		t.Fatalf("expected 1 held mid-call SFU offer, got %d", len(heldPeerCOffers))
	}
	sfuMidOffer := *heldPeerCOffers[0].SDP
	heldPeerCOffersMu.Unlock()

	epC.mu.Lock()
	midPeerOffer, err := peerC.CreateOffer(nil)
	if err != nil {
		epC.mu.Unlock()
		t.Fatalf("peerC mid-call CreateOffer: %v", err)
	}
	midPeerOfferSDP := midPeerOffer.SDP
	epC.mu.Unlock()

	if err := svc.HandleRtcSignal(ctx, chID, epC.userID, epC.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindOffer,
		SessionRef: epC.sessionRef,
		RoomID:     &room.RoomID,
		SDP:        &midPeerOfferSDP,
	}); err != nil {
		t.Fatalf("mid-call glare HandleRtcSignal Offer failed: %v", err)
	}

	epC.mu.Lock()
	if err := peerC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sfuMidOffer}); err != nil {
		epC.mu.Unlock()
		t.Fatalf("peerC SetRemoteDescription mid-call SFU offer: %v", err)
	}
	midAns, err := peerC.CreateAnswer(nil)
	if err != nil {
		epC.mu.Unlock()
		t.Fatalf("peerC CreateAnswer mid-call: %v", err)
	}
	if err := peerC.SetLocalDescription(midAns); err != nil {
		epC.mu.Unlock()
		t.Fatalf("peerC SetLocalDescription mid-call answer: %v", err)
	}
	midAnsSDP := midAns.SDP
	epC.mu.Unlock()

	if err := svc.HandleRtcSignal(ctx, chID, epC.userID, epC.deviceID, protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindAnswer,
		SessionRef: epC.sessionRef,
		RoomID:     &room.RoomID,
		SDP:        &midAnsSDP,
	}); err != nil {
		t.Fatalf("mid-call HandleRtcSignal Answer failed: %v", err)
	}
	if midCallAnswers.Load() < 1 {
		t.Fatalf("expected queued mid-call offer to be answered after HandleRtcSignal Answer, got %d answers", midCallAnswers.Load())
	}
}

func TestRTC_SFU_ConcurrentJoinSameDevice_NoLeak(t *testing.T) {
	ctx := context.Background()
	nowMs := int64(1_760_000_000_000)
	st := newTestSQLiteStore(t)
	gate, _, chID := setupActivatedSelfhost(t, st, nowMs)

	// Measure goroutine delta after 12 sequential sfu_join + sfu_leave cycles.
	runtime.GC()
	time.Sleep(100 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	seqSvc, err := NewService(Config{
		Store:              st,
		LicenseGate:        gate,
		DisableDefaultSTUN: true,
		LoopbackOnly:       true,
	})
	if err != nil {
		t.Fatalf("NewService seq: %v", err)
	}
	seqRoom, err := seqSvc.CreateRoom(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
		ConversationID: "cnv_general",
		MediaKind:      protocol.RtcMediaKindAudio,
	})
	if err != nil {
		t.Fatalf("CreateRoom seq: %v", err)
	}
	for i := 0; i < 12; i++ {
		if i > 0 {
			seqRoom, err = seqSvc.CreateRoom(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
				ConversationID: "cnv_general",
				MediaKind:      protocol.RtcMediaKindAudio,
			})
			if err != nil {
				t.Fatalf("CreateRoom seq %d: %v", i, err)
			}
		}
		ref := fmt.Sprintf("seq_ref_%d", i)
		if err := seqSvc.HandleRtcSignal(ctx, chID, "usr_alice", "dev_same", protocol.RtcSignalPayload{
			Kind:       protocol.RtcSignalKindSFUJoin,
			SessionRef: ref,
			RoomID:     &seqRoom.RoomID,
		}); err != nil {
			t.Fatalf("seq sfu_join %d: %v", i, err)
		}
		if err := seqSvc.HandleRtcSignal(ctx, chID, "usr_alice", "dev_same", protocol.RtcSignalPayload{
			Kind:       protocol.RtcSignalKindSFULeave,
			SessionRef: ref,
			RoomID:     &seqRoom.RoomID,
		}); err != nil {
			t.Fatalf("seq sfu_leave %d: %v", i, err)
		}
	}
	_ = seqSvc.Close()
	runtime.GC()
	time.Sleep(600 * time.Millisecond)
	afterSeq := runtime.NumGoroutine()

	// Now run 12 concurrent sfu_join calls for the exact same (userID, deviceID).
	concSvc, err := NewService(Config{
		Store:              st,
		LicenseGate:        gate,
		DisableDefaultSTUN: true,
		LoopbackOnly:       true,
	})
	if err != nil {
		t.Fatalf("NewService conc: %v", err)
	}
	concRoom, err := concSvc.CreateRoom(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
		ConversationID: "cnv_general",
		MediaKind:      protocol.RtcMediaKindAudio,
	})
	if err != nil {
		t.Fatalf("CreateRoom conc: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs <- concSvc.HandleRtcSignal(ctx, chID, "usr_alice", "dev_same", protocol.RtcSignalPayload{
				Kind:       protocol.RtcSignalKindSFUJoin,
				SessionRef: fmt.Sprintf("conc_ref_%d", idx),
				RoomID:     &concRoom.RoomID,
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for jErr := range errs {
		if jErr != nil {
			t.Fatalf("concurrent sfu_join failed: %v", jErr)
		}
	}

	// Only 1 peer entry must exist for (usr_alice, dev_same).
	concSvc.roomsMu.RLock()
	rm := concSvc.rooms[concRoom.RoomID]
	concSvc.roomsMu.RUnlock()
	if rm == nil {
		t.Fatalf("expected active room after concurrent joins")
	}
	rm.mu.RLock()
	peerCount := len(rm.peers)
	rm.mu.RUnlock()
	if peerCount != 1 {
		t.Fatalf("expected 1 peer in room after concurrent same-device joins, got %d", peerCount)
	}

	// Leave and close service, then confirm goroutines return near baseline (no PeerConnection leak).
	if err := concSvc.HandleRtcSignal(ctx, chID, "usr_alice", "dev_same", protocol.RtcSignalPayload{
		Kind:       protocol.RtcSignalKindSFULeave,
		SessionRef: "conc_leave",
		RoomID:     &concRoom.RoomID,
	}); err != nil {
		t.Fatalf("conc sfu_leave: %v", err)
	}
	_ = concSvc.Close()

	var afterConcAndClose int
	for attempt := 0; attempt < 20; attempt++ {
		runtime.GC()
		time.Sleep(150 * time.Millisecond)
		afterConcAndClose = runtime.NumGoroutine()
		if afterConcAndClose <= afterSeq+4 {
			break
		}
	}
	t.Logf("goroutines baseline=%d afterSeq=%d afterConcAndClose=%d", baseline, afterSeq, afterConcAndClose)
	if afterConcAndClose > afterSeq+6 {
		t.Fatalf("PeerConnection/goroutine leak detected: baseline=%d afterSeq=%d afterConcAndClose=%d",
			baseline, afterSeq, afterConcAndClose)
	}
}

func TestRTC_CreateRoom_ConcurrentCloseAndJoin_NoLeak(t *testing.T) {
	ctx := context.Background()
	nowMs := int64(1_760_000_000_000)
	st := newTestSQLiteStore(t)
	gate, _, chID := setupActivatedSelfhost(t, st, nowMs)

	runtime.GC()
	time.Sleep(100 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	for iter := 0; iter < 5; iter++ {
		svc, err := NewService(Config{
			Store:              st,
			LicenseGate:        gate,
			DisableDefaultSTUN: true,
			LoopbackOnly:       true,
		})
		if err != nil {
			t.Fatalf("NewService iter %d: %v", iter, err)
		}

		room, err := svc.CreateRoom(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
			ConversationID: "cnv_general",
			MediaKind:      protocol.RtcMediaKindAudio,
		})
		if err != nil {
			t.Fatalf("CreateRoom iter %d: %v", iter, err)
		}

		var wg sync.WaitGroup
		for j := 0; j < 6; j++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_ = svc.HandleRtcSignal(ctx, chID, "usr_alice", "dev_race", protocol.RtcSignalPayload{
					Kind:       protocol.RtcSignalKindSFUJoin,
					SessionRef: fmt.Sprintf("race_%d_%d", iter, idx),
					RoomID:     &room.RoomID,
				})
			}(j)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = svc.CreateRoom(ctx, chID, "usr_bob", protocol.CreateRtcRoomRequest{
				ConversationID: "cnv_general",
				MediaKind:      protocol.RtcMediaKindAudioScreen,
			})
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = svc.Close()
		}()
		wg.Wait()
	}

	var after int
	for attempt := 0; attempt < 20; attempt++ {
		runtime.GC()
		time.Sleep(150 * time.Millisecond)
		after = runtime.NumGoroutine()
		if after <= baseline+6 {
			break
		}
	}
	t.Logf("concurrent Close+Join+CreateRoom goroutines baseline=%d after=%d", baseline, after)
	if after > baseline+8 {
		t.Fatalf("goroutine leak on concurrent Close+Join: baseline=%d after=%d", baseline, after)
	}
}

func ptr[T any](v T) *T { return &v }
