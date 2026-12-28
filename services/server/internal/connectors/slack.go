package connectors

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/protocol"
)

type slackDriver struct {
	wsMu     sync.Mutex
	wsCancel context.CancelFunc
	wsWg     sync.WaitGroup
}

func newSlackDriver() ConnectorDriver {
	return &slackDriver{}
}

func (d *slackDriver) Platform() protocol.ConnectorPlatform {
	return protocol.ConnectorPlatformSlack
}

func (d *slackDriver) ValidateCredentials(creds map[string]string) error {
	hasEvents := strings.TrimSpace(creds["signing_secret"]) != ""
	hasSocket := strings.TrimSpace(creds["app_token"]) != "" && strings.TrimSpace(creds["bot_token"]) != ""
	if !hasEvents && !hasSocket {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "signing_secret or app_token+bot_token required for Slack", nil)
	}
	return nil
}

func (d *slackDriver) Start(ctx context.Context, dctx DriverContext) error {
	wsURL := strings.TrimSpace(dctx.Credentials["ws_url"])
	appTok := strings.TrimSpace(dctx.Credentials["app_token"])
	if wsURL == "" && !(strings.EqualFold(strings.TrimSpace(dctx.Credentials["socket_mode"]), "true") && appTok != "") {
		return nil
	}
	if wsURL == "" {
		base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
		if base == "" {
			base = strings.TrimRight(dctx.Config.SlackAPIBaseURL, "/")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/apps.connections.open", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+appTok)
		resp, err := dctx.HTTPClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		var openResp struct {
			OK  bool   `json:"ok"`
			URL string `json:"url"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&openResp); err != nil || !openResp.OK || openResp.URL == "" {
			return newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, "Slack apps.connections.open failed", err)
		}
		wsURL = openResp.URL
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
			var env struct {
				EnvelopeID string          `json:"envelope_id"`
				Type       string          `json:"type"`
				Payload    json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			var ingestErr error
			if env.Type == "events_api" && len(env.Payload) > 0 {
				if res, pErr := parseSlackEventPayload(env.Payload, dctx.Binding.ExternalChannelID); pErr == nil {
					for _, evt := range res.Events {
						if dctx.OnInbound != nil {
							ingestErr = dctx.OnInbound(runCtx, dctx.Binding.ID, evt)
							if ingestErr != nil {
								break
							}
						}
					}
				} else {
					ingestErr = pErr
				}
			} else if env.Type == "interactive" && len(env.Payload) > 0 {
				if res, pErr := parseSlackInteractivePayload(env.Payload, dctx.Binding.ExternalChannelID); pErr == nil && res.CardAction != nil && dctx.OnCard != nil {
					ingestErr = dctx.OnCard(runCtx, dctx.Binding.ID, *res.CardAction)
				}
			}
			if env.EnvelopeID != "" && ingestErr == nil {
				ack, _ := json.Marshal(map[string]string{"envelope_id": env.EnvelopeID})
				if err := conn.Write(runCtx, websocket.MessageText, ack); err != nil {
					return
				}
			}
		}
	}()
	return nil
}

func (d *slackDriver) Stop(context.Context) error {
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

func (d *slackDriver) HandleInboundEvent(_ context.Context, dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	secret := strings.TrimSpace(dctx.Credentials["signing_secret"])
	if secret == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	tsStr := strings.TrimSpace(r.Header.Get("X-Slack-Request-Timestamp"))
	sig := strings.TrimSpace(r.Header.Get("X-Slack-Signature"))
	if tsStr == "" || sig == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	tsSec, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	if tsSec <= 0 {
		return InboundResult{}, ErrStaleWebhookTimestamp
	}
	nowMs := time.Now().UnixMilli()
	if dctx.Clock != nil {
		nowMs = dctx.Clock()
	}
	nowSec := nowMs / 1000
	window := dctx.Config.SlackReplayWindow
	if window <= 0 {
		window = 300 * time.Second
	}
	winSec := int64(window.Seconds())
	if winSec < 0 {
		winSec = 0
	}
	var absDiff uint64
	if nowSec >= tsSec {
		absDiff = uint64(nowSec) - uint64(tsSec)
	} else {
		absDiff = uint64(tsSec) - uint64(nowSec)
	}
	if absDiff > uint64(winSec) {
		return InboundResult{}, ErrStaleWebhookTimestamp
	}

	if !strings.HasPrefix(strings.ToLower(sig), "v0=") {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	got, err := hex.DecodeString(strings.TrimSpace(sig[len("v0="):]))
	if err != nil || len(got) != sha256.Size {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("v0:" + tsStr + ":" + string(rawBody)))
	if !hmac.Equal(got, mac.Sum(nil)) {
		return InboundResult{}, ErrInvalidWebhookSignature
	}

	return parseSlackEventPayload(rawBody, dctx.Binding.ExternalChannelID)
}

func parseSlackEventPayload(rawBody []byte, defaultChannel string) (InboundResult, error) {
	var payload struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
		Event     struct {
			Type        string `json:"type"`
			Subtype     string `json:"subtype"`
			BotID       string `json:"bot_id"`
			ClientMsgID string `json:"client_msg_id"`
			TS          string `json:"ts"`
			Channel     string `json:"channel"`
			User        string `json:"user"`
			Username    string `json:"username"`
			Text        string `json:"text"`
		} `json:"event"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid Slack payload", err)
	}
	if payload.Type == "url_verification" {
		return InboundResult{Challenge: payload.Challenge}, nil
	}
	if payload.Type != "event_callback" || payload.Event.Type != "message" || payload.Event.BotID != "" || payload.Event.Subtype == "bot_message" {
		return InboundResult{Ignored: true, Reason: "non_user_message_slack_event"}, nil
	}
	extMsgID := firstNonEmpty(payload.Event.ClientMsgID, payload.Event.TS)
	if extMsgID == "" || strings.TrimSpace(payload.Event.Text) == "" {
		return InboundResult{Ignored: true, Reason: "empty_slack_message"}, nil
	}
	return InboundResult{
		Events: []InboundEvent{{
			ExternalMsgID:       extMsgID,
			ExternalChannelID:   payload.Event.Channel,
			ExternalUserID:      payload.Event.User,
			ExternalDisplayName: firstNonEmpty(payload.Event.Username, payload.Event.User),
			BodyText:            strings.TrimSpace(payload.Event.Text),
		}},
	}, nil
}

func parseSlackInteractivePayload(rawBody []byte, defaultChannel string) (InboundResult, error) {
	var inter struct {
		Type    string `json:"type"`
		User    struct {
			ID string `json:"id"`
		} `json:"user"`
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
		Actions []struct {
			ActionID string `json:"action_id"`
			Value    string `json:"value"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(rawBody, &inter); err != nil {
		return InboundResult{}, err
	}
	if inter.Type != "block_actions" || len(inter.Actions) == 0 {
		return InboundResult{Ignored: true, Reason: "non_block_actions_slack"}, nil
	}
	var val struct {
		ActionKind   string `json:"action_kind"`
		WorkItemID   string `json:"work_item_id"`
		Status       string `json:"status"`
		ApprovalID   string `json:"approval_id"`
		ApprovalKind string `json:"approval_kind"`
		SpaceID      string `json:"space_id"`
		DispatchID   string `json:"dispatch_id"`
	}
	if json.Unmarshal([]byte(inter.Actions[0].Value), &val) != nil {
		return InboundResult{Ignored: true, Reason: "invalid_slack_action_value"}, nil
	}
	return InboundResult{
		CardAction: &CardActionEvent{
			ActionKind:        CardActionKind(firstNonEmpty(val.ActionKind, string(CardActionWorkItemStatus))),
			ExternalChannelID: firstNonEmpty(inter.Channel.ID, defaultChannel),
			ExternalUserID:    inter.User.ID,
			WorkItemID:        val.WorkItemID,
			Status:            protocol.WorkItemStatus(val.Status),
			ApprovalID:        val.ApprovalID,
			ApprovalKind:      val.ApprovalKind,
			SpaceID:           val.SpaceID,
			DispatchID:        val.DispatchID,
		},
	}, nil
}

func (d *slackDriver) SendToExternal(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	botToken := strings.TrimSpace(dctx.Credentials["bot_token"])
	if botToken == "" {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "bot_token is required for Slack outbound", nil)
	}
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.SlackAPIBaseURL, "/")
	}
	text := fmt.Sprintf("[%s] %s", msg.SenderName, msg.BodyText)
	body := map[string]any{
		"channel": dctx.Binding.ExternalChannelID,
		"text":    text,
	}
	if msg.Kind == protocol.MessageKindWorkCard || msg.Kind == protocol.MessageKindAgentReport || msg.DeepLink != "" || len(msg.Actions) > 0 {
		blocks := []map[string]any{
			{
				"type": "section",
				"text": map[string]string{
					"type": "mrkdwn",
					"text": fmt.Sprintf("*%s*\n%s", firstNonEmpty(msg.Title, msg.SenderName), msg.BodyText),
				},
			},
		}
		var elems []map[string]any
		for _, act := range msg.Actions {
			if act.URL != "" {
				elems = append(elems, map[string]any{
					"type": "button",
					"text": map[string]string{"type": "plain_text", "text": act.Label},
					"url":  act.URL,
				})
				continue
			}
			valBytes, _ := json.Marshal(map[string]string{
				"action_kind":   string(act.ActionKind),
				"work_item_id":  act.WorkItemID,
				"status":        act.Status,
				"approval_id":   act.ApprovalID,
				"approval_kind": act.ApprovalKind,
				"space_id":      act.SpaceID,
				"dispatch_id":   act.DispatchID,
			})
			btn := map[string]any{
				"type":      "button",
				"action_id": fmt.Sprintf("tinadec_%s_%s", act.ActionKind, firstNonEmpty(act.ApprovalID, act.WorkItemID, act.DispatchID)),
				"text":      map[string]string{"type": "plain_text", "text": act.Label},
				"value":     string(valBytes),
			}
			if act.Style == "primary" || act.Style == "danger" {
				btn["style"] = act.Style
			}
			elems = append(elems, btn)
		}
		if msg.DeepLink != "" {
			elems = append(elems, map[string]any{
				"type": "button",
				"text": map[string]string{"type": "plain_text", "text": "Open in Denv"},
				"url":  msg.DeepLink,
			})
		}
		if len(elems) > 0 {
			blocks = append(blocks, map[string]any{"type": "actions", "elements": elems})
		}
		body["blocks"] = blocks
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat.postMessage", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+botToken)
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var res struct {
		OK    bool   `json:"ok"`
		TS    string `json:"ts"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &res); err != nil || resp.StatusCode/100 != 2 || !res.OK {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("Slack chat.postMessage failed: %s", string(respBytes)), err)
	}
	if res.TS != "" {
		return res.TS, nil
	}
	return "", ErrUpstreamFailed
}
