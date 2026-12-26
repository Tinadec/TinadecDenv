package perm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// GuestScope describes visibility filters for store queries (SearchQuery, WorkViewsFilter).
type GuestScope struct {
	IsGuest           bool
	RestrictConv      bool
	AllowedConvIDs    []string
	RestrictWork      bool
	AllowedWorkIDs    []string
	RestrictMilestone bool
	AllowedMlsIDs     []string
}

// ToolCheckResult is returned by CheckAgentToolGrant.
type ToolCheckResult struct {
	Allowed          bool
	RequiresApproval bool
	Reason           string
}

// Evaluator provides RBAC, zero-visibility guest, agent access, and approval evaluation.
type Evaluator struct {
	channels store.ChannelStore
	perms    store.PermStore
	im       store.IMStore
}

func NewEvaluator(channels store.ChannelStore, perms store.PermStore, im store.IMStore) *Evaluator {
	return &Evaluator{
		channels: channels,
		perms:    perms,
		im:       im,
	}
}

func IsAdminRole(role protocol.BaseRole) bool {
	return role == protocol.BaseRoleOwner || role == protocol.BaseRoleAdmin
}

func (e *Evaluator) memberHasRolePermission(ctx context.Context, channelID string, member store.ChannelMemberRecord, branch string, permNames ...string) (bool, error) {
	if len(member.RoleTagIDs) == 0 {
		return false, nil
	}
	roles, err := e.perms.ListRoleTags(ctx, channelID)
	if err != nil {
		return false, err
	}
	for _, r := range roles {
		if !slices.Contains(member.RoleTagIDs, r.ID) {
			continue
		}
		var list []string
		switch branch {
		case "space_admin":
			list = r.Permissions.SpaceAdmin
		case "chat_access":
			list = r.Permissions.ChatAccess
		case "work_scm":
			list = r.Permissions.WorkSCM
		case "agent_device":
			list = r.Permissions.AgentDevice
		}
		for _, p := range list {
			if p == "*" || slices.Contains(permNames, p) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (e *Evaluator) CanManageChannel(ctx context.Context, channelID, userID string) (bool, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if IsAdminRole(member.BaseRole) {
		return true, nil
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		return false, nil
	}
	return e.memberHasRolePermission(ctx, channelID, member, "space_admin", "manage_channel", "space_admin")
}

func (e *Evaluator) CanManageRoles(ctx context.Context, channelID, userID string) (bool, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if IsAdminRole(member.BaseRole) {
		return true, nil
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		return false, nil
	}
	return e.memberHasRolePermission(ctx, channelID, member, "space_admin", "manage_roles", "space_admin")
}

func (e *Evaluator) CanReadConversation(ctx context.Context, channelID, userID string, conv protocol.ConversationDto) (bool, error) {
	if conv.ChannelID != "" && conv.ChannelID != channelID {
		return false, nil
	}
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return e.CanReadConversationForMember(ctx, channelID, member, conv)
}

func directConversation(kind protocol.ConversationKind) bool {
	return kind == protocol.ConversationKindMemberDM || kind == protocol.ConversationKindAgentDM
}

func (e *Evaluator) CanReadConversationForMember(ctx context.Context, channelID string, member store.ChannelMemberRecord, conv protocol.ConversationDto) (bool, error) {
	if conv.ChannelID != "" && conv.ChannelID != channelID {
		return false, nil
	}
	if directConversation(conv.Kind) {
		if member.BaseRole == protocol.BaseRoleGuest {
			return false, nil
		}
		return e.im.IsConversationMember(ctx, conv.ID, protocol.PrincipalKindUser, member.UserID)
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		vis, err := e.perms.GetGuestVisibility(ctx, channelID, member.UserID)
		if err != nil {
			return false, err
		}
		return slices.Contains(vis.ConversationIDs, conv.ID), nil
	}
	if conv.Visibility == protocol.ConversationVisibilityMembers || IsAdminRole(member.BaseRole) {
		return true, nil
	}
	return e.im.IsConversationMember(ctx, conv.ID, protocol.PrincipalKindUser, member.UserID)
}

func (e *Evaluator) CanWriteConversation(ctx context.Context, channelID, userID string, conv protocol.ConversationDto) (bool, error) {
	canRead, err := e.CanReadConversation(ctx, channelID, userID, conv)
	if err != nil || !canRead {
		return false, err
	}
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if conv.Kind == protocol.ConversationKindAnnouncement {
		if IsAdminRole(member.BaseRole) {
			return true, nil
		}
		if member.BaseRole == protocol.BaseRoleGuest {
			return false, nil
		}
		return e.memberHasRolePermission(ctx, channelID, member, "chat_access", "post_announcement", "manage_announcements")
	}
	return true, nil
}

func (e *Evaluator) CanCreateConversation(ctx context.Context, channelID, userID string) (bool, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return member.BaseRole != protocol.BaseRoleGuest, nil
}

func (e *Evaluator) CanReadWorkItem(ctx context.Context, channelID, userID, workItemID string) (bool, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		vis, err := e.perms.GetGuestVisibility(ctx, channelID, userID)
		if err != nil {
			return false, err
		}
		return slices.Contains(vis.WorkItemIDs, workItemID), nil
	}
	return true, nil
}

func (e *Evaluator) CanReadMilestone(ctx context.Context, channelID, userID, milestoneID string) (bool, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		vis, err := e.perms.GetGuestVisibility(ctx, channelID, userID)
		if err != nil {
			return false, err
		}
		return slices.Contains(vis.MilestoneIDs, milestoneID), nil
	}
	return true, nil
}

func (e *Evaluator) CanWriteWork(ctx context.Context, channelID, userID string) (bool, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return member.BaseRole != protocol.BaseRoleGuest, nil
}

func (e *Evaluator) CanReadAttachment(ctx context.Context, channelID, userID string, att store.AttachmentRecord) (bool, error) {
	if att.ChannelID != "" && att.ChannelID != channelID {
		return false, nil
	}
	switch att.ScopeKind {
	case protocol.AttachmentScopeKindConversation:
		conv, err := e.im.GetConversation(ctx, channelID, att.ScopeID, userID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		return e.CanReadConversation(ctx, channelID, userID, conv)
	case protocol.AttachmentScopeKindWorkItem:
		return e.CanReadWorkItem(ctx, channelID, userID, att.ScopeID)
	default:
		return false, nil
	}
}

func (e *Evaluator) GuestRestrictions(ctx context.Context, channelID, userID string) (GuestScope, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return GuestScope{
				IsGuest:           true,
				RestrictConv:      true,
				AllowedConvIDs:    []string{},
				RestrictWork:      true,
				AllowedWorkIDs:    []string{},
				RestrictMilestone: true,
				AllowedMlsIDs:     []string{},
			}, nil
		}
		return GuestScope{}, err
	}
	return e.GuestRestrictionsForMember(ctx, channelID, member)
}

