package connectors

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

func TestPhase2LarkPbbp2CodecAndRoundTrip(t *testing.T) {
	orig := larkPbbp2Frame{
		SeqID:           42,
		LogID:           999,
		Service:         7,
		Method:          1,
		Headers:         []larkPbbp2Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: "m-1"}},
		PayloadEncoding: "json",
		PayloadType:     "im.message.receive_v1",
		Payload:         []byte(`{"hello":"world"}`),
		LogIDNew:        "log-new-1",
	}
	encoded := encodeLarkPbbp2Frame(orig)
	decoded, err := decodeLarkPbbp2Frame(encoded)
	if err != nil {
		t.Fatalf("decode pbbp2: %v", err)
	}
	if decoded.SeqID != 42 || decoded.Service != 7 || decoded.Method != 1 || decoded.header("type") != "event" || string(decoded.Payload) != `{"hello":"world"}` {
		t.Fatalf("unexpected decoded frame: %+v", decoded)
	}
}

func TestPhase2DiscordAndDingTalkAndTelegramActions(t *testing.T) {
	// Discord Ed25519 interaction button parsing & verification
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen ed25519: %v", err)
	}
	body := []byte(`{"id":"i-1","type":3,"channel_id":"c-1","user":{"id":"u-1","username":"alice"},"data":{"custom_id":"tinadec:approval_approve:diff_approval:apr-9:sp-1:"}}`)
	ts := "1700000000"
	sig := ed25519.Sign(priv, append([]byte(ts), body...))
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("X-Signature-Timestamp", ts)
	req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(sig))

	drv := newDiscordDriver()
	res, err := drv.HandleInboundEvent(context.Background(), DriverContext{
		Binding:     protocol.ConnectorBindingDto{ExternalChannelID: "c-1"},
		Credentials: map[string]string{"public_key": hex.EncodeToString(pub)},
	}, req, body)
	if err != nil || res.CardAction == nil {
		t.Fatalf("discord card action parse failed: res=%+v err=%v", res, err)
	}
	if res.CardAction.ActionKind != CardActionApprovalApprove || res.CardAction.ApprovalID != "apr-9" || res.CardAction.ApprovalKind != "diff_approval" {
		t.Fatalf("unexpected discord card action: %+v", res.CardAction)
	}

	// DingTalk callback parsing
	dtRes, err := parseDingTalkPayload([]byte(`{"userId":"dt-1","openConversationId":"oc-1","content":"{\"cardPrivateData\":{\"params\":{\"action_kind\":\"approval_reject\",\"approval_id\":\"apr-2\",\"approval_kind\":\"interaction_gate\",\"space_id\":\"sp-1\"}}}"}`), "/v1.0/card/instances/callback", "oc-1")
	if err != nil || dtRes.CardAction == nil || dtRes.CardAction.ActionKind != CardActionApprovalReject || dtRes.CardAction.ApprovalID != "apr-2" {
		t.Fatalf("unexpected dingtalk card action: %+v err=%v", dtRes, err)
	}

	// Telegram callback query parsing
	tgCard, ok := parseTelegramCallbackQuery(&telegramCallbackQuery{
		ID:   "cq-1",
		Data: "tinadec:approval_approve:diff_approval:apr-7:sp-1",
	}, "12345")
	if !ok || tgCard.ActionKind != CardActionApprovalApprove || tgCard.ApprovalID != "apr-7" {
		t.Fatalf("unexpected telegram callback action: ok=%v card=%+v", ok, tgCard)
	}
}

