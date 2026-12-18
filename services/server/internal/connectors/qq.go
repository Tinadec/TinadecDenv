package connectors

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/protocol"
)

type qqDriver struct {
	mu          sync.Mutex
	cachedToken string
	tokenExpAt  int64
	seqCounter  atomic.Int64

	wsMu     sync.Mutex
	wsConn   *websocket.Conn
	wsCancel context.CancelFunc
	wsWg     sync.WaitGroup
	receipts sync.Map
}

func newQQDriver() ConnectorDriver {
	return &qqDriver{}
}

func (d *qqDriver) Platform() protocol.ConnectorPlatform {
	return protocol.ConnectorPlatformQq
}

func isOneBotMode(creds map[string]string) bool {
	mode := strings.ToLower(strings.TrimSpace(creds["mode"]))
	if mode == "onebot" || mode == "onebot_v11" {
		return true
	}
	if mode == "official" {
		return false
	}
	return strings.TrimSpace(creds["client_secret"]) == "" && strings.TrimSpace(creds["access_token"]) != ""
}

func (d *qqDriver) ValidateCredentials(creds map[string]string) error {
	if isOneBotMode(creds) {
		if strings.TrimSpace(creds["access_token"]) == "" {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "access_token is required for QQ OneBot v11 mode", nil)
		}
		return nil
	}
	if strings.TrimSpace(creds["app_id"]) == "" || strings.TrimSpace(creds["client_secret"]) == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "app_id and client_secret are required for QQ Official Bot mode", nil)
	}
	return nil
}

func repeatSeed32(secret string) []byte {
	b := []byte(secret)
	if len(b) == 0 {
		return make([]byte, 32)
	}
	seed := make([]byte, 0, 32)
	for len(seed) < 32 {
		seed = append(seed, b...)
	}
	return seed[:32]
}

func resolveQQEd25519Keys(creds map[string]string) (ed25519.PublicKey, ed25519.PrivateKey, error) {
	var priv ed25519.PrivateKey
	var pub ed25519.PublicKey

	if pemStr := strings.TrimSpace(creds["ed25519_private_key_pem"]); pemStr != "" {
		block, _ := pem.Decode([]byte(pemStr))
		if block == nil {
			return nil, nil, errors.New("invalid ed25519_private_key_pem")
		}
		keyAny, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, nil, err
		}
		k, ok := keyAny.(ed25519.PrivateKey)
		if !ok {
			return nil, nil, errors.New("PEM is not an Ed25519 private key")
		}
		priv = k
		pub = k.Public().(ed25519.PublicKey)
	}
	if pemPub := strings.TrimSpace(creds["ed25519_public_key_pem"]); pemPub != "" {
		block, _ := pem.Decode([]byte(pemPub))
		if block == nil {
			return nil, nil, errors.New("invalid ed25519_public_key_pem")
		}
		keyAny, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, nil, err
		}
		k, ok := keyAny.(ed25519.PublicKey)
		if !ok {
			return nil, nil, errors.New("PEM is not an Ed25519 public key")
		}
		pub = k
	}
	if priv == nil {
		if secret := strings.TrimSpace(creds["client_secret"]); secret != "" {
			priv = ed25519.NewKeyFromSeed(repeatSeed32(secret))
			if pub == nil {
				pub = priv.Public().(ed25519.PublicKey)
			}
		}
	}
	if pub == nil {
		return nil, nil, errors.New("missing Ed25519 public key")
	}
	return pub, priv, nil
}

func (d *qqDriver) Start(ctx context.Context, dctx DriverContext) error {
	if !isOneBotMode(dctx.Credentials) {
		return nil
	}
	wsURL := strings.TrimSpace(dctx.Credentials["ws_url"])
	if wsURL == "" {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	d.wsMu.Lock()
	d.wsCancel = cancel
	d.wsMu.Unlock()

	hdr := http.Header{}
	if tok := strings.TrimSpace(dctx.Credentials["access_token"]); tok != "" {
		hdr.Set("Authorization", "Bearer "+tok)
	}
	conn, _, err := websocket.Dial(runCtx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		cancel()
		return err
	}
	d.setWSConn(conn)

	d.wsWg.Add(1)
	go func() {
		defer d.wsWg.Done()
		d.readOneBotLoop(runCtx, conn, dctx)
	}()
	return nil
}

func (d *qqDriver) Stop(ctx context.Context) error {
	d.wsMu.Lock()
	cancel := d.wsCancel
	conn := d.wsConn
	d.wsCancel = nil
	d.wsConn = nil
	d.wsMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "shutdown")
	}
	d.wsWg.Wait()
	return nil
}

