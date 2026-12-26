package rtc

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/work"
)

type recordedSignal struct {
	ChannelID      string
	ConversationID string
	Op             string
	Payload        any
}

type fakeSignalBroadcaster struct {
	mu     sync.Mutex
	events []recordedSignal
}

func (f *fakeSignalBroadcaster) BroadcastConversationSignal(channelID, conversationID, op string, payload any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, recordedSignal{
		ChannelID:      channelID,
		ConversationID: conversationID,
		Op:             op,
		Payload:        payload,
	})
}

func (f *fakeSignalBroadcaster) snapshot() []recordedSignal {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedSignal(nil), f.events...)
}

type fakeOfficeBridge struct {
	online bool
	called atomic.Int32
	result GeneratedNotesPayload
	model  string
	err    error
}

func (f *fakeOfficeBridge) HasOnlineCompanion(_ context.Context, _, _ string) bool {
	return f.online
}

func (f *fakeOfficeBridge) GenerateMeetingNotes(_ context.Context, _ OfficeNotesRequest) (GeneratedNotesPayload, string, error) {
	f.called.Add(1)
	return f.result, f.model, f.err
}

type fakeIMEventBroadcaster struct {
	mu     sync.Mutex
	events []protocol.ImEventPayload
}

func (f *fakeIMEventBroadcaster) BroadcastIMEvent(_, _ string, ev protocol.ImEventPayload) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
}

func (f *fakeIMEventBroadcaster) BroadcastReadAck(_, _ string, _ protocol.ImReadAckPayload) {}

func (f *fakeIMEventBroadcaster) snapshot() []protocol.ImEventPayload {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]protocol.ImEventPayload(nil), f.events...)
}

type realIMPublisherAdapter struct {
	imSvc *im.Service
}

func (a realIMPublisherAdapter) PublishMeetingNoteMessage(
	ctx context.Context,
	channelID, convID, actorID, bodyText string,
	payloadJSON map[string]json.RawMessage,
) (protocol.MessageDto, error) {
	msg, _, err := a.imSvc.SendMessage(ctx, channelID, convID, actorID, protocol.MessageSenderKindUser, im.SendMessageInput{
		Kind:        protocol.MessageKindRTCEvent,
		BodyText:    bodyText,
		PayloadJSON: payloadJSON,
	})
	return msg, err
}

func (a realIMPublisherAdapter) PublishCallCardMessage(
	ctx context.Context,
	channelID, convID, actorID, clientMsgID, bodyText string,
	payloadJSON map[string]json.RawMessage,
) (protocol.MessageDto, error) {
	msg, _, err := a.imSvc.SendMessage(ctx, channelID, convID, actorID, protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: clientMsgID,
		Kind:        protocol.MessageKindCallRecord,
		BodyText:    bodyText,
		PayloadJSON: payloadJSON,
	})
	return msg, err
}

func importTestRelayLicense(t *testing.T, gate *license.Gate, priv ed25519.PrivateKey, chID string, relayEnabled bool, nowMs, expAt int64) {
	t.Helper()
	licPayload := protocol.LicensePayload{
		ChannelID:         chID,
		InstancePubkeyHex: gate.InstancePubkeyHex(),
		PlanTier:          protocol.PlanTierProExpanded,
		MaxMembers:        50,
		MaxWorkerDevices:  10,
		RelayEnabled:      relayEnabled,
		AllowLocalAuth:    true,
		GraceDays:         7,
		IssuedAt:          nowMs,
		ExpiresAt:         &expAt,
	}
	lic, err := license.SignLicensePayload(licPayload, priv, "k1")
	if err != nil {
		t.Fatalf("sign license payload: %v", err)
	}
	if _, err := gate.ImportOfflineLicense(context.Background(), lic); err != nil {
		t.Fatalf("import offline license: %v", err)
	}
}

func addGuestToChannel(t *testing.T, st store.Store, chID, userID, handle string, nowMs int64) {
	t.Helper()
	_, err := st.CreateUser(context.Background(), store.UserRecord{
		ID:           userID,
		Handle:       handle,
		Email:        handle + "@example.com",
		PasswordHash: "x",
		DisplayName:  strings.ToUpper(handle[:1]) + handle[1:],
		State:        protocol.UserStateActive,
		CreatedAt:    nowMs,
		UpdatedAt:    nowMs,
	})
	if err != nil {
		t.Fatalf("create guest user: %v", err)
	}
	inv, err := st.CreateInvite(context.Background(), store.ChannelInviteRecord{
		ID:        protocol.NewID(protocol.IdPrefixInvite),
		ChannelID: chID,
		Code:      "GUEST_" + strings.ToUpper(handle),
		BaseRole:  protocol.InviteRoleGuest,
		CreatedBy: "usr_alice",
		MaxUses:   ptr(int32(5)),
		CreatedAt: nowMs,
	})
	if err != nil {
		t.Fatalf("create guest invite: %v", err)
	}
	_, _, err = st.JoinChannelWithQuotaCheck(context.Background(), chID, inv.Code, store.ChannelMemberRecord{
		ChannelID:   chID,
		UserID:      userID,
		Handle:      handle,
		DisplayName: strings.ToUpper(handle[:1]) + handle[1:],
		BaseRole:    protocol.BaseRoleGuest,
		JoinedAt:    nowMs,
		UpdatedAt:   nowMs,
	}, 20, nowMs)
	if err != nil {
		t.Fatalf("join guest: %v", err)
	}
}