func TestPhase3MultiTenantAppsAndISVPlaceholders(t *testing.T) {
	env := setupConnTestEnv(t)
	svc, err := NewService(env.ctx, Config{
		Store:         env.store,
		Gate:          env.gate,
		IM:            env.imSvc,
		PublicBaseURL: "https://denv.lincube.top",
		Clock:         func() int64 { return env.nowMs.Load() },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.EnsureAppSchema(env.ctx); err != nil {
		t.Fatalf("EnsureAppSchema: %v", err)
	}

	catalog := svc.ListAppCatalog()
	if len(catalog) != 6 {
		t.Fatalf("expected 6 catalog entries (3 official + 3 ISV placeholders), got %d", len(catalog))
	}
	foundISV := 0
	for _, item := range catalog {
		if item.InstallMode == AppInstallModeISVStore {
			foundISV++
			if item.Status != AppStatusPendingQualification || item.FallbackMode != AppInstallModeSelfBuiltWS {
				t.Fatalf("expected ISV placeholder pending_qualification + self_built_ws fallback, got %+v", item)
			}
		}
	}
	if foundISV != 3 {
		t.Fatalf("expected 3 ISV placeholders, got %d", foundISV)
	}

	// ISV placeholder returns explicit ErrAppPendingQualification
	if _, err := svc.BeginAppInstall(env.ctx, "lark_isv", env.channelID, env.channelID, env.convID, env.ownerID, "https://denv.lincube.top"); err != ErrAppPendingQualification {
		t.Fatalf("expected ErrAppPendingQualification, got %v", err)
	}

	// Telegram Official App install + bind token consume
	initRes, err := svc.BeginAppInstall(env.ctx, "telegram", env.channelID, env.channelID, env.convID, env.ownerID, "https://denv.lincube.top")
	if err != nil || initRes.BindToken == "" || !strings.Contains(initRes.AuthorizeURL, initRes.BindToken) {
		t.Fatalf("unexpected telegram BeginInstall: %+v err=%v", initRes, err)
	}
	inst, err := svc.HandleAppCallback(env.ctx, "telegram", url.Values{
		"state":   {initRes.BindToken},
		"chat_id": {"-100123456"},
	})
	if err != nil || inst.ExternalTenantID != "-100123456" {
		t.Fatalf("unexpected telegram callback: %+v err=%v", inst, err)
	}
	// Replay of single-use bind token must fail
	if _, err := svc.HandleAppCallback(env.ctx, "telegram", url.Values{"state": {initRes.BindToken}, "chat_id": {"-100123456"}}); err == nil {
		t.Fatalf("expected bind token replay error")
	}

	// Channel subscription persistence
	sub, err := svc.UpsertChannelSubscription(env.ctx, ChannelSubscriptionDto{
		InstallationID:        inst.ID,
		ChannelID:             env.channelID,
		ConversationID:        env.convID,
		ExternalChannelID:     "-100123456",
		Events:                []string{"work_item", "approval", "companion_reply"},
		AllowCompanionMention: true,
		DeepLinkEnabled:       true,
	})
	if err != nil || sub.ID == "" {
		t.Fatalf("UpsertChannelSubscription: %+v err=%v", sub, err)
	}
	subs, err := svc.ListChannelSubscriptions(env.ctx, env.channelID)
	if err != nil || len(subs) != 1 {
		t.Fatalf("expected 1 subscription, got %d err=%v", len(subs), err)
	}

	// Verify Slack outbound includes Block Kit deep link button
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"ts":"123.456"}`))
	}))
	defer srv.Close()
	sl := newSlackDriver()
	_, err = sl.SendToExternal(env.ctx, DriverContext{
		Binding:     protocol.ConnectorBindingDto{ExternalChannelID: "C123"},
		Credentials: map[string]string{"bot_token": "xoxb-test", "api_base_url": srv.URL},
		HTTPClient:  &http.Client{Timeout: 5 * time.Second},
	}, OutboundMessage{
		MessageID:  "m-1",
		Kind:       protocol.MessageKindWorkCard,
		SenderName: "TinadecDenv",
		Title:      "Approval Needed",
		BodyText:   "Edit config.yaml",
		DeepLink:   "https://denv.lincube.top/s/sp/c/cv?focus=apr1",
		Actions:    []OutboundAction{{Label: "Approve", Style: "primary", ActionKind: CardActionApprovalApprove, ApprovalID: "apr1", ApprovalKind: "diff_approval", SpaceID: "sp"}},
	})
	if err != nil || gotBody["blocks"] == nil {
		t.Fatalf("expected slack Block Kit output, err=%v body=%+v", err, gotBody)
	}
}
