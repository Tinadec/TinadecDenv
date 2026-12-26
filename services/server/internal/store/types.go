package store

import (
	"encoding/json"

	"tinadec.dev/denv/server/internal/protocol"
)

// DMMessageBodyMaxBytes is the maximum UTF-8 serialized length of dm_messages.body_json (16 KiB).
const DMMessageBodyMaxBytes = 16384

type UserRecord struct {
	ID            string
	Handle        string
	Email         string
	EmailVerified bool
	PasswordHash  string
	DisplayName   string
	AvatarURL     string
	StatusText    string
	State         protocol.UserState
	CreatedAt     int64
	UpdatedAt     int64
}

type UserProfilePatch struct {
	DisplayName *string
	AvatarURL   *string
	StatusText  *string
}

func (u UserRecord) ToDto() protocol.UserDto {
	return protocol.UserDto{
		ID:            u.ID,
		Handle:        u.Handle,
		Email:         u.Email,
		EmailVerified: u.EmailVerified,
		DisplayName:   u.DisplayName,
		AvatarURL:     u.AvatarURL,
		StatusText:    u.StatusText,
		State:         u.State,
		CreatedAt:     u.CreatedAt,
		UpdatedAt:     u.UpdatedAt,
	}
}

func (u UserRecord) ToSummary() protocol.UserSummaryDto {
	var statusText *string
	if u.StatusText != "" {
		s := u.StatusText
		statusText = &s
	}
	return protocol.UserSummaryDto{
		ID:          u.ID,
		Handle:      u.Handle,
		DisplayName: u.DisplayName,
		AvatarURL:   u.AvatarURL,
		StatusText:  statusText,
	}
}

type SSOIdentityRecord struct {
	Provider  string
	Subject   string
	UserID    string
	Issuer    string
	RawClaims map[string]json.RawMessage
	LinkedAt  int64
}

type AuthSessionRecord struct {
	ID                  string
	UserID              string
	TokenFamilyID       string
	RefreshTokenHash    string
	DeviceID            string
	DeviceName          string
	ClientKind          protocol.ClientKind
	ExpiresAt           int64
	RevokedAt           *int64
	Rotated             bool
	ReplacedBySessionID *string
	CreatedAt           int64
}

type OIDCStateRecord struct {
	State               string
	Provider            string
	CodeChallenge       string
	CodeChallengeMethod string
	RedirectURI         string
	CreatedAt           int64
	ExpiresAt           int64
	ConsumedAt          *int64
}

type FriendsListData struct {
	Friends          []protocol.FriendItemDto
	IncomingRequests []protocol.FriendRequestDto
	OutgoingRequests []protocol.FriendRequestDto
	Blocked          []protocol.UserSummaryDto
}

type DMMessageRecord struct {
	ID          string
	DMID        string
	Seq         int64
	SenderID    string
	ClientMsgID string
	Kind        protocol.DmMessageKind
	BodyJSON    map[string]json.RawMessage
	CreatedAt   int64
	EditedAt    *int64
	RecalledAt  *int64
}

type RegisteredChannelRecord struct {
	ID                string
	OwnerUserID       string
	HostMode          protocol.HostMode
	Name              string
	Description       string
	AvatarURL         string
	EndpointURL       string
	IsPublicListed    bool
	InstancePubkeyHex string
	ChannelSecretHash string
	PlanTier          protocol.PlanTier
	MaxMembers        int32
	MaxWorkerDevices  int32
	RelayEnabled      bool
	AllowLocalAuth    bool
	GraceDays         int32
	LastHeartbeatAt   *int64
	ReportedMembers   int32
	ReportedWorkers   int32
	LicenseExpiresAt  *int64
	CreatedAt         int64
	UpdatedAt         int64
}