func (d *qqDriver) setWSConn(conn *websocket.Conn) {
	d.wsMu.Lock()
	old := d.wsConn
	d.wsConn = conn
	d.wsMu.Unlock()
	if old != nil && old != conn {
		_ = old.Close(websocket.StatusNormalClosure, "replaced")
	}
}

func (d *qqDriver) getWSConn() *websocket.Conn {
	d.wsMu.Lock()
	defer d.wsMu.Unlock()
	return d.wsConn
}

func (d *qqDriver) HandleReverseWS(w http.ResponseWriter, r *http.Request, dctx DriverContext) error {
	expectedTok := strings.TrimSpace(dctx.Credentials["access_token"])
	if expectedTok == "" {
		return ErrInvalidWebhookSignature
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	gotTok := ""
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		gotTok = strings.TrimSpace(auth[len("bearer "):])
	} else {
		gotTok = strings.TrimSpace(r.URL.Query().Get("access_token"))
	}
	if subtle.ConstantTimeCompare([]byte(gotTok), []byte(expectedTok)) != 1 {
		return ErrInvalidWebhookSignature
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return err
	}
	d.setWSConn(conn)
	d.readOneBotLoop(r.Context(), conn, dctx)
	return nil
}

func (d *qqDriver) readOneBotLoop(ctx context.Context, conn *websocket.Conn, dctx DriverContext) {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			d.wsMu.Lock()
			if d.wsConn == conn {
				d.wsConn = nil
			}
			d.wsMu.Unlock()
			return
		}
		var response oneBotReceipt
		if json.Unmarshal(data, &response) == nil && response.Echo != "" {
			if waiter, ok := d.receipts.LoadAndDelete(response.Echo); ok {
				waiter.(chan oneBotReceipt) <- response
			}
			continue
		}
		evt, ok := parseOneBotEvent(data, dctx.Binding.ExternalChannelID)
		if ok && dctx.OnInbound != nil {
			_ = dctx.OnInbound(ctx, dctx.Binding.ID, evt)
		}
	}
}

func (d *qqDriver) HandleInboundEvent(ctx context.Context, dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	if isOneBotMode(dctx.Credentials) {
		return d.handleOneBotWebhook(dctx, r, rawBody)
	}
	return d.handleOfficialWebhook(dctx, r, rawBody)
}

func (d *qqDriver) handleOfficialWebhook(dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	pub, priv, err := resolveQQEd25519Keys(dctx.Credentials)
	if err != nil {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	ts := strings.TrimSpace(r.Header.Get("X-Signature-Timestamp"))
	sigHex := strings.TrimSpace(r.Header.Get("X-Signature-Ed25519"))
	if ts == "" || sigHex == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	sigBytes, err := hex.DecodeString(sigHex)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	msg := append([]byte(ts), rawBody...)
	if !ed25519.Verify(pub, msg, sigBytes) {
		return InboundResult{}, ErrInvalidWebhookSignature
	}

	var envelope struct {
		Op int             `json:"op"`
		T  string          `json:"t"`
		D  json.RawMessage `json:"d"`
	}
	if err := json.Unmarshal(rawBody, &envelope); err != nil {
		return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid QQ webhook payload", err)
	}

	if envelope.Op == 13 {
		var val struct {
			PlainToken string `json:"plain_token"`
			EventTS    string `json:"event_ts"`
		}
		if err := json.Unmarshal(envelope.D, &val); err != nil || val.PlainToken == "" {
			return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid QQ op=13 validation payload", err)
		}
		if priv == nil {
			return InboundResult{}, ErrInvalidWebhookSignature
		}
		sig := ed25519.Sign(priv, []byte(val.EventTS+val.PlainToken))
		return InboundResult{
			PlainToken: val.PlainToken,
			Signature:  hex.EncodeToString(sig),
		}, nil
	}

	var data struct {
		ID          string `json:"id"`
		Content     string `json:"content"`
		GroupOpenID string `json:"group_openid"`
		ChannelID   string `json:"channel_id"`
		Author      struct {
			ID           string `json:"id"`
			MemberOpenID string `json:"member_openid"`
			UserOpenID   string `json:"user_openid"`
			Username     string `json:"username"`
		} `json:"author"`
	}
	if err := json.Unmarshal(envelope.D, &data); err != nil {
		return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid QQ event body", err)
	}
	if data.ID == "" || strings.TrimSpace(data.Content) == "" {
		return InboundResult{Ignored: true, Reason: "empty_or_non_message_event"}, nil
	}
	extUID := data.Author.MemberOpenID
	if extUID == "" {
		extUID = data.Author.UserOpenID
	}
	if extUID == "" {
		extUID = data.Author.ID
	}
	extChan := data.GroupOpenID
	if extChan == "" {
		extChan = data.ChannelID
	}
	if extChan == "" && strings.EqualFold(dctx.Credentials["target_type"], "c2c") {
		extChan = extUID
	}
	return InboundResult{
		Events: []InboundEvent{{
			ExternalMsgID:       data.ID,
			ExternalChannelID:   extChan,
			ExternalUserID:      extUID,
			ExternalDisplayName: data.Author.Username,
			BodyText:            strings.TrimSpace(data.Content),
		}},
	}, nil
}

func (d *qqDriver) handleOneBotWebhook(dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	secret := strings.TrimSpace(dctx.Credentials["access_token"])
	if secret == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	sigHdr := strings.TrimSpace(r.Header.Get("X-Signature"))

	verified := false
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		tok := strings.TrimSpace(auth[len("bearer "):])
		if subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) == 1 {
			verified = true
		}
	}
	if !verified && strings.HasPrefix(strings.ToLower(sigHdr), "sha1=") {
		got, err := hex.DecodeString(strings.TrimSpace(sigHdr[len("sha1="):]))
		if err == nil && len(got) == sha1.Size {
			mac := hmac.New(sha1.New, []byte(secret))
			_, _ = mac.Write(rawBody)
			if hmac.Equal(got, mac.Sum(nil)) {
				verified = true
			}
		}
	}
	if !verified {
		return InboundResult{}, ErrInvalidWebhookSignature
	}

	evt, ok := parseOneBotEvent(rawBody, dctx.Binding.ExternalChannelID)
	if !ok {
		return InboundResult{Ignored: true, Reason: "non_message_post_type"}, nil
	}
	return InboundResult{Events: []InboundEvent{evt}}, nil
}

