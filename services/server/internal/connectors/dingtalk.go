package connectors

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/protocol"
)

type dingtalkDriver struct {
	mu          sync.Mutex
	cachedToken string
	tokenExpAt  int64

	wsMu     sync.Mutex
	wsCancel context.CancelFunc
	wsWg     sync.WaitGroup
}

func newDingTalkDriver() ConnectorDriver {
	return &dingtalkDriver{}
}

func (d *dingtalkDriver) Platform() protocol.ConnectorPlatform {
	return protocol.ConnectorPlatformDingtalk
}

func (d *dingtalkDriver) ValidateCredentials(creds map[string]string) error {
	hasApp := strings.TrimSpace(creds["client_id"]) != "" && strings.TrimSpace(creds["client_secret"]) != ""
	hasLegacyApp := strings.TrimSpace(creds["app_key"]) != "" && strings.TrimSpace(creds["app_secret"]) != ""
	hasWebhook := strings.TrimSpace(creds["webhook_url"]) != ""
	if !hasApp && !hasLegacyApp && !hasWebhook {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "client_id+client_secret (or webhook_url) required for DingTalk", nil)
	}
	return nil
}

func dingtalkClientCreds(creds map[string]string) (string, string) {
	return firstNonEmpty(creds["client_id"], creds["app_key"]), firstNonEmpty(creds["client_secret"], creds["app_secret"])
}

func (d *dingtalkDriver) apiBase(dctx DriverContext) string {
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base != "" {
		return base
	}
	if strings.TrimSpace(dctx.Config.DingTalkAPIBaseURL) != "" {
		return strings.TrimRight(dctx.Config.DingTalkAPIBaseURL, "/")
	}
	return "https://api.dingtalk.com"
}

