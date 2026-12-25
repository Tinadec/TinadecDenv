package perm

// AccessTier represents Notion-style 5-tier access levels.
type AccessTier string

const (
	AccessNone    AccessTier = "none"
	AccessView    AccessTier = "view"
	AccessComment AccessTier = "comment"
	AccessSuggest AccessTier = "suggest"
	AccessEdit    AccessTier = "edit"
	AccessAdmin   AccessTier = "admin"
)

func AccessTierRank(t AccessTier) int {
	switch t {
	case AccessView:
		return 1
	case AccessComment:
		return 2
	case AccessSuggest:
		return 3
	case AccessEdit:
		return 4
	case AccessAdmin:
		return 5
	default:
		return 0
	}
}

func ValidAccessTier(t string) bool {
	switch AccessTier(t) {
	case "", AccessNone, AccessView, AccessComment, AccessSuggest, AccessEdit, AccessAdmin:
		return true
	default:
		return false
	}
}

// SecurityLevel ranks Jira/Linear-style confidentiality levels.
func SecurityLevelRank(lvl string) int {
	switch lvl {
	case "", "public":
		return 0
	case "internal":
		return 1
	case "restricted":
		return 2
	case "confidential":
		return 3
	default:
		return 1
	}
}

// PolicyTraceStep records one evaluation layer for explainability UI.
type PolicyTraceStep struct {
	Layer   string `json:"layer"`
	Matched bool   `json:"matched"`
	Effect  string `json:"effect,omitempty"`
	Detail  string `json:"detail"`
	RuleID  string `json:"rule_id,omitempty"`
}

// PolicyDecision is the unified auditable result emitted by EvaluatePolicy.
type PolicyDecision struct {
	Allowed          bool              `json:"allowed"`
	Effect           string            `json:"effect"` // "allow" | "deny"
	AccessLevel      AccessTier        `json:"access_level"`
	RequiresApproval bool              `json:"requires_approval"`
	ApproverCount    int               `json:"approver_count,omitempty"`
	ReasonCode       string            `json:"reason_code"`
	MatchedLayer     string            `json:"matched_layer"`
	MatchedRuleID    string            `json:"matched_rule_id,omitempty"`
	Explanation      string            `json:"explanation"`
	Trace            []PolicyTraceStep `json:"trace"`
}

// PolicyRequest describes a single authorization check.
type PolicyRequest struct {
	ChannelID      string `json:"channel_id"`
	ActorUserID    string `json:"actor_user_id"`
	AgentID        string `json:"agent_id,omitempty"`
	ResourceKind   string `json:"resource_kind"`
	ResourceID     string `json:"resource_id"`
	Action         string `json:"action"`
	RequiredTier   string `json:"required_tier,omitempty"`
	ParentKind     string `json:"parent_kind,omitempty"`
	ParentID       string `json:"parent_id,omitempty"`
	SecurityLevel  string `json:"security_level,omitempty"`
	EstimatedToken int64  `json:"estimated_tokens,omitempty"`
	EstimatedCents int64  `json:"estimated_cents,omitempty"`
}

// ResourcePolicyDto configures unified visibility, inheritance, lock, security & IM/doc protections.
type ResourcePolicyDto struct {
	ChannelID            string         `json:"channel_id"`
	ResourceKind         string         `json:"resource_kind"`
	ResourceID           string         `json:"resource_id"`
	ParentKind           string         `json:"parent_kind"`
	ParentID             string         `json:"parent_id"`
	InheritParent        bool           `json:"inherit_parent"`
	IsPrivate            bool           `json:"is_private"`
	IsLocked             bool           `json:"is_locked"`
	SecurityLevel        string         `json:"security_level"`
	DefaultAccessLevel   string         `json:"default_access_level"`
	ProtectedContent     bool           `json:"protected_content"`
	WatermarkEnabled     bool           `json:"watermark_enabled"`
	AllowExport          bool           `json:"allow_export"`
	SlowmodeSeconds      int            `json:"slowmode_seconds"`
	AllowEveryoneMention bool           `json:"allow_everyone_mention"`
	OwnerUserID          string         `json:"owner_user_id"`
	Conditions           map[string]any `json:"conditions"`
	UpdatedBy            string         `json:"updated_by"`
	UpdatedAt            int64          `json:"updated_at"`
}