func (e *Evaluator) GuestRestrictionsForMember(ctx context.Context, channelID string, member store.ChannelMemberRecord) (GuestScope, error) {
	if member.BaseRole != protocol.BaseRoleGuest {
		return GuestScope{}, nil
	}
	vis, err := e.perms.GetGuestVisibility(ctx, channelID, member.UserID)
	if err != nil {
		return GuestScope{}, err
	}
	return GuestScope{
		IsGuest:           true,
		RestrictConv:      true,
		AllowedConvIDs:    nonNilSlice(vis.ConversationIDs),
		RestrictWork:      true,
		AllowedWorkIDs:    nonNilSlice(vis.WorkItemIDs),
		RestrictMilestone: true,
		AllowedMlsIDs:     nonNilSlice(vis.MilestoneIDs),
	}, nil
}

func (e *Evaluator) FilterVisibleConversations(ctx context.Context, channelID, userID string, convs []protocol.ConversationDto) ([]protocol.ConversationDto, error) {
	out := make([]protocol.ConversationDto, 0, len(convs))
	if len(convs) == 0 {
		return out, nil
	}

	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return out, nil
		}
		return nil, err
	}
	return e.FilterVisibleConversationsForMember(ctx, channelID, member, convs)
}

func (e *Evaluator) FilterVisibleConversationsForMember(ctx context.Context, channelID string, member store.ChannelMemberRecord, convs []protocol.ConversationDto) ([]protocol.ConversationDto, error) {
	out := make([]protocol.ConversationDto, 0, len(convs))
	if len(convs) == 0 {
		return out, nil
	}

	var allowedConversations map[string]struct{}
	switch {
	case member.BaseRole == protocol.BaseRoleGuest:
		visibility, err := e.perms.GetGuestVisibility(ctx, channelID, member.UserID)
		if err != nil {
			return nil, err
		}
		allowedConversations = make(map[string]struct{}, len(visibility.ConversationIDs))
		for _, id := range visibility.ConversationIDs {
			allowedConversations[id] = struct{}{}
		}

	default:
		hasPrivate := false
		for _, conv := range convs {
			if directConversation(conv.Kind) || (!IsAdminRole(member.BaseRole) && conv.Visibility != protocol.ConversationVisibilityMembers) {
				hasPrivate = true
				break
			}
		}
		if hasPrivate {
			memberships, err := e.im.ListUserConversationMemberships(ctx, channelID, member.UserID)
			if err != nil {
				return nil, err
			}
			allowedConversations = memberships
		}
	}

	for _, conv := range convs {
		if conv.ChannelID != "" && conv.ChannelID != channelID {
			continue
		}
		if directConversation(conv.Kind) {
			if _, ok := allowedConversations[conv.ID]; ok && member.BaseRole != protocol.BaseRoleGuest {
				out = append(out, conv)
			}
			continue
		}
		if member.BaseRole == protocol.BaseRoleGuest {
			if _, ok := allowedConversations[conv.ID]; ok {
				out = append(out, conv)
			}
			continue
		}
		if IsAdminRole(member.BaseRole) || conv.Visibility == protocol.ConversationVisibilityMembers {
			out = append(out, conv)
			continue
		}
		if _, ok := allowedConversations[conv.ID]; ok {
			out = append(out, conv)
		}
	}
	return out, nil
}

