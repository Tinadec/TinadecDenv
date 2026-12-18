package canvas

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Supported spatial object kinds (exact parity with SpatialBoardCoordinator.cs).
const (
	KindWork      = "work"
	KindSection   = "section"
	KindSticky    = "sticky"
	KindText      = "text"
	KindDrawing   = "drawing"
	KindMedia     = "media"
	KindConnector = "connector"
	KindBoard     = "board"
)

// Actor kinds for board mutations and comments.
const (
	ActorHuman = "human"
	ActorAI    = "ai"
)

// Board sync modes between Office personal boards and Denv multiplayer boards.
const (
	SyncModeLocal         = "local"
	SyncModePublished     = "published"
	SyncModeBidirectional = "bidirectional"
)

// Machine-readable error & rejection codes matching SpatialBoardCoordinator.cs plus AI politeness guards.
const (
	CodeInvalidObjectID     = "invalid_object_id"
	CodeInvalidObjectKind   = "invalid_object_kind"
	CodeParentCycleDetected = "parent_cycle_detected"
	CodeBoardPropsInvalid   = "board_props_invalid"
	CodeHumanDragConflict   = "human_drag_conflict"
	CodeAIProposalRequired  = "ai_proposal_required"
	CodeBoardNotFound       = "board_not_found"
	CodeValidationError     = "validation_error"
)

// Sentinel errors.
var (
	ErrBoardNotFound     = errors.New("canvas: board not found")
	ErrBoardAlreadyExist = errors.New("canvas: board already exists")
	ErrCommentNotFound   = errors.New("canvas: comment pin not found")
	ErrObjectNotFound    = errors.New("canvas: object not found")
	ErrInvalidInput      = errors.New("canvas: invalid input")
)

// ValidationError is returned when an atomic batch-level invariant fails
// (e.g., ForbiddenBoardPropKeys -> code "board_props_invalid").
type ValidationError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *ValidationError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// AsValidationError unwraps err into *ValidationError if present.
func AsValidationError(err error) (*ValidationError, bool) {
	var ve *ValidationError
	if errors.As(err, &ve) && ve != nil {
		return ve, true
	}
	return nil, false
}

// LwwTimestamp is a logical LWW timestamp ordered by Lamport ascending, then ordinal WriterID.
type LwwTimestamp struct {
	Lamport  int64  `json:"lamport"`
	WriterID string `json:"writer_id"`
}

// Board owner kinds aligned with canvas.schema.ts CanvasOwnerKind.
const (
	OwnerKindProject  = "project"
	OwnerKindChannel  = "channel"
	OwnerKindSpace    = "space"
	OwnerKindPersonal = "personal"
)

// BoardRecord is the first-class spatial canvas document header keyed by board_id (NOT session_id).
type BoardRecord struct {
	BoardID             string `json:"board_id"`
	OwnerKind           string `json:"owner_kind"` // project | channel | space | personal
	SpaceID             string `json:"space_id"`
	ProjectID           string `json:"project_id,omitempty"`
	ChannelID           string `json:"channel_id,omitempty"`
	Title               string `json:"title"`
	OwnerUserID         string `json:"owner_user_id,omitempty"`
	SourceNodeID        string `json:"source_node_id,omitempty"`
	SourceOfficeBoardID string `json:"source_office_board_id,omitempty"`
	SyncMode            string `json:"sync_mode"` // local | published | bidirectional
	Seq                 int64  `json:"seq"`
	Archived            bool   `json:"archived"`
	CreatedAtUnixMs     int64  `json:"created_at_unix_ms"`
	UpdatedAtUnixMs     int64  `json:"updated_at_unix_ms"`
}

// CreateBoardRequest defines parameters to create a new board document.
type CreateBoardRequest struct {
	BoardID             string `json:"board_id,omitempty"`
	OwnerKind           string `json:"owner_kind,omitempty"`
	SpaceID             string `json:"space_id"`
	ProjectID           string `json:"project_id,omitempty"`
	ChannelID           string `json:"channel_id,omitempty"`
	Title               string `json:"title"`
	OwnerUserID         string `json:"owner_user_id,omitempty"`
	SourceNodeID        string `json:"source_node_id,omitempty"`
	SourceOfficeBoardID string `json:"source_office_board_id,omitempty"`
	SyncMode            string `json:"sync_mode,omitempty"`
}