// ResourceOverrideDto represents a 3-state ACL override entry (allow | deny | inherit).
type ResourceOverrideDto struct {
	ID           string         `json:"id"`
	ChannelID    string         `json:"channel_id"`
	ResourceKind string         `json:"resource_kind"`
	ResourceID   string         `json:"resource_id"`
	SubjectKind  string         `json:"subject_kind"`
	SubjectID    string         `json:"subject_id"`
	Action       string         `json:"action"`
	Effect       string         `json:"effect"` // "allow" | "deny" | "inherit"
	AccessLevel  string         `json:"access_level"`
	Conditions   map[string]any `json:"conditions"`
	ExpiresAt    int64          `json:"expires_at"`
	CreatedBy    string         `json:"created_by"`
	CreatedAt    int64          `json:"created_at"`
	UpdatedAt    int64          `json:"updated_at"`
}

// CategoryDto represents a Slack/Discord IM category container for permission inheritance.
type CategoryDto struct {
	ID         string   `json:"id"`
	ChannelID  string   `json:"channel_id"`
	Name       string   `json:"name"`
	SortOrder  int      `json:"sort_order"`
	IsPrivate  bool     `json:"is_private"`
	MemberIDs  []string `json:"member_ids"`
	RoleTagIDs []string `json:"role_tag_ids"`
	CreatedAt  int64    `json:"created_at"`
	UpdatedAt  int64    `json:"updated_at"`
}

// MemberSanctionDto represents an expiring mute/ban/readonly/slowmode sanction.
type MemberSanctionDto struct {
	ID        string `json:"id"`
	ChannelID string `json:"channel_id"`
	UserID    string `json:"user_id"`
	ScopeKind string `json:"scope_kind"` // "space" | "conversation" | "category" | "project"
	ScopeID   string `json:"scope_id"`
	Kind      string `json:"kind"` // "mute" | "ban" | "readonly" | "slowmode"
	Reason    string `json:"reason"`
	ExpiresAt int64  `json:"expires_at"` // 0 = permanent until revoked
	CreatedBy string `json:"created_by"`
	CreatedAt int64  `json:"created_at"`
	RevokedAt int64  `json:"revoked_at"`
}

// AdminCapabilitiesDto configures Telegram-style granular per-admin rights.
type AdminCapabilitiesDto struct {
	ChannelID        string   `json:"channel_id"`
	UserID           string   `json:"user_id"`
	Capabilities     []string `json:"capabilities"`
	IsAnonymousAdmin bool     `json:"is_anonymous_admin"`
	UpdatedBy        string   `json:"updated_by"`
	UpdatedAt        int64    `json:"updated_at"`
}

