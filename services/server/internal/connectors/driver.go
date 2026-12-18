package connectors

import (
	"context"
	"encoding/json"
	"net/http"

	"tinadec.dev/denv/server/internal/protocol"
)

// WebhookResponse is the package-local JSON response returned by connector webhook endpoints.
type WebhookResponse struct {
	OK                bool   `json:"ok"`
	Deduplicated      bool   `json:"deduplicated,omitempty"`
	MessageID         string `json:"message_id,omitempty"`
	Challenge         string `json:"challenge,omitempty"`
	PlainToken        string `json:"plain_token,omitempty"`
	Signature         string `json:"signature,omitempty"`
	UpdatedWorkItemID string `json:"updated_work_item_id,omitempty"`
	Status            string `json:"status,omitempty"`
	Ignored           bool   `json:"ignored,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

// InboundEvent represents a normalized incoming message from an external messaging platform.
type InboundEvent struct {
	ExternalMsgID       string
	ExternalChannelID   string
	ExternalUserID      string
	ExternalDisplayName string
	BodyText            string
	ThreadRootExtMsgID  string
	RawMetadata         map[string]any
}

// CardActionEvent represents an interactive card button callback (e.g. Lark task card status action).
type CardActionEvent struct {
	ExternalChannelID string
	ExternalUserID    string
	WorkItemID        string
	Status            protocol.WorkItemStatus
}

// OutboundMessage represents a Denv IM message formatted for external delivery.
type OutboundMessage struct {
	MessageID   string
	Kind        protocol.MessageKind
	SenderID    string
	SenderName  string
	BodyText    string
	PayloadJSON map[string]json.RawMessage
}

// InboundResult is returned by ConnectorDriver.HandleInboundEvent.
type InboundResult struct {
	Events      []InboundEvent
	CardAction  *CardActionEvent
	Challenge   string
	PlainToken  string
	Signature   string
	RawResponse []byte
	Ignored     bool
	Reason      string
}

// DriverContext supplies runtime configuration and callbacks to a ConnectorDriver.
type DriverContext struct {
	Binding     protocol.ConnectorBindingDto
	Credentials map[string]string
	HTTPClient  *http.Client
	Config      Config
	Clock       func() int64
	OnInbound   func(ctx context.Context, bindingID string, evt InboundEvent) error
	OnCard      func(ctx context.Context, bindingID string, card CardActionEvent) error
}

// ConnectorDriver defines the unified adapter contract for all external messaging platforms.
type ConnectorDriver interface {
	Platform() protocol.ConnectorPlatform
	ValidateCredentials(creds map[string]string) error
	Start(ctx context.Context, dctx DriverContext) error
	Stop(ctx context.Context) error
	SendToExternal(ctx context.Context, dctx DriverContext, msg OutboundMessage) (externalMsgID string, err error)
	HandleInboundEvent(ctx context.Context, dctx DriverContext, r *http.Request, rawBody []byte) (InboundResult, error)
}

// ReverseWSDriver is optionally implemented by drivers supporting inbound WebSocket connections (e.g. OneBot v11).
type ReverseWSDriver interface {
	HandleReverseWS(w http.ResponseWriter, r *http.Request, dctx DriverContext) error
}

func platformBadge(platform protocol.ConnectorPlatform) string {
	switch platform {
	case protocol.ConnectorPlatformQq:
		return "[QQ]"
	case protocol.ConnectorPlatformWechat:
		return "[微信]"
	case protocol.ConnectorPlatformWecom:
		return "[企微]"
	case protocol.ConnectorPlatformLark:
		return "[飞书]"
	case protocol.ConnectorPlatformSlack:
		return "[Slack]"
	case protocol.ConnectorPlatformTelegram:
		return "[Telegram]"
	default:
		return "[" + string(platform) + "]"
	}
}
