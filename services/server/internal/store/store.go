package store

import (
	"context"
	"encoding/json"

	"tinadec.dev/denv/server/internal/protocol"
)

type Lifecycle interface {
	Migrate(ctx context.Context) error
	Close() error
	Mode() protocol.HostMode
}

type AuthStore interface {
	CreateUser(ctx context.Context, user UserRecord) (UserRecord, error)
	GetUserByID(ctx context.Context, userID string) (UserRecord, error)
	GetUserByIdentifier(ctx context.Context, identifier string) (UserRecord, error)
	UpdateUserProfile(ctx context.Context, userID string, patch UserProfilePatch, now int64) (UserRecord, error)
	UpsertSSOIdentity(ctx context.Context, identity SSOIdentityRecord, newUser UserRecord) (UserRecord, error)
	CreateAuthSession(ctx context.Context, sess AuthSessionRecord) error
	GetAuthSessionByID(ctx context.Context, sessionID string) (AuthSessionRecord, error)
	RotateAuthSession(ctx context.Context, oldRefreshTokenHash string, newSess AuthSessionRecord, now int64) (AuthSessionRecord, error)
	RevokeAuthSession(ctx context.Context, sessionID, refreshTokenHash string, now int64) error
	SaveOIDCState(ctx context.Context, rec OIDCStateRecord) error
	ConsumeOIDCState(ctx context.Context, state, provider string, now int64) (OIDCStateRecord, error)
}

type InstanceStateStore interface {
	GetInstanceKV(ctx context.Context, key string) (string, error)
	SetInstanceKV(ctx context.Context, key, value string, now int64) error
}

type HubStore interface {
	ListFriends(ctx context.Context, userID string) (FriendsListData, error)
	CreateOrDedupFriendRequest(ctx context.Context, requesterID, targetUserID, newReqID string, now int64) (protocol.FriendRequestDto, bool, error)
	UpdateFriendRequest(ctx context.Context, reqID, actorUserID string, action protocol.FriendRequestAction, now int64) (protocol.FriendRequestDto, error)
	CreateDmConversationIdempotent(ctx context.Context, kind protocol.DmKind, memberIDs []string, newDmID string, now int64) (protocol.DmConversationDto, bool, error)
	ListDmConversations(ctx context.Context, userID string) ([]protocol.DmConversationDto, error)
	GetDmConversation(ctx context.Context, dmID string) (protocol.DmConversationDto, error)
	IsDmMember(ctx context.Context, dmID, userID string) (bool, error)
	InsertDmMessageIdempotent(ctx context.Context, msg DMMessageRecord) (protocol.DmMessageDto, bool, error)
	ListDmMessages(ctx context.Context, dmID string, afterSeq, beforeSeq *int64, limit int) (protocol.DmMessagesPageResponse, error)
	// UpdateDmReadAck returns the persisted cursor, bounded by the committed DM tail.
	UpdateDmReadAck(ctx context.Context, dmID, userID string, readSeq int64) (int64, error)
	RegisterChannel(ctx context.Context, rec RegisteredChannelRecord) (RegisteredChannelRecord, error)
	GetRegisteredChannel(ctx context.Context, channelID string) (RegisteredChannelRecord, error)
	UpdateChannelHeartbeat(ctx context.Context, channelID, instancePubkeyHex string, reportedMembers, reportedWorkers int32, now int64) (RegisteredChannelRecord, error)
	EntitleRegisteredChannel(ctx context.Context, channelID string, planTier protocol.PlanTier, maxMembers, maxWorkers int32, relayEnabled, allowLocalAuth bool, graceDays int32, licenseExpiresAt *int64, now int64) (RegisteredChannelRecord, error)
	SearchPublicDirectory(ctx context.Context, q string, kind protocol.DirectoryKind, cursor string, limit int) (PublicDirectoryResult, error)
}

type ChannelStore interface {
	GetChannel(ctx context.Context, channelID string) (ChannelRecord, error)
	GetSingletonChannel(ctx context.Context) (ChannelRecord, error)
	CreateChannelSingleton(ctx context.Context, params CreateSingletonChannelParams) (ChannelRecord, error)
	UpdateChannel(ctx context.Context, channelID string, patch ChannelPatch, now int64) (ChannelRecord, error)
	UpdateChannelLicenseState(ctx context.Context, channelID, quotaJWT, offlineLicenseBlob string, lastSyncAt, now int64) error
	CreateInvite(ctx context.Context, inv ChannelInviteRecord) (ChannelInviteRecord, error)
	GetInviteByCode(ctx context.Context, code string) (ChannelInviteRecord, error)
	JoinChannelWithQuotaCheck(ctx context.Context, channelID, inviteCode string, member ChannelMemberRecord, maxMembers int32, now int64) (ChannelMemberRecord, ChannelRecord, error)
	GetChannelMember(ctx context.Context, channelID, userID string) (ChannelMemberRecord, error)
	ListChannelMembers(ctx context.Context, channelID string) ([]ChannelMemberRecord, error)
	CountChannelMembers(ctx context.Context, channelID string) (int32, error)
}

