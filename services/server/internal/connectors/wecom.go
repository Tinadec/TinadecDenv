package connectors

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/protocol"
)

type wecomDriver struct {
	mu          sync.Mutex
	cachedToken string
	tokenExpAt  int64

	wsMu     sync.Mutex
	wsCancel context.CancelFunc
	wsWg     sync.WaitGroup
}

func newWeComDriver() ConnectorDriver {
	return &wecomDriver{}
}

func (d *wecomDriver) Platform() protocol.ConnectorPlatform {
	return protocol.ConnectorPlatformWecom
}

func (d *wecomDriver) ValidateCredentials(creds map[string]string) error {
	if strings.TrimSpace(creds["token"]) == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "token is required for WeCom connector", nil)
	}
	if encKey := strings.TrimSpace(creds["encoding_aes_key"]); encKey != "" {
		if _, err := decodeWeComAESKey(encKey); err != nil {
			return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid encoding_aes_key", err)
		}
	}
	return nil
}

// Start establishes an optional WeCom intelligent bot openws long connection when
// openws_url (or openws=true with bot_id+secret) is configured.
func (d *wecomDriver) Start(ctx context.Context, dctx DriverContext) error {
	wsURL := strings.TrimSpace(dctx.Credentials["openws_url"])
	botID := strings.TrimSpace(dctx.Credentials["bot_id"])
	secret := strings.TrimSpace(dctx.Credentials["bot_secret"])
	if wsURL == "" && !(strings.EqualFold(strings.TrimSpace(dctx.Credentials["openws"]), "true") && botID != "" && secret != "") {
		return nil
	}
	if wsURL == "" {
		wsURL = "wss://openws.work.weixin.qq.com"
	}
	runCtx, cancel := context.WithCancel(ctx)
	d.wsMu.Lock()
	d.wsCancel = cancel
	d.wsWg.Add(1)
	d.wsMu.Unlock()

	conn, _, err := websocket.Dial(runCtx, wsURL, nil)
	if err != nil {
		cancel()
		d.wsWg.Done()
		return err
	}
	go func() {
		defer d.wsWg.Done()
		defer conn.Close(websocket.StatusNormalClosure, "shutdown")
		if botID != "" && secret != "" {
			sub, _ := json.Marshal(map[string]any{
				"cmd":     "aibot_subscribe",
				"headers": map[string]string{"req_id": fmt.Sprintf("sub_%d", time.Now().UnixMilli())},
				"body":    map[string]string{"bot_id": botID, "secret": secret},
			})
			_ = conn.Write(runCtx, websocket.MessageText, sub)
		}
		for {
			_, data, err := conn.Read(runCtx)
			if err != nil {
				return
			}
			var frame struct {
				Cmd     string            `json:"cmd"`
				Headers map[string]string `json:"headers"`
				Body    struct {
					MsgID string `json:"msgid"`
					Chat  string `json:"chatid"`
					From  struct {
						UserID string `json:"userid"`
					} `json:"from"`
					Text struct {
						Content string `json:"content"`
					} `json:"text"`
				} `json:"body"`
			}
			if json.Unmarshal(data, &frame) != nil {
				continue
			}
			if frame.Cmd == "ping" {
				pong, _ := json.Marshal(map[string]any{"cmd": "pong", "headers": frame.Headers})
				_ = conn.Write(runCtx, websocket.MessageText, pong)
				continue
			}
			if frame.Cmd == "aibot_msg_callback" && frame.Body.MsgID != "" && strings.TrimSpace(frame.Body.Text.Content) != "" && dctx.OnInbound != nil {
				_ = dctx.OnInbound(runCtx, dctx.Binding.ID, InboundEvent{
					ExternalMsgID:       frame.Body.MsgID,
					ExternalChannelID:   firstNonEmpty(frame.Body.Chat, dctx.Binding.ExternalChannelID),
					ExternalUserID:      frame.Body.From.UserID,
					ExternalDisplayName: frame.Body.From.UserID,
					BodyText:            strings.TrimSpace(frame.Body.Text.Content),
				})
			}
		}
	}()
	return nil
}

func (d *wecomDriver) Stop(context.Context) error {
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

func decodeWeComAESKey(encodingAESKey string) ([]byte, error) {
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encodingAESKey) + "=")
	if err != nil || len(k) != 32 {
		return nil, errors.New("encoding_aes_key must decode to 32 bytes")
	}
	return k, nil
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("invalid PKCS#7 padded length")
	}
	pad := int(data[len(data)-1])
	if pad < 1 || pad > blockSize || pad > len(data) {
		return nil, errors.New("invalid PKCS#7 padding byte")
	}
	for i := len(data) - pad; i < len(data); i++ {
		if int(data[i]) != pad {
			return nil, errors.New("corrupt PKCS#7 padding")
		}
	}
	return data[:len(data)-pad], nil
}