func (r RegisteredChannelRecord) ToDto() protocol.RegisteredChannelDto {
	var ep *string
	if r.EndpointURL != "" {
		v := r.EndpointURL
		ep = &v
	}
	return protocol.RegisteredChannelDto{
		ID:             r.ID,
		OwnerUserID:    r.OwnerUserID,
		Name:           r.Name,
		Description:    r.Description,
		HostMode:       r.HostMode,
		EndpointURL:    ep,
		IsPublicListed: r.IsPublicListed,
		PlanTier:       r.PlanTier,
		CreatedAt:      r.CreatedAt,
		UpdatedAt:      r.UpdatedAt,
	}
}

type PublicDirectoryResult struct {
	Channels   []protocol.PublicChannelDto
	Agents     []protocol.PublicAgentCardDto
	NextCursor *string
}

type ChannelRecord struct {
	ID                 string
	SingletonLock      int32
	Name               string
	Description        string
	AvatarURL          string
	DefaultChatStyle   protocol.ChatStyle
	OwnerUserID        string
	QuotaTokenJWT      string
	OfflineLicenseBlob string
	LastOfficialSyncAt int64
	CreatedAt          int64
	UpdatedAt          int64
}

func (c ChannelRecord) ToDto() protocol.ChannelDto {
	var syncAt *int64
	if c.LastOfficialSyncAt > 0 {
		v := c.LastOfficialSyncAt
		syncAt = &v
	}
	var avatarPtr *string
	if c.AvatarURL != "" {
		v := c.AvatarURL
		avatarPtr = &v
	}
	return protocol.ChannelDto{
		ID:                 c.ID,
		Name:               c.Name,
		Description:        c.Description,
		AvatarURL:          avatarPtr,
		DefaultChatStyle:   c.DefaultChatStyle,
		OwnerUserID:        c.OwnerUserID,
		LastOfficialSyncAt: syncAt,
		CreatedAt:          c.CreatedAt,
		UpdatedAt:          c.UpdatedAt,
	}
}

type CreateSingletonChannelParams struct {
	Channel               ChannelRecord
	OwnerMember           ChannelMemberRecord
	DefaultConversationID string // "cnv_general" on selfhost; unique cnv_* on official multi-tenant PG
	DefaultConversation   string // title, e.g. "General"
}

type ChannelPatch struct {
	Name             *string
	Description      *string
	AvatarURL        *string
	DefaultChatStyle *protocol.ChatStyle
}

type ChannelInviteRecord struct {
	ID                     string
	ChannelID              string
	Code                   string
	BaseRole               protocol.InviteRole
	MaxUses                *int32
	UsesCount              int32
	ExpiresAt              *int64
	VisibleConversationIDs []string
	VisibleWorkItemIDs     []string
	CreatedBy              string
	CreatedAt              int64
}

type ChannelMemberRecord struct {
	ChannelID   string
	UserID      string
	Handle      string
	DisplayName string
	AvatarURL   string
	BaseRole    protocol.BaseRole
	RoleTagIDs  []string
	JoinedAt    int64
	UpdatedAt   int64
}

func (m ChannelMemberRecord) ToDto() protocol.ChannelMemberDto {
	tags := m.RoleTagIDs
	if tags == nil {
		tags = []string{}
	}
	return protocol.ChannelMemberDto{
		ChannelID:   m.ChannelID,
		UserID:      m.UserID,
		BaseRole:    m.BaseRole,
		RoleTagIds:  tags,
		DisplayName: m.DisplayName,
		AvatarURL:   m.AvatarURL,
		JoinedAt:    m.JoinedAt,
	}
}

type RoleTagRecord struct {
	ID          string
	ChannelID   string
	Name        string
	ColorHex    string
	Permissions protocol.RolePermissions
	SortOrder   int32
	CreatedAt   int64
}

func (r RoleTagRecord) ToDto() protocol.RoleTagDto {
	return protocol.RoleTagDto{
		ID:          r.ID,
		ChannelID:   r.ChannelID,
		Name:        r.Name,
		ColorHex:    r.ColorHex,
		Permissions: normalizeRolePermissions(r.Permissions),
		SortOrder:   r.SortOrder,
		CreatedAt:   r.CreatedAt,
	}
}

type RoleTagPatch struct {
	Name        *string
	ColorHex    *string
	Permissions *protocol.RolePermissions
	SortOrder   *int32
}

