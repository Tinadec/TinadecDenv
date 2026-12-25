package gateway

import (
	"context"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
)

// IMDispatcher routes inbound WebSocket im.send and im.read_ack frames to IM domain logic.
type IMDispatcher interface {
	SendClientMessage(ctx context.Context, channelID, convID, actorID string, input im.SendMessageInput) (protocol.MessageDto, bool, error)
	UpdateReadAck(ctx context.Context, channelID, actorID, convID string, readSeq int64) (int64, error)
}

// DMDispatcher is an optional dispatcher for Official Hub WS im.send / im.read_ack with scope="dm".
type DMDispatcher interface {
	SendDMMessage(ctx context.Context, actorUserID, dmID string, req im.SendDMMessageRequest) (protocol.DmMessageDto, bool, error)
	UpdateDMReadAck(ctx context.Context, actorUserID, dmID string, readSeq int64) (int64, error)
}

// ExecDispatcher routes inbound WebSocket exec.* frames and reconnect outbox replay to work.Service.
type ExecDispatcher interface {
	RenewLease(ctx context.Context, channelID, actorDeviceID string, payload protocol.ExecLeaseRenewPayload) (protocol.TaskExecutionDto, error)
	RequestApproval(ctx context.Context, channelID, actorDeviceID string, payload protocol.ExecApprovalRequestedPayload) (protocol.ExecApprovalRequestedPayload, error)
	DecideApproval(ctx context.Context, channelID, actorID string, payload protocol.ExecApprovalDecidedPayload) (protocol.ExecApprovalDecidedPayload, bool, error)
	FinishTask(ctx context.Context, channelID, actorDeviceID string, payload protocol.ExecTaskFinishedPayload) (protocol.ExecTaskFinishedPayload, error)
	PendingWorkerOutbox(ctx context.Context, channelID, workerDeviceID string) ([]protocol.ExecTaskAssignPayload, []protocol.ExecApprovalDecidedPayload, error)
	AckExecutionDelivered(ctx context.Context, execID string) error
	AckApprovalDelivered(ctx context.Context, approvalID string) error
}

// RtcSignalHandler handles SFU / room signaling (sfu_join, sfu_leave, room-scoped signals) for M3 rtc.
type RtcSignalHandler interface {
	HandleRtcSignal(ctx context.Context, channelID, userID, deviceID string, payload protocol.RtcSignalPayload) error
}

// PresenceHook notifies M3 notify/other subscribers when user presence or focus changes.
type PresenceHook interface {
	OnPresenceChanged(ctx context.Context, channelID, userID string, isOnline bool, activeConvID string)
}

// PresenceHookFunc adapts a plain function to PresenceHook.
type PresenceHookFunc func(ctx context.Context, channelID, userID string, isOnline bool, activeConvID string)

func (f PresenceHookFunc) OnPresenceChanged(ctx context.Context, channelID, userID string, isOnline bool, activeConvID string) {
	if f != nil {
		f(ctx, channelID, userID, isOnline, activeConvID)
	}
}
