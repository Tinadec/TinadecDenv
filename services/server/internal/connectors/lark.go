package connectors

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/protocol"
)

type larkDriver struct {
	mu          sync.Mutex
	cachedToken string
	tokenExpAt  int64

	wsMu     sync.Mutex
	wsCancel context.CancelFunc
	wsWg     sync.WaitGroup
}

func newLarkDriver() ConnectorDriver {
	return &larkDriver{}
}

func (d *larkDriver) Platform() protocol.ConnectorPlatform {
	return protocol.ConnectorPlatformLark
}

func (d *larkDriver) ValidateCredentials(creds map[string]string) error {
	hasApp := strings.TrimSpace(creds["app_id"]) != "" && strings.TrimSpace(creds["app_secret"]) != ""
	hasVerify := strings.TrimSpace(creds["encrypt_key"]) != "" || strings.TrimSpace(creds["verification_token"]) != ""
	if !hasApp && !hasVerify {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "app_id/app_secret or verification_token/encrypt_key required for Lark", nil)
	}
	return nil
}

func (d *larkDriver) Start(ctx context.Context, dctx DriverContext) error {
	wsURL := strings.TrimSpace(dctx.Credentials["ws_url"])
	longConn := strings.EqualFold(strings.TrimSpace(dctx.Credentials["long_conn"]), "true")
	if wsURL == "" && !longConn {
		return nil
	}
	var pingInterval time.Duration
	var serviceID int32
	if wsURL == "" {
		if strings.TrimSpace(dctx.Credentials["app_id"]) == "" || strings.TrimSpace(dctx.Credentials["app_secret"]) == "" {
			return nil
		}
		var err error
		wsURL, pingInterval, serviceID, err = d.fetchLongConnEndpoint(ctx, dctx)
		if err != nil {
			return err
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
		d.runPbbp2Loop(runCtx, conn, dctx, pingInterval, serviceID)
	}()
	return nil
}

func (d *larkDriver) Stop(context.Context) error {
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

func decryptLarkPayload(encryptKey, b64Cipher string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64Cipher))
	if err != nil {
		return nil, err
	}
	if len(raw) <= aes.BlockSize || (len(raw)-aes.BlockSize)%aes.BlockSize != 0 {
		return nil, errors.New("invalid Lark encrypted payload length")
	}
	keySum := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(keySum[:])
	if err != nil {
		return nil, err
	}
	iv, ct := raw[:aes.BlockSize], raw[aes.BlockSize:]
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ct)
	return pkcs7Unpad(plain, aes.BlockSize)
}

func (d *larkDriver) HandleInboundEvent(_ context.Context, dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	verifyKey := firstNonEmpty(dctx.Credentials["encrypt_key"], dctx.Credentials["verification_token"])
	if verifyKey == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	ts := strings.TrimSpace(r.Header.Get("X-Lark-Request-Timestamp"))
	nonce := strings.TrimSpace(r.Header.Get("X-Lark-Request-Nonce"))
	sig := strings.TrimSpace(r.Header.Get("X-Lark-Signature"))
	if ts == "" || nonce == "" || sig == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	sum := sha256.Sum256(append([]byte(ts+nonce+verifyKey), rawBody...))
	expectedHex := hex.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(expectedHex)) != 1 {
		return InboundResult{}, ErrInvalidWebhookSignature
	}

	plainBody := rawBody
	var encWrap struct {
		Encrypt string `json:"encrypt"`
	}
	if json.Unmarshal(rawBody, &encWrap) == nil && encWrap.Encrypt != "" {
		encKey := strings.TrimSpace(dctx.Credentials["encrypt_key"])
		if encKey == "" {
			return InboundResult{}, ErrInvalidWebhookSignature
		}
		dec, err := decryptLarkPayload(encKey, encWrap.Encrypt)
		if err != nil {
			return InboundResult{}, ErrInvalidWebhookSignature
		}
		plainBody = dec
	}

	return parseLarkEventJSON(plainBody)
}

