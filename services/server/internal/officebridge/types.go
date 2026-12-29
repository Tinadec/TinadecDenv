package officebridge

import (
	"encoding/json"
	"errors"
	"net/http"
)

// Domain errors with HTTP status codes and machine-readable codes.
type BridgeError struct {
	HTTPStatus int
	Code       string
	Message    string
}

func (e *BridgeError) Error() string {
	if e == nil {
		return ""
	}
	return e.Code + ": " + e.Message
}

var (
	ErrNodeNotFound           = &BridgeError{HTTPStatus: http.StatusNotFound, Code: "office_node_not_found", Message: "Office node not found"}
	ErrNodeUnbound            = &BridgeError{HTTPStatus: http.StatusServiceUnavailable, Code: "office_node_unbound", Message: "No TinadecOffice node is bound to this space. Bind your local TinadecOffice to enable AI companions."}
	ErrNodeOffline            = &BridgeError{HTTPStatus: http.StatusServiceUnavailable, Code: "office_node_offline", Message: "The owning TinadecOffice node is currently offline."}
	ErrNodePaused             = &BridgeError{HTTPStatus: http.StatusServiceUnavailable, Code: "office_node_paused", Message: "AI routing on this TinadecOffice node is currently paused by an administrator."}
	ErrNodeRevoked            = &BridgeError{HTTPStatus: http.StatusUnauthorized, Code: "office_node_revoked", Message: "This TinadecOffice node token has been revoked."}
	ErrTokenExpired           = &BridgeError{HTTPStatus: http.StatusUnauthorized, Code: "office_node_token_expired", Message: "This TinadecOffice node token has expired."}
	ErrCompanionNotFound      = &BridgeError{HTTPStatus: http.StatusNotFound, Code: "companion_not_found", Message: "Synced companion not found"}
	ErrAmbiguousCompanion     = &BridgeError{HTTPStatus: http.StatusConflict, Code: "ambiguous_companion", Message: "Multiple synced companions match this identifier across nodes; specify node_id explicitly."}
	ErrCompanionPaused        = &BridgeError{HTTPStatus: http.StatusServiceUnavailable, Code: "companion_paused", Message: "This AI companion is currently paused."}
	ErrCompanionNotSynced     = &BridgeError{HTTPStatus: http.StatusServiceUnavailable, Code: "companion_not_synced", Message: "This AI companion is not synced to this space."}
	ErrInvalidPairingCode     = &BridgeError{HTTPStatus: http.StatusBadRequest, Code: "invalid_pairing_code", Message: "Pairing code is invalid or already used."}
	ErrPairingCodeExpired     = &BridgeError{HTTPStatus: http.StatusGone, Code: "pairing_code_expired", Message: "Pairing code has expired."}
	ErrPairingRateLimited     = &BridgeError{HTTPStatus: http.StatusTooManyRequests, Code: "pairing_rate_limited", Message: "Too many pairing attempts. Please retry later."}
	ErrPairingLockedOut       = &BridgeError{HTTPStatus: http.StatusTooManyRequests, Code: "pairing_locked_out", Message: "Pairing temporarily locked after consecutive failed attempts."}
	ErrUnauthorizedNode       = &BridgeError{HTTPStatus: http.StatusUnauthorized, Code: "unauthorized_office_node", Message: "Invalid office node credentials."}
	ErrForbidden              = &BridgeError{HTTPStatus: http.StatusForbidden, Code: "forbidden", Message: "Access denied."}
	ErrSpaceAccessDenied      = &BridgeError{HTTPStatus: http.StatusForbidden, Code: "space_access_denied", Message: "Space does not belong to the authenticated channel."}
	ErrSpaceNotFound          = &BridgeError{HTTPStatus: http.StatusNotFound, Code: "space_not_found", Message: "Space not found."}
	ErrConversationAccess     = &BridgeError{HTTPStatus: http.StatusForbidden, Code: "conversation_access_denied", Message: "Conversation does not belong to this space or caller lacks access."}
	ErrTokenQueryForbidden    = &BridgeError{HTTPStatus: http.StatusBadRequest, Code: "token_query_forbidden", Message: "Passing bearer tokens in URL query parameters is forbidden; use Authorization: Bearer header or ?ticket=."}
	ErrInvalidSSETicket       = &BridgeError{HTTPStatus: http.StatusUnauthorized, Code: "invalid_sse_ticket", Message: "SSE ticket is invalid, expired, or already used."}
	ErrSessionRevoked         = &BridgeError{HTTPStatus: http.StatusUnauthorized, Code: "session_revoked", Message: "User session has been revoked or expired."}
	ErrOriginNotAllowed       = &BridgeError{HTTPStatus: http.StatusForbidden, Code: "origin_not_allowed", Message: "WebSocket Origin is not allowed."}
	ErrRPCTimeout             = &BridgeError{HTTPStatus: http.StatusGatewayTimeout, Code: "office_rpc_timeout", Message: "Timed out waiting for response from TinadecOffice node."}
	ErrValidation             = &BridgeError{HTTPStatus: http.StatusBadRequest, Code: "validation_error", Message: "Invalid request parameters."}
	ErrUnsupportedStoreDriver = &BridgeError{HTTPStatus: http.StatusInternalServerError, Code: "office_bridge_store_unsupported", Message: "Office bridge requires a shared SQLite or PostgreSQL store backend."}
	ErrDispatchNotFound       = &BridgeError{HTTPStatus: http.StatusNotFound, Code: "dispatch_not_found", Message: "Active dispatch not found in this space."}
	ErrDiffApprovalNotFound   = &BridgeError{HTTPStatus: http.StatusNotFound, Code: "diff_approval_not_found", Message: "Diff approval record not found in this space."}
	ErrDiffApprovalExpired    = &BridgeError{HTTPStatus: http.StatusGone, Code: "diff_approval_expired", Message: "Diff approval has expired and can no longer be approved."}
	ErrDiffHashMismatch       = &BridgeError{HTTPStatus: http.StatusConflict, Code: "diff_hash_mismatch", Message: "Diff approval base_sha256 or diff_sha256 does not match the recorded snapshot."}
	ErrDiffNonceMismatch      = &BridgeError{HTTPStatus: http.StatusConflict, Code: "diff_nonce_mismatch", Message: "Diff approval nonce does not match the recorded snapshot."}
	ErrInvalidFilePath        = &BridgeError{HTTPStatus: http.StatusBadRequest, Code: "invalid_file_path", Message: "File path must be a normalized relative workspace path without traversal segments."}
	ErrWorkThreadNotFound     = &BridgeError{HTTPStatus: http.StatusNotFound, Code: "work_thread_not_found", Message: "Work thread not found."}
	ErrGateNotFound           = &BridgeError{HTTPStatus: http.StatusNotFound, Code: "interaction_gate_not_found", Message: "Interaction gate not found."}
	ErrGateExpired            = &BridgeError{HTTPStatus: http.StatusGone, Code: "interaction_gate_expired", Message: "Interaction gate has expired and can no longer be decided."}
	ErrGateNonceMismatch      = &BridgeError{HTTPStatus: http.StatusConflict, Code: "interaction_gate_nonce_mismatch", Message: "Interaction gate nonce does not match the recorded snapshot."}
	ErrGateAlreadyDecided     = &BridgeError{HTTPStatus: http.StatusConflict, Code: "interaction_gate_already_decided", Message: "Interaction gate has already been decided with a different outcome."}
	ErrGuestAccessDenied      = &BridgeError{HTTPStatus: http.StatusForbidden, Code: "guest_access_denied", Message: "Guests have zero visibility into workspace nodes, work threads, and interaction gates."}
	ErrRemoteToolFailed       = &BridgeError{HTTPStatus: http.StatusBadGateway, Code: "remote_tool_failed", Message: "Remote tool invocation failed."}
	ErrP2PTargetOffline       = &BridgeError{HTTPStatus: http.StatusServiceUnavailable, Code: "p2p_target_offline", Message: "Target node for P2P signaling is offline."}
)