type PermStore interface {
	ListRoleTags(ctx context.Context, channelID string) ([]protocol.RoleTagDto, error)
	CreateRoleTag(ctx context.Context, rec RoleTagRecord) (protocol.RoleTagDto, error)
	PatchRoleTag(ctx context.Context, channelID, roleID string, patch RoleTagPatch) (protocol.RoleTagDto, error)
	AssignMemberRoleTags(ctx context.Context, channelID, userID string, roleIDs []string) error
	ReplaceGuestVisibility(ctx context.Context, channelID, userID string, convIDs, workItemIDs, milestoneIDs []string, createdBy string, now int64) (GuestVisibilityUpdate, error)
	GetGuestVisibility(ctx context.Context, channelID, userID string) (GuestVisibilityRecord, error)
	ListWorkerDevices(ctx context.Context, channelID string) ([]protocol.WorkerDeviceDto, error)
	CountWorkerDevices(ctx context.Context, channelID string) (int32, error)
	RegisterWorkerDeviceWithQuotaCheck(ctx context.Context, dev WorkerDeviceRecord, maxWorkers int32) (protocol.WorkerDeviceDto, error)
	DeleteWorkerDevice(ctx context.Context, channelID, deviceID string) error
	UpdateWorkerDevicePresence(ctx context.Context, channelID, deviceID string, online bool, seenAt int64) error
	ListAgentProfiles(ctx context.Context, channelID string) ([]protocol.AgentProfileDto, error)
	GetAgentProfile(ctx context.Context, channelID, agentID string) (protocol.AgentProfileDto, error)
	GetAgentProfileByHandle(ctx context.Context, channelID, handle string) (protocol.AgentProfileDto, error)
	CreateAgentProfile(ctx context.Context, rec AgentProfileRecord) (protocol.AgentProfileDto, error)
	PatchAgentProfile(ctx context.Context, channelID, agentID string, patch AgentProfilePatch, now int64) (protocol.AgentProfileDto, error)
	ListPermissionGrants(ctx context.Context, channelID string, subjectKind *protocol.PermissionSubjectKind, subjectID *string) ([]protocol.PermissionGrantDto, error)
	ReplacePermissionGrants(ctx context.Context, channelID string, targetType protocol.PermissionTargetType, targetID string, sourcePrompt *string, grants []PermissionGrantRecord, createdBy string, now int64) ([]protocol.PermissionGrantDto, error)
}

type IMStore interface {
	ListConversations(ctx context.Context, channelID, userID string) ([]protocol.ConversationDto, error)
	CreateConversation(ctx context.Context, conv ConversationRecord, members []ConversationMemberRecord) (protocol.ConversationDto, error)
	GetConversation(ctx context.Context, channelID, convID, userID string) (protocol.ConversationDto, error)
	IsConversationMember(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string) (bool, error)
	ListUserConversationMemberships(ctx context.Context, channelID, userID string) (map[string]struct{}, error)
	InsertMessageIdempotent(ctx context.Context, msg MessageRecord, mentionedUserIDs []string) (protocol.MessageDto, bool, error)
	ListMessages(ctx context.Context, channelID, convID string, afterSeq, beforeSeq *int64, limit int) (protocol.MessagesPageResponse, error)
	ListMessagesAroundSeq(ctx context.Context, channelID, convID string, aroundSeq int64, limit int) (protocol.MessagesPageResponse, error)
	GetMessageByID(ctx context.Context, channelID, msgID string) (protocol.MessageDto, error)
	UpdateMessageBody(ctx context.Context, channelID, msgID, bodyText string, payloadJSON map[string]json.RawMessage, editedAt int64) (protocol.MessageDto, error)
	UpdateMessagePayload(ctx context.Context, channelID, msgID string, payloadJSON map[string]json.RawMessage) (protocol.MessageDto, error)
	RecallMessage(ctx context.Context, channelID, msgID string, recalledAt int64) (protocol.MessageDto, error)
	ToggleMessageReaction(ctx context.Context, channelID, messageID, userID, emoji string, now int64) (protocol.ReactionToggleDto, error)
	ListMessageReactions(ctx context.Context, channelID string, messageIDs []string) (MessageReactions, error)
	UpdateReadAck(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string, readSeq int64) error
	SetConversationNotificationPref(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID, pref string, now int64) error
	GetConversationNotificationPref(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string) (string, error)
	SetConversationPinned(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string, pinned bool, now int64) error
	MarkInboxItemsRead(ctx context.Context, channelID, userID string, itemIDs []string, readAt int64) (int, error)
	ListReadInboxItemIDs(ctx context.Context, channelID, userID string) (map[string]int64, error)
	GetThread(ctx context.Context, channelID, convID, rootMsgID string, afterSeq *int64, limit int) (protocol.ThreadResponse, error)
	SearchMessages(ctx context.Context, query SearchQuery) ([]protocol.MessageDto, error)
	SearchWorkItems(ctx context.Context, query SearchQuery) ([]protocol.WorkItemDto, error)
	SearchAttachments(ctx context.Context, query SearchQuery) ([]protocol.AttachmentDto, error)
	GetAttachmentBySHA256(ctx context.Context, channelID, sha256Hex string) (AttachmentRecord, error)
	CreateAttachment(ctx context.Context, att AttachmentRecord) (protocol.AttachmentDto, error)
	GetAttachmentByID(ctx context.Context, channelID, attID string) (AttachmentRecord, error)
	CreateAttachmentUpload(ctx context.Context, up AttachmentUploadRecord) error
	GetAttachmentUpload(ctx context.Context, channelID, uploadID string) (AttachmentUploadRecord, error)
	UpdateAttachmentUpload(ctx context.Context, uploadID string, receivedBytes int64, sha256Hex *string) error
	DeleteAttachmentUpload(ctx context.Context, uploadID string) error
	CreateMediaAvatar(ctx context.Context, rec MediaAvatarRecord) error
	GetMediaAvatarByID(ctx context.Context, id string) (MediaAvatarRecord, error)
	ListMediaAvatarsByUser(ctx context.Context, userID string) ([]MediaAvatarRecord, error)
	DeleteMediaAvatar(ctx context.Context, id string) error
}

