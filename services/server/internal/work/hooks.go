package work

import (
	"context"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
)

// DomainHooks allows M3 modules (notify, scm) to react to Work Center and Approval events
// without creating circular imports.
type DomainHooks interface {
	OnApprovalRequested(ctx context.Context, approval protocol.ApprovalRequestDto)
	OnWorkItemChanged(ctx context.Context, item protocol.WorkItemDto, createSCMIssue bool, scmConnectionID *string)
}

// NoopDomainHooks is the default DomainHooks implementation.
type NoopDomainHooks struct{}

func (NoopDomainHooks) OnApprovalRequested(context.Context, protocol.ApprovalRequestDto) {}
func (NoopDomainHooks) OnWorkItemChanged(context.Context, protocol.WorkItemDto, bool, *string) {
}

// ExecBroadcaster pushes real-time work & execution events to connected WebSocket clients
// (implemented directly by gateway.Hub).
type ExecBroadcaster interface {
	BroadcastWorkUpdated(channelID string, payload protocol.ExecWorkUpdatedPayload)
	SendTaskAssignToWorker(channelID, workerDeviceID, ownerUserID string, payload protocol.ExecTaskAssignPayload) (delivered bool)
	SendApprovalRequested(channelID string, approverUserIDs []string, payload protocol.ExecApprovalRequestedPayload)
	SendApprovalDecidedToWorker(channelID, workerDeviceID, ownerUserID string, payload protocol.ExecApprovalDecidedPayload) (delivered bool)
	BroadcastTaskFinished(channelID string, payload protocol.ExecTaskFinishedPayload)
	CloseExecutionStreams(executionID string)
}

// IMBridge defines the IM service methods used by work.Service (implemented directly by *im.Service).
type IMBridge interface {
	GetConversation(ctx context.Context, channelID, convID, userID string) (protocol.ConversationDto, error)
	CanReadConversation(ctx context.Context, channelID, userID string, conv protocol.ConversationDto) (bool, error)
	GetMessageByID(ctx context.Context, channelID, msgID string) (protocol.MessageDto, error)
	PostSystemOrAgentMessage(ctx context.Context, params im.SystemMessageParams) (protocol.MessageDto, error)
	CheckDelegation(ctx context.Context, channelID string, agent protocol.AgentProfileDto, parentExecutionID *string) error
}