func NewBridgeError(status int, code, msg string) *BridgeError {
	return &BridgeError{HTTPStatus: status, Code: code, Message: msg}
}

func AsBridgeError(err error) (*BridgeError, bool) {
	var be *BridgeError
	if errors.As(err, &be) && be != nil {
		return be, true
	}
	return nil, false
}

// --- Wire Envelope & Frame Types ---

const (
	FrameTypePing                      = "ping"
	FrameTypePong                      = "pong"
	FrameTypeNodeHello                 = "node.hello"
	FrameTypeNodeWelcome               = "node.welcome"
	FrameTypeNodePaused                = "node.paused"
	FrameTypeNodeRevoked               = "node.revoked"
	FrameTypeNodeUnbind                = "node.unbind"
	FrameTypeRosterSync                = "roster.sync"
	FrameTypeCompanionCreate           = "companion.create"
	FrameTypeCompanionCreated          = "companion.created"
	FrameTypeChatDispatch              = "chat.dispatch"
	FrameTypeChatThinking              = "chat.thinking"
	FrameTypeChatDelta                 = "chat.delta"
	FrameTypeChatWorkSession           = "chat.work_session"
	FrameTypeChatRecruitment           = "chat.recruitment"
	FrameTypeChatToolEvent             = "chat.tool_event"
	FrameTypeChatCancel                = "chat.cancel"
	FrameTypeChatDiffApproval          = "chat.diff_approval"
	FrameTypeChatComplete              = "chat.complete"
	FrameTypeChatError                 = "chat.error"
	FrameTypeGroupAddCompanion         = "group.add_companion"
	FrameTypeRecruitmentDecision       = "recruitment.decision"
	FrameTypeRecruitmentDecisionResult = "recruitment.decision_result"
	FrameTypeDiffDecision              = "diff.decision"
	FrameTypeDiffDecisionResult        = "diff.decision_result"

	// Unified Node Bus v4 frames (Doc 02)
	FrameTypeNodeManifestSync         = "node.manifest_sync"
	FrameTypeSessionDispatch          = "session.dispatch"
	FrameTypeSessionSteer             = "session.steer"
	FrameTypeSessionCancel            = "session.cancel"
	FrameTypeSessionArchive           = "session.archive"
	FrameTypeSessionDelta             = "session.delta"
	FrameTypeSessionProgress          = "session.progress"
	FrameTypeSessionArtifact          = "session.artifact"
	FrameTypeSessionComplete          = "session.complete"
	FrameTypeSessionError             = "session.error"
	FrameTypeInteractionGateRequested = "interaction.gate_requested"
	FrameTypeInteractionGateDecided   = "interaction.gate_decided"
	FrameTypeInteractionGateResult    = "interaction.gate_result"
	FrameTypeToolRemoteInvoke         = "tool.remote_invoke"
	FrameTypeToolRemoteResult         = "tool.remote_result"
	FrameTypeP2POffer                 = "p2p.offer"
	FrameTypeP2PAnswer                = "p2p.answer"
	FrameTypeP2PICE                   = "p2p.ice"

	// Bidirectional Local Partner Group <-> Denv Channel Bridge & Opt-in Live2D Bundle Sync
	FrameTypeChannelBridgeOpen      = "channel.bridge.open"
	FrameTypeChannelBridgeOpened    = "channel.bridge.opened"
	FrameTypeChannelBridgeMessage   = "channel.bridge.message"
	FrameTypeChannelBridgeTopicSync = "channel.bridge.topic_sync"
	FrameTypeChannelBridgeClose     = "channel.bridge.close"
	FrameTypeCompanionLive2dSync    = "companion.live2d_bundle.sync"
)