type WorkStore interface {
	QueryWorkViews(ctx context.Context, channelID string, filter WorkViewsFilter) (WorkViewsResult, error)
	CreateWorkItemSequential(ctx context.Context, item WorkItemRecord) (protocol.WorkItemDto, error)
	GetWorkItem(ctx context.Context, channelID, itemID string) (protocol.WorkItemDto, error)
	PatchWorkItem(ctx context.Context, channelID, itemID string, patch WorkItemPatch, now int64) (protocol.WorkItemDto, error)
	CreateWorkDependencyChecked(ctx context.Context, dep WorkDependencyRecord) (protocol.WorkItemDependencyDto, error)
	DeleteWorkDependency(ctx context.Context, channelID, depID string) error
	ListWorkMilestones(ctx context.Context, channelID string) ([]protocol.WorkMilestoneDto, error)
	CreateWorkMilestone(ctx context.Context, m WorkMilestoneRecord) (protocol.WorkMilestoneDto, error)
}

type ExecStore interface {
	CreateTaskExecution(ctx context.Context, exec TaskExecutionRecord) (protocol.TaskExecutionDto, error)
	GetTaskExecution(ctx context.Context, channelID, execID string) (TaskExecutionRecord, error)
	GetExecutionAncestors(ctx context.Context, channelID, execID string) ([]TaskExecutionRecord, error)
	ListPendingExecutionsForWorker(ctx context.Context, channelID, workerDeviceID string) ([]TaskExecutionRecord, error)
	MarkExecutionDeliveredToWorker(ctx context.Context, execID string, deliveredAt int64) error
	RenewExecutionLease(ctx context.Context, execID, leaseToken string, phase protocol.ExecutionPhase, coreSessionID, coreRunID *string, progressPct *int32, newExpiresAt, now int64) (TaskExecutionRecord, error)
	FinishTaskExecution(ctx context.Context, execID string, status protocol.ExecutionTerminalStatus, coreSessionID, coreRunID *string, resultSummaryMD string, errCode, errMsg *string, now int64) (TaskExecutionRecord, error)
	SweepExpiredLeases(ctx context.Context, now int64) ([]TaskExecutionRecord, error)
	CreateApprovalRequest(ctx context.Context, req ApprovalRequestRecord) (protocol.ApprovalRequestDto, error)
	GetApprovalRequest(ctx context.Context, channelID, approvalID string) (ApprovalRequestRecord, error)
	ListUndeliveredApprovalsForWorker(ctx context.Context, channelID, workerDeviceID string) ([]ApprovalRequestRecord, error)
	DecideApprovalIdempotent(ctx context.Context, channelID, approvalID string, decision protocol.ApprovalDecisionValue, scope *protocol.ApprovalScopeValue, reason *string, idempotencyKey, decidedBy string, now int64) (ApprovalRequestRecord, bool, error)
	MarkApprovalDeliveredToWorker(ctx context.Context, approvalID string, deliveredAt int64) error
}

// Store is the unified persistence interface implemented by pgstore.PGStore and sqlitestore.SQLiteStore.
type Store interface {
	Dispatches() *DispatchQueue
	Lifecycle
	AuthStore
	InstanceStateStore
	HubStore
	ChannelStore
	PermStore
	IMStore
	WorkStore
	ExecStore
}