// BoardObject is the authoritative object projection on a multiplayer spatial canvas.
type BoardObject struct {
	ID              string                     `json:"id"`
	Kind            string                     `json:"kind"`
	ParentID        *string                    `json:"parent_id"`
	SortKey         string                     `json:"sort_key"`
	X               float64                    `json:"x"`
	Y               float64                    `json:"y"`
	Width           float64                    `json:"width"`
	Height          float64                    `json:"height"`
	Rotation        float64                    `json:"rotation"`
	Props           map[string]json.RawMessage `json:"props"`
	PropTimestamps  map[string]LwwTimestamp    `json:"prop_timestamps"`
	Deleted         bool                       `json:"deleted"`
	DeletedTs       *LwwTimestamp              `json:"deleted_ts,omitempty"`
	UpdatedAtUnixMs int64                      `json:"updated_at_unix_ms"`
}

// PropertyOp is a property-level LWW mutation operation for one object on a board.
type PropertyOp struct {
	BoardID      string                     `json:"board_id,omitempty"`
	ClientOpID   string                     `json:"client_op_id"`
	ObjectID     string                     `json:"object_id"`
	Kind         *string                    `json:"kind,omitempty"`
	ParentID     *string                    `json:"parent_id,omitempty"`
	HasParentID  bool                       `json:"has_parent_id,omitempty"`
	SortKey      *string                    `json:"sort_key,omitempty"`
	X            *float64                   `json:"x,omitempty"`
	Y            *float64                   `json:"y,omitempty"`
	Width        *float64                   `json:"width,omitempty"`
	Height       *float64                   `json:"height,omitempty"`
	Rotation     *float64                   `json:"rotation,omitempty"`
	Props        map[string]json.RawMessage `json:"props,omitempty"`
	Timestamps   map[string]LwwTimestamp    `json:"timestamps,omitempty"`
	Deleted      *bool                      `json:"deleted,omitempty"`
	DeletedTs    *LwwTimestamp              `json:"deleted_ts,omitempty"`
	ActorRole    string                     `json:"actor_role,omitempty"`
	ProposalOnly *bool                      `json:"proposal_only,omitempty"`
}

// AIWritePolicy governs AI polite canvas writes:
//   - AI NEVER silently overwrites an element currently locked or dragged by a human.
//   - By default (AllowDirectMutation == false), new AI elements are tagged into the proposal
//     layer (props.proposal=true, props.proposal_status="pending", default kind "sticky"),
//     and modifying existing non-proposal human elements is rejected unless they reside inside
//     an explicitly authorized TargetSectionID.
type AIWritePolicy struct {
	ProposalSectionID       string   `json:"proposal_section_id,omitempty"`
	AllowedTargetSectionIDs []string `json:"allowed_target_section_ids,omitempty"`
	AllowDirectMutation     bool     `json:"allow_direct_mutation,omitempty"`
}

// OpsRequest submits a batched set of property-level LWW operations to a board.
type OpsRequest struct {
	BoardID       string         `json:"board_id,omitempty"`
	ClientID      string         `json:"client_id"`
	BaseSeq       int64          `json:"base_seq"`
	ActorKind     string         `json:"actor_kind,omitempty"` // human | ai (default: human)
	AIWritePolicy *AIWritePolicy `json:"ai_write_policy,omitempty"`
	Ops           []PropertyOp   `json:"ops"`
}

// RejectedOp describes an individual operation rejected during batch application.
type RejectedOp struct {
	ClientOpID string `json:"client_op_id"`
	ObjectID   string `json:"object_id"`
	Code       string `json:"code"`
	Message    string `json:"message"`
}

// OpsResponse is the authoritative result of applying a batch of LWW operations.
type OpsResponse struct {
	BoardID       string                 `json:"board_id"`
	Seq           int64                  `json:"seq"`
	AcceptedOpIDs []string               `json:"accepted_op_ids"`
	RejectedOps   []RejectedOp           `json:"rejected_ops"`
	Objects       map[string]BoardObject `json:"objects"`
}

// CommentReply is a threaded reply on a comment pin.
type CommentReply struct {
	ReplyID         string   `json:"reply_id"`
	AuthorID        string   `json:"author_id"`
	AuthorName      string   `json:"author_name"`
	AuthorKind      string   `json:"author_kind"` // human | ai
	Body            string   `json:"body"`
	Mentions        []string `json:"mentions"`
	CreatedAtUnixMs int64    `json:"created_at_unix_ms"`
}