func TestRTC_LiveKitHS256JWT_And_ExternalSFU_Tokens(t *testing.T) {
	ctx := context.Background()
	st := newTestSQLiteStore(t)
	nowMs := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC).UnixMilli()
	gate, _, chID := setupActivatedSelfhost(t, st, nowMs)

	conv, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID:        protocol.NewID(protocol.IdPrefixConversation),
		ChannelID: chID,
		Kind:      protocol.ConversationKindGroup,
		Title:     "Engineering",
		CreatedBy: "usr_alice",
		CreatedAt: nowMs,
		UpdatedAt: nowMs,
	}, nil)
	if err != nil {
		t.Fatalf("create conv: %v", err)
	}

	rtcSvc, err := NewService(Config{
		Store:                 st,
		LicenseGate:           gate,
		DisableDefaultSTUN:    true,
		Clock:                 func() int64 { return nowMs },
		AllowLoopbackForTests: true,
	})
	if err != nil {
		t.Fatalf("new rtc service: %v", err)
	}
	defer rtcSvc.Close()

	notesSvc, err := NewNotesService(ctx, NotesConfig{
		Store:                 st,
		LicenseGate:           gate,
		Clock:                 func() int64 { return nowMs },
		AllowLoopbackForTests: true,
	})
	if err != nil {
		t.Fatalf("new notes service: %v", err)
	}
	defer notesSvc.Close()

	// Configure LiveKit provider via Admin API (encrypted in instance_kv)
	provLK := ProviderLiveKit
	lkURL := "wss://93.184.216.34:7880"
	lkKey := "APIKeyLiveKit123"
	lkSec := "SuperSecretLiveKitSigningKey_4567890"
	lkTTL := 3600
	_, err = notesSvc.UpdateAdminConfig(ctx, AdminRTCUpdateRequest{
		Provider:           &provLK,
		LiveKitURL:         &lkURL,
		LiveKitAPIKey:      &lkKey,
		LiveKitAPISecret:   &lkSec,
		LiveKitTokenTTLSec: &lkTTL,
	})
	if err != nil {
		t.Fatalf("update admin config to livekit: %v", err)
	}

	// Create room via rtc.Service -> hot-reloads LiveKit provider and mints HS256 JWT!
	joinResp, err := rtcSvc.CreateRoomWithProvider(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
		ConversationID: conv.ID,
		MediaKind:      protocol.RtcMediaKindAudioScreen,
	})
	if err != nil {
		t.Fatalf("CreateRoomWithProvider livekit: %v", err)
	}
	if joinResp.Provider != ProviderLiveKit {
		t.Fatalf("expected provider=livekit, got %q", joinResp.Provider)
	}
	if joinResp.Endpoint != lkURL {
		t.Fatalf("expected endpoint=%s, got %q", lkURL, joinResp.Endpoint)
	}
	if joinResp.Token == "" {
		t.Fatalf("expected non-empty LiveKit JWT")
	}

	// Verify HS256 JWT signature & all standard LiveKit grants
	claims, err := VerifyLiveKitJWT(joinResp.Token, lkSec, nowMs/1000)
	if err != nil {
		t.Fatalf("VerifyLiveKitJWT failed: %v", err)
	}
	if claims.Iss != lkKey || claims.Sub != "usr_alice" || strings.TrimSpace(claims.Name) == "" {
		t.Fatalf("unexpected LiveKit claims: %+v", claims)
	}
	if claims.Video.Room != joinResp.RoomID || !claims.Video.RoomJoin || !claims.Video.CanPublish || !claims.Video.CanSubscribe || !claims.Video.CanPublishData {
		t.Fatalf("unexpected LiveKit video grant: %+v", claims.Video)
	}
	if claims.Exp != (nowMs/1000)+int64(lkTTL) {
		t.Fatalf("unexpected exp=%d", claims.Exp)
	}

	// Tampered secret / expired token must fail verification
	if _, err := VerifyLiveKitJWT(joinResp.Token, "wrong-secret", nowMs/1000); err == nil {
		t.Fatalf("expected VerifyLiveKitJWT to reject wrong secret")
	}
	if _, err := VerifyLiveKitJWT(joinResp.Token, lkSec, claims.Exp+10); err == nil {
		t.Fatalf("expected VerifyLiveKitJWT to reject expired token")
	}

	// Hot-switch to external_sfu without restarting!
	provExt := ProviderExternalSFU
	sfuURL := "wss://93.184.216.34:8443/signal"
	sfuKey := "ext_sfu_key_1"
	sfuSec := "ext_sfu_secret_xyz987654321"
	_, err = notesSvc.UpdateAdminConfig(ctx, AdminRTCUpdateRequest{
		Provider:                 &provExt,
		ExternalSFUURL:           &sfuURL,
		ExternalSFUAPIKey:        &sfuKey,
		ExternalSFUSigningSecret: &sfuSec,
	})
	if err != nil {
		t.Fatalf("update admin config to external_sfu: %v", err)
	}

	tokResp, err := notesSvc.IssueRoomToken(ctx, chID, "usr_bob", joinResp.RoomID, conv.ID)
	if err != nil {
		t.Fatalf("IssueRoomToken external_sfu: %v", err)
	}
	if tokResp.Provider != ProviderExternalSFU || tokResp.Endpoint != sfuURL || tokResp.Token == "" {
		t.Fatalf("unexpected external_sfu token response: %+v", tokResp)
	}
	extClaims, err := VerifyExternalSFUJWT(tokResp.Token, sfuSec, nowMs/1000)
	if err != nil {
		t.Fatalf("VerifyExternalSFUJWT failed: %v", err)
	}
	if extClaims.Sub != "usr_bob" || extClaims.Name != "Bob" || extClaims.Room != joinResp.RoomID || !extClaims.Permissions.Publish || !extClaims.Permissions.Subscribe || !extClaims.Permissions.Data {
		t.Fatalf("unexpected external_sfu claims: %+v", extClaims)
	}
}