// AgentPolicyDto configures Multica/Hifox/Teamily AI agent access, dual boundary, memory & budget.
type AgentPolicyDto struct {
	ChannelID               string   `json:"channel_id"`
	AgentID                 string   `json:"agent_id"`
	VisibilityScope         string   `json:"visibility_scope"` // "private_owner" | "specific_subjects" | "workspace"
	AllowedUserIDs          []string `json:"allowed_user_ids"`
	AllowedRoleTagIDs       []string `json:"allowed_role_tag_ids"`
	AllowedDepartmentIDs    []string `json:"allowed_department_ids"`
	EnforceDualBoundary     bool     `json:"enforce_dual_boundary"`
	MemoryScopeMode         string   `json:"memory_scope_mode"` // "project_isolated" | "agent_private" | "shared_space"
	AllowedProjectIDs       []string `json:"allowed_project_ids"`
	AllowedTools            []string `json:"allowed_tools"`
	DeniedTools             []string `json:"denied_tools"`
	RequireApprovalTools    []string `json:"require_approval_tools"`
	WorktreeIsolated        bool     `json:"worktree_isolated"`
	SecretRotationOnlyOwner bool     `json:"secret_rotation_only_owner"`
	DailyBudgetTokens       int64    `json:"daily_budget_tokens"`
	MonthlyBudgetCents      int64    `json:"monthly_budget_cents"`
	TokensUsedToday         int64    `json:"tokens_used_today"`
	SpendUsedMonthCents     int64    `json:"spend_used_month_cents"`
	BudgetPeriodKey         string   `json:"budget_period_key"`
	UpdatedBy               string   `json:"updated_by"`
	UpdatedAt               int64    `json:"updated_at"`
}

// WorkflowGuardDto configures Jira/Linear transition guards and field-level edit locks.
type WorkflowGuardDto struct {
	ID                string   `json:"id"`
	ChannelID         string   `json:"channel_id"`
	ProjectID         string   `json:"project_id"`
	GuardKind         string   `json:"guard_kind"` // "transition" | "field_edit"
	FromState         string   `json:"from_state"`
	ToState           string   `json:"to_state"`
	FieldName         string   `json:"field_name"`
	AllowedRoles      []string `json:"allowed_roles"`
	AllowedRoleTagIDs []string `json:"allowed_role_tag_ids"`
	AllowedUserIDs    []string `json:"allowed_user_ids"`
	RequireApproval   bool     `json:"require_approval"`
	ApproverCount     int      `json:"approver_count"`
	RequiredFields    []string `json:"required_fields"`
	Enabled           bool     `json:"enabled"`
	CreatedBy         string   `json:"created_by"`
	CreatedAt         int64    `json:"created_at"`
	UpdatedAt         int64    `json:"updated_at"`
}

// ShareLinkDto represents a Notion/Lark external share link (never exposes password hash/salt).
type ShareLinkDto struct {
	ID               string `json:"id"`
	ChannelID        string `json:"channel_id"`
	ResourceKind     string `json:"resource_kind"`
	ResourceID       string `json:"resource_id"`
	Label            string `json:"label"`
	AccessLevel      string `json:"access_level"`
	HasPassword      bool   `json:"has_password"`
	AllowDownload    bool   `json:"allow_download"`
	WatermarkEnabled bool   `json:"watermark_enabled"`
	NoIndex          bool   `json:"no_index"`
	MaxUses          int    `json:"max_uses"`
	UseCount         int    `json:"use_count"`
	ExpiresAt        int64  `json:"expires_at"`
	RevokedAt        int64  `json:"revoked_at"`
	CreatedBy        string `json:"created_by"`
	CreatedAt        int64  `json:"created_at"`
}

// ServicePrincipalDto represents an Autopilot/Webhook non-human identity.
type ServicePrincipalDto struct {
	ID                string   `json:"id"`
	ChannelID         string   `json:"channel_id"`
	Name              string   `json:"name"`
	Kind              string   `json:"kind"` // "autopilot" | "webhook" | "ci"
	TokenPrefix       string   `json:"token_prefix"`
	Scopes            []string `json:"scopes"`
	AllowedProjectIDs []string `json:"allowed_project_ids"`
	OwnerUserID       string   `json:"owner_user_id"`
	RateLimitPerMin   int      `json:"rate_limit_per_min"`
	BudgetCapTokens   int64    `json:"budget_cap_tokens"`
	ExpiresAt         int64    `json:"expires_at"`
	LastUsedAt        int64    `json:"last_used_at"`
	RevokedAt         int64    `json:"revoked_at"`
	CreatedAt         int64    `json:"created_at"`
}

