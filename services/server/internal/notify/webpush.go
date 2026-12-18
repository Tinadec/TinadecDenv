package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/SherClockHolmes/webpush-go"

	"tinadec.dev/denv/server/internal/protocol"
)

type webPushPayload struct {
	Type           string `json:"type"`
	ChannelID      string `json:"channel_id"`
	ConversationID string `json:"conversation_id,omitempty"`
	MessageID      string `json:"message_id,omitempty"`
	ApprovalID     string `json:"approval_id,omitempty"`
	WorkItemID     string `json:"work_item_id,omitempty"`
	Title          string `json:"title"`
	Body           string `json:"body"`
	URL            string `json:"url,omitempty"`
	CreatedAt      int64  `json:"created_at"`
}

// SubscribeWebPush registers or updates a browser Web Push subscription for (channelID, userID).
func (s *Service) SubscribeWebPush(ctx context.Context, channelID, userID string, req protocol.WebPushSubscribeRequest) (protocol.WebPushSubscribeResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	endpoint := strings.TrimSpace(req.Endpoint)
	p256dh := strings.TrimSpace(req.Keys.P256DH)
	auth := strings.TrimSpace(req.Keys.Auth)
	if cid == "" || endpoint == "" || p256dh == "" || auth == "" {
		return protocol.WebPushSubscribeResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "endpoint, keys.p256dh, and keys.auth are required", nil)
	}
	if uid == "" {
		return protocol.WebPushSubscribeResponse{}, ErrUnauthorized
	}

	nowMs := s.clock()
	var devID *string
	if req.DeviceID != nil && strings.TrimSpace(*req.DeviceID) != "" {
		d := strings.TrimSpace(*req.DeviceID)
		devID = &d
	}

	err := s.upsertWebPushSubscription(ctx, webPushSubRecord{
		ID:        protocol.NewID("wps_"),
		ChannelID: cid,
		UserID:    uid,
		DeviceID:  devID,
		Endpoint:  endpoint,
		P256DH:    p256dh,
		Auth:      auth,
		CreatedAt: nowMs,
		UpdatedAt: nowMs,
	})
	if err != nil {
		return protocol.WebPushSubscribeResponse{}, err
	}
	return protocol.WebPushSubscribeResponse{Subscribed: true}, nil
}

// VAPIDPublicKey returns the instance's VAPID public key for browser PushManager subscription.
func (s *Service) VAPIDPublicKey() string {
	return s.vapidPublicKey
}

func (s *Service) dispatchWebPush(ctx context.Context, channelID, userID string, payload webPushPayload) {
	subs, err := s.listWebPushSubscriptions(ctx, channelID, userID)
	if err != nil || len(subs) == 0 {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	subscriber := strings.TrimSpace(s.cfg.VAPIDSubscriber)
	if subscriber == "" {
		subscriber = "mailto:notify@tinadec.dev"
	}

	for _, sub := range subs {
		wpSub := &webpush.Subscription{
			Endpoint: sub.Endpoint,
			Keys: webpush.Keys{
				P256dh: sub.P256DH,
				Auth:   sub.Auth,
			},
		}
		opts := &webpush.Options{
			Subscriber:      subscriber,
			VAPIDPublicKey:  s.vapidPublicKey,
			VAPIDPrivateKey: s.vapidPrivateKey,
			TTL:             300,
			HTTPClient:      s.cfg.PushHTTPClient,
		}
		resp, sendErr := webpush.SendNotificationWithContext(ctx, raw, wpSub, opts)
		if resp != nil {
			status := resp.StatusCode
			_ = resp.Body.Close()
			if status == http.StatusNotFound || status == http.StatusGone {
				_ = s.deleteWebPushSubscriptionByEndpoint(ctx, channelID, sub.Endpoint)
			}
			continue
		}
		if sendErr != nil && errors.Is(sendErr, context.Canceled) {
			return
		}
	}
}