type GuestVisibilityRecord struct {
	UserID          string
	ConversationIDs []string
	WorkItemIDs     []string
	MilestoneIDs    []string
	// Kept for explicit cleanup by administrators, never for authorization.
	UnavailableConversationIDs []string
}

func (g GuestVisibilityRecord) ToDto() protocol.GuestVisibilityDto {
	uid := g.UserID
	return protocol.GuestVisibilityDto{
		UserID:          &uid,
		ConversationIds: nonNilStrings(g.ConversationIDs),
		WorkItemIds:     nonNilStrings(g.WorkItemIDs),
		MilestoneIds:    nonNilStrings(g.MilestoneIDs),
	}
}

type WorkerDeviceRecord struct {
	ID           string
	ChannelID    string
	OwnerUserID  string
	DisplayName  string
	OSPlatform   string
	RoleLabels   []string
	Capabilities map[string]json.RawMessage
	BuddyAgentID *string
	LastSeenAt   *int64
	IsOnline     bool
	CreatedAt    int64
}

func (d WorkerDeviceRecord) ToDto() protocol.WorkerDeviceDto {
	return protocol.WorkerDeviceDto{
		ID:           d.ID,
		ChannelID:    d.ChannelID,
		OwnerUserID:  d.OwnerUserID,
		DisplayName:  d.DisplayName,
		OSPlatform:   d.OSPlatform,
		RoleLabels:   nonNilStrings(d.RoleLabels),
		Capabilities: nonNilRawMap(d.Capabilities),
		BuddyAgentID: d.BuddyAgentID,
		LastSeenAt:   d.LastSeenAt,
		IsOnline:     d.IsOnline,
		CreatedAt:    d.CreatedAt,
	}
}

type AgentProfileRecord struct {
	ID               string
	ChannelID        string
	OwnerUserID      string
	WorkerDeviceID   string
	CoreAgentSlug    string
	Handle           string
	DisplayName      string
	AvatarPetKey     string
	BioCard          map[string]json.RawMessage
	DefaultReplyMode protocol.AgentReplyMode
	ApprovalTarget   protocol.ApprovalTarget
	State            protocol.AgentState
	TrustedPeerIDs   []string
	CreatedAt        int64
	UpdatedAt        int64
}

func (a AgentProfileRecord) ToDto() protocol.AgentProfileDto {
	return protocol.AgentProfileDto{
		ID:               a.ID,
		ChannelID:        a.ChannelID,
		OwnerUserID:      a.OwnerUserID,
		WorkerDeviceID:   a.WorkerDeviceID,
		CoreAgentSlug:    a.CoreAgentSlug,
		Handle:           a.Handle,
		DisplayName:      a.DisplayName,
		AvatarPetKey:     a.AvatarPetKey,
		BioCard:          nonNilRawMap(a.BioCard),
		DefaultReplyMode: a.DefaultReplyMode,
		ApprovalTarget:   a.ApprovalTarget,
		State:            a.State,
		TrustedPeerIds:   a.TrustedPeerIDs,
		CreatedAt:        a.CreatedAt,
		UpdatedAt:        a.UpdatedAt,
	}
}

type AgentProfilePatch struct {
	DisplayName      *string
	AvatarPetKey     *string
	BioCard          map[string]json.RawMessage
	DefaultReplyMode *protocol.AgentReplyMode
	ApprovalTarget   *protocol.ApprovalTarget
	TrustedPeerIDs   *[]string
	State            *protocol.AgentState
}

type PermissionGrantRecord struct {
	ID           string
	ChannelID    string
	SubjectKind  protocol.PermissionSubjectKind
	SubjectID    string
	ResourceKind protocol.PermissionResourceKind
	ResourceID   string
	Actions      []string
	Constraints  map[string]json.RawMessage
	SourcePrompt *string
	CreatedBy    string
	CreatedAt    int64
}

