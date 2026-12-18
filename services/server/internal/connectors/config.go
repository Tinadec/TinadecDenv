package connectors

import (
	"context"
	"net/http"
	"time"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// WriteGate enforces SelfHost 7-day offline grace write protection.
// Implemented directly by license.LicenseGate (nil on Official).
type WriteGate interface {
	AllowWrite(ctx context.Context) error
}

// IMBridge posts inbound external messages into Denv conversations.
// Implemented directly by *im.Service.
type IMBridge interface {
	SendMessage(ctx context.Context, channelID, convID, actorID string, senderKind protocol.MessageSenderKind, input im.SendMessageInput) (protocol.MessageDto, bool, error)
}

// WorkBroadcaster pushes exec.work_updated events to WebSocket clients.
// Implemented directly by *gateway.Hub.
type WorkBroadcaster interface {
	BroadcastWorkUpdated(channelID string, payload protocol.ExecWorkUpdatedPayload)
}

// WorkUpdater updates work item status from interactive connector card callbacks (e.g. Lark cards).
type WorkUpdater interface {
	PatchWorkItem(ctx context.Context, channelID, actorID, workItemID string, req protocol.PatchWorkItemRequest) (protocol.WorkItemDto, error)
}

// Config configures the Omni-Channel Connectors service and all 5 platform drivers.
type Config struct {
	Store           store.Store
	Gate            WriteGate       // nil on Official, non-nil on SelfHost
	IM              IMBridge        // wired via Config or SetIMBridge
	WorkBroadcaster WorkBroadcaster // wired via Config or SetWorkBroadcaster
	WorkUpdater     WorkUpdater
	Evaluator       *perm.Evaluator // optional; constructed from Store if nil
	DataDir         string
	EncryptionKey   []byte
	HTTPClient      *http.Client
	Clock           func() int64

	// Configurable platform API base URLs (for local httptest / self-hosted enterprise relays).
	QQAPIBaseURL       string
	QQTokenURL         string
	WeComAPIBaseURL    string
	LarkAPIBaseURL     string
	SlackAPIBaseURL    string
	TelegramAPIBaseURL string

	SlackReplayWindow    time.Duration // defaults to 300s
	TelegramPollInterval time.Duration // defaults to 2s
}