// Start opens a DingTalk Stream mode outbound WebSocket connection when stream_mode=true or ws_url is provided.
func (d *dingtalkDriver) Start(ctx context.Context, dctx DriverContext) error {
	wsURL := strings.TrimSpace(dctx.Credentials["ws_url"])
	clientID, clientSecret := dingtalkClientCreds(dctx.Credentials)
	if wsURL == "" && !(strings.EqualFold(strings.TrimSpace(dctx.Credentials["stream_mode"]), "true") && clientID != "" && clientSecret != "") {
		return nil
	}
	if wsURL == "" {
		openURL := d.apiBase(dctx) + "/v1.0/gateway/connections/open"
		body, _ := json.Marshal(map[string]any{
			"clientId":     clientID,
			"clientSecret": clientSecret,
			"subscriptions": []map[string]string{
				{"type": "CALLBACK", "topic": "/v1.0/im/bot/messages/get"},
				{"type": "CALLBACK", "topic": "/v1.0/card/instances/callback"},
			},
			"ua": "tinadec-denv/1.0",
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, openURL, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := dctx.HTTPClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		var openResp struct {
			Endpoint string `json:"endpoint"`
			Ticket   string `json:"ticket"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&openResp); err != nil || openResp.Endpoint == "" {
			return newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, "DingTalk stream gateway open failed", err)
		}
		wsURL = openResp.Endpoint
		if openResp.Ticket != "" {
			sep := "?"
			if strings.Contains(wsURL, "?") {
				sep = "&"
			}
			wsURL += sep + "ticket=" + openResp.Ticket
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	d.wsMu.Lock()
	d.wsCancel = cancel
	d.wsMu.Unlock()

	conn, _, err := websocket.Dial(runCtx, wsURL, nil)
	if err != nil {
		cancel()
		return err
	}

	d.wsWg.Add(1)
	go func() {
		defer d.wsWg.Done()
		defer conn.Close(websocket.StatusNormalClosure, "shutdown")
		for {
			_, data, err := conn.Read(runCtx)
			if err != nil {
				return
			}
			var frame struct {
				SpecVersion string            `json:"specVersion"`
				Type        string            `json:"type"`
				Headers     map[string]string `json:"headers"`
				Data        string            `json:"data"`
			}
			if json.Unmarshal(data, &frame) != nil {
				continue
			}
			msgID := frame.Headers["messageId"]
			if frame.Type == "SYSTEM" && frame.Headers["topic"] == "ping" {
				pong, _ := json.Marshal(map[string]any{
					"code":    200,
					"headers": map[string]string{"contentType": "application/json", "messageId": msgID},
					"message": "OK",
					"data":    frame.Data,
				})
				_ = conn.Write(runCtx, websocket.MessageText, pong)
				continue
			}
			if frame.Type == "CALLBACK" {
				res, pErr := parseDingTalkPayload([]byte(frame.Data), frame.Headers["topic"], dctx.Binding.ExternalChannelID)
				if pErr == nil {
					for _, evt := range res.Events {
						if dctx.OnInbound != nil {
							_ = dctx.OnInbound(runCtx, dctx.Binding.ID, evt)
						}
					}
					if res.CardAction != nil && dctx.OnCard != nil {
						_ = dctx.OnCard(runCtx, dctx.Binding.ID, *res.CardAction)
					}
				}
				ackData, _ := json.Marshal(map[string]any{"response": map[string]any{"ok": pErr == nil}})
				ack, _ := json.Marshal(map[string]any{
					"code":    200,
					"headers": map[string]string{"contentType": "application/json", "messageId": msgID},
					"message": "OK",
					"data":    string(ackData),
				})
				_ = conn.Write(runCtx, websocket.MessageText, ack)
			}
		}
	}()
	return nil
}

func (d *dingtalkDriver) Stop(context.Context) error {
	d.wsMu.Lock()
	cancel := d.wsCancel
	d.wsCancel = nil
	d.wsMu.Unlock()
	if cancel != nil {
		cancel()
	}
	d.wsWg.Wait()
	return nil
}

func (d *dingtalkDriver) HandleInboundEvent(_ context.Context, dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	secret := firstNonEmpty(dctx.Credentials["webhook_secret"], dctx.Credentials["app_secret"], dctx.Credentials["client_secret"])
	if secret == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	ts := strings.TrimSpace(r.Header.Get("timestamp"))
	sig := strings.TrimSpace(r.Header.Get("sign"))
	if ts == "" || sig == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ts + "\n" + secret))
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(expected)) {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	return parseDingTalkPayload(rawBody, "", dctx.Binding.ExternalChannelID)
}

func parseDingTalkPayload(raw []byte, topic, defaultChannel string) (InboundResult, error) {
	if topic == "/v1.0/card/instances/callback" {
		var cardCB struct {
			UserID            string `json:"userId"`
			OutTrackID        string `json:"outTrackId"`
			ConversationID    string `json:"openConversationId"`
			Content           string `json:"content"`
			ActionValue       map[string]string
		}
		if err := json.Unmarshal(raw, &cardCB); err != nil {
			return InboundResult{}, err
		}
		var inner struct {
			CardPrivateData struct {
				Params map[string]string `json:"params"`
			} `json:"cardPrivateData"`
		}
		_ = json.Unmarshal([]byte(cardCB.Content), &inner)
		p := inner.CardPrivateData.Params
		if p != nil && (p["approval_id"] != "" || p["work_item_id"] != "") {
			actionKind := CardActionKind(firstNonEmpty(p["action_kind"], string(CardActionWorkItemStatus)))
			return InboundResult{
				CardAction: &CardActionEvent{
					ActionKind:        actionKind,
					ExternalChannelID: firstNonEmpty(cardCB.ConversationID, defaultChannel),
					ExternalUserID:    cardCB.UserID,
					WorkItemID:        p["work_item_id"],
					Status:            protocol.WorkItemStatus(p["status"]),
					ApprovalID:        p["approval_id"],
					ApprovalKind:      p["approval_kind"],
					SpaceID:           p["space_id"],
					DispatchID:        p["dispatch_id"],
				},
			}, nil
		}
		return InboundResult{Ignored: true, Reason: "empty_dingtalk_card_callback"}, nil
	}

	var msg struct {
		MsgID          string `json:"msgId"`
		ConversationID string `json:"conversationId"`
		SenderStaffID  string `json:"senderStaffId"`
		SenderID       string `json:"senderId"`
		SenderNick     string `json:"senderNick"`
		Text           struct {
			Content string `json:"content"`
		} `json:"text"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid DingTalk message payload", err)
	}
	body := strings.TrimSpace(msg.Text.Content)
	if msg.MsgID == "" || body == "" {
		return InboundResult{Ignored: true, Reason: "empty_dingtalk_message"}, nil
	}
	extUID := firstNonEmpty(msg.SenderStaffID, msg.SenderID, "dt_user")
	return InboundResult{
		Events: []InboundEvent{{
			ExternalMsgID:       msg.MsgID,
			ExternalChannelID:   firstNonEmpty(msg.ConversationID, defaultChannel),
			ExternalUserID:      extUID,
			ExternalDisplayName: firstNonEmpty(msg.SenderNick, extUID),
			BodyText:            body,
		}},
	}, nil
}

func (d *dingtalkDriver) getAccessToken(ctx context.Context, dctx DriverContext) (string, error) {
	nowMs := time.Now().UnixMilli()
	if dctx.Clock != nil {
		nowMs = dctx.Clock()
	}
	d.mu.Lock()
	if d.cachedToken != "" && nowMs+30_000 < d.tokenExpAt {
		tok := d.cachedToken
		d.mu.Unlock()
		return tok, nil
	}
	d.mu.Unlock()

	clientID, clientSecret := dingtalkClientCreds(dctx.Credentials)
	b, _ := json.Marshal(map[string]string{
		"appKey":    clientID,
		"appSecret": clientSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.apiBase(dctx)+"/v1.0/oauth2/accessToken", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var res struct {
		AccessToken string `json:"accessToken"`
		ExpireIn    int64  `json:"expireIn"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&res); err != nil || res.AccessToken == "" {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, "DingTalk accessToken failed", err)
	}
	exp := res.ExpireIn
	if exp <= 0 {
		exp = 7200
	}
	d.mu.Lock()
	d.cachedToken = res.AccessToken
	d.tokenExpAt = nowMs + exp*1000
	d.mu.Unlock()
	return res.AccessToken, nil
}

func (d *dingtalkDriver) SendToExternal(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	text := formatOutboundMarkdown(msg)
	if webhook := strings.TrimSpace(dctx.Credentials["webhook_url"]); webhook != "" {
		payload := map[string]any{
			"msgtype": "actionCard",
			"actionCard": map[string]any{
				"title":          firstNonEmpty(msg.Title, msg.SenderName, "TinadecDenv"),
				"text":           text,
				"singleTitle":    "在 Denv 中查看",
				"singleURL":      firstNonEmpty(msg.DeepLink, "https://denv.lincube.top"),
				"btnOrientation": "1",
			},
		}
		if msg.DeepLink == "" && len(msg.Actions) == 0 {
			payload = map[string]any{
				"msgtype": "text",
				"text":    map[string]string{"content": fmt.Sprintf("[%s] %s", msg.SenderName, msg.BodyText)},
			}
		}
		b, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(b))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := dctx.HTTPClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("DingTalk webhook HTTP %d", resp.StatusCode), nil)
		}
		return fmt.Sprintf("dt_%s", msg.MessageID), nil
	}

	token, err := d.getAccessToken(ctx, dctx)
	if err != nil {
		return "", err
	}
	clientID, _ := dingtalkClientCreds(dctx.Credentials)
	msgParam, _ := json.Marshal(map[string]string{
		"title": firstNonEmpty(msg.Title, "TinadecDenv"),
		"text":  text,
	})
	payload := map[string]any{
		"robotCode":          firstNonEmpty(dctx.Credentials["robot_code"], clientID),
		"openConversationId": dctx.Binding.ExternalChannelID,
		"msgKey":             "sampleMarkdown",
		"msgParam":           string(msgParam),
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.apiBase(dctx)+"/v1.0/robot/groupMessages/send", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-acs-dingtalk-access-token", token)
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var res struct {
		ProcessQueryKey string `json:"processQueryKey"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&res); err != nil || resp.StatusCode/100 != 2 {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, "DingTalk groupMessages/send failed", err)
	}
	return firstNonEmpty(res.ProcessQueryKey, fmt.Sprintf("dt_%s", msg.MessageID)), nil
}

func formatOutboundMarkdown(msg OutboundMessage) string {
	var b strings.Builder
	if msg.Title != "" {
		b.WriteString("### ")
		b.WriteString(msg.Title)
		b.WriteString("\n\n")
	}
	if msg.SenderName != "" {
		b.WriteString("**")
		b.WriteString(msg.SenderName)
		b.WriteString("**: ")
	}
	b.WriteString(msg.BodyText)
	if msg.DeepLink != "" {
		b.WriteString("\n\n[在 Denv 中查看](")
		b.WriteString(msg.DeepLink)
		b.WriteString(")")
	}
	return b.String()
}