func decryptWeComCiphertext(encodingAESKey, corpID, cipherB64 string, requireReceiveID bool) ([]byte, error) {
	key, err := decodeWeComAESKey(encodingAESKey)
	if err != nil {
		return nil, err
	}
	ct, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cipherB64))
	if err != nil || len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("invalid WeCom ciphertext")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, key[:aes.BlockSize]).CryptBlocks(plain, ct)
	paddingBlock := 32
	if len(plain)%paddingBlock != 0 {
		paddingBlock = aes.BlockSize
	}
	unpadded, err := pkcs7Unpad(plain, paddingBlock)
	if err != nil {
		return nil, err
	}
	if len(unpadded) < 20 {
		return nil, errors.New("WeCom plaintext too short")
	}
	msgLen := int(binary.BigEndian.Uint32(unpadded[16:20]))
	if msgLen < 0 || 20+msgLen > len(unpadded) {
		return nil, errors.New("invalid WeCom embedded msg length")
	}
	msg := unpadded[20 : 20+msgLen]
	receiveID := string(unpadded[20+msgLen:])
	if corpID != "" {
		if requireReceiveID {
			if receiveID != corpID {
				return nil, errors.New("WeCom receiveId mismatch")
			}
		} else if receiveID != "" && receiveID != corpID {
			return nil, errors.New("WeCom receiveId mismatch")
		}
	}
	return msg, nil
}

func computeWeComSignature(token, timestamp, nonce, encrypt string) string {
	parts := []string{token, timestamp, nonce, encrypt}
	sort.Strings(parts)
	h := sha1.Sum([]byte(strings.Join(parts, "")))
	return hex.EncodeToString(h[:])
}

func (d *wecomDriver) HandleInboundEvent(_ context.Context, dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	token := strings.TrimSpace(dctx.Credentials["token"])
	if token == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	q := r.URL.Query()
	msgSig := strings.TrimSpace(q.Get("msg_signature"))
	if msgSig == "" {
		msgSig = strings.TrimSpace(r.Header.Get("X-Wecom-Signature"))
	}
	ts := strings.TrimSpace(q.Get("timestamp"))
	if ts == "" {
		ts = strings.TrimSpace(r.Header.Get("X-Wecom-Timestamp"))
	}
	nonce := strings.TrimSpace(q.Get("nonce"))
	if nonce == "" {
		nonce = strings.TrimSpace(r.Header.Get("X-Wecom-Nonce"))
	}
	echostr := strings.TrimSpace(q.Get("echostr"))

	if r.Method == http.MethodGet && echostr != "" {
		expected := computeWeComSignature(token, ts, nonce, echostr)
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(msgSig)), []byte(expected)) != 1 {
			return InboundResult{}, ErrInvalidWebhookSignature
		}
		if encKey := strings.TrimSpace(dctx.Credentials["encoding_aes_key"]); encKey != "" {
			plain, err := decryptWeComCiphertext(encKey, strings.TrimSpace(dctx.Credentials["corp_id"]), echostr, false)
			if err != nil {
				return InboundResult{}, ErrInvalidWebhookSignature
			}
			return InboundResult{RawResponse: plain}, nil
		}
		return InboundResult{RawResponse: []byte(echostr)}, nil
	}

	var outerXML struct {
		Encrypt      string `xml:"Encrypt"`
		MsgId        string `xml:"MsgId"`
		FromUserName string `xml:"FromUserName"`
		Content      string `xml:"Content"`
		ToUserName   string `xml:"ToUserName"`
	}
	var outerJSON struct {
		Encrypt      string `json:"Encrypt"`
		MsgId        string `json:"MsgId"`
		FromUserName string `json:"FromUserName"`
		SenderName   string `json:"SenderName"`
		Content      string `json:"Content"`
		ToUserName   string `json:"ToUserName"`
	}

	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) > 0 && trimmed[0] == '<' {
		_ = xml.Unmarshal(trimmed, &outerXML)
	} else if len(trimmed) > 0 {
		_ = json.Unmarshal(trimmed, &outerJSON)
	}

	encryptStr := outerXML.Encrypt
	if encryptStr == "" {
		encryptStr = outerJSON.Encrypt
	}

	expected := computeWeComSignature(token, ts, nonce, encryptStr)
	if msgSig == "" || subtle.ConstantTimeCompare([]byte(strings.ToLower(msgSig)), []byte(expected)) != 1 {
		return InboundResult{}, ErrInvalidWebhookSignature
	}

	innerBytes := trimmed
	if encKey := strings.TrimSpace(dctx.Credentials["encoding_aes_key"]); encKey != "" && encryptStr != "" {
		dec, err := decryptWeComCiphertext(encKey, strings.TrimSpace(dctx.Credentials["corp_id"]), encryptStr, true)
		if err != nil {
			return InboundResult{}, ErrInvalidWebhookSignature
		}
		innerBytes = bytes.TrimSpace(dec)
	}

	var msgID, fromUser, senderName, content, toUser string
	if len(innerBytes) > 0 && innerBytes[0] == '<' {
		var x struct {
			MsgId        string `xml:"MsgId"`
			FromUserName string `xml:"FromUserName"`
			SenderName   string `xml:"SenderName"`
			Content      string `xml:"Content"`
			ToUserName   string `xml:"ToUserName"`
		}
		if err := xml.Unmarshal(innerBytes, &x); err != nil {
			return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid WeCom XML payload", err)
		}
		msgID, fromUser, senderName, content, toUser = x.MsgId, x.FromUserName, x.SenderName, x.Content, x.ToUserName
	} else {
		var j struct {
			MsgId        string `json:"MsgId"`
			MsgIDLower   string `json:"msg_id"`
			FromUserName string `json:"FromUserName"`
			FromUser     string `json:"from_user"`
			SenderName   string `json:"SenderName"`
			DisplayName  string `json:"display_name"`
			Content      string `json:"Content"`
			Text         string `json:"text"`
			ToUserName   string `json:"ToUserName"`
		}
		if err := json.Unmarshal(innerBytes, &j); err != nil {
			return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid WeCom JSON payload", err)
		}
		msgID = firstNonEmpty(j.MsgId, j.MsgIDLower)
		fromUser = firstNonEmpty(j.FromUserName, j.FromUser)
		senderName = firstNonEmpty(j.SenderName, j.DisplayName)
		content = firstNonEmpty(j.Content, j.Text)
		toUser = j.ToUserName
	}

	if strings.TrimSpace(msgID) == "" || strings.TrimSpace(content) == "" {
		return InboundResult{Ignored: true, Reason: "empty_wecom_message"}, nil
	}
	return InboundResult{
		Events: []InboundEvent{{
			ExternalMsgID:       strings.TrimSpace(msgID),
			ExternalChannelID:   firstNonEmpty(toUser, dctx.Binding.ExternalChannelID),
			ExternalUserID:      strings.TrimSpace(fromUser),
			ExternalDisplayName: firstNonEmpty(senderName, fromUser),
			BodyText:            strings.TrimSpace(content),
		}},
	}, nil
}