func TestRTC_HotReload_STUN_TURN_NAT_DERP_And_RedactedAdminConfig(t *testing.T) {
	ctx := context.Background()
	st := newTestSQLiteStore(t)
	nowMs := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC).UnixMilli()
	gate, licPriv, chID := setupActivatedSelfhost(t, st, nowMs)
	importTestRelayLicense(t, gate, licPriv, chID, true, nowMs, nowMs+30*86400_000)

	rtcSvc, err := NewService(Config{
		Store:              st,
		LicenseGate:        gate,
		DisableDefaultSTUN: true,
		Clock:              func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("new rtc service: %v", err)
	}
	defer rtcSvc.Close()

	notesSvc, err := NewNotesService(ctx, NotesConfig{
		Store:       st,
		LicenseGate: gate,
		Clock:       func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("new notes service: %v", err)
	}
	defer notesSvc.Close()

	// Initially TURN is not configured
	if _, err := rtcSvc.GetTurnCredentialsExtended(ctx, chID, "usr_alice"); !errors.Is(err, ErrTurnNotConfigured) {
		t.Fatalf("expected ErrTurnNotConfigured before admin config, got %v", err)
	}

	// Update STUN/TURN/NAT/DERP + secrets via Admin RTC config
	stuns := []string{"stun:stun.example.org:3478"}
	turns := []string{"turn:turn.example.org:3478?transport=udp", "turns:turn.example.org:5349?transport=tcp"}
	turnSecret := "my-super-secret-coturn-key-999"
	turnTTL := 1800
	nats := []string{"203.0.113.55"}
	derps := []DERPServerConfig{{
		RegionID:   900,
		RegionCode: "sg",
		RegionName: "SelfHost SG DERP",
		HostName:   "derp.example.org",
		Port:       443,
		STUNPort:   3478,
		URL:        "https://93.184.216.34",
	}}
	llmKey := "sk-test-llm-secret-12345"
	sttKey := "sk-test-stt-secret-67890"
	adminResp, err := notesSvc.UpdateAdminConfig(ctx, AdminRTCUpdateRequest{
		STUNServers:          &stuns,
		TURNURLs:             &turns,
		TURNSharedSecret:     &turnSecret,
		TURNCredentialTTLSec: &turnTTL,
		NAT1To1IPs:           &nats,
		DERPServers:          &derps,
		AINotes: &AdminAINotesPatch{
			LLMAPIKey: &llmKey,
			STTAPIKey: &sttKey,
		},
	})
	if err != nil {
		t.Fatalf("UpdateAdminConfig: %v", err)
	}

	// Verify secrets are redacted on response & GET
	if adminResp.TURNSharedSecret != "" || !adminResp.HasTURNSharedSecret || adminResp.TURNSharedSecretMasked == "" {
		t.Fatalf("TURN secret not properly redacted: %+v", adminResp)
	}
	if adminResp.AINotes.LLMAPIKey != "" || !adminResp.AINotes.HasLLMAPIKey || adminResp.AINotes.STTAPIKey != "" || !adminResp.AINotes.HasSTTAPIKey {
		t.Fatalf("AI Notes secrets not properly redacted: %+v", adminResp.AINotes)
	}

	// Verify secrets are encrypted at rest in instance_kv (no plaintext!)
	rawKV, err := st.GetInstanceKV(ctx, kvKeyRTCRuntimeConfig)
	if err != nil {
		t.Fatalf("GetInstanceKV: %v", err)
	}
	for _, secret := range []string{turnSecret, llmKey, sttKey} {
		if strings.Contains(rawKV, secret) {
			t.Fatalf("plaintext secret leaked into instance_kv!")
		}
	}

	// Blank secret update MUST preserve existing stored secrets!
	stuns2 := []string{"stun:stun2.example.org:3478"}
	empty := ""
	preservedResp, err := notesSvc.UpdateAdminConfig(ctx, AdminRTCUpdateRequest{
		STUNServers:      &stuns2,
		TURNSharedSecret: &empty,
		AINotes: &AdminAINotesPatch{
			LLMAPIKey: &empty,
		},
	})
	if err != nil {
		t.Fatalf("UpdateAdminConfig blank preserve: %v", err)
	}
	if !preservedResp.HasTURNSharedSecret || !preservedResp.AINotes.HasLLMAPIKey || !preservedResp.AINotes.HasSTTAPIKey {
		t.Fatalf("blank secret update wiped existing secrets: %+v", preservedResp)
	}

	// Explicit clear_secrets clears only named secret
	clearedResp, err := notesSvc.UpdateAdminConfig(ctx, AdminRTCUpdateRequest{
		ClearSecrets: []string{"stt_api_key"},
	})
	if err != nil {
		t.Fatalf("UpdateAdminConfig clear_secrets: %v", err)
	}
	if clearedResp.AINotes.HasSTTAPIKey || !clearedResp.AINotes.HasLLMAPIKey || !clearedResp.HasTURNSharedSecret {
		t.Fatalf("clear_secrets did not selectively clear stt_api_key: %+v", clearedResp)
	}

	// Verify rtc.Service immediately hot-reloaded STUN/TURN/NAT/DERP without restart!
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/rtc/turn-credentials", nil)
	rtcSvc.ServeTurnCredentials(rec, req, chID, "usr_alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("ServeTurnCredentials expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	var turnResp TurnCredentialsExtendedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &turnResp); err != nil {
		t.Fatalf("decode turn response: %v", err)
	}
	if len(turnResp.ICEServers) != 2 || turnResp.ICEServers[0].Urls[0] != "stun:stun2.example.org:3478" {
		t.Fatalf("expected hot-reloaded STUN+TURN servers, got %+v", turnResp.ICEServers)
	}
	if turnResp.ICEServers[1].Urls[0] != "turn:turn.example.org:3478?transport=udp" || turnResp.ICEServers[1].Username == nil {
		t.Fatalf("expected hot-reloaded TURN server with HMAC credentials, got %+v", turnResp.ICEServers[1])
	}
	if len(turnResp.DERPServers) != 1 || turnResp.DERPServers[0].RegionCode != "sg" {
		t.Fatalf("expected hot-reloaded DERP metadata, got %+v", turnResp.DERPServers)
	}
	if len(turnResp.NAT1To1IPs) != 1 || turnResp.NAT1To1IPs[0] != "203.0.113.55" {
		t.Fatalf("expected hot-reloaded NAT 1:1 IPs, got %+v", turnResp.NAT1To1IPs)
	}
}

func TestRTC_SSRF_Rejection_On_External_URLs(t *testing.T) {
	ctx := context.Background()
	st := newTestSQLiteStore(t)
	nowMs := time.Now().UnixMilli()

	// Production SSRF mode (AllowLoopbackForTests = false)
	notesSvc, err := NewNotesService(ctx, NotesConfig{
		Store: st,
		Clock: func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("new notes service: %v", err)
	}
	defer notesSvc.Close()

	blockedURLs := []string{
		"http://127.0.0.1:7880",
		"http://[::1]:7880",
		"http://localhost:8080/v1",
		"http://169.254.169.254/latest/meta-data",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://10.0.0.5/v1",
		"http://172.16.0.1/v1",
		"http://192.168.1.10/v1",
		"http://100.64.0.1/v1",
		"http://[::ffff:127.0.0.1]/v1",
		"file:///etc/passwd",
		"gopher://127.0.0.1:6379",
		"https://user:pass@api.openai.com/v1",
	}

	for _, u := range blockedURLs {
		if err := ValidateExternalURL(ctx, u, []string{"http", "https", "ws", "wss"}, false); err == nil {
			t.Fatalf("SSRF guard failed to block %q", u)
		}
		// Admin Update MUST reject SSRF LLM URL
		bad := u
		if _, err := notesSvc.UpdateAdminConfig(ctx, AdminRTCUpdateRequest{
			AINotes: &AdminAINotesPatch{LLMBaseURL: &bad},
		}); err == nil {
			t.Fatalf("UpdateAdminConfig failed to block SSRF LLM URL %q", u)
		}
	}

	// Admin Test endpoint MUST reject SSRF draft URLs cleanly in checks
	ssrfDraft := "http://169.254.169.254/latest/meta-data"
	testResp, err := notesSvc.TestAdminConfig(ctx, AdminRTCTestRequest{
		Target: "llm",
		Config: &AdminRTCUpdateRequest{
			AINotes: &AdminAINotesPatch{LLMBaseURL: &ssrfDraft},
		},
	})
	if err != nil {
		t.Fatalf("TestAdminConfig returned unexpected error: %v", err)
	}
	if testResp.OK || len(testResp.Checks) != 1 || testResp.Checks[0].OK || !strings.Contains(testResp.Checks[0].Error, "SSRF") {
		t.Fatalf("expected SSRF check failure, got %+v", testResp)
	}
}

func TestRTC_MeetingNotes_ACL_Transcripts_Broadcast_And_AudioSTT(t *testing.T) {
	ctx := context.Background()
	st := newTestSQLiteStore(t)
	nowMs := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli()
	gate, _, chID := setupActivatedSelfhost(t, st, nowMs)
	addGuestToChannel(t, st, chID, "usr_guest", "guest", nowMs)

	conv, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID:        protocol.NewID(protocol.IdPrefixConversation),
		ChannelID: chID,
		Kind:      protocol.ConversationKindGroup,
		Title:     "Product Sync",
		CreatedBy: "usr_alice",
		CreatedAt: nowMs,
		UpdatedAt: nowMs,
	}, nil)
	if err != nil {
		t.Fatalf("create conv: %v", err)
	}

	// Mock Whisper-compatible STT server
	var sttAuthHeader string
	var sttModelField string
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/audio/transcriptions") {
			http.NotFound(w, r)
			return
		}
		sttAuthHeader = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		sttModelField = r.FormValue("model")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":     "We agreed to ship v2 on Friday. Bob will update the deployment docs.",
			"language": "en",
			"segments": []map[string]any{
				{"start": 1.0, "end": 4.2, "text": "We agreed to ship v2 on Friday."},
				{"start": 4.5, "end": 8.0, "text": "Bob will update the deployment docs."},
			},
		})
	}))
	defer sttSrv.Close()

	broadcaster := &fakeSignalBroadcaster{}
	notesSvc, err := NewNotesService(ctx, NotesConfig{
		Store:                 st,
		LicenseGate:           gate,
		SignalBroadcaster:     broadcaster,
		Clock:                 func() int64 { return nowMs },
		AllowLoopbackForTests: true,
	})
	if err != nil {
		t.Fatalf("new notes service: %v", err)
	}
	defer notesSvc.Close()

	// Create active meeting for room
	detail, created, err := notesSvc.CreateOrGetActiveMeeting(ctx, chID, "usr_alice", "rm_sync_1", CreateMeetingRequest{
		ConversationID: conv.ID,
		Title:          "Weekly Product Sync",
	})
	if err != nil || !created {
		t.Fatalf("CreateOrGetActiveMeeting failed: created=%v err=%v", created, err)
	}
	mtgID := detail.Meeting.ID

	// Second call by Bob returns same active meeting & merges Bob into participants
	detail2, created2, err := notesSvc.CreateOrGetActiveMeeting(ctx, chID, "usr_bob", "rm_sync_1", CreateMeetingRequest{
		ConversationID: conv.ID,
	})
	if err != nil || created2 || detail2.Meeting.ID != mtgID || len(detail2.Meeting.Participants) != 2 {
		t.Fatalf("expected existing active meeting with 2 participants, got created=%v id=%s parts=%d err=%v", created2, detail2.Meeting.ID, len(detail2.Meeting.Participants), err)
	}

	// Zero-visibility Guest MUST be denied on every endpoint!
	if _, err := notesSvc.GetActiveMeetingByRoom(ctx, chID, "usr_guest", "rm_sync_1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest GetActiveMeetingByRoom expected ErrForbidden, got %v", err)
	}
	if _, err := notesSvc.AddTranscriptSegment(ctx, chID, "usr_guest", mtgID, AddTranscriptRequest{Text: "sneak"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest AddTranscriptSegment expected ErrForbidden, got %v", err)
	}
	if _, err := notesSvc.GenerateMeetingNotes(ctx, chID, "usr_guest", mtgID, GenerateNotesRequest{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest GenerateMeetingNotes expected ErrForbidden, got %v", err)
	}
	if _, err := notesSvc.ListConversationMeetings(ctx, chID, "usr_guest", conv.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest ListConversationMeetings expected ErrForbidden, got %v", err)
	}
	if _, err := notesSvc.IssueRoomToken(ctx, chID, "usr_guest", "rm_sync_1", conv.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest IssueRoomToken expected ErrForbidden, got %v", err)
	}

	// Negative/inverted transcript timestamps MUST return validation error
	if _, err := notesSvc.AddTranscriptSegment(ctx, chID, "usr_alice", mtgID, AddTranscriptRequest{
		Text:    "bad start",
		StartMs: -5,
	}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for negative start_ms, got %v", err)
	}
	if _, err := notesSvc.AddTranscriptSegment(ctx, chID, "usr_alice", mtgID, AddTranscriptRequest{
		Text:    "bad range",
		StartMs: 5000,
		EndMs:   1000,
	}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for end_ms < start_ms, got %v", err)
	}

	// Append browser_stt segment + verify WS broadcast
	seg1, err := notesSvc.AddTranscriptSegment(ctx, chID, "usr_alice", mtgID, AddTranscriptRequest{
		Source:  TranscriptSourceBrowserSTT,
		Text:    "Welcome everyone, let's review the release checklist.",
		StartMs: 500,
		EndMs:   2500,
	})
	if err != nil {
		t.Fatalf("AddTranscriptSegment: %v", err)
	}
	if seg1.Seq != 1 || seg1.SpeakerID != "usr_alice" || strings.TrimSpace(seg1.SpeakerName) == "" || seg1.Source != TranscriptSourceBrowserSTT {
		t.Fatalf("unexpected seg1: %+v", seg1)
	}

	// Audio transcribe fails with 503 before STT endpoint is configured
	if _, err := notesSvc.TranscribeAudio(ctx, chID, "usr_alice", mtgID, []byte("fake-audio"), "clip.webm", "", "", "en", 10000, 18000); !errors.Is(err, ErrSTTNotConfigured) {
		t.Fatalf("expected ErrSTTNotConfigured, got %v", err)
	}

	// Configure STT endpoint and transcribe audio clip
	sttURL := sttSrv.URL + "/v1"
	sttKey := "stt-secret-token"
	_, err = notesSvc.UpdateAdminConfig(ctx, AdminRTCUpdateRequest{
		AINotes: &AdminAINotesPatch{
			STTBaseURL: &sttURL,
			STTAPIKey:  &sttKey,
		},
	})
	if err != nil {
		t.Fatalf("UpdateAdminConfig STT: %v", err)
	}

	transResp, err := notesSvc.TranscribeAudio(ctx, chID, "usr_bob", mtgID, []byte("RIFF....fake-audio"), "meeting.webm", "usr_bob", "Bob", "en", 10000, 18000)
	if err != nil {
		t.Fatalf("TranscribeAudio: %v", err)
	}
	if sttAuthHeader != "Bearer stt-secret-token" || sttModelField != "whisper-1" {
		t.Fatalf("unexpected STT upstream request: auth=%q model=%q", sttAuthHeader, sttModelField)
	}
	if len(transResp.Segments) != 2 || transResp.Segments[0].Seq != 2 || transResp.Segments[1].Seq != 3 {
		t.Fatalf("expected 2 persisted STT segments (seq 2,3), got %+v", transResp.Segments)
	}

	// Verify 3 rtc.transcript_added WS broadcasts emitted
	events := broadcaster.snapshot()
	if len(events) != 3 {
		t.Fatalf("expected 3 rtc.transcript_added WS events, got %d", len(events))
	}
	for _, ev := range events {
		if ev.Op != "rtc.transcript_added" || ev.ChannelID != chID || ev.ConversationID != conv.ID {
			t.Fatalf("unexpected broadcast event: %+v", ev)
		}
	}

	// Oversized audio (>25 MiB) rejected
	big := bytes.Repeat([]byte{1}, (25<<20)+10)
	if _, err := notesSvc.TranscribeAudio(ctx, chID, "usr_bob", mtgID, big, "huge.webm", "", "", "", 0, 0); err == nil || HTTPStatusOf(err) != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 audio_too_large, got %v", err)
	}

	// End meeting & check conversation history
	ended, err := notesSvc.EndMeeting(ctx, chID, "usr_alice", mtgID)
	if err != nil || ended.Status != MeetingStatusEnded || ended.EndedAt == nil {
		t.Fatalf("EndMeeting failed: %+v err=%v", ended, err)
	}
	hist, err := notesSvc.ListConversationMeetings(ctx, chID, "usr_bob", conv.ID)
	if err != nil || len(hist.Items) != 1 || hist.Items[0].SegmentCount != 3 {
		t.Fatalf("unexpected conversation meeting history: %+v err=%v", hist, err)
	}
}

