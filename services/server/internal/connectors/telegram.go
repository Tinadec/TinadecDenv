package connectors

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

type telegramDriver struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newTelegramDriver() ConnectorDriver {
	return &telegramDriver{}
}

func (d *telegramDriver) Platform() protocol.ConnectorPlatform {
	return protocol.ConnectorPlatformTelegram
}

func (d *telegramDriver) ValidateCredentials(creds map[string]string) error {
	if strings.TrimSpace(creds["bot_token"]) == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "bot_token is required for Telegram connector", nil)
	}
	return nil
}

func (d *telegramDriver) Start(ctx context.Context, dctx DriverContext) error {
	if !strings.EqualFold(strings.TrimSpace(dctx.Credentials["poll"]), "true") {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cancel = cancel
	d.mu.Unlock()

	interval := dctx.Config.TelegramPollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		var offset int64
		for {
			updates, _, err := d.fetchUpdates(runCtx, dctx, offset)
			if err == nil {
				for _, u := range updates {
					if u.CallbackQuery != nil && dctx.OnCard != nil {
						if card, ok := parseTelegramCallbackQuery(u.CallbackQuery, dctx.Binding.ExternalChannelID); ok {
							_ = dctx.OnCard(runCtx, dctx.Binding.ID, card)
							d.answerCallbackQuery(runCtx, dctx, u.CallbackQuery.ID)
						}
					} else if evt, ok := parseTelegramUpdate(u, dctx.Binding.ExternalChannelID); ok && dctx.OnInbound != nil {
						if err := dctx.OnInbound(runCtx, dctx.Binding.ID, evt); err != nil {
							break
						}
					}
					offset = max(offset, u.UpdateID+1)
				}
			}
			select {
			case <-runCtx.Done():
				return
			case <-time.After(interval):
			}
		}
	}()
	return nil
}

func (d *telegramDriver) Stop(context.Context) error {
	d.mu.Lock()
	cancel := d.cancel
	d.cancel = nil
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	d.wg.Wait()
	return nil
}

type telegramCallbackQuery struct {
	ID   string `json:"id"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message *struct {
		Chat struct {
			ID int64 `json:"id"`
		} `json:"chat"`
	} `json:"message"`
	Data string `json:"data"`
}

type telegramUpdate struct {
	UpdateID      int64                  `json:"update_id"`
	Message       *telegramMessage       `json:"message"`
	EditedMessage *telegramMessage       `json:"edited_message"`
	ChannelPost   *telegramMessage       `json:"channel_post"`
	CallbackQuery *telegramCallbackQuery `json:"callback_query"`
}

type telegramMessage struct {
	MessageID int64 `json:"message_id"`
	Chat      struct {
		ID int64 `json:"id"`
	} `json:"chat"`
	From *struct {
		ID        int64  `json:"id"`
		Username  string `json:"username"`
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
	} `json:"from"`
	Text string `json:"text"`
}

func parseTelegramUpdate(u telegramUpdate, defaultChannel string) (InboundEvent, bool) {
	msg := u.Message
	if msg == nil {
		msg = u.ChannelPost
	}
	if msg == nil {
		return InboundEvent{}, false
	}
	if msg.MessageID == 0 || strings.TrimSpace(msg.Text) == "" {
		return InboundEvent{}, false
	}
	var extUID, dispName string
	if msg.From != nil {
		extUID = strconv.FormatInt(msg.From.ID, 10)
		fullName := strings.TrimSpace(msg.From.FirstName + " " + msg.From.LastName)
		dispName = firstNonEmpty(fullName, msg.From.Username, extUID)
	}
	if msg.Chat.ID == 0 {
		return InboundEvent{}, false
	}
	extChan := strconv.FormatInt(msg.Chat.ID, 10)
	return InboundEvent{
		ExternalMsgID:       strconv.FormatInt(msg.MessageID, 10),
		ExternalChannelID:   extChan,
		ExternalUserID:      extUID,
		ExternalDisplayName: dispName,
		BodyText:            strings.TrimSpace(msg.Text),
	}, true
}

func (d *telegramDriver) fetchUpdates(ctx context.Context, dctx DriverContext, offset int64) ([]telegramUpdate, int64, error) {
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.TelegramAPIBaseURL, "/")
	}
	endpoint := fmt.Sprintf("%s/bot%s/getUpdates?offset=%d&timeout=1", base, dctx.Credentials["bot_token"], offset)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, offset, err
	}
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return nil, offset, err
	}
	defer resp.Body.Close()
	var parsed struct {
		OK     bool             `json:"ok"`
		Result []telegramUpdate `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&parsed); err != nil || resp.StatusCode/100 != 2 || !parsed.OK {
		return nil, offset, ErrUpstreamFailed
	}
	next := offset
	for _, u := range parsed.Result {
		if u.UpdateID >= next {
			next = u.UpdateID + 1
		}
	}
	return parsed.Result, next, nil
}