func (d *wecomDriver) getAccessToken(ctx context.Context, dctx DriverContext) (string, error) {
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
		base = strings.TrimRight(dctx.Config.WeComAPIBaseURL, "/")
	}
	u := fmt.Sprintf("%s/cgi-bin/gettoken?corpid=%s&corpsecret=%s",
		base, url.QueryEscape(dctx.Credentials["corp_id"]), url.QueryEscape(dctx.Credentials["corp_secret"]))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		ErrCode     int    `json:"errcode"`
		ErrMsg      string `json:"errmsg"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || parsed.ErrCode != 0 || parsed.AccessToken == "" {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("WeCom gettoken failed: %s", string(respBytes)), err)
	}
	expSec := parsed.ExpiresIn
	if expSec <= 0 {
		expSec = 7200
	}
	d.mu.Lock()
	d.cachedToken = parsed.AccessToken
	d.tokenExpAt = nowMs + expSec*1000
	d.mu.Unlock()
	return parsed.AccessToken, nil
}

func (d *wecomDriver) SendToExternal(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	token, err := d.getAccessToken(ctx, dctx)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.WeComAPIBaseURL, "/")
	}
	text := fmt.Sprintf("[%s] %s", msg.SenderName, msg.BodyText)
	var endpoint string
	var bodyMap map[string]any
	if strings.EqualFold(strings.TrimSpace(dctx.Credentials["target_type"]), "appchat") {
		endpoint = fmt.Sprintf("%s/cgi-bin/appchat/send?access_token=%s", base, url.QueryEscape(token))
		bodyMap = map[string]any{
			"chatid":  dctx.Binding.ExternalChannelID,
			"msgtype": "text",
			"text":    map[string]string{"content": text},
		}
	} else {
		endpoint = fmt.Sprintf("%s/cgi-bin/message/send?access_token=%s", base, url.QueryEscape(token))
		agentID, _ := strconv.Atoi(strings.TrimSpace(dctx.Credentials["agent_id"]))
		bodyMap = map[string]any{
			"toparty": dctx.Binding.ExternalChannelID,
			"msgtype": "text",
			"agentid": agentID,
			"text":    map[string]string{"content": text},
		}
	}
	b, _ := json.Marshal(bodyMap)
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
	var res struct {
		ErrCode int    `json:"errcode"`
		MsgID   string `json:"msgid"`
	}
	if err := json.Unmarshal(respBytes, &res); err != nil || resp.StatusCode/100 != 2 || res.ErrCode != 0 {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("WeCom send failed: %s", string(respBytes)), err)
	}
	if res.MsgID != "" {
		return res.MsgID, nil
	}
	return "", nil
}

// wechatDriver implements the WeChat webhook/bridge adapter (platform = "wechat", badge = "[微信]").
type wechatDriver struct{}

func newWeChatDriver() ConnectorDriver {
	return &wechatDriver{}
}

func (d *wechatDriver) Platform() protocol.ConnectorPlatform {
	return protocol.ConnectorPlatformWechat
}

func (d *wechatDriver) ValidateCredentials(creds map[string]string) error {
	if strings.TrimSpace(creds["webhook_secret"]) == "" && strings.TrimSpace(creds["access_token"]) == "" && strings.TrimSpace(creds["token"]) == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "webhook_secret or access_token is required for WeChat bridge", nil)
	}
	return nil
}

func (d *wechatDriver) Start(context.Context, DriverContext) error { return nil }
func (d *wechatDriver) Stop(context.Context) error                 { return nil }

func (d *wechatDriver) HandleInboundEvent(_ context.Context, dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	sec := firstNonEmpty(dctx.Credentials["webhook_secret"], dctx.Credentials["token"], dctx.Credentials["access_token"])
	if sec == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	sig := strings.TrimSpace(r.Header.Get("X-Wechat-Signature"))
	tok := strings.TrimSpace(r.Header.Get("X-Wechat-Token"))
	auth := strings.TrimSpace(r.Header.Get("Authorization"))

	verified := false
	if sig != "" {
		hexPart := strings.TrimPrefix(strings.ToLower(sig), "sha256=")
		if got, err := hex.DecodeString(hexPart); err == nil && len(got) == sha256.Size {
			mac := hmac.New(sha256.New, []byte(sec))
			_, _ = mac.Write(rawBody)
			if hmac.Equal(got, mac.Sum(nil)) {
				verified = true
			}
		}
	}
	if !verified && tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(sec)) == 1 {
		verified = true
	}
	if !verified && strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		bTok := strings.TrimSpace(auth[len("bearer "):])
		if subtle.ConstantTimeCompare([]byte(bTok), []byte(sec)) == 1 {
			verified = true
		}
	}
	if !verified {
		return InboundResult{}, ErrInvalidWebhookSignature
	}

	var payload struct {
		MsgID       string `json:"msg_id"`
		ID          string `json:"id"`
		FromUser    string `json:"from_user"`
		SenderID    string `json:"sender_id"`
		SenderName  string `json:"sender_name"`
		DisplayName string `json:"display_name"`
		Content     string `json:"content"`
		Text        string `json:"text"`
		RoomID      string `json:"room_id"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid WeChat webhook payload", err)
	}
	extMsgID := firstNonEmpty(payload.MsgID, payload.ID)
	body := firstNonEmpty(payload.Content, payload.Text)
	if extMsgID == "" || body == "" {
		return InboundResult{Ignored: true, Reason: "empty_wechat_message"}, nil
	}
	extUID := firstNonEmpty(payload.FromUser, payload.SenderID, "wx_user")
	return InboundResult{
		Events: []InboundEvent{{
			ExternalMsgID:       extMsgID,
			ExternalChannelID:   firstNonEmpty(payload.RoomID, dctx.Binding.ExternalChannelID),
			ExternalUserID:      extUID,
			ExternalDisplayName: firstNonEmpty(payload.SenderName, payload.DisplayName, extUID),
			BodyText:            body,
		}},
	}, nil
}

func (d *wechatDriver) SendToExternal(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	endpoint := strings.TrimSpace(dctx.Credentials["outbound_webhook_url"])
	if endpoint == "" {
		base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
		if base == "" {
			return "", ErrUpstreamFailed
		}
		endpoint = base + "/send"
	}
	b, _ := json.Marshal(map[string]any{
		"to":       dctx.Binding.ExternalChannelID,
		"msg_type": "text",
		"content":  fmt.Sprintf("[%s] %s", msg.SenderName, msg.BodyText),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := firstNonEmpty(dctx.Credentials["access_token"], dctx.Credentials["webhook_secret"]); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("WeChat outbound HTTP %d", resp.StatusCode), nil)
	}
	var receipt struct {
		MessageID string `json:"message_id"`
		MsgID     string `json:"msg_id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&receipt); err != nil {
		return "", ErrUpstreamFailed
	}
	return firstNonEmpty(receipt.MessageID, receipt.MsgID), nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