func (e *Evaluator) FilterVisibleWorkItems(ctx context.Context, channelID, userID string, items []protocol.WorkItemDto) ([]protocol.WorkItemDto, error) {
	scope, err := e.GuestRestrictions(ctx, channelID, userID)
	if err != nil {
		return nil, err
	}
	if !scope.IsGuest {
		out := make([]protocol.WorkItemDto, 0, len(items))
		out = append(out, items...)
		return out, nil
	}
	out := make([]protocol.WorkItemDto, 0)
	for _, it := range items {
		if slices.Contains(scope.AllowedWorkIDs, it.ID) {
			out = append(out, it)
		}
	}
	return out, nil
}

func (e *Evaluator) FilterVisibleMilestones(ctx context.Context, channelID, userID string, milestones []protocol.WorkMilestoneDto) ([]protocol.WorkMilestoneDto, error) {
	scope, err := e.GuestRestrictions(ctx, channelID, userID)
	if err != nil {
		return nil, err
	}
	if !scope.IsGuest {
		out := make([]protocol.WorkMilestoneDto, 0, len(milestones))
		out = append(out, milestones...)
		return out, nil
	}
	out := make([]protocol.WorkMilestoneDto, 0)
	for _, m := range milestones {
		if slices.Contains(scope.AllowedMlsIDs, m.ID) {
			out = append(out, m)
		}
	}
	return out, nil
}

func (e *Evaluator) FilterVisibleAgents(ctx context.Context, channelID, userID string, agents []protocol.AgentProfileDto) ([]protocol.AgentProfileDto, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return []protocol.AgentProfileDto{}, nil
		}
		return nil, err
	}
	if member.BaseRole != protocol.BaseRoleGuest {
		out := make([]protocol.AgentProfileDto, 0, len(agents))
		out = append(out, agents...)
		return out, nil
	}
	uk := protocol.PermissionSubjectKindUser
	grants, err := e.perms.ListPermissionGrants(ctx, channelID, &uk, &userID)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{})
	for _, g := range grants {
		if g.ResourceKind == protocol.PermissionResourceKindAgent && hasAnyAgentUseAction(g.Actions) {
			allowed[g.ResourceID] = struct{}{}
		}
	}
	out := make([]protocol.AgentProfileDto, 0)
	for _, a := range agents {
		if _, ok := allowed[a.ID]; ok {
			out = append(out, a)
		}
	}
	return out, nil
}