// ApiTokenDto represents a fine-grained Personal Access Token (PAT).
type ApiTokenDto struct {
	ID                string   `json:"id"`
	ChannelID         string   `json:"channel_id"`
	UserID            string   `json:"user_id"`
	Name              string   `json:"name"`
	TokenPrefix       string   `json:"token_prefix"`
	Scopes            []string `json:"scopes"`
	AllowedProjectIDs []string `json:"allowed_project_ids"`
	ExpiresAt         int64    `json:"expires_at"`
	LastUsedAt        int64    `json:"last_used_at"`
	RevokedAt         int64    `json:"revoked_at"`
	CreatedAt         int64    `json:"created_at"`
}

// ApprovalChainStep defines one step of a Lark-style multi-step approval chain.
type ApprovalChainStep struct {
	Name            string   `json:"name"`
	ApproverRoles   []string `json:"approver_roles"`
	ApproverUserIDs []string `json:"approver_user_ids"`
	MinApprovals    int      `json:"min_approvals"`
}

// ApprovalChainDto configures multi-step approval chains and temporary delegation.
type ApprovalChainDto struct {
	ID                 string              `json:"id"`
	ChannelID          string              `json:"channel_id"`
	RuleKey            string              `json:"rule_key"`
	Name               string              `json:"name"`
	ResourceKind       string              `json:"resource_kind"`
	ActionPattern      string              `json:"action_pattern"`
	Steps              []ApprovalChainStep `json:"steps"`
	DelegateFromUserID string              `json:"delegate_from_user_id"`
	DelegateToUserID   string              `json:"delegate_to_user_id"`
	DelegateUntil      int64               `json:"delegate_until"`
	Enabled            bool                `json:"enabled"`
	CreatedBy          string              `json:"created_by"`
	CreatedAt          int64               `json:"created_at"`
	UpdatedAt          int64               `json:"updated_at"`
}

// OffboardingEventDto summarizes an executed Lark-style one-click offboarding.
type OffboardingEventDto struct {
	ID               string         `json:"id"`
	ChannelID        string         `json:"channel_id"`
	TargetUserID     string         `json:"target_user_id"`
	ReassignToUserID string         `json:"reassign_to_user_id"`
	ExecutedBy       string         `json:"executed_by"`
	Summary          map[string]any `json:"summary"`
	CreatedAt        int64          `json:"created_at"`
}

// AccessReviewItem records one grant/role reviewed in a periodic campaign.
type AccessReviewItem struct {
	ID           string `json:"id"`
	SubjectKind  string `json:"subject_kind"`
	SubjectID    string `json:"subject_id"`
	ResourceKind string `json:"resource_kind"`
	ResourceID   string `json:"resource_id"`
	Detail       string `json:"detail"`
	Decision     string `json:"decision"` // "pending" | "keep" | "revoke"
	ReviewedBy   string `json:"reviewed_by,omitempty"`
	ReviewedAt   int64  `json:"reviewed_at,omitempty"`
}

// AccessReviewDto represents a periodic access review campaign.
type AccessReviewDto struct {
	ID          string             `json:"id"`
	ChannelID   string             `json:"channel_id"`
	Title       string             `json:"title"`
	Status      string             `json:"status"` // "open" | "completed"
	ScopeKind   string             `json:"scope_kind"`
	Items       []AccessReviewItem `json:"items"`
	DueAt       int64              `json:"due_at"`
	CreatedBy   string             `json:"created_by"`
	CreatedAt   int64              `json:"created_at"`
	CompletedAt int64              `json:"completed_at"`
}

// ImpactPreviewResponse reports blast radius before applying a policy change.
type ImpactPreviewResponse struct {
	ResourceKind   string   `json:"resource_kind"`
	ResourceID     string   `json:"resource_id"`
	ProposedEffect string   `json:"proposed_effect"`
	WillGainAccess []string `json:"will_gain_access"`
	WillLoseAccess []string `json:"will_lose_access"`
	Warnings       []string `json:"warnings"`
}