func parseLarkEventJSON(plainBody []byte) (InboundResult, error) {
	type cardCallback struct {
		OpenID     string `json:"open_id"`
		OpenChatID string `json:"open_chat_id"`
		Operator   struct {
			OpenID string `json:"open_id"`
		} `json:"operator"`
		Context struct {
			OpenChatID string `json:"open_chat_id"`
		} `json:"context"`
		Action *struct {
			Value struct {
				ActionKind   string `json:"action_kind"`
				WorkItemID   string `json:"work_item_id"`
				Status       string `json:"status"`
				ApprovalID   string `json:"approval_id"`
				ApprovalKind string `json:"approval_kind"`
				SpaceID      string `json:"space_id"`
				DispatchID   string `json:"dispatch_id"`
				Reason       string `json:"reason"`
			} `json:"value"`
		} `json:"action"`
	}
	var base struct {
		cardCallback
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
		Schema    string `json:"schema"`
		Header    struct {
			EventType string `json:"event_type"`
		} `json:"header"`
		Event json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal(plainBody, &base); err != nil {
		return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid Lark JSON payload", err)
	}
	if base.Type == "url_verification" {
		return InboundResult{Challenge: base.Challenge}, nil
	}
	if base.Header.EventType == "card.action.trigger" {
		if err := json.Unmarshal(base.Event, &base.cardCallback); err != nil {
			return InboundResult{}, ErrValidation
		}
	}
	if base.Action != nil && (base.Action.Value.WorkItemID != "" || base.Action.Value.Status != "" || base.Action.Value.ApprovalID != "" || base.Action.Value.DispatchID != "") {
		val := base.Action.Value
		actionKind := CardActionKind(strings.TrimSpace(val.ActionKind))
		if actionKind == "" {
			actionKind = CardActionWorkItemStatus
		}
		if actionKind == CardActionWorkItemStatus {
			st := protocol.WorkItemStatus(strings.TrimSpace(val.Status))
			if strings.TrimSpace(val.WorkItemID) == "" || !st.Valid() {
				return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid Lark card action work_item_id or status", nil)
			}
			return InboundResult{
				CardAction: &CardActionEvent{
					ActionKind:        CardActionWorkItemStatus,
					ExternalUserID:    firstNonEmpty(base.Operator.OpenID, base.OpenID),
					ExternalChannelID: firstNonEmpty(base.Context.OpenChatID, base.OpenChatID),
					WorkItemID:        strings.TrimSpace(val.WorkItemID),
					Status:            st,
				},
			}, nil
		}
		return InboundResult{
			CardAction: &CardActionEvent{
				ActionKind:        actionKind,
				ExternalUserID:    firstNonEmpty(base.Operator.OpenID, base.OpenID),
				ExternalChannelID: firstNonEmpty(base.Context.OpenChatID, base.OpenChatID),
				ApprovalID:        strings.TrimSpace(val.ApprovalID),
				ApprovalKind:      strings.TrimSpace(val.ApprovalKind),
				SpaceID:           strings.TrimSpace(val.SpaceID),
				DispatchID:        strings.TrimSpace(val.DispatchID),
				Reason:            strings.TrimSpace(val.Reason),
			},
		}, nil
	}

	if base.Header.EventType == "im.message.receive_v1" || len(base.Event) > 0 {
		var ev struct {
			Sender struct {
				SenderID struct {
					OpenID  string `json:"open_id"`
					UserID  string `json:"user_id"`
					UnionID string `json:"union_id"`
				} `json:"sender_id"`
				SenderName string `json:"sender_name"`
			} `json:"sender"`
			Message struct {
				MessageID   string `json:"message_id"`
				ChatID      string `json:"chat_id"`
				MessageType string `json:"message_type"`
				Content     string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(base.Event, &ev); err != nil {
			return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid Lark message event", err)
		}
		if ev.Message.MessageID == "" {
			return InboundResult{Ignored: true, Reason: "non_message_lark_event"}, nil
		}
		bodyText := ev.Message.Content
		var textObj struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(ev.Message.Content), &textObj) == nil && textObj.Text != "" {
			bodyText = textObj.Text
		}
		extUID := firstNonEmpty(ev.Sender.SenderID.OpenID, ev.Sender.SenderID.UserID, ev.Sender.SenderID.UnionID)
		return InboundResult{
			Events: []InboundEvent{{
				ExternalMsgID:       ev.Message.MessageID,
				ExternalChannelID:   ev.Message.ChatID,
				ExternalUserID:      extUID,
				ExternalDisplayName: firstNonEmpty(ev.Sender.SenderName, extUID),
				BodyText:            strings.TrimSpace(bodyText),
			}},
		}, nil
	}

	return InboundResult{Ignored: true, Reason: "ignored_lark_event"}, nil
}

func (d *larkDriver) getTenantAccessToken(ctx context.Context, dctx DriverContext) (string, error) {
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

	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.LarkAPIBaseURL, "/")
	}
	endpoint := base + "/open-apis/auth/v3/tenant_access_token/internal"
	b, _ := json.Marshal(map[string]string{
		"app_id":     dctx.Credentials["app_id"],
		"app_secret": dctx.Credentials["app_secret"],
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int64  `json:"expire"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || parsed.Code != 0 || parsed.TenantAccessToken == "" {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("Lark token failed: %s", string(respBytes)), err)
	}
	expSec := parsed.Expire
	if expSec <= 0 {
		expSec = 7200
	}
	d.mu.Lock()
	d.cachedToken = parsed.TenantAccessToken
	d.tokenExpAt = nowMs + expSec*1000
	d.mu.Unlock()
	return parsed.TenantAccessToken, nil
}

func (d *larkDriver) SendToExternal(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	token, err := d.getTenantAccessToken(ctx, dctx)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.LarkAPIBaseURL, "/")
	}
	endpoint := base + "/open-apis/im/v1/messages?receive_id_type=chat_id"

	msgType := "text"
	var contentStr string
	if msg.Kind == protocol.MessageKindWorkCard || msg.Kind == protocol.MessageKindAgentReport || msg.DeepLink != "" || len(msg.Actions) > 0 {
		msgType = "interactive"
		elements := []any{
			map[string]any{"tag": "markdown", "content": fmt.Sprintf("**%s**: %s", msg.SenderName, msg.BodyText)},
		}
		var btns []any
		for _, act := range msg.Actions {
			btnType := "default"
			if act.Style == "primary" {
				btnType = "primary"
			} else if act.Style == "danger" {
				btnType = "danger"
			}
			if act.URL != "" {
				btns = append(btns, map[string]any{
					"tag":  "button",
					"text": map[string]string{"tag": "plain_text", "content": act.Label},
					"type": btnType,
					"url":  act.URL,
				})
				continue
			}
			btns = append(btns, map[string]any{
				"tag":  "button",
				"text": map[string]string{"tag": "plain_text", "content": act.Label},
				"type": btnType,
				"value": map[string]string{
					"action_kind":   string(act.ActionKind),
					"work_item_id":  act.WorkItemID,
					"status":        act.Status,
					"approval_id":   act.ApprovalID,
					"approval_kind": act.ApprovalKind,
					"space_id":      act.SpaceID,
					"dispatch_id":   act.DispatchID,
				},
			})
		}
		if msg.DeepLink != "" {
			btns = append(btns, map[string]any{
				"tag":  "button",
				"text": map[string]string{"tag": "plain_text", "content": "在 Denv 中查看"},
				"type": "default",
				"url":  msg.DeepLink,
			})
		}
		if len(btns) > 0 {
			elements = append(elements, map[string]any{"tag": "action", "actions": btns})
		}
		cardBytes, _ := json.Marshal(map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"title": map[string]any{"tag": "plain_text", "content": firstNonEmpty(msg.Title, "TinadecDenv Task Update")},
			},
			"body": map[string]any{"elements": elements},
		})
		contentStr = string(cardBytes)
	} else {
		txtBytes, _ := json.Marshal(map[string]string{"text": fmt.Sprintf("[%s] %s", msg.SenderName, msg.BodyText)})
		contentStr = string(txtBytes)
	}

	b, _ := json.Marshal(map[string]string{
		"receive_id": dctx.Binding.ExternalChannelID,
		"msg_type":   msgType,
		"content":    contentStr,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var res struct {
		Code int `json:"code"`
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBytes, &res); err != nil || resp.StatusCode/100 != 2 || res.Code != 0 {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("Lark send failed: %s", string(respBytes)), err)
	}
	if res.Data.MessageID != "" {
		return res.Data.MessageID, nil
	}
	return "", ErrUpstreamFailed
}
