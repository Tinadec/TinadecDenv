package im

import (
	"context"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// DomainHooks allows M3 modules (notify, connectors) to subscribe to IM lifecycle events
// without creating package import cycles.
type DomainHooks interface {
	OnMessageCreated(ctx context.Context, msg protocol.MessageDto)
}

// NoopDomainHooks is the default DomainHooks implementation.
type NoopDomainHooks struct{}

func (NoopDomainHooks) OnMessageCreated(context.Context, protocol.MessageDto) {}

// Broadcaster pushes real-time IM events to connected WebSocket clients (implemented by gateway.Hub).
type Broadcaster interface {
	BroadcastIMEvent(channelID, conversationID string, ev protocol.ImEventPayload)
	BroadcastReadAck(channelID, userID string, ack protocol.ImReadAckPayload)
}

// ReadAckSyncEvent is broadcast to a user's other active sessions in the same channel on monotonic read_ack advance.
type ReadAckSyncEvent struct {
	ConversationID  string
	LastReadSeq     int64
	SourceDeviceID  string
	SourceSessionID string
	EventID         string
	UpdatedAt       int64
}

// ReadAckSyncBroadcaster pushes read_ack.sync frames to a user's other devices/sessions.
type ReadAckSyncBroadcaster interface {
	BroadcastReadAckSync(channelID, userID, excludeSessionID string, payload ReadAckSyncEvent)
}

// DMBroadcaster is an optional extension implemented when Official Hub real-time DM delivery is wired.
type DMBroadcaster interface {
	BroadcastDMMessage(dmID string, memberUserIDs []string, msg protocol.DmMessageDto)
	BroadcastDMReadAck(dmID, userID string, memberUserIDs []string, readSeq int64)
}

// MentionDispatchParams carries validated Path 1 (@Agent mention) dispatch data.
type MentionDispatchParams struct {
	ExecutionID       string
	ChannelID         string
	ConversationID    string
	TriggerMessage    protocol.MessageDto
	Agent             protocol.AgentProfileDto
	RequesterUserID   string
	ParentExecutionID *string
	RequestedTool     *string
	WorkspaceHint     *string
}

// CompanionRouter resolves client targets before commit and delivers a single persisted request.
type CompanionRouter interface {
	ListOfficeTargets(context.Context, string) ([]store.Dispatch, error)
	DeliverCompanion(context.Context, store.Dispatch, protocol.MessageDto, protocol.ConversationDto) error
}

// ObserveDispatchParams carries validated Path 3 (autonomous_observe) dispatch data.
type ObserveDispatchParams struct {
	ChannelID      string
	ConversationID string
	AnchorMessage  protocol.MessageDto
	Agent          protocol.AgentProfileDto
}

// AgentTrigger is implemented by work.Service to execute Path 1 and Path 3 dispatches
// without im importing work.
type AgentTrigger interface {
	DispatchMentionedAgent(ctx context.Context, params MentionDispatchParams) error
	DispatchAutonomousObserve(ctx context.Context, params ObserveDispatchParams) error
}
