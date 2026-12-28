package connectors

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/protocol"
)

type discordDriver struct {
	wsMu     sync.Mutex
	wsCancel context.CancelFunc
	wsWg     sync.WaitGroup
	seq      atomic.Int64
}

func newDiscordDriver() ConnectorDriver {
	return &discordDriver{}
}

func (d *discordDriver) Platform() protocol.ConnectorPlatform {
	return protocol.ConnectorPlatformDiscord
}

func (d *discordDriver) ValidateCredentials(creds map[string]string) error {
	if strings.TrimSpace(creds["bot_token"]) == "" && strings.TrimSpace(creds["public_key"]) == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "bot_token (or public_key for Interactions) is required for Discord", nil)
	}
	return nil
}

func (d *discordDriver) apiBase(dctx DriverContext) string {
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base != "" {
		return base
	}
	if strings.TrimSpace(dctx.Config.DiscordAPIBaseURL) != "" {
		return strings.TrimRight(dctx.Config.DiscordAPIBaseURL, "/")
	}
	return "https://discord.com/api/v10"
}

// Start connects to Discord Gateway WS v10 when gateway_ws=true or ws_url is provided.
func (d *discordDriver) Start(ctx context.Context, dctx DriverContext) error {
	botToken := strings.TrimSpace(dctx.Credentials["bot_token"])
	wsURL := strings.TrimSpace(dctx.Credentials["ws_url"])
	if wsURL == "" && !(strings.EqualFold(strings.TrimSpace(dctx.Credentials["gateway_ws"]), "true") && botToken != "") {
		return nil
	}
	if wsURL == "" {
		wsURL = "wss://gateway.discord.gg/?v=10&encoding=json"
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
		var hbCancel context.CancelFunc
		defer func() {
			if hbCancel != nil {
				hbCancel()
			}
		}()

		for {
			_, data, err := conn.Read(runCtx)
			if err != nil {
				return
			}
			var payload struct {
				Op int             `json:"op"`
				S  *int64          `json:"s"`
				T  string          `json:"t"`
				D  json.RawMessage `json:"d"`
			}
			if json.Unmarshal(data, &payload) != nil {
				continue
			}
			if payload.S != nil {
				d.seq.Store(*payload.S)
			}
			switch payload.Op {
			case 10: // HELLO
				var hello struct {
					HeartbeatInterval int `json:"heartbeat_interval"`
				}
				_ = json.Unmarshal(payload.D, &hello)
				iv := time.Duration(hello.HeartbeatInterval) * time.Millisecond
				if iv <= 0 {
					iv = 30 * time.Second
				}
				if hbCancel != nil {
					hbCancel()
				}
				hbCtx, hc := context.WithCancel(runCtx)
				hbCancel = hc
				go func() {
					t := time.NewTicker(iv)
					defer t.Stop()
					for {
						select {
						case <-hbCtx.Done():
							return
						case <-t.C:
							s := d.seq.Load()
							hb, _ := json.Marshal(map[string]any{"op": 1, "d": s})
							_ = conn.Write(hbCtx, websocket.MessageText, hb)
						}
					}
				}()
				// IDENTIFY (intents: GUILDS | GUILD_MESSAGES | DIRECT_MESSAGES | MESSAGE_CONTENT)
				ident, _ := json.Marshal(map[string]any{
					"op": 2,
					"d": map[string]any{
						"token":   botToken,
						"intents": (1 << 0) | (1 << 9) | (1 << 12) | (1 << 15),
						"properties": map[string]string{
							"os": "linux", "browser": "tinadec-denv", "device": "tinadec-denv",
						},
					},
				})
				_ = conn.Write(runCtx, websocket.MessageText, ident)

			case 0: // DISPATCH
				switch payload.T {
				case "MESSAGE_CREATE":
					if evt, ok := parseDiscordMessage(payload.D, dctx.Binding.ExternalChannelID); ok && dctx.OnInbound != nil {
						_ = dctx.OnInbound(runCtx, dctx.Binding.ID, evt)
					}
				case "INTERACTION_CREATE":
					if res, err := parseDiscordInteraction(payload.D, dctx.Binding.ExternalChannelID); err == nil {
						if res.CardAction != nil && dctx.OnCard != nil {
							_ = dctx.OnCard(runCtx, dctx.Binding.ID, *res.CardAction)
						}
						for _, evt := range res.Events {
							if dctx.OnInbound != nil {
								_ = dctx.OnInbound(runCtx, dctx.Binding.ID, evt)
							}
						}
					}
				}
			}
		}
	}()
	return nil
}