func (d *telegramDriver) HandleInboundEvent(_ context.Context, dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error) {
	sec := strings.TrimSpace(dctx.Credentials["secret_token"])
	if sec == "" {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	got := strings.TrimSpace(r.Header.Get("X-Telegram-Bot-Api-Secret-Token"))
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(sec)) != 1 {
		return InboundResult{}, ErrInvalidWebhookSignature
	}
	var upd telegramUpdate
	if err := json.Unmarshal(rawBody, &upd); err != nil {
		return InboundResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid Telegram update payload", err)
	}
	if upd.CallbackQuery != nil {
		if card, ok := parseTelegramCallbackQuery(upd.CallbackQuery, dctx.Binding.ExternalChannelID); ok {
			return InboundResult{CardAction: &card}, nil
		}
		return InboundResult{Ignored: true, Reason: "unhandled_telegram_callback"}, nil
	}
	evt, ok := parseTelegramUpdate(upd, dctx.Binding.ExternalChannelID)
	if !ok {
		return InboundResult{Ignored: true, Reason: "non_text_telegram_update"}, nil
	}
	return InboundResult{Events: []InboundEvent{evt}}, nil
}

func parseTelegramCallbackQuery(cq *telegramCallbackQuery, defaultChannel string) (CardActionEvent, bool) {
	if cq == nil || !strings.HasPrefix(cq.Data, "tinadec:") {
		return CardActionEvent{}, false
	}
	// Format: tinadec:<action_kind>:<kind>:<id>:<space_id>
	parts := strings.Split(cq.Data, ":")
	if len(parts) < 4 {
		return CardActionEvent{}, false
	}
	chID := defaultChannel
	if cq.Message != nil && cq.Message.Chat.ID != 0 {
		chID = strconv.FormatInt(cq.Message.Chat.ID, 10)
	}
	card := CardActionEvent{
		ActionKind:        CardActionKind(parts[1]),
		ExternalChannelID: chID,
		ExternalUserID:    strconv.FormatInt(cq.From.ID, 10),
	}
	if card.ActionKind == CardActionWorkItemStatus {
		card.WorkItemID = parts[3]
		if len(parts) >= 5 {
			card.Status = protocol.WorkItemStatus(parts[4])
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
	return card, true
}

func (d *telegramDriver) answerCallbackQuery(ctx context.Context, dctx DriverContext, callbackID string) {
	if strings.TrimSpace(callbackID) == "" {
		return
	}
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.TelegramAPIBaseURL, "/")
	}
	endpoint := fmt.Sprintf("%s/bot%s/answerCallbackQuery", base, dctx.Credentials["bot_token"])
	b, _ := json.Marshal(map[string]any{"callback_query_id": callbackID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := dctx.HTTPClient.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}

func (d *telegramDriver) SendToExternal(ctx context.Context, dctx DriverContext, msg OutboundMessage) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.TelegramAPIBaseURL, "/")
	}
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", base, dctx.Credentials["bot_token"])
	text := fmt.Sprintf("[%s] %s", msg.SenderName, msg.BodyText)
	if msg.Title != "" {
		text = fmt.Sprintf("%s\n%s", msg.Title, text)
	}
	payload := map[string]any{
		"chat_id": dctx.Binding.ExternalChannelID,
		"text":    text,
	}
	var row []map[string]any
	for _, act := range msg.Actions {
		if act.URL != "" {
			row = append(row, map[string]any{"text": act.Label, "url": act.URL})
			continue
		}
		targetID := firstNonEmpty(act.ApprovalID, act.WorkItemID, act.DispatchID)
		kind := firstNonEmpty(act.ApprovalKind, "work")
		data := fmt.Sprintf("tinadec:%s:%s:%s:%s", act.ActionKind, kind, targetID, act.SpaceID)
		if act.ActionKind == CardActionWorkItemStatus {
			data = fmt.Sprintf("tinadec:%s:work:%s:%s", act.ActionKind, act.WorkItemID, act.Status)
		}
		if len(data) > 64 {
			data = data[:64]
		}
		row = append(row, map[string]any{"text": act.Label, "callback_data": data})
	}
	if msg.DeepLink != "" {
		row = append(row, map[string]any{"text": "在 Denv 中查看", "url": msg.DeepLink})
	}
	if len(row) > 0 {
		payload["reply_markup"] = map[string]any{"inline_keyboard": [][]map[string]any{row}}
	}
	b, _ := json.Marshal(payload)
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
		OK     bool `json:"ok"`
		Result struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(respBytes, &res); err != nil || resp.StatusCode/100 != 2 || !res.OK {
		return "", newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("Telegram sendMessage failed: %s", string(respBytes)), err)
	}
	if res.Result.MessageID != 0 {
		return strconv.FormatInt(res.Result.MessageID, 10), nil
	}
	return "", ErrUpstreamFailed
}