func TestRTC_MeetingNotes_3Tier_And_PublishWithRealWorkItems(t *testing.T) {
	ctx := context.Background()
	st := newTestSQLiteStore(t)
	nowMs := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC).UnixMilli()
	gate, _, chID := setupActivatedSelfhost(t, st, nowMs)

	imSvc, err := im.NewService(im.ServiceConfig{
		Store:   st,
		Gate:    gate,
		DataDir: t.TempDir(),
		Clock:   func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("new im service: %v", err)
	}
	workSvc, err := work.NewService(work.ServiceConfig{
		Store: st,
		Gate:  gate,
		IM:    imSvc,
		Clock: func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("new work service: %v", err)
	}

	conv, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID:        protocol.NewID(protocol.IdPrefixConversation),
		ChannelID: chID,
		Kind:      protocol.ConversationKindGroup,
		Title:     "Release War Room",
		CreatedBy: "usr_alice",
		CreatedAt: nowMs,
		UpdatedAt: nowMs,
	}, nil)
	if err != nil {
		t.Fatalf("create conv: %v", err)
	}

	ob := &fakeOfficeBridge{
		online: false,
		model:  "office:NotesBot",
		result: GeneratedNotesPayload{
			Title:     "Office Companion Notes",
			Summary:   "Generated via TinadecOffice companion bridge.",
			Decisions: []string{"Ship release candidate today"},
			ActionItems: []NoteActionItem{
				{Title: "Verify Windows binary build", AssigneeName: "Bob", DueHint: "today"},
			},
		},
	}

	var llmStatus atomic.Int32
	llmStatus.Store(http.StatusOK)
	var llmAuthSeen string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		llmAuthSeen = r.Header.Get("Authorization")
		_, _ = io.ReadAll(r.Body)
		if stCode := int(llmStatus.Load()); stCode != http.StatusOK {
			http.Error(w, "upstream overloaded", stCode)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "gpt-4o-mini-mock",
			"choices": []map[string]any{
				{
					"message": map[string]any{
						"content": "```json\n" + `{
							"title": "Release War Room — AI Summary",
							"summary": "The team finalized the LiveKit rollout plan and assigned follow-up work.",
							"decisions": ["Adopt pluggable RTCProvider with Builtin Pion default and LiveKit enterprise option."],
							"action_items": [
								{"title": "Prepare LiveKit helm chart", "assignee_name": "Bob", "due_hint": "Friday"},
								{"title": "Publish release changelog", "assignee_name": "Alice", "due_hint": "tomorrow"}
							]
						}` + "\n```",
					},
				},
			},
		})
	}))
	defer llmSrv.Close()

	notesSvc, err := NewNotesService(ctx, NotesConfig{
		Store:                 st,
		LicenseGate:           gate,
		IMPublisher:           realIMPublisherAdapter{imSvc: imSvc},
		WorkCreator:           workSvc,
		OfficeBridge:          ob,
		Clock:                 func() int64 { return nowMs },
		AllowLoopbackForTests: true,
	})
	if err != nil {
		t.Fatalf("new notes service: %v", err)
	}
	defer notesSvc.Close()

	detail, _, err := notesSvc.CreateOrGetActiveMeeting(ctx, chID, "usr_alice", "rm_war_1", CreateMeetingRequest{
		ConversationID: conv.ID,
		Title:          "Release War Room",
	})
	if err != nil {
		t.Fatalf("CreateOrGetActiveMeeting: %v", err)
	}
	mtgID := detail.Meeting.ID

	// 1. Zero-Key Offline Extractor on EMPTY transcript (must never fail or blank-screen!)
	emptyGen, err := notesSvc.GenerateMeetingNotes(ctx, chID, "usr_alice", mtgID, GenerateNotesRequest{})
	if err != nil {
		t.Fatalf("offline generate on empty transcript failed: %v", err)
	}
	if emptyGen.Note.GeneratorTier != "offline_extractor" || strings.TrimSpace(emptyGen.Note.Summary) == "" {
		t.Fatalf("unexpected empty offline note: %+v", emptyGen.Note)
	}

	// Add bilingual transcript segments
	_, _ = notesSvc.AddTranscriptSegment(ctx, chID, "usr_alice", mtgID, AddTranscriptRequest{
		Source:  TranscriptSourceManual,
		Text:    "We decided to enable LiveKit as a pluggable heavy RTC provider.",
		StartMs: 1000,
		EndMs:   4000,
	})
	_, _ = notesSvc.AddTranscriptSegment(ctx, chID, "usr_bob", mtgID, AddTranscriptRequest{
		Source:  TranscriptSourceBrowserSTT,
		Text:    "TODO: Bob will prepare the coturn and LiveKit deployment guide by Friday.",
		StartMs: 5000,
		EndMs:   9000,
	})
	_, _ = notesSvc.AddTranscriptSegment(ctx, chID, "usr_alice", mtgID, AddTranscriptRequest{
		Source:  TranscriptSourceManual,
		Text:    "确认采用零依赖纯标准库签发 HS256 JWT，待办：Alice 明天前整理发布说明。",
		StartMs: 10000,
		EndMs:   15000,
	})

	// 2. Priority 3 (Zero-Key Offline Structured Extractor) with real transcript
	offGen, err := notesSvc.GenerateMeetingNotes(ctx, chID, "usr_alice", mtgID, GenerateNotesRequest{})
	if err != nil {
		t.Fatalf("offline generate: %v", err)
	}
	if offGen.Note.GeneratorTier != "offline_extractor" {
		t.Fatalf("expected offline_extractor, got %q", offGen.Note.GeneratorTier)
	}
	if len(offGen.Note.Decisions) < 2 {
		t.Fatalf("expected >=2 extracted decisions (EN+ZH), got %+v", offGen.Note.Decisions)
	}
	if len(offGen.Note.ActionItems) < 2 {
		t.Fatalf("expected >=2 extracted action items, got %+v", offGen.Note.ActionItems)
	}
	if offGen.Note.ActionItems[0].AssigneeUserID != "usr_bob" {
		t.Fatalf("expected Bob matched to usr_bob, got %+v", offGen.Note.ActionItems[0])
	}
	if len(offGen.Note.Participants) != 2 || len(offGen.Note.TimelineRefs) == 0 {
		t.Fatalf("expected participant stats & timeline refs: %+v", offGen.Note)
	}

	// 3. Priority 2 (Office Companion Bridge) when companion comes online
	ob.online = true
	obGen, err := notesSvc.GenerateMeetingNotes(ctx, chID, "usr_alice", mtgID, GenerateNotesRequest{})
	if err != nil {
		t.Fatalf("office_bridge generate: %v", err)
	}
	if obGen.Note.GeneratorTier != "office_bridge" || obGen.Note.GeneratorModel != "office:NotesBot" || ob.called.Load() != 1 {
		t.Fatalf("expected office_bridge tier, got %+v calls=%d", obGen.Note, ob.called.Load())
	}

	// 4. Priority 1 (External OpenAI-compatible LLM) takes precedence when configured
	llmURL := llmSrv.URL + "/v1"
	llmKey := "sk-live-mock-key"
	_, err = notesSvc.UpdateAdminConfig(ctx, AdminRTCUpdateRequest{
		AINotes: &AdminAINotesPatch{
			LLMBaseURL: &llmURL,
			LLMAPIKey:  &llmKey,
		},
	})
	if err != nil {
		t.Fatalf("UpdateAdminConfig LLM: %v", err)
	}

	llmGen, err := notesSvc.GenerateMeetingNotes(ctx, chID, "usr_alice", mtgID, GenerateNotesRequest{})
	if err != nil {
		t.Fatalf("llm generate: %v", err)
	}
	if llmAuthSeen != "Bearer sk-live-mock-key" {
		t.Fatalf("expected Bearer auth header to LLM, got %q", llmAuthSeen)
	}
	if llmGen.Note.GeneratorTier != "llm" || llmGen.Note.GeneratorModel != "gpt-4o-mini-mock" {
		t.Fatalf("expected llm tier, got %+v", llmGen.Note)
	}
	if len(llmGen.Note.ActionItems) != 2 || llmGen.Note.ActionItems[0].AssigneeUserID != "usr_bob" || llmGen.Note.ActionItems[1].AssigneeUserID != "usr_alice" {
		t.Fatalf("expected enriched assignees on LLM action items: %+v", llmGen.Note.ActionItems)
	}

	// 5. Graceful fallback when LLM returns HTTP 500 and Office Bridge is offline
	llmStatus.Store(http.StatusInternalServerError)
	ob.online = false
	fbGen, err := notesSvc.GenerateMeetingNotes(ctx, chID, "usr_alice", mtgID, GenerateNotesRequest{PreferTier: "auto"})
	if err != nil {
		t.Fatalf("expected graceful fallback on LLM 500, got error: %v", err)
	}
	if fbGen.Note.GeneratorTier != "offline_extractor" || !strings.Contains(fbGen.FallbackReason, "llm fallback") {
		t.Fatalf("expected offline_extractor fallback with reason, got tier=%q reason=%q", fbGen.Note.GeneratorTier, fbGen.FallbackReason)
	}

	// 6. Publish LLM note to conversation + create REAL Denv WorkItems!
	pubResp, err := notesSvc.PublishMeetingNotes(ctx, chID, "usr_alice", mtgID, PublishNotesRequest{
		NoteID:          llmGen.Note.ID,
		CreateWorkItems: true,
	})
	if err != nil {
		t.Fatalf("PublishMeetingNotes: %v", err)
	}
	if len(pubResp.WorkItems) != 2 {
		t.Fatalf("expected 2 created WorkItems, got %d", len(pubResp.WorkItems))
	}
	if pubResp.Message.Kind != protocol.MessageKindRTCEvent || pubResp.Message.ConversationID != conv.ID {
		t.Fatalf("unexpected published message: %+v", pubResp.Message)
	}
	if string(pubResp.Message.PayloadJSON["card_type"]) != `"ai_meeting_notes"` {
		t.Fatalf("expected card_type=ai_meeting_notes in message payload, got %s", string(pubResp.Message.PayloadJSON["card_type"]))
	}
	if pubResp.Note.PublishedMessageID == nil || *pubResp.Note.PublishedMessageID != pubResp.Message.ID {
		t.Fatalf("expected published_message_id persisted on note: %+v", pubResp.Note)
	}
	if len(pubResp.Note.CreatedWorkItemIDs) != 2 {
		t.Fatalf("expected 2 linked work_item IDs on note, got %+v", pubResp.Note.CreatedWorkItemIDs)
	}

	// Verify WorkItems genuinely exist in store with real assignees and labels
	for i, wi := range pubResp.WorkItems {
		fetched, gErr := st.GetWorkItem(ctx, chID, wi.ID)
		if gErr != nil {
			t.Fatalf("GetWorkItem(%s) failed: %v", wi.ID, gErr)
		}
		if fetched.Title != llmGen.Note.ActionItems[i].Title {
			t.Fatalf("work item %d title mismatch: got %q want %q", i, fetched.Title, llmGen.Note.ActionItems[i].Title)
		}
		if fetched.AssigneeID == nil || *fetched.AssigneeID != llmGen.Note.ActionItems[i].AssigneeUserID {
			t.Fatalf("work item %d assignee mismatch: %+v", i, fetched.AssigneeID)
		}
	}

	// Re-publishing with create_work_items:true MUST be idempotent (zero duplicate WorkItems!)
	pubAgain, err := notesSvc.PublishMeetingNotes(ctx, chID, "usr_alice", mtgID, PublishNotesRequest{
		NoteID:          llmGen.Note.ID,
		CreateWorkItems: true,
	})
	if err != nil {
		t.Fatalf("re-publish failed: %v", err)
	}
	if len(pubAgain.WorkItems) != 0 {
		t.Fatalf("expected 0 duplicate WorkItems on re-publish, got %d", len(pubAgain.WorkItems))
	}
}