func (g PermissionGrantRecord) ToDto() protocol.PermissionGrantDto {
	id := g.ID
	cid := g.ChannelID
	cb := g.CreatedBy
	ca := g.CreatedAt
	return protocol.PermissionGrantDto{
		ID:           &id,
		ChannelID:    &cid,
		SubjectKind:  g.SubjectKind,
		SubjectID:    g.SubjectID,
		ResourceKind: g.ResourceKind,
		ResourceID:   g.ResourceID,
		Actions:      nonNilStrings(g.Actions),
		Constraints:  nonNilRawMap(g.Constraints),
		SourcePrompt: g.SourcePrompt,
		CreatedBy:    &cb,
		CreatedAt:    &ca,
	}
}

type ConversationRecord struct {
	ConversationMetadata
	SeedChannelMembers bool
	ID                 string
	ChannelID          string
	Kind               protocol.ConversationKind
	Title              string
	AvatarURL          string
	Visibility         protocol.ConversationVisibility
	AutonomousAgentIDs []string
	LastSeq            int64
	LastMessageAt      int64
	LastPreviewText    string
	CreatedBy          string
	CreatedAt          int64
	UpdatedAt          int64
}

type ConversationMemberRecord struct {
	ConversationID string
	MemberKind     protocol.PrincipalKind
	MemberID       string
	Role           string
	ReadSeq        int64
	MentionUnread  int32
	Pinned         bool
	Muted          bool
	JoinedAt       int64
}

type MessageRecord struct {
	Dispatches     []Dispatch
	ID             string
	ChannelID      string
	ConversationID string
	Seq            int64
	SenderKind     protocol.MessageSenderKind
	SenderID       string
	ClientMsgID    string
	ThreadRootID   *string
	ReplyToID      *string
	Kind           protocol.MessageKind
	BodyText       string
	PayloadJSON    map[string]json.RawMessage
	CreatedAt      int64
	EditedAt       *int64
	RecalledAt     *int64
}

func (m MessageRecord) ToDto() protocol.MessageDto {
	return protocol.MessageDto{
		ID:             m.ID,
		ChannelID:      m.ChannelID,
		ConversationID: m.ConversationID,
		Seq:            m.Seq,
		SenderKind:     m.SenderKind,
		SenderID:       m.SenderID,
		ClientMsgID:    m.ClientMsgID,
		ThreadRootID:   m.ThreadRootID,
		ReplyToID:      m.ReplyToID,
		Kind:           m.Kind,
		BodyText:       m.BodyText,
		PayloadJSON:    nonNilRawMap(m.PayloadJSON),
		CreatedAt:      m.CreatedAt,
		EditedAt:       m.EditedAt,
		RecalledAt:     m.RecalledAt,
	}
}

type AttachmentRecord struct {
	ID             string
	ChannelID      string
	UploaderID     string
	FileName       string
	MimeType       string
	SizeBytes      int64
	SHA256Hex      string
	StorageBackend string
	StorageKey     string
	ExternalURL    string
	ScopeKind      protocol.AttachmentScopeKind
	ScopeID        string
	CreatedAt      int64
}

func (a AttachmentRecord) ToDto() protocol.AttachmentDto {
	backend := a.StorageBackend
	if backend == "" {
		backend = "local"
	}
	dto := protocol.AttachmentDto{
		ID:             a.ID,
		ChannelID:      a.ChannelID,
		UploaderID:     a.UploaderID,
		FileName:       a.FileName,
		MimeType:       a.MimeType,
		SizeBytes:      a.SizeBytes,
		SHA256Hex:      a.SHA256Hex,
		ScopeKind:      a.ScopeKind,
		ScopeID:        a.ScopeID,
		CreatedAt:      a.CreatedAt,
		StorageBackend: &backend,
	}
	if a.ExternalURL != "" {
		ext := a.ExternalURL
		dto.ExternalURL = &ext
	}
	return dto
}

type MediaAvatarRecord struct {
	ID             string
	UserID         string
	StorageBackend string
	StorageKey     string
	ExternalURL    string
	ContentType    string
	SizeBytes      int64
	Width          int32
	Height         int32
	SHA256Hex      string
	CreatedAt      int64
}