// CommentPin is a spatial comment thread anchored to a board coordinate or object.
type CommentPin struct {
	PinID           string         `json:"pin_id"`
	BoardID         string         `json:"board_id"`
	ObjectID        *string        `json:"object_id"`
	X               float64        `json:"x"`
	Y               float64        `json:"y"`
	AuthorID        string         `json:"author_id"`
	AuthorName      string         `json:"author_name"`
	AuthorKind      string         `json:"author_kind"` // human | ai
	Body            string         `json:"body"`
	Mentions        []string       `json:"mentions"`
	Replies         []CommentReply `json:"replies"`
	Resolved        bool           `json:"resolved"`
	CreatedAtUnixMs int64          `json:"created_at_unix_ms"`
	UpdatedAtUnixMs int64          `json:"updated_at_unix_ms"`
}

// CreateCommentRequest creates a comment pin on a board.
type CreateCommentRequest struct {
	PinID      string   `json:"pin_id,omitempty"`
	ObjectID   *string  `json:"object_id,omitempty"`
	X          float64  `json:"x"`
	Y          float64  `json:"y"`
	AuthorID   string   `json:"author_id,omitempty"`
	AuthorName string   `json:"author_name,omitempty"`
	AuthorKind string   `json:"author_kind,omitempty"`
	Body       string   `json:"body"`
	Mentions   []string `json:"mentions,omitempty"`
}

// ReplyCommentRequest appends a reply to an existing comment pin.
type ReplyCommentRequest struct {
	ReplyID    string   `json:"reply_id,omitempty"`
	AuthorID   string   `json:"author_id,omitempty"`
	AuthorName string   `json:"author_name,omitempty"`
	AuthorKind string   `json:"author_kind,omitempty"`
	Body       string   `json:"body"`
	Mentions   []string `json:"mentions,omitempty"`
}

// PatchCommentRequest updates mutable fields on a comment pin.
type PatchCommentRequest struct {
	Body        *string  `json:"body,omitempty"`
	Mentions    []string `json:"mentions,omitempty"`
	HasMentions bool     `json:"has_mentions,omitempty"`
	Resolved    *bool    `json:"resolved,omitempty"`
	X           *float64 `json:"x,omitempty"`
	Y           *float64 `json:"y,omitempty"`
	ObjectID    *string  `json:"object_id,omitempty"`
	HasObjectID bool     `json:"has_object_id,omitempty"`
}

// Viewport describes a collaborator's canvas camera position and zoom.
type Viewport struct {
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Zoom float64 `json:"zoom"`
}

// Collaborator describes live human or AI presence on a spatial board.
type Collaborator struct {
	ClientID          string    `json:"client_id"`
	DisplayName       string    `json:"display_name"`
	Color             string    `json:"color"`
	Role              string    `json:"role"` // human | ai
	AgentInstanceID   *string   `json:"agent_instance_id,omitempty"`
	Status            string    `json:"status,omitempty"`
	CursorX           *float64  `json:"cursor_x,omitempty"`
	CursorY           *float64  `json:"cursor_y,omitempty"`
	Selection         []string  `json:"selection"`
	DraggingObjectIDs []string  `json:"dragging_object_ids,omitempty"`
	Viewport          *Viewport `json:"viewport,omitempty"`
	ActiveTool        string    `json:"active_tool,omitempty"`
	FollowingClientID *string   `json:"following_client_id,omitempty"`
	UpdatedAtUnixMs   int64     `json:"updated_at_unix_ms"`
}

// PresencePatch applies incremental updates to a connected collaborator's presence.
type PresencePatch struct {
	ClientID             string    `json:"client_id,omitempty"`
	DisplayName          string    `json:"display_name,omitempty"`
	Color                string    `json:"color,omitempty"`
	Status               string    `json:"status,omitempty"`
	CursorX              *float64  `json:"cursor_x,omitempty"`
	CursorY              *float64  `json:"cursor_y,omitempty"`
	ClearCursor          bool      `json:"clear_cursor,omitempty"`
	Selection            []string  `json:"selection,omitempty"`
	HasSelection         bool      `json:"has_selection,omitempty"`
	DraggingObjectIDs    []string  `json:"dragging_object_ids,omitempty"`
	HasDraggingObjectIDs bool      `json:"has_dragging_object_ids,omitempty"`
	Viewport             *Viewport `json:"viewport,omitempty"`
	ActiveTool           string    `json:"active_tool,omitempty"`
	FollowingClientID    *string   `json:"following_client_id,omitempty"`
	HasFollowingClientID bool      `json:"has_following_client_id,omitempty"`
}