func (e *Evaluator) CanUseAgent(ctx context.Context, channelID, userID, agentID string) (bool, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	agent, err := e.perms.GetAgentProfile(ctx, channelID, agentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, ErrAgentNotFound
		}
		return false, err
	}
	if agent.State == protocol.AgentStateDisabled {
		return false, nil
	}
	return e.canUseAgentWithLoaded(ctx, channelID, userID, member, agent)
}

func (e *Evaluator) canUseAgentWithLoaded(ctx context.Context, channelID, userID string, member store.ChannelMemberRecord, agent protocol.AgentProfileDto) (bool, error) {
	if agent.State == protocol.AgentStateDisabled {
		return false, nil
	}
	if IsAdminRole(member.BaseRole) || agent.OwnerUserID == userID {
		return true, nil
	}

	allGrants, err := e.perms.ListPermissionGrants(ctx, channelID, nil, nil)
	if err != nil {
		return false, err
	}
	var agentAccessGrants []protocol.PermissionGrantDto
	for _, g := range allGrants {
		if g.ResourceKind == protocol.PermissionResourceKindAgent && g.ResourceID == agent.ID {
			agentAccessGrants = append(agentAccessGrants, g)
		}
	}

	if member.BaseRole == protocol.BaseRoleGuest {
		for _, g := range agentAccessGrants {
			if g.SubjectKind == protocol.PermissionSubjectKindUser && g.SubjectID == userID && hasAnyAgentUseAction(g.Actions) {
				return true, nil
			}
		}
		return false, nil
	}

	if len(agentAccessGrants) == 0 {
		return true, nil
	}
	for _, g := range agentAccessGrants {
		if grantMatchesMember(g, member) && hasAnyAgentUseAction(g.Actions) {
			return true, nil
		}
	}
	return false, nil
}

// CheckAgentToolGrant evaluates runtime tool execution against persisted permission_grants
// (enforcing agent disabled state, deny_actions / denied_actions, require_owner_approval_on,
// and PermissionGrantDto.Actions allowlist).
func (e *Evaluator) CheckAgentToolGrant(ctx context.Context, channelID, userID, agentID, toolName string) (ToolCheckResult, error) {
	member, err := e.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ToolCheckResult{Allowed: false, Reason: "agent_access_denied"}, nil
		}
		return ToolCheckResult{}, err
	}
	agent, err := e.perms.GetAgentProfile(ctx, channelID, agentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ToolCheckResult{}, ErrAgentNotFound
		}
		return ToolCheckResult{}, err
	}
	if agent.State == protocol.AgentStateDisabled {
		return ToolCheckResult{Allowed: false, Reason: "agent_disabled"}, nil
	}
	canUse, err := e.canUseAgentWithLoaded(ctx, channelID, userID, member, agent)
	if err != nil {
		return ToolCheckResult{}, err
	}
	if !canUse {
		return ToolCheckResult{Allowed: false, Reason: "agent_access_denied"}, nil
	}
	if strings.TrimSpace(toolName) == "" {
		return ToolCheckResult{Allowed: true}, nil
	}

	allGrants, err := e.perms.ListPermissionGrants(ctx, channelID, nil, nil)
	if err != nil {
		return ToolCheckResult{}, err
	}

	normTool := normalizeActionToken(toolName)
	var applicableGrants []protocol.PermissionGrantDto
	for _, g := range allGrants {
		isTarget := (g.ResourceKind == protocol.PermissionResourceKindAgent && g.ResourceID == agentID) ||
			(g.SubjectKind == protocol.PermissionSubjectKindAgent && g.SubjectID == agentID)
		if !isTarget {
			continue
		}
		applies := (g.SubjectKind == protocol.PermissionSubjectKindAgent && g.SubjectID == agentID) ||
			grantMatchesMember(g, member)
		if !applies {
			continue
		}
		applicableGrants = append(applicableGrants, g)
	}

	if len(applicableGrants) == 0 {
		return ToolCheckResult{Allowed: true}, nil
	}

	requiresApproval := false
	actionAllowed := false

	for _, g := range applicableGrants {
		denied := extractStringListConstraint(g.Constraints, "deny_actions", "denied_actions", "denied_paths")
		for _, d := range denied {
			if matchToolOrAction(normTool, d) {
				return ToolCheckResult{Allowed: false, Reason: "denied_by_grant_constraint"}, nil
			}
		}
		approvalList := extractStringListConstraint(g.Constraints, "require_owner_approval_on")
		for _, a := range approvalList {
			if matchToolOrAction(normTool, a) {
				requiresApproval = true
			}
		}
		for _, act := range g.Actions {
			if matchToolOrAction(normTool, act) {
				actionAllowed = true
			}
		}
	}

	if requiresApproval {
		return ToolCheckResult{
			Allowed:          true,
			RequiresApproval: true,
			Reason:           "requires_owner_approval",
		}, nil
	}
	if !actionAllowed {
		return ToolCheckResult{
			Allowed: false,
			Reason:  "tool_not_in_grant_actions",
		}, nil
	}
	return ToolCheckResult{Allowed: true}, nil
}