func parseOneBotEvent(rawBody []byte, defaultChannel string) (InboundEvent, bool) {
	var msg struct {
		PostType    string          `json:"post_type"`
		MessageType string          `json:"message_type"`
		MessageID   json.RawMessage `json:"message_id"`
		GroupID     json.RawMessage `json:"group_id"`
		UserID      json.RawMessage `json:"user_id"`
		RawMessage  string          `json:"raw_message"`
		Message     json.RawMessage `json:"message"`
		Sender      struct {
			UserID   json.RawMessage `json:"user_id"`
			Nickname string          `json:"nickname"`
			Card     string          `json:"card"`
		} `json:"sender"`
	}
	if err := json.Unmarshal(rawBody, &msg); err != nil {
		return InboundEvent{}, false
	}
	if msg.PostType != "message" {
		return InboundEvent{}, false
	}
	extMsgID := jsonValueToString(msg.MessageID)
	if extMsgID == "" {
		return InboundEvent{}, false
	}
	body := strings.TrimSpace(msg.RawMessage)
	if body == "" && len(msg.Message) > 0 {
		var s string
		if json.Unmarshal(msg.Message, &s) == nil {
			body = strings.TrimSpace(s)
		}
	}
	extUID := jsonValueToString(msg.Sender.UserID)
	if extUID == "" {
		extUID = jsonValueToString(msg.UserID)
	}
	disp := strings.TrimSpace(msg.Sender.Card)
	if disp == "" {
		disp = strings.TrimSpace(msg.Sender.Nickname)
	}
	extChan := jsonValueToString(msg.GroupID)
	if extChan == "" && msg.MessageType == "private" {
		extChan = extUID
	}
	return InboundEvent{
		ExternalMsgID:       extMsgID,
		ExternalChannelID:   extChan,
		ExternalUserID:      extUID,
		ExternalDisplayName: disp,
		BodyText:            body,
	}, true
}

func (d *qqDriver) SendToExternal(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	if isOneBotMode(dctx.Credentials) {
		return d.sendOneBot(ctx, dctx, msg)
	}
	return d.sendOfficial(ctx, dctx, msg)
}

type oneBotReceipt struct {
	Echo    string `json:"echo"`
	Status  string `json:"status"`
	RetCode int    `json:"retcode"`
	Data    struct {
		MessageID json.RawMessage `json:"message_id"`
	} `json:"data"`
}

func (r oneBotReceipt) messageID() (string, error) {
	if id := jsonValueToString(r.Data.MessageID); r.Status == "ok" && r.RetCode == 0 && id != "" {
		return id, nil
	}
	return "", ErrUpstreamFailed
}