// BoardSnapshot is the full authoritative board state + active collaborators keyed by board_id.
type BoardSnapshot struct {
	BoardID             string                 `json:"board_id"`
	OwnerKind           string                 `json:"owner_kind"`
	SpaceID             string                 `json:"space_id"`
	ProjectID           string                 `json:"project_id,omitempty"`
	ChannelID           string                 `json:"channel_id,omitempty"`
	Title               string                 `json:"title"`
	SyncMode            string                 `json:"sync_mode"`
	SourceNodeID        string                 `json:"source_node_id,omitempty"`
	SourceOfficeBoardID string                 `json:"source_office_board_id,omitempty"`
	Seq                 int64                  `json:"seq"`
	Objects             map[string]BoardObject `json:"objects"`
	Comments            []CommentPin           `json:"comments"`
	Collaborators       []Collaborator         `json:"collaborators"`
	CreatedAtUnixMs     int64                  `json:"created_at_unix_ms"`
	UpdatedAtUnixMs     int64                  `json:"updated_at_unix_ms"`
}

// OpLogEntry represents one persisted batch in `canvas_ops` for incremental delta sync.
type OpLogEntry struct {
	BoardID         string       `json:"board_id"`
	Seq             int64        `json:"seq"`
	ClientID        string       `json:"client_id"`
	ActorKind       string       `json:"actor_kind"`
	Ops             []PropertyOp `json:"ops"`
	AcceptedOpIDs   []string     `json:"accepted_op_ids"`
	CreatedAtUnixMs int64        `json:"created_at_unix_ms"`
}

// PublishBoardRequest publishes or bidirectionally syncs an Office personal board into Denv.
type PublishBoardRequest struct {
	BoardID             string        `json:"board_id,omitempty"`
	SpaceID             string        `json:"space_id"`
	ProjectID           string        `json:"project_id,omitempty"`
	ChannelID           string        `json:"channel_id,omitempty"`
	Title               string        `json:"title"`
	OwnerUserID         string        `json:"owner_user_id,omitempty"`
	SourceNodeID        string        `json:"source_node_id"`
	SourceOfficeBoardID string        `json:"source_office_board_id"`
	Bidirectional       bool          `json:"bidirectional"`
	Objects             []BoardObject `json:"objects,omitempty"`
	Comments            []CommentPin  `json:"comments,omitempty"`
}

// SyncPullResponse returns incremental op-log entries since a client's last known seq,
// or a full snapshot when since_seq == 0.
type SyncPullResponse struct {
	BoardID  string         `json:"board_id"`
	FromSeq  int64          `json:"from_seq"`
	HeadSeq  int64          `json:"head_seq"`
	Entries  []OpLogEntry   `json:"entries"`
	Snapshot *BoardSnapshot `json:"snapshot,omitempty"`
}

// NormalizeActorKind returns "ai" if kind matches "ai" (case-insensitive), else "human".
func NormalizeActorKind(kind string) string {
	if strings.EqualFold(strings.TrimSpace(kind), ActorAI) {
		return ActorAI
	}
	return ActorHuman
}

// NormalizeOwnerKind resolves a valid CanvasOwnerKind (project | channel | space | personal).
func NormalizeOwnerKind(kind, projectID, channelID string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case OwnerKindProject:
		return OwnerKindProject
	case OwnerKindChannel:
		return OwnerKindChannel
	case OwnerKindSpace:
		return OwnerKindSpace
	case OwnerKindPersonal:
		return OwnerKindPersonal
	}
	if strings.TrimSpace(projectID) != "" {
		return OwnerKindProject
	}
	if strings.TrimSpace(channelID) != "" {
		return OwnerKindChannel
	}
	return OwnerKindSpace
}

// NormalizeSyncMode normalizes a board sync mode to local|published|bidirectional.
func NormalizeSyncMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case SyncModePublished:
		return SyncModePublished
	case SyncModeBidirectional:
		return SyncModeBidirectional
	default:
		return SyncModeLocal
	}
}