type AttachmentUploadRecord struct {
	UploadID      string
	ChannelID     string
	UploaderID    string
	FileName      string
	MimeType      string
	TotalSize     int64
	SHA256Hex     *string
	ReceivedBytes int64
	TempPath      string
	CreatedAt     int64
}

type SearchQuery struct {
	ChannelID              string
	Query                  string
	RestrictConversations  bool
	AllowedConversationIDs []string
	RestrictWorkItems      bool
	AllowedWorkItemIDs     []string
	Limit                  int
	Offset                 int
}

type WorkViewsFilter struct {
	Status              *protocol.WorkItemStatus
	AssigneeID          *string
	MilestoneID         *string
	FromTS              *int64
	ToTS                *int64
	Label               *string
	RestrictWorkItems   bool
	AllowedWorkItemIDs  []string
	RestrictMilestones  bool
	AllowedMilestoneIDs []string
}

type WorkViewsResult struct {
	Items        []protocol.WorkItemDto
	Milestones   []protocol.WorkMilestoneDto
	Dependencies []protocol.WorkItemDependencyDto
	SCMLinks     []protocol.ScmWorkLinkDto
}

type WorkMilestoneRecord struct {
	ID         string
	ChannelID  string
	Title      string
	TargetDate int64
	State      protocol.MilestoneState
	CreatedAt  int64
}

func (m WorkMilestoneRecord) ToDto() protocol.WorkMilestoneDto {
	return protocol.WorkMilestoneDto{
		ID:         m.ID,
		ChannelID:  m.ChannelID,
		Title:      m.Title,
		TargetDate: m.TargetDate,
		State:      m.State,
		CreatedAt:  m.CreatedAt,
	}
}

type WorkItemRecord struct {
	ID                   string
	ChannelID            string
	Number               int32
	Title                string
	DescriptionMD        string
	Status               protocol.WorkItemStatus
	Priority             protocol.WorkItemPriority
	AssigneeKind         *protocol.PrincipalKind
	AssigneeID           *string
	ReviewerUserID       *string
	MilestoneID          *string
	StartAt              *int64
	DueAt                *int64
	ProgressPct          int32
	BoardOrder           int32
	SourceConversationID *string
	SourceMessageID      *string
	SourceMessageIDs     []string
	Labels               []string
	CreatedBy            string
	CreatedAt            int64
	UpdatedAt            int64
}

func (w WorkItemRecord) ToDto() protocol.WorkItemDto {
	return protocol.WorkItemDto{
		ID:                   w.ID,
		ChannelID:            w.ChannelID,
		Title:                w.Title,
		DescriptionMD:        w.DescriptionMD,
		Status:               w.Status,
		Priority:             w.Priority,
		AssigneeKind:         w.AssigneeKind,
		AssigneeID:           w.AssigneeID,
		ReviewerUserID:       w.ReviewerUserID,
		MilestoneID:          w.MilestoneID,
		StartAt:              w.StartAt,
		DueAt:                w.DueAt,
		ProgressPct:          w.ProgressPct,
		BoardOrder:           w.BoardOrder,
		Labels:               nonNilStrings(w.Labels),
		SourceConversationID: w.SourceConversationID,
		SourceMessageIds:     w.SourceMessageIDs,
		CreatedBy:            w.CreatedBy,
		CreatedAt:            w.CreatedAt,
		UpdatedAt:            w.UpdatedAt,
	}
}

type WorkItemPatch struct {
	Title          *string
	DescriptionMD  *string
	Status         *protocol.WorkItemStatus
	Priority       *protocol.WorkItemPriority
	AssigneeKind   *protocol.PrincipalKind
	AssigneeID     *string
	ReviewerUserID *string
	MilestoneID    *string
	StartAt        *int64
	DueAt          *int64
	ProgressPct    *int32
	BoardOrder     *int32
	Labels         *[]string
}

type WorkDependencyRecord struct {
	ID            string
	ChannelID     string
	PredecessorID string
	SuccessorID   string
	RelationType  protocol.DependencyRelationType
	CreatedAt     int64
}