func (d *qqDriver) sendOneBot(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	action := "send_group_msg"
	params := map[string]any{
		"message": fmt.Sprintf("[%s] %s", msg.SenderName, msg.BodyText),
	}
	targetType := strings.ToLower(strings.TrimSpace(dctx.Credentials["target_type"]))
	if targetType == "private" {
		action = "send_private_msg"
		if uid, err := strconv.ParseInt(dctx.Binding.ExternalChannelID, 10, 64); err == nil {
			params["user_id"] = uid
		} else {
			params["user_id"] = dctx.Binding.ExternalChannelID
		}
	} else {
		if gid, err := strconv.ParseInt(dctx.Binding.ExternalChannelID, 10, 64); err == nil {
			params["group_id"] = gid
		} else {
			params["group_id"] = dctx.Binding.ExternalChannelID
		}
	}

	frame := map[string]any{
		"action": action,
		"params": params,
		"echo":   msg.MessageID,
	}

	if conn := d.getWSConn(); conn != nil {
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		waiter := make(chan oneBotReceipt, 1)
		d.receipts.Store(msg.MessageID, waiter)
		defer d.receipts.Delete(msg.MessageID)
		b, _ := json.Marshal(frame)
		if err := conn.Write(waitCtx, websocket.MessageText, b); err != nil {
			return "", err
		}
		select {
		case receipt := <-waiter:
			return receipt.messageID()
		case <-waitCtx.Done():
			return "", waitCtx.Err()
		}
	}

	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.QQAPIBaseURL, "/")
	}
	endpoint := base + "/" + action
	b, _ := json.Marshal(params)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(dctx.Credentials["access_token"]); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("OneBot HTTP %d: %s", resp.StatusCode, string(respBytes)), nil)
	}
	var res oneBotReceipt
	if err := json.Unmarshal(respBytes, &res); err != nil {
		return "", err
	}
	return res.messageID()
}

func (d *qqDriver) getOfficialAccessToken(ctx context.Context, dctx DriverContext) (string, error) {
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

	tokURL := strings.TrimSpace(dctx.Credentials["token_url"])
	if tokURL == "" {
		tokURL = dctx.Config.QQTokenURL
	}
	body, _ := json.Marshal(map[string]string{
		"appId":        dctx.Credentials["app_id"],
		"clientSecret": dctx.Credentials["client_secret"],
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokURL, bytes.NewReader(body))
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
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("QQ getAppAccessToken HTTP %d", resp.StatusCode), nil)
	}
	var parsed struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || parsed.AccessToken == "" {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, "invalid QQ token response", err)
	}
	expSec, _ := strconv.ParseInt(jsonValueToString(parsed.ExpiresIn), 10, 64)
	if expSec <= 0 {
		expSec = 7200
	}
	d.mu.Lock()
	d.cachedToken = parsed.AccessToken
	d.tokenExpAt = nowMs + expSec*1000
	d.mu.Unlock()
	return parsed.AccessToken, nil
}

func (d *qqDriver) sendOfficial(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	token, err := d.getOfficialAccessToken(ctx, dctx)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.QQAPIBaseURL, "/")
	}
	targetType := strings.ToLower(strings.TrimSpace(dctx.Credentials["target_type"]))
	var endpoint string
	switch targetType {
	case "c2c":
		endpoint = fmt.Sprintf("%s/v2/users/%s/messages", base, dctx.Binding.ExternalChannelID)
	case "guild":
		endpoint = fmt.Sprintf("%s/channels/%s/messages", base, dctx.Binding.ExternalChannelID)
	default:
		endpoint = fmt.Sprintf("%s/v2/groups/%s/messages", base, dctx.Binding.ExternalChannelID)
	}
	seq := d.seqCounter.Add(1)
	payload, _ := json.Marshal(map[string]any{
		"content":  fmt.Sprintf("[%s] %s", msg.SenderName, msg.BodyText),
		"msg_type": 0,
		"msg_seq":  seq,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "QQBot "+token)
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("QQ send HTTP %d: %s", resp.StatusCode, string(respBytes)), nil)
	}
	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(respBytes, &out)
	if out.ID != "" {
		return out.ID, nil
	}
	return "", ErrUpstreamFailed
}

func jsonValueToString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str
	}
	var num int64
	if json.Unmarshal(raw, &num) == nil {
		return strconv.FormatInt(num, 10)
	}
	return strings.Trim(s, `"`)
}