func (e *Evaluator) CanApproveExecution(actorID string, eligibleApproverIDs []string, _ *store.ChannelMemberRecord) bool {
	return slices.Contains(eligibleApproverIDs, actorID)
}

func grantMatchesMember(g protocol.PermissionGrantDto, member store.ChannelMemberRecord) bool {
	switch g.SubjectKind {
	case protocol.PermissionSubjectKindEveryoneMember:
		return member.BaseRole != protocol.BaseRoleGuest
	case protocol.PermissionSubjectKindUser:
		return g.SubjectID == member.UserID
	case protocol.PermissionSubjectKindRoleTag:
		return slices.Contains(member.RoleTagIDs, g.SubjectID)
	default:
		return false
	}
}

func hasAnyAgentUseAction(actions []string) bool {
	for _, a := range actions {
		switch canonicalActionFamily(normalizeActionToken(a)) {
		case "*", "invoke", "chat", "assign_task", "read_workspace", "edit_code", "run_test", "git_push", "delete":
			return true
		}
	}
	return false
}

func extractStringListConstraint(constraints map[string]json.RawMessage, keys ...string) []string {
	if len(constraints) == 0 {
		return nil
	}
	var out []string
	for _, k := range keys {
		raw, ok := constraints[k]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var arr []string
		if json.Unmarshal(raw, &arr) == nil {
			out = append(out, arr...)
		}
	}
	return out
}

func normalizeActionToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, " ", "_")
	s = strings.ReplaceAll(s, "-", "_")
	return s
}

func canonicalActionFamily(norm string) string {
	switch {
	case norm == "rm" || norm == "rm_rf" || norm == "delete" || strings.HasPrefix(norm, "fs.delete"):
		return "delete"
	case norm == "read_workspace" || strings.HasPrefix(norm, "fs.read") || norm == "read" || norm == "view":
		return "read_workspace"
	case norm == "run_test" || norm == "test":
		return "run_test"
	case norm == "edit_code" || norm == "write" || norm == "write_file" || norm == "edit_file" || strings.HasPrefix(norm, "fs.write") || strings.HasPrefix(norm, "fs.edit"):
		return "edit_code"
	case norm == "git_push" || norm == "push":
		return "git_push"
	default:
		return norm
	}
}

func matchToolOrAction(normTool, rule string) bool {
	r := normalizeActionToken(rule)
	if r == "" || normTool == "" {
		return false
	}
	if r == normTool || r == "*" {
		return true
	}
	return canonicalActionFamily(normTool) == canonicalActionFamily(r)
}

func nonNilSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