func (d WorkDependencyRecord) ToDto() protocol.WorkItemDependencyDto {
	return protocol.WorkItemDependencyDto{
		ID:            d.ID,
		ChannelID:     d.ChannelID,
		PredecessorID: d.PredecessorID,
		SuccessorID:   d.SuccessorID,
		RelationType:  d.RelationType,
		CreatedAt:     d.CreatedAt,
	}
}

type TaskExecutionRecord struct {
	ID                  string
	ChannelID           string
	WorkItemID          *string
	ConversationID      string
	TriggerMessageID    *string
	ParentExecutionID   *string
	AgentID             string
	WorkerDeviceID      string
	RequesterUserID     string
	ApprovalTarget      protocol.ApprovalTarget
	LeaseID             string
	LeaseToken          string
	Phase               protocol.ExecutionPhase
	Status              protocol.ExecutionStatus
	CoreSessionID       *string
	CoreRunID           *string
	ProgressPct         int32
	Prompt              string
	WorkspaceHint       *string
	ResultSummaryMD     *string
	ErrorCode           *string
	ErrorMessage        *string
	LeaseExpiresAt      int64
	DeliveredToWorkerAt *int64
	CreatedAt           int64
	UpdatedAt           int64
}

func (e TaskExecutionRecord) ToDto() protocol.TaskExecutionDto {
	return protocol.TaskExecutionDto{
		ID:               e.ID,
		ChannelID:        e.ChannelID,
		WorkItemID:       e.WorkItemID,
		ConversationID:   e.ConversationID,
		TriggerMessageID: e.TriggerMessageID,
		AgentID:          e.AgentID,
		WorkerDeviceID:   e.WorkerDeviceID,
		RequesterUserID:  e.RequesterUserID,
		ApprovalTarget:   e.ApprovalTarget,
		LeaseID:          e.LeaseID,
		Phase:            e.Phase,
		Status:           e.Status,
		CoreSessionID:    e.CoreSessionID,
		CoreRunID:        e.CoreRunID,
		ProgressPct:      e.ProgressPct,
		ResultSummaryMD:  e.ResultSummaryMD,
		LeaseExpiresAt:   e.LeaseExpiresAt,
		CreatedAt:        e.CreatedAt,
		UpdatedAt:        e.UpdatedAt,
	}
}

type ApprovalRequestRecord struct {
	ID                     string
	ChannelID              string
	ExecutionID            string
	ConversationID         string
	WorkItemID             *string
	CardMessageID          string
	CorePermissionReqID    string
	CoreApprovalID         *string
	ToolName               string
	ParamsSummary          map[string]json.RawMessage
	RiskLevel              protocol.ApprovalRiskLevel
	EligibleApproverIDs    []string
	Status                 protocol.ApprovalStatusValue
	Decision               *protocol.ApprovalDecisionValue
	DecisionScope          *protocol.ApprovalScopeValue
	DecisionReason         *string
	DecisionIdempotencyKey *string
	DecidedByUserID        *string
	DecidedAt              *int64
	DeliveredToWorkerAt    *int64
	CreatedAt              int64
}

func (a ApprovalRequestRecord) ToDto() protocol.ApprovalRequestDto {
	return protocol.ApprovalRequestDto{
		ID:                  a.ID,
		ChannelID:           a.ChannelID,
		ExecutionID:         a.ExecutionID,
		ConversationID:      a.ConversationID,
		WorkItemID:          a.WorkItemID,
		CorePermissionReqID: a.CorePermissionReqID,
		CoreApprovalID:      a.CoreApprovalID,
		ToolName:            a.ToolName,
		ParamsSummary:       nonNilRawMap(a.ParamsSummary),
		RiskLevel:           a.RiskLevel,
		EligibleApproverIds: nonNilStrings(a.EligibleApproverIDs),
		Status:              a.Status,
		Decision:            a.Decision,
		DecidedByUserID:     a.DecidedByUserID,
		DecisionReason:      a.DecisionReason,
		DecidedAt:           a.DecidedAt,
		CreatedAt:           a.CreatedAt,
	}
}