// Strict safety caps for inbound Office node tool traces and inline diffs (Phase 2 Pillar 5.1).
const (
	MaxToolEventsPerDispatch  = 64
	MaxToolNameLen            = 128
	MaxToolArgsPreviewLen     = 1024
	MaxToolArgsPreviewLines   = 24
	MaxToolOutputPreviewLen   = 2048
	MaxToolOutputPreviewLines = 40
	MaxUnifiedDiffLen         = 32768
	MaxUnifiedDiffLines       = 400
	MaxDiffSummaryLen         = 512
	MaxDiffApprovalsPerTurn   = 16
	DefaultDiffApprovalTTLMs  = int64(15 * 60 * 1000)
	MaxDiffApprovalTTLMs      = int64(24 * 60 * 60 * 1000)
)

type WireEnvelope struct {
	Type    string          `json:"type"`
	ID      string          `json:"id,omitempty"`
	TS      int64           `json:"ts"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// --- REST & Domain DTOs ---

type PairingCodeDto struct {
	Code      string `json:"code"`
	SpaceID   string `json:"space_id"`
	ServerURL string `json:"server_url"`
	WSURL     string `json:"ws_url"`
	ExpiresAt int64  `json:"expires_at"`
	CreatedAt int64  `json:"created_at"`
}

type SSETicketDto struct {
	Ticket    string `json:"ticket"`
	JTI       string `json:"jti"`
	UserID    string `json:"user_id"`
	SpaceID   string `json:"space_id"`
	SessionID string `json:"session_id,omitempty"`
	Scope     string `json:"scope"`
	ExpiresAt int64  `json:"expires_at"`
	EventsURL string `json:"events_url"`
}

// SSETicketInfo contains the validated claims bound to a consumed single-use SSE ticket.
type SSETicketInfo struct {
	JTI            string
	ChannelID      string
	UserID         string
	SpaceID        string
	SessionID      string
	SessionVersion int
	Scope          string
	ExpiresAt      int64
}

type PairNodeRequest struct {
	Code            string   `json:"code"`
	NodeName        string   `json:"node_name"`
	HostLabel       string   `json:"host_label,omitempty"`
	GatewayURL      string   `json:"gateway_url,omitempty"`
	Version         string   `json:"version,omitempty"`
	NodeKind        string   `json:"node_kind,omitempty"`
	OS              string   `json:"os,omitempty"`
	Arch            string   `json:"arch,omitempty"`
	ProtocolVersion int      `json:"protocol_version,omitempty"`
	Capabilities    []string `json:"capabilities,omitempty"`
}

type PairNodeResponse struct {
	NodeID              string `json:"node_id"`
	NodeToken           string `json:"node_token"`
	SpaceID             string `json:"space_id"`
	SpaceName           string `json:"space_name"`
	WSURL               string `json:"ws_url"`
	HeartbeatIntervalMs int64  `json:"heartbeat_interval_ms"`
}

type OfficeNodeDto struct {
	NodeID               string               `json:"node_id"`
	NodeName             string               `json:"node_name"`
	HostLabel            string               `json:"host_label"`
	GatewayURL           string               `json:"gateway_url"`
	SpaceID              string               `json:"space_id"`
	OwnerUserID          string               `json:"owner_user_id,omitempty"`
	NodeKind             string               `json:"node_kind,omitempty"`
	Ring                 string               `json:"ring,omitempty"`
	ProbeJSON            json.RawMessage      `json:"probe,omitempty"`
	ProviderProxyEnabled bool                 `json:"provider_proxy_enabled,omitempty"`
	ToolsHand            []string             `json:"tools_hand,omitempty"`
	OS                   string               `json:"os,omitempty"`
	Arch                 string               `json:"arch,omitempty"`
	ProtocolVersion      int                  `json:"protocol_version,omitempty"`
	Capabilities         []string             `json:"capabilities,omitempty"`
	TokenCreatedAt       int64                `json:"token_created_at,omitempty"`
	TokenExpiresAt       int64                `json:"token_expires_at,omitempty"`
	RevokedAt            int64                `json:"revoked_at,omitempty"`
	TokenGeneration      int                  `json:"token_generation,omitempty"`
	Online               bool                 `json:"online"`
	Paused               bool                 `json:"paused"`
	Version              string               `json:"version"`
	LastSeenAt           int64                `json:"last_seen_at"`
	CreatedAt            int64                `json:"created_at"`
	SyncedCompanionCount int                  `json:"synced_companion_count"`
	Companions           []SyncedCompanionDto `json:"companions,omitempty"`
}

type SyncedCompanionDto struct {
	CompanionID     string   `json:"companion_id"`
	NodeID          string   `json:"node_id"`
	NodeName        string   `json:"node_name,omitempty"`
	HostLabel       string   `json:"host_label,omitempty"`
	SpaceID         string   `json:"space_id"`
	Name            string   `json:"name"`
	Avatar          string   `json:"avatar"`
	RoleSummary     string   `json:"role_summary"`
	Capabilities    []string `json:"capabilities"`
	Online          bool     `json:"online"`
	Paused          bool     `json:"paused"`
	RecruitmentMode string   `json:"recruitment_mode"`
	SyncEnabled     bool     `json:"sync_enabled"`
	UpdatedAt       int64    `json:"updated_at"`
}

type RemoteCreateCompanionRequest struct {
	Name            string `json:"name"`
	RoleSummary     string `json:"role_summary,omitempty"`
	Persona         string `json:"persona,omitempty"`
	Avatar          string `json:"avatar,omitempty"`
	Model           string `json:"model,omitempty"`
	RecruitmentMode string `json:"recruitment_mode,omitempty"`
}

type DispatchHistoryItem struct {
	MessageID  string `json:"message_id,omitempty"`
	SenderName string `json:"sender_name"`
	SenderKind string `json:"sender_kind"`
	Text       string `json:"text"`
	CreatedAt  int64  `json:"created_at"`
}

type DispatchInput struct {
	ExecutionID      string                `json:"-"`
	ChannelID        string                `json:"channel_id,omitempty"`
	SpaceID          string                `json:"space_id"`
	NodeID           string                `json:"node_id,omitempty"`
	ConversationID   string                `json:"conversation_id"`
	ConversationKind string                `json:"conversation_kind"` // dm | group | channel | topic
	TopicID          string                `json:"topic_id,omitempty"`
	CompanionID      string                `json:"companion_id"`
	SenderUserID     string                `json:"sender_user_id"`
	SenderName       string                `json:"sender_name"`
	MessageID        string                `json:"message_id,omitempty"`
	Text             string                `json:"text"`
	History          []DispatchHistoryItem `json:"history,omitempty"`
	QueueIfOffline   bool                  `json:"queue_if_offline,omitempty"`
}

type DispatchResult struct {
	DispatchID  string `json:"dispatch_id"`
	NodeID      string `json:"node_id"`
	CompanionID string `json:"companion_id"`
	Status      string `json:"status"`
}

type RecruitmentCardDto struct {
	EventID           string `json:"event_id"`
	Kind              string `json:"kind"`   // pull | recruit
	Status            string `json:"status"` // applied | pending_approval | approved | rejected | undone
	ActorCompanionID  string `json:"actor_companion_id"`
	TargetCompanionID string `json:"target_companion_id,omitempty"`
	TargetName        string `json:"target_name"`
	TargetAvatar      string `json:"target_avatar,omitempty"`
	RoleSummary       string `json:"role_summary,omitempty"`
	ConversationID    string `json:"conversation_id,omitempty"`
	TopicID           string `json:"topic_id,omitempty"`
	CanUndo           bool   `json:"can_undo"`
	CreatedAt         string `json:"created_at,omitempty"`
}

type RecruitmentDecisionRequest struct {
	ChannelID      string `json:"channel_id,omitempty"`
	EventID        string `json:"event_id"`
	NodeID         string `json:"node_id"`
	CompanionID    string `json:"companion_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	TopicID        string `json:"topic_id,omitempty"`
	Action         string `json:"action"` // approve | reject | undo
	ActorUserID    string `json:"actor_user_id,omitempty"`
}