func TestRTC_NotesStore_IdempotentMigrations_And_PGPlaceholders(t *testing.T) {
	ctx := context.Background()
	st := newTestSQLiteStore(t)
	ns, err := NewNotesStoreFromDB(ctx, st.DB())
	if err != nil {
		t.Fatalf("NewNotesStoreFromDB: %v", err)
	}
	// Idempotent re-run
	if err := ns.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate failed: %v", err)
	}

	pgStore := &NotesStore{isPostgres: true}
	got := pgStore.q("SELECT * FROM rtc_meetings WHERE channel_id = ? AND room_id = ? LIMIT ?")
	want := "SELECT * FROM rtc_meetings WHERE channel_id = $1 AND room_id = $2 LIMIT $3"
	if got != want {
		t.Fatalf("pg placeholder rewrite mismatch: got %q want %q", got, want)
	}
}

func TestRTC_DiscoverableCallRoom_Lifecycle_CallCard_Notes_Disconnect_And_ACL(t *testing.T) {
	ctx := context.Background()
	st := newTestSQLiteStore(t)
	var nowMs atomic.Int64
	startMs := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC).UnixMilli()
	nowMs.Store(startMs)
	clock := func() int64 { return nowMs.Load() }

	gate, _, chID := setupActivatedSelfhost(t, st, startMs)
	addGuestToChannel(t, st, chID, "usr_guest", "guest", startMs)

	imSvc, err := im.NewService(im.ServiceConfig{
		Store:   st,
		Gate:    gate,
		DataDir: t.TempDir(),
		Clock:   clock,
	})
	if err != nil {
		t.Fatalf("new im service: %v", err)
	}
	imBC := &fakeIMEventBroadcaster{}
	imSvc.SetBroadcaster(imBC)

	workSvc, err := work.NewService(work.ServiceConfig{
		Store: st,
		Gate:  gate,
		IM:    imSvc,
		Clock: clock,
	})
	if err != nil {
		t.Fatalf("new work service: %v", err)
	}

	conv, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID:        protocol.NewID(protocol.IdPrefixConversation),
		ChannelID: chID,
		Kind:      protocol.ConversationKindGroup,
		Title:     "Design Review",
		CreatedBy: "usr_alice",
		CreatedAt: startMs,
		UpdatedAt: startMs,
	}, nil)
	if err != nil {
		t.Fatalf("create conv: %v", err)
	}

	sigBC := &fakeSignalBroadcaster{}
	imAdapter := realIMPublisherAdapter{imSvc: imSvc}
	notesSvc, err := NewNotesService(ctx, NotesConfig{
		Store:             st,
		LicenseGate:       gate,
		IMPublisher:       imAdapter,
		CallCardPub:       imAdapter,
		IMBroadcaster:     imBC,
		WorkCreator:       workSvc,
		SignalBroadcaster: sigBC,
		Clock:             clock,
	})
	if err != nil {
		t.Fatalf("new notes service: %v", err)
	}
	defer notesSvc.Close()

	rtcSvc, err := NewService(Config{
		Store:              st,
		LicenseGate:        gate,
		DisableDefaultSTUN: true,
		Clock:              clock,
	})
	if err != nil {
		t.Fatalf("new rtc service: %v", err)
	}
	defer rtcSvc.Close()

	// 1. Before any call: active-room returns active=false
	beforeResp, err := notesSvc.GetActiveCallRoom(ctx, chID, "usr_bob", conv.ID)
	if err != nil || beforeResp.Active || beforeResp.Room != nil {
		t.Fatalf("expected active=false before call, got %+v err=%v", beforeResp, err)
	}

	// 2. Alice starts a video call via CreateRoomWithOptions -> persists call_card + active meeting + broadcasts rtc.room_state
	createResp, err := rtcSvc.CreateRoomWithOptions(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
		ConversationID: conv.ID,
		MediaKind:      protocol.RtcMediaKindAudioScreen,
	}, "video")
	if err != nil {
		t.Fatalf("CreateRoomWithOptions: %v", err)
	}
	if createResp.Room == nil || createResp.CallMessageID == "" || createResp.MeetingID == "" || createResp.Mode != CallModeVideo {
		t.Fatalf("expected call room + call_message_id + meeting_id + mode=video, got %+v", createResp)
	}
	roomID := createResp.RoomID
	callMsgID := createResp.CallMessageID
	meetingID := createResp.MeetingID

	// Verify active-room discovery for Bob
	activeResp, err := notesSvc.GetActiveCallRoom(ctx, chID, "usr_bob", conv.ID)
	if err != nil || !activeResp.Active || activeResp.Room == nil || activeResp.Room.RoomID != roomID || activeResp.Room.Mode != CallModeVideo || len(activeResp.Room.Participants) != 1 {
		t.Fatalf("unexpected active-room response: %+v err=%v", activeResp, err)
	}

	// Verify persisted call_card message in conversation
	callMsg, err := st.GetMessageByID(ctx, chID, callMsgID)
	if err != nil {
		t.Fatalf("GetMessageByID(call_card): %v", err)
	}
	if callMsg.Kind != protocol.MessageKindCallRecord {
		t.Fatalf("expected MessageKindCallRecord, got %q", callMsg.Kind)
	}
	var card CallCardPayload
	if err := json.Unmarshal(callMsg.PayloadJSON["call_card"], &card); err != nil {
		t.Fatalf("decode call_card payload: %v", err)
	}
	if card.RoomID != roomID || card.MeetingID != meetingID || card.Mode != CallModeVideo || card.Status != "active" || card.InitiatorID != "usr_alice" || len(card.Participants) != 1 {
		t.Fatalf("unexpected initial call_card: %+v", card)
	}

	// 3. Zero-visibility guest MUST be rejected on active-room, join, and leave
	if _, err := notesSvc.GetActiveCallRoom(ctx, chID, "usr_guest", conv.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest GetActiveCallRoom expected ErrForbidden, got %v", err)
	}
	if _, err := notesSvc.JoinCallRoom(ctx, chID, "usr_guest", roomID, JoinCallRoomRequest{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest JoinCallRoom expected ErrForbidden, got %v", err)
	}
	if _, err := notesSvc.LeaveCallRoom(ctx, chID, "usr_guest", roomID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest LeaveCallRoom expected ErrForbidden, got %v", err)
	}

	// 3b. Cross-conversation roomID mismatch MUST be rejected with 403 Forbidden (even if caller can read otherConv!)
	otherConv, err := st.CreateConversation(ctx, store.ConversationRecord{
		ID:        protocol.NewID(protocol.IdPrefixConversation),
		ChannelID: chID,
		Kind:      protocol.ConversationKindGroup,
		Title:     "Other Public Room",
		CreatedBy: "usr_alice",
		CreatedAt: startMs,
		UpdatedAt: startMs,
	}, nil)
	if err != nil {
		t.Fatalf("create otherConv: %v", err)
	}
	// Grant guest visibility ONLY to otherConv (NOT conv)
	if _, err := st.ReplaceGuestVisibility(ctx, chID, "usr_guest", []string{otherConv.ID}, nil, nil, "usr_alice", startMs); err != nil {
		t.Fatalf("grant guest otherConv: %v", err)
	}
	if _, err := notesSvc.EnsureCallRoomStarted(ctx, chID, "usr_guest", roomID, otherConv.ID, CallModeAudio); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-conversation EnsureCallRoomStarted expected ErrForbidden, got %v", err)
	}
	if _, err := notesSvc.JoinCallRoom(ctx, chID, "usr_bob", roomID, JoinCallRoomRequest{ConversationID: otherConv.ID}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-conversation JoinCallRoom expected ErrForbidden, got %v", err)
	}
	if _, err := notesSvc.IssueRoomToken(ctx, chID, "usr_guest", roomID, otherConv.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-conversation IssueRoomToken expected ErrForbidden, got %v", err)
	}

	// 4. Bob joins the active call -> participants become 2, call_card updated, rtc.room_state + message.updated broadcast
	nowMs.Store(startMs + 15_000)
	joinResp, err := notesSvc.JoinCallRoom(ctx, chID, "usr_bob", roomID, JoinCallRoomRequest{})
	if err != nil {
		t.Fatalf("Bob JoinCallRoom: %v", err)
	}
	if len(joinResp.Room.Participants) != 2 || joinResp.Room.Status != "active" {
		t.Fatalf("expected 2 active participants after Bob joins, got %+v", joinResp.Room)
	}

	callMsg, _ = st.GetMessageByID(ctx, chID, callMsgID)
	_ = json.Unmarshal(callMsg.PayloadJSON["call_card"], &card)
	if len(card.Participants) != 2 {
		t.Fatalf("expected persisted call_card updated to 2 participants, got %+v", card)
	}

	// 5. Generate AI meeting notes -> note_id attached to call room & call_card!
	_, _ = notesSvc.AddTranscriptSegment(ctx, chID, "usr_alice", meetingID, AddTranscriptRequest{
		Source: TranscriptSourceManual,
		Text:   "We agreed to polish the call card UI today.",
	})
	genResp, err := notesSvc.GenerateMeetingNotes(ctx, chID, "usr_alice", meetingID, GenerateNotesRequest{})
	if err != nil {
		t.Fatalf("GenerateMeetingNotes: %v", err)
	}
	noteID := genResp.Note.ID

	callMsg, _ = st.GetMessageByID(ctx, chID, callMsgID)
	_ = json.Unmarshal(callMsg.PayloadJSON["call_card"], &card)
	if card.NoteID != noteID {
		t.Fatalf("expected call_card.note_id=%s, got %q", noteID, card.NoteID)
	}

	// 6. Alice leaves via REST -> Bob still in call (active, 1 participant)
	nowMs.Store(startMs + 60_000)
	aliceLeave, err := notesSvc.LeaveCallRoom(ctx, chID, "usr_alice", roomID)
	if err != nil || aliceLeave.Ended || aliceLeave.Room.Status != "active" || len(aliceLeave.Room.Participants) != 1 {
		t.Fatalf("unexpected Alice leave result: %+v err=%v", aliceLeave, err)
	}

	// 7. Bob disconnects (last participant leaves after 95 seconds) -> call ends with duration_sec=95 & note_id!
	nowMs.Store(startMs + 95_000)
	notesSvc.OnUserDisconnected(ctx, chID, "usr_bob")

	afterResp, err := notesSvc.GetActiveCallRoom(ctx, chID, "usr_alice", conv.ID)
	if err != nil || afterResp.Active {
		t.Fatalf("expected active=false after last participant disconnected, got %+v err=%v", afterResp, err)
	}

	callMsg, _ = st.GetMessageByID(ctx, chID, callMsgID)
	card = CallCardPayload{}
	_ = json.Unmarshal(callMsg.PayloadJSON["call_card"], &card)
	if card.Status != "ended" || card.DurationSec == nil || *card.DurationSec != 95 || card.NoteID != noteID || len(card.Participants) != 0 {
		t.Fatalf("expected ended call_card with duration_sec=95 and note_id=%s, got %+v", noteID, card)
	}

	// Verify rtc.room_state broadcasts include both active & ended states, and message.updated events fired!
	sigEvents := sigBC.snapshot()
	var sawActiveState, sawEndedState bool
	for _, ev := range sigEvents {
		if ev.Op == "rtc.room_state" {
			if stDto, ok := ev.Payload.(CallRoomStateDto); ok {
				if stDto.Status == "active" && len(stDto.Participants) == 2 {
					sawActiveState = true
				}
				if stDto.Status == "ended" && stDto.DurationSec != nil && *stDto.DurationSec == 95 && stDto.NoteID == noteID {
					sawEndedState = true
				}
			}
		}
	}
	if !sawActiveState || !sawEndedState {
		t.Fatalf("missing expected rtc.room_state broadcasts: active=%v ended=%v (total=%d)", sawActiveState, sawEndedState, len(sigEvents))
	}

	imEvents := imBC.snapshot()
	updatedCount := 0
	for _, ev := range imEvents {
		if ev.EventKind == protocol.ImEventKindMessageUpdated && ev.Message != nil && ev.Message.ID == callMsgID {
			updatedCount++
		}
	}
	if updatedCount < 3 {
		t.Fatalf("expected >=3 message.updated broadcasts for call_card lifecycle, got %d", updatedCount)
	}

	// 8. Joining or re-starting an ended call with the same roomID returns 409 conflict (never overwrites ended record!)
	if _, err := notesSvc.JoinCallRoom(ctx, chID, "usr_alice", roomID, JoinCallRoomRequest{}); err == nil || HTTPStatusOf(err) != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when joining ended room, got %v", err)
	}
	if _, err := notesSvc.EnsureCallRoomStarted(ctx, chID, "usr_alice", roomID, conv.ID, CallModeAudio); err == nil || HTTPStatusOf(err) != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when restarting ended roomID, got %v", err)
	}

	// 9. Starting a fresh call in the same conversation after end creates a brand-new room & call_card!
	nowMs.Store(startMs + 120_000)
	secondCall, err := rtcSvc.CreateRoomWithOptions(ctx, chID, "usr_alice", protocol.CreateRtcRoomRequest{
		ConversationID: conv.ID,
		MediaKind:      protocol.RtcMediaKindAudio,
	}, "audio")
	if err != nil {
		t.Fatalf("second CreateRoomWithOptions failed: %v", err)
	}
	if secondCall.RoomID == roomID || secondCall.CallMessageID == callMsgID {
		t.Fatalf("expected new room_id and new call_message_id after prior call ended: old=(%s,%s) new=(%s,%s)", roomID, callMsgID, secondCall.RoomID, secondCall.CallMessageID)
	}
}