func (d *discordDriver) Stop(context.Context) error {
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

func parseDiscordMessage(raw []byte, defaultChannel string) (InboundEvent, bool) {
	var msg struct {
		ID        string `json:"id"`
		ChannelID string `json:"channel_id"`
		Content   string `json:"content"`
		Author    struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Bot      bool   `json:"bot"`
		} `json:"author"`
	}
	if json.Unmarshal(raw, &msg) != nil || msg.Author.Bot || msg.ID == "" || strings.TrimSpace(msg.Content) == "" {
		return InboundEvent{}, false
	}
	return InboundEvent{
		ExternalMsgID:       msg.ID,
		ExternalChannelID:   firstNonEmpty(msg.ChannelID, defaultChannel),
		ExternalUserID:      msg.Author.ID,
		ExternalDisplayName: firstNonEmpty(msg.Author.Username, msg.Author.ID),
		BodyText:            strings.TrimSpace(msg.Content),
	}, true
}

func parseDiscordInteraction(raw []byte, defaultChannel string) (InboundResult, error) {
	var inter struct {
		ID        string `json:"id"`
		Type      int    `json:"type"` // 1=PING, 2=SLASH_COMMAND, 3=MESSAGE_COMPONENT
		ChannelID string `json:"channel_id"`
		Member    *struct {
			User struct {
				ID       string `json:"id"`
				Username string `json:"username"`
			} `json:"user"`
		} `json:"member"`
		User *struct {
			ID       string `json:"id"`
			Username string `json:"username"`
		} `json:"user"`
		Data struct {
			Name     string `json:"name"`
			CustomID string `json:"custom_id"`
			Options  []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"options"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &inter); err != nil {
		return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid Discord interaction payload", err)
	}
	if inter.Type == 1 {
		return InboundResult{RawResponse: []byte(`{"type":1}`)}, nil
	}
	userID, userName := "", ""
	if inter.Member != nil {
		userID = inter.Member.User.ID
		userName = inter.Member.User.Username
	} else if inter.User != nil {
		userID = inter.User.ID
		userName = inter.User.Username
	}
	if inter.Type == 3 && strings.HasPrefix(inter.Data.CustomID, "tinadec:") {
		// Format: tinadec:<action_kind>:<approval_kind|work>:<id>:<space_id>:<status|empty>
		parts := strings.Split(inter.Data.CustomID, ":")
		if len(parts) >= 4 {
			card := &CardActionEvent{
				ActionKind:        CardActionKind(parts[1]),
				ExternalChannelID: firstNonEmpty(inter.ChannelID, defaultChannel),
				ExternalUserID:    userID,
			}
			if card.ActionKind == CardActionWorkItemStatus {
				card.WorkItemID = parts[3]
				if len(parts) >= 6 {
					card.Status = protocol.WorkItemStatus(parts[5])
				}
			} else if card.ActionKind == CardActionCompanionCancel {
				card.DispatchID = parts[3]
				if len(parts) >= 5 {
					card.SpaceID = parts[4]
				}
			} else {
				card.ApprovalKind = parts[2]
				card.ApprovalID = parts[3]
				if len(parts) >= 5 {
					card.SpaceID = parts[4]
				}
			}
			return InboundResult{CardAction: card}, nil
		}
	}
	if inter.Type == 2 && inter.Data.Name != "" {
		prompt := ""
		for _, opt := range inter.Data.Options {
			if opt.Value != "" {
				prompt = strings.TrimSpace(prompt + " " + opt.Value)
			}
		}
		if prompt != "" {
			return InboundResult{
				Events: []InboundEvent{{
					ExternalMsgID:       inter.ID,
					ExternalChannelID:   firstNonEmpty(inter.ChannelID, defaultChannel),
					ExternalUserID:      userID,
					ExternalDisplayName: firstNonEmpty(userName, userID),
					BodyText:            prompt,
				}},
			}, nil
		}
	}
	return InboundResult{Ignored: true, Reason: "unhandled_discord_interaction"}, nil
}

func (d *discordDriver) HandleInboundEvent(_ context.Context, dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	pubHex := strings.TrimSpace(dctx.Credentials["public_key"])
	if pubHex == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	pubBytes, err := hex.DecodeString(pubHex)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	sigHex := strings.TrimSpace(r.Header.Get("X-Signature-Ed25519"))
	ts := strings.TrimSpace(r.Header.Get("X-Signature-Timestamp"))
	if sigHex == "" || ts == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	sigBytes, err := hex.DecodeString(sigHex)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	msg := append([]byte(ts), rawBody...)
	if !ed25519.Verify(ed25519.PublicKey(pubBytes), msg, sigBytes) {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	return parseDiscordInteraction(rawBody, dctx.Binding.ExternalChannelID)
}

func (d *discordDriver) SendToExternal(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	botToken := strings.TrimSpace(dctx.Credentials["bot_token"])
	if botToken == "" {
		return "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "bot_token is required for Discord outbound", nil)
	}
	payload := map[string]any{
		"content": fmt.Sprintf("[%s] %s", msg.SenderName, msg.BodyText),
	}
	if msg.Title != "" || msg.DeepLink != "" || len(msg.Actions) > 0 {
		embed := map[string]any{
			"title":       firstNonEmpty(msg.Title, msg.SenderName, "TinadecDenv"),
			"description": msg.BodyText,
			"color":       0x5865F2,
		}
		if msg.DeepLink != "" {
			embed["url"] = msg.DeepLink
		}
		payload = map[string]any{
			"embeds": []map[string]any{embed},
		}
		var buttons []map[string]any
		for _, act := range msg.Actions {
			if act.URL != "" {
				buttons = append(buttons, map[string]any{
					"type": 2, "style": 5, "label": act.Label, "url": act.URL,
				})
				continue
			}
			style := 2
			if act.Style == "primary" {
				style = 1
			} else if act.Style == "danger" {
				style = 4
			}
			targetID := firstNonEmpty(act.ApprovalID, act.WorkItemID, act.DispatchID)
			kind := firstNonEmpty(act.ApprovalKind, "work")
			cid := fmt.Sprintf("tinadec:%s:%s:%s:%s:%s", act.ActionKind, kind, targetID, act.SpaceID, act.Status)
			if len(cid) > 100 {
				cid = cid[:100]
			}
			buttons = append(buttons, map[string]any{
				"type": 2, "style": style, "label": act.Label, "custom_id": cid,
			})
		}
		if msg.DeepLink != "" && len(buttons) < 5 {
			buttons = append(buttons, map[string]any{
				"type": 2, "style": 5, "label": "Open in Denv", "url": msg.DeepLink,
			})
		}
		if len(buttons) > 0 {
			payload["components"] = []map[string]any{
				{"type": 1, "components": buttons},
			}
		}
	}
	b, _ := json.Marshal(payload)
	endpoint := fmt.Sprintf("%s/channels/%s/messages", d.apiBase(dctx), dctx.Binding.ExternalChannelID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bot "+botToken)
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var res struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(respBytes, &res); err != nil || resp.StatusCode/100 != 2 || res.ID == "" {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("Discord sendMessage failed: %s", string(respBytes)), err)
	}
	return res.ID, nil
}