type WorkSessionCardDto struct {
	SessionID string          `json:"session_id"`
	Title     string          `json:"title,omitempty"`
	Status    string          `json:"status"`
	Summary   string          `json:"summary,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// --- WS Frame Payloads ---

type NodeHelloPayload struct {
	NodeID          string   `json:"node_id"`
	NodeName        string   `json:"node_name,omitempty"`
	HostLabel       string   `json:"host_label,omitempty"`
	GatewayURL      string   `json:"gateway_url,omitempty"`
	Version         string   `json:"version,omitempty"`
	ProtocolVersion int      `json:"protocol_version,omitempty"`
	NodeKind        string   `json:"node_kind,omitempty"`
	OS              string   `json:"os,omitempty"`
	Arch            string   `json:"arch,omitempty"`
	Capabilities    []string `json:"capabilities,omitempty"`
}

type NodeWelcomePayload struct {
	NodeID              string `json:"node_id"`
	SpaceID             string `json:"space_id"`
	Paused              bool   `json:"paused"`
	HeartbeatIntervalMs int64  `json:"heartbeat_interval_ms"`
}

type RosterCompanionPayload struct {
	CompanionID     string   `json:"companion_id"`
	Name            string   `json:"name"`
	Avatar          string   `json:"avatar"`
	RoleSummary     string   `json:"role_summary"`
	Capabilities    []string `json:"capabilities"`
	Online          bool     `json:"online"`
	Paused          bool     `json:"paused"`
	RecruitmentMode string   `json:"recruitment_mode"`
	SyncEnabled     *bool    `json:"sync_enabled,omitempty"`
}

type RosterSyncPayload struct {
	SpaceID    string                   `json:"space_id,omitempty"`
	Full       bool                     `json:"full"`
	Companions []RosterCompanionPayload `json:"companions"`
}

type CompanionCreatePayload struct {
	SpaceID           string `json:"space_id"`
	RequestedByUserID string `json:"requested_by_user_id,omitempty"`
	Name              string `json:"name"`
	RoleSummary       string `json:"role_summary,omitempty"`
	Persona           string `json:"persona,omitempty"`
	Avatar            string `json:"avatar,omitempty"`
	Model             string `json:"model,omitempty"`
	RecruitmentMode   string `json:"recruitment_mode,omitempty"`
}

type CompanionCreatedPayload struct {
	OK                bool                    `json:"ok"`
	Code              string                  `json:"code,omitempty"`
	Message           string                  `json:"message,omitempty"`
	CorrelationID     string                  `json:"correlation_id,omitempty"`
	RequestedByUserID string                  `json:"requested_by_user_id,omitempty"`
	SpaceID           string                  `json:"space_id,omitempty"`
	NodeID            string                  `json:"node_id,omitempty"`
	Companion         *RosterCompanionPayload `json:"companion,omitempty"`
}

type ChatDispatchPayload struct {
	DispatchID       string                `json:"dispatch_id"`
	SpaceID          string                `json:"space_id"`
	ConversationID   string                `json:"conversation_id"`
	ConversationKind string                `json:"conversation_kind"`
	TopicID          string                `json:"topic_id,omitempty"`
	CompanionID      string                `json:"companion_id"`
	SenderUserID     string                `json:"sender_user_id"`
	SenderName       string                `json:"sender_name"`
	MessageID        string                `json:"message_id,omitempty"`
	Text             string                `json:"text"`
	History          []DispatchHistoryItem `json:"history,omitempty"`
}

type ChatThinkingPayload struct {
	DispatchID     string `json:"dispatch_id"`
	ConversationID string `json:"conversation_id"`
	TopicID        string `json:"topic_id,omitempty"`
	CompanionID    string `json:"companion_id"`
	Status         string `json:"status"` // thinking | tool_call
	Summary        string `json:"summary,omitempty"`
	ToolName       string `json:"tool_name,omitempty"`
	CallID         string `json:"call_id,omitempty"`
}

type ChatDeltaPayload struct {
	DispatchID     string `json:"dispatch_id"`
	ConversationID string `json:"conversation_id"`
	TopicID        string `json:"topic_id,omitempty"`
	CompanionID    string `json:"companion_id"`
	Delta          string `json:"delta"`
	Seq            int    `json:"seq"`
}

type ChatWorkSessionPayload struct {
	DispatchID     string          `json:"dispatch_id"`
	ConversationID string          `json:"conversation_id"`
	TopicID        string          `json:"topic_id,omitempty"`
	CompanionID    string          `json:"companion_id"`
	SessionID      string          `json:"session_id"`
	Title          string          `json:"title,omitempty"`
	Status         string          `json:"status"`
	Summary        string          `json:"summary,omitempty"`
	Payload        json.RawMessage `json:"payload,omitempty"`
}

type ChatRecruitmentPayload struct {
	DispatchID     string             `json:"dispatch_id"`
	ConversationID string             `json:"conversation_id"`
	TopicID        string             `json:"topic_id,omitempty"`
	CompanionID    string             `json:"companion_id"`
	Event          RecruitmentCardDto `json:"event"`
}

type GroupAddCompanionPayload struct {
	DispatchID     string `json:"dispatch_id,omitempty"`
	ConversationID string `json:"conversation_id"`
	TopicID        string `json:"topic_id,omitempty"`
	CompanionID    string `json:"companion_id"`
	CompanionName  string `json:"companion_name"`
	Avatar         string `json:"avatar,omitempty"`
	RoleSummary    string `json:"role_summary,omitempty"`
}

type ChatCompletePayload struct {
	DispatchID        string               `json:"dispatch_id"`
	ConversationID    string               `json:"conversation_id"`
	TopicID           string               `json:"topic_id,omitempty"`
	CompanionID       string               `json:"companion_id"`
	Text              string               `json:"text"`
	WorkSessions      []WorkSessionCardDto `json:"work_sessions,omitempty"`
	RecruitmentEvents []RecruitmentCardDto `json:"recruitment_events,omitempty"`
	ToolTrace         []ToolTraceEntry     `json:"tool_trace,omitempty"`
	DiffApprovals     []DiffApprovalDto    `json:"diff_approvals,omitempty"`
}

// ToolTraceEntry is a strictly bounded plain-text record of an agent tool call persisted on the message.
type ToolTraceEntry struct {
	ToolCallID    string `json:"tool_call_id"`
	ToolName      string `json:"tool_name"`
	Phase         string `json:"phase"`  // start | progress | completed | failed | cancelled
	Status        string `json:"status"` // running | ok | error | cancelled
	ArgsPreview   string `json:"args_preview,omitempty"`
	OutputPreview string `json:"output_preview,omitempty"`
	DurationMs    int64  `json:"duration_ms,omitempty"`
	ErrorMessage  string `json:"error_message,omitempty"`
	Seq           int    `json:"seq,omitempty"`
	TimestampMs   int64  `json:"ts,omitempty"`
}

type ChatToolEventPayload struct {
	DispatchID     string `json:"dispatch_id"`
	SpaceID        string `json:"space_id,omitempty"`
	ConversationID string `json:"conversation_id"`
	TopicID        string `json:"topic_id,omitempty"`
	CompanionID    string `json:"companion_id"`
	NodeID         string `json:"node_id,omitempty"`
	ToolCallID     string `json:"tool_call_id"`
	ToolName       string `json:"tool_name"`
	Phase          string `json:"phase"`
	Status         string `json:"status"`
	ArgsPreview    string `json:"args_preview,omitempty"`
	OutputPreview  string `json:"output_preview,omitempty"`
	DurationMs     int64  `json:"duration_ms,omitempty"`
	ErrorMessage   string `json:"error_message,omitempty"`
	Seq            int    `json:"seq,omitempty"`
	TimestampMs    int64  `json:"ts,omitempty"`
}

type ChatCancelPayload struct {
	DispatchID     string `json:"dispatch_id"`
	SpaceID        string `json:"space_id"`
	ConversationID string `json:"conversation_id"`
	TopicID        string `json:"topic_id,omitempty"`
	CompanionID    string `json:"companion_id"`
	CancelledBy    string `json:"cancelled_by"`
	Reason         string `json:"reason,omitempty"`
}

type CancelDispatchResult struct {
	OK               bool   `json:"ok"`
	DispatchID       string `json:"dispatch_id"`
	SpaceID          string `json:"space_id"`
	ConversationID   string `json:"conversation_id,omitempty"`
	Status           string `json:"status"`
	AlreadyCancelled bool   `json:"already_cancelled,omitempty"`
	NotifiedNode     bool   `json:"notified_node"`
}

type DiffApprovalDto struct {
	ApprovalID            string `json:"approval_id"`
	SpaceID               string `json:"space_id"`
	ChannelID             string `json:"channel_id,omitempty"`
	ConversationID        string `json:"conversation_id"`
	TopicID               string `json:"topic_id,omitempty"`
	DispatchID            string `json:"dispatch_id"`
	NodeID                string `json:"node_id"`
	CompanionID           string `json:"companion_id,omitempty"`
	WorkspaceID           string `json:"workspace_id,omitempty"`
	FilePath              string `json:"file_path"`
	UnifiedDiff           string `json:"unified_diff"`
	RiskLevel             string `json:"risk_level"` // low | medium | high
	Summary               string `json:"summary,omitempty"`
	BaseSHA256            string `json:"base_sha256"`
	DiffSHA256            string `json:"diff_sha256"`
	ExpiresAt             int64  `json:"expires_at"`
	Nonce                 string `json:"nonce"`
	Decision              string `json:"decision"` // pending | approved | rejected | expired
	DecidedBy             string `json:"decided_by,omitempty"`
	DecidedAt             int64  `json:"decided_at,omitempty"`
	DecisionReason        string `json:"decision_reason,omitempty"`
	DeliveredToNodeAt     int64  `json:"delivered_to_node_at,omitempty"`
	ApplyStatus           string `json:"apply_status,omitempty"`
	ApplyError            string `json:"apply_error,omitempty"`
	CreatedAt             int64  `json:"created_at"`
	UpdatedAt             int64  `json:"updated_at"`
}

type ChatDiffApprovalPayload struct {
	ApprovalID     string `json:"approval_id"`
	DispatchID     string `json:"dispatch_id"`
	SpaceID        string `json:"space_id,omitempty"`
	ConversationID string `json:"conversation_id"`
	TopicID        string `json:"topic_id,omitempty"`
	CompanionID    string `json:"companion_id"`
	WorkspaceID    string `json:"workspace_id,omitempty"`
	FilePath       string `json:"file_path"`
	UnifiedDiff    string `json:"unified_diff"`
	RiskLevel      string `json:"risk_level,omitempty"`
	Summary        string `json:"summary,omitempty"`
	BaseSHA256     string `json:"base_sha256"`
	DiffSHA256     string `json:"diff_sha256"`
	ExpiresAt      int64  `json:"expires_at,omitempty"`
	Nonce          string `json:"nonce,omitempty"`
}

type DiffDecisionRequest struct {
	ChannelID          string `json:"channel_id,omitempty"`
	SpaceID            string `json:"space_id,omitempty"`
	ApprovalID         string `json:"approval_id,omitempty"`
	Action             string `json:"action"` // approve | reject
	Reason             string `json:"reason,omitempty"`
	ExpectedBaseSHA256 string `json:"expected_base_sha256,omitempty"`
	ExpectedDiffSHA256 string `json:"expected_diff_sha256,omitempty"`
	Nonce              string `json:"nonce,omitempty"`
	IdempotencyKey     string `json:"idempotency_key,omitempty"`
	ActorUserID        string `json:"actor_user_id,omitempty"`
}

type DiffDecisionResult struct {
	OK             bool            `json:"ok"`
	Applied        bool            `json:"applied"`
	AlreadyDecided bool            `json:"already_decided"`
	NotifiedNode   bool            `json:"notified_node"`
	Approval       DiffApprovalDto `json:"approval"`
}

type DiffDecisionPayload struct {
	ApprovalID     string `json:"approval_id"`
	SpaceID        string `json:"space_id"`
	ConversationID string `json:"conversation_id"`
	DispatchID     string `json:"dispatch_id"`
	WorkspaceID    string `json:"workspace_id,omitempty"`
	FilePath       string `json:"file_path"`
	BaseSHA256     string `json:"base_sha256"`
	DiffSHA256     string `json:"diff_sha256"`
	Nonce          string `json:"nonce"`
	ExpiresAt      int64  `json:"expires_at"`
	Decision       string `json:"decision"` // approved | rejected
	DecidedBy      string `json:"decided_by"`
	DecidedAt      int64  `json:"decided_at"`
	Reason         string `json:"reason,omitempty"`
}

type DiffDecisionResultPayload struct {
	ApprovalID   string `json:"approval_id"`
	OK           bool   `json:"ok"`
	ApplyStatus  string `json:"apply_status"` // applied | hash_mismatch | expired | rejected | error
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

type ChatErrorPayload struct {
	DispatchID     string `json:"dispatch_id"`
	ConversationID string `json:"conversation_id"`
	TopicID        string `json:"topic_id,omitempty"`
	CompanionID    string `json:"companion_id"`
	Code           string `json:"code"`
	Message        string `json:"message"`
}

type RecruitmentDecisionPayload struct {
	EventID        string `json:"event_id"`
	Action         string `json:"action"`
	ActorUserID    string `json:"actor_user_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	TopicID        string `json:"topic_id,omitempty"`
}

type RecruitmentDecisionResultPayload struct {
	OK      bool                `json:"ok"`
	Code    string              `json:"code,omitempty"`
	Message string              `json:"message,omitempty"`
	Event   *RecruitmentCardDto `json:"event,omitempty"`
}

// --- Live Client SSE Event ---

// SSEEvent and its data are immutable once published. Only concurrent live
// readers of the same publication share the encoded frame.
type SSEEvent struct {
	frame          *liveSSEFrame
	EventID        string `json:"event_id"`
	Sequence       int64  `json:"sequence"`
	Event          string `json:"event"`
	SpaceID        string `json:"space_id"`
	ConversationID string `json:"conversation_id,omitempty"`
	DispatchID     string `json:"dispatch_id,omitempty"`
	Data           any    `json:"data"`
	TS             int64  `json:"ts"`
}
