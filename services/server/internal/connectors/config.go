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

// WorkUpdater updates work item status from interactive connector card callbacks (e.g. Lark/DingTalk/TG/Discord/Slack cards).
type WorkUpdater interface {
	PatchWorkItem(ctx context.Context, channelID, actorID, workItemID string, req protocol.PatchWorkItemRequest) (protocol.WorkItemDto, error)
}

// WorkCreator optionally creates work items from authorized external IM `/task <title>` commands.
type WorkCreator interface {
	CreateWorkItem(ctx context.Context, channelID, actorID string, req protocol.CreateWorkItemRequest) (protocol.WorkItemDto, error)
}

// CompanionDispatchRequest is a controlled command routed from an identity-linked external IM user
// to an Office Companion via officebridge.
type CompanionDispatchRequest struct {
	ChannelID      string
	SpaceID        string
	ConversationID string
	CompanionQuery string
	SenderUserID   string
	SenderName     string
	MessageID      string
	Text           string
}

// CompanionDispatchOutcome summarizes the dispatch result returned to the IM caller.
type CompanionDispatchOutcome struct {
	DispatchID string
	Status     string // dispatched | queued
	NodeID     string
}

// CompanionDispatcher routes authorized external IM mentions to OfficeBridge companions.
type CompanionDispatcher interface {
	DispatchFromExternalIM(ctx context.Context, req CompanionDispatchRequest) (CompanionDispatchOutcome, error)
	CancelFromExternalIM(ctx context.Context, channelID, spaceID, dispatchID, actorUserID, reason string) error
	DecideApprovalFromExternalIM(ctx context.Context, channelID, spaceID, approvalKind, approvalID, decision, actorUserID, reason string) error
}

// OfficeApprovalNotification mirrors officebridge.ApprovalNotification without package import cycles.
type OfficeApprovalNotification struct {
	Kind           string
	ID             string
	SpaceID        string
	ChannelID      string
	ConversationID string
	TopicID        string
	DispatchID     string
	NodeID         string
	CompanionID    string
	Title          string
	Summary        string
	RiskLevel      string
	DeepLink       string
	ExpiresAt      int64
}

// Config configures the Omni-Channel Connectors service and all 8 platform drivers.
type Config struct {
	Store               store.Store
	Gate                WriteGate       // nil on Official, non-nil on SelfHost
	IM                  IMBridge        // wired via Config or SetIMBridge
	WorkBroadcaster     WorkBroadcaster // wired via Config or SetWorkBroadcaster
	WorkUpdater         WorkUpdater
	WorkCreator         WorkCreator
	CompanionDispatcher CompanionDispatcher
	Evaluator           *perm.Evaluator // optional; constructed from Store if nil
	DataDir             string
	PublicBaseURL       string
	EncryptionKey       []byte
	HTTPClient          *http.Client
	Clock               func() int64

	// Configurable platform API base URLs (for local httptest / self-hosted enterprise relays).
	QQAPIBaseURL       string
	QQTokenURL         string
	WeComAPIBaseURL    string
	LarkAPIBaseURL     string
	DingTalkAPIBaseURL string
	DiscordAPIBaseURL  string
	SlackAPIBaseURL    string
	TelegramAPIBaseURL string

	SlackReplayWindow    time.Duration // defaults to 300s
	TelegramPollInterval time.Duration // defaults to 2s
}
