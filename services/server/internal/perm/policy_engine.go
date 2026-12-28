package perm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// EvaluatePolicy executes the deterministic 9-layer RBAC + ABAC + Hierarchical Inheritance
// evaluation engine and emits a full auditable trace for UI explanation.
func (s *Service) EvaluatePolicy(ctx context.Context, req PolicyRequest) (PolicyDecision, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return PolicyDecision{}, err
	}
	nowMs := s.clock()
	dec := PolicyDecision{
		Allowed:      false,
		Effect:       "deny",
		AccessLevel:  AccessNone,
		ReasonCode:   "default_deny",
		MatchedLayer: "default",
		Trace:        make([]PolicyTraceStep, 0, 9),
	}

	// Layer 1: Membership / State Gate
	member, err := s.channels.GetChannelMember(ctx, req.ChannelID, req.ActorUserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			dec.ReasonCode = "not_space_member"
			dec.MatchedLayer = "state_gate"
			dec.Explanation = "User is not a member of this space."
			dec.Trace = append(dec.Trace, PolicyTraceStep{
				Layer: "state_gate", Matched: true, Effect: "deny", Detail: dec.Explanation,
			})
			return dec, nil
		}
		return PolicyDecision{}, err
	}
	dec.Trace = append(dec.Trace, PolicyTraceStep{
		Layer: "state_gate", Matched: false, Detail: fmt.Sprintf("active space member (%s)", member.BaseRole),
	})

	// Check resource policy (and walk parent inheritance chain up to 6 hops)
	chain := s.loadPolicyChain(ctx, req.ChannelID, req.ResourceKind, req.ResourceID, req.ParentKind, req.ParentID)
	var directPol *ResourcePolicyDto
	if len(chain) > 0 {
		directPol = &chain[0]
	}

	// Layer 2: Active Expiring Sanctions (Telegram/Discord mute, ban, readonly)
	if !IsAdminRole(member.BaseRole) {
		sanction := s.findActiveSanction(ctx, req.ChannelID, req.ActorUserID, req.ResourceKind, req.ResourceID, chain, nowMs)
		if sanction != nil {
			blocked := false
			switch sanction.Kind {
			case "ban":
				blocked = true
			case "mute":
				blocked = isWriteAction(req.Action) || isMessageAction(req.Action)
			case "readonly":
				blocked = isWriteAction(req.Action)
			case "slowmode":
				// Slowmode is enforced as a cooldown in IM message send paths rather than a blanket deny.
				blocked = false
			}
			if blocked {
				dec.ReasonCode = "member_sanctioned_" + sanction.Kind
				dec.MatchedLayer = "sanction"
				dec.MatchedRuleID = sanction.ID
				dec.Explanation = fmt.Sprintf("Blocked by active %s sanction: %s", sanction.Kind, sanction.Reason)
				dec.Trace = append(dec.Trace, PolicyTraceStep{
					Layer: "sanction", Matched: true, Effect: "deny", RuleID: sanction.ID, Detail: dec.Explanation,
				})
				return dec, nil
			}
		}
	}
	dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "sanction", Matched: false, Detail: "no blocking sanction"})

	// Resolve actor's department IDs for dept-scoped overrides & delegated admin checks
	actorDeptIDs := s.actorDepartmentIDs(ctx, req.ChannelID, req.ActorUserID)

	// Layer 3: Explicit Deny Override (resource + inherited ancestors)
	overrides := s.loadOverridesForChain(ctx, req.ChannelID, chain, req.ResourceKind, req.ResourceID, nowMs)
	for _, ov := range overrides {
		if ov.Effect != "deny" {
			continue
		}
		if overrideMatchesSubject(ov, member, actorDeptIDs, req.AgentID) && overrideMatchesAction(ov.Action, req.Action) {
			dec.ReasonCode = "explicit_deny_override"
			dec.MatchedLayer = "explicit_deny"
			dec.MatchedRuleID = ov.ID
			dec.Explanation = fmt.Sprintf("Explicitly denied by override rule %s on %s:%s", ov.ID, ov.ResourceKind, ov.ResourceID)
			dec.Trace = append(dec.Trace, PolicyTraceStep{
				Layer: "explicit_deny", Matched: true, Effect: "deny", RuleID: ov.ID, Detail: dec.Explanation,
			})
			return dec, nil
		}
	}
	dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "explicit_deny", Matched: false, Detail: "no explicit deny override"})

	// Layer 4: Locked Page/Document Protection & Private Container Dual Boundary (AI Agent Safety)
	if directPol != nil && directPol.IsLocked && isWriteAction(req.Action) && !isAdminAction(req.Action) && !IsAdminRole(member.BaseRole) {
		dec.ReasonCode = "resource_locked"
		dec.MatchedLayer = "lock_gate"
		dec.Explanation = "Resource is locked against edits (Notion-style page lock)."
		dec.Trace = append(dec.Trace, PolicyTraceStep{
			Layer: "lock_gate", Matched: true, Effect: "deny", Detail: dec.Explanation,
		})
		return dec, nil
	}

	if req.AgentID != "" {
		agentDec, agentErr := s.evaluateAgentBoundary(ctx, req, member, actorDeptIDs, chain)
		if agentErr != nil {
			return PolicyDecision{}, agentErr
		}
		dec.Trace = append(dec.Trace, agentDec.Trace...)
		if !agentDec.Allowed {
			dec.ReasonCode = agentDec.ReasonCode
			dec.MatchedLayer = agentDec.MatchedLayer
			dec.MatchedRuleID = agentDec.MatchedRuleID
			dec.Explanation = agentDec.Explanation
			return dec, nil
		}
		if agentDec.RequiresApproval {
			dec.RequiresApproval = true
		}
	}

	// Private container & security-level check (non-admin users)
	isPrivate := false
	maxSecRank := SecurityLevelRank(req.SecurityLevel)
	for _, p := range chain {
		if p.IsPrivate {
			isPrivate = true
		}
		if r := SecurityLevelRank(p.SecurityLevel); r > maxSecRank {
			maxSecRank = r
		}
	}

	// Layer 5: Direct / Inherited Allow Override (3-state ACL + Notion 5-tier)
	bestAllowTier := AccessNone
	var bestAllowRule *ResourceOverrideDto
	for i := range overrides {
		ov := &overrides[i]
		if ov.Effect != "allow" {
			continue
		}
		if !overrideMatchesSubject(*ov, member, actorDeptIDs, req.AgentID) || !overrideMatchesAction(ov.Action, req.Action) {
			continue
		}
		tier := AccessTier(ov.AccessLevel)
		if tier == "" {
			tier = inferTierForAction(req.Action)
		}
		if AccessTierRank(tier) > AccessTierRank(bestAllowTier) {
			bestAllowTier = tier
			bestAllowRule = ov
		}
	}
	if bestAllowRule != nil {
		reqTier := requiredAccessTier(req.Action, req.RequiredTier)
		if AccessTierRank(bestAllowTier) >= AccessTierRank(reqTier) {
			dec.Allowed = true
			dec.Effect = "allow"
			dec.AccessLevel = bestAllowTier
			dec.ReasonCode = "allowed_by_override"
			dec.MatchedLayer = "resource_override"
			dec.MatchedRuleID = bestAllowRule.ID
			dec.Explanation = fmt.Sprintf("Granted %s via override on %s:%s", bestAllowTier, bestAllowRule.ResourceKind, bestAllowRule.ResourceID)
			dec.Trace = append(dec.Trace, PolicyTraceStep{
				Layer: "resource_override", Matched: true, Effect: "allow", RuleID: bestAllowRule.ID, Detail: dec.Explanation,
			})
			return s.applyApprovalChainIfAny(ctx, req, dec), nil
		}
		dec.Trace = append(dec.Trace, PolicyTraceStep{
			Layer: "resource_override", Matched: true, Effect: "deny", RuleID: bestAllowRule.ID,
			Detail: fmt.Sprintf("override grants %s, below required %s", bestAllowTier, reqTier),
		})
	} else {
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "resource_override", Matched: false, Detail: "no matching allow override"})
	}

	// Layer 6: Space Owner / Admin & Delegated Admin Subtree & Project Permission Scheme
	if IsAdminRole(member.BaseRole) {
		dec.Allowed = true
		dec.Effect = "allow"
		dec.AccessLevel = AccessAdmin
		dec.ReasonCode = "space_admin_role"
		dec.MatchedLayer = "role_hierarchy"
		dec.Explanation = fmt.Sprintf("Allowed by base space role: %s", member.BaseRole)
		dec.Trace = append(dec.Trace, PolicyTraceStep{
			Layer: "role_hierarchy", Matched: true, Effect: "allow", Detail: dec.Explanation,
		})
		return s.applyApprovalChainIfAny(ctx, req, dec), nil
	}

	// Check explicit project permission scheme binding (Jira-style)
	if projectID := resolveProjectID(req, chain); projectID != "" {
		schemeAllowed, schemeMatched, schemeDetail := s.evalProjectScheme(ctx, req.ChannelID, projectID, req.ActorUserID, member, actorDeptIDs, req.Action)
		if schemeMatched {
			if schemeAllowed {
				dec.Allowed = true
				dec.Effect = "allow"
				dec.AccessLevel = inferTierForAction(req.Action)
				dec.ReasonCode = "allowed_by_project_scheme"
				dec.MatchedLayer = "project_scheme"
				dec.Explanation = schemeDetail
				dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "project_scheme", Matched: true, Effect: "allow", Detail: schemeDetail})
				return s.applyApprovalChainIfAny(ctx, req, dec), nil
			}
			dec.ReasonCode = "denied_by_project_scheme"
			dec.MatchedLayer = "project_scheme"
			dec.Explanation = schemeDetail
			dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "project_scheme", Matched: true, Effect: "deny", Detail: schemeDetail})
			return dec, nil
		}
	}

	// Check Feishu-style delegated admin role over resource's department subtree
	if req.ResourceKind == "department" || isAdminAction(req.Action) {
		if delOK, delRoleID, delDetail := s.checkDelegatedAdmin(ctx, req.ChannelID, req.ActorUserID, req.ResourceKind, req.ResourceID, req.Action); delOK {
			dec.Allowed = true
			dec.Effect = "allow"
			dec.AccessLevel = AccessAdmin
			dec.ReasonCode = "delegated_admin_subtree"
			dec.MatchedLayer = "delegated_admin"
			dec.MatchedRuleID = delRoleID
			dec.Explanation = delDetail
			dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "delegated_admin", Matched: true, Effect: "allow", RuleID: delRoleID, Detail: delDetail})
			return s.applyApprovalChainIfAny(ctx, req, dec), nil
		}
	}

	// Layer 7: Resource Owner
	if directPol != nil && directPol.OwnerUserID != "" && directPol.OwnerUserID == req.ActorUserID {
		dec.Allowed = true
		dec.Effect = "allow"
		dec.AccessLevel = AccessAdmin
		dec.ReasonCode = "resource_owner"
		dec.MatchedLayer = "ownership"
		dec.Explanation = "Allowed as owner of this resource."
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "ownership", Matched: true, Effect: "allow", Detail: dec.Explanation})
		return s.applyApprovalChainIfAny(ctx, req, dec), nil
	}

	// Layer 8: Default Policy (fail-closed for guests, private resources, high security levels)
	if member.BaseRole == protocol.BaseRoleGuest {
		dec.ReasonCode = "guest_default_deny"
		dec.MatchedLayer = "default"
		dec.Explanation = "Guests are denied by default unless explicitly granted access."
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "default", Matched: true, Effect: "deny", Detail: dec.Explanation})
		return dec, nil
	}
	if isPrivate {
		dec.ReasonCode = "private_resource_denied"
		dec.MatchedLayer = "default"
		dec.Explanation = "Resource (or parent container) is private and requires an explicit grant or role binding."
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "default", Matched: true, Effect: "deny", Detail: dec.Explanation})
		return dec, nil
	}
	if maxSecRank >= SecurityLevelRank("confidential") {
		dec.ReasonCode = "security_level_confidential"
		dec.MatchedLayer = "default"
		dec.Explanation = "Confidential security level requires admin role or explicit grant."
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "default", Matched: true, Effect: "deny", Detail: dec.Explanation})
		return dec, nil
	}

	// Non-private resource: honor default_access_level (Notion 5-tier)
	defTier := AccessEdit
	if directPol != nil && directPol.DefaultAccessLevel != "" {
		defTier = AccessTier(directPol.DefaultAccessLevel)
	}
	reqTier := requiredAccessTier(req.Action, req.RequiredTier)
	if AccessTierRank(defTier) >= AccessTierRank(reqTier) {
		dec.Allowed = true
		dec.Effect = "allow"
		dec.AccessLevel = defTier
		dec.ReasonCode = "default_member_allow"
		dec.MatchedLayer = "default"
		dec.Explanation = fmt.Sprintf("Allowed by default internal access level (%s).", defTier)
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "default", Matched: true, Effect: "allow", Detail: dec.Explanation})
		return s.applyApprovalChainIfAny(ctx, req, dec), nil
	}

	dec.ReasonCode = "default_tier_insufficient"
	dec.MatchedLayer = "default"
	dec.Explanation = fmt.Sprintf("Default access level (%s) is below required (%s).", defTier, reqTier)
	dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "default", Matched: true, Effect: "deny", Detail: dec.Explanation})
	return dec, nil
}

// evaluateAgentBoundary enforces Multica/Hifox/Teamily agent governance:
// visibility scope, private-project dual boundary, tool ACLs, and budget circuit breakers.
func (s *Service) evaluateAgentBoundary(
	ctx context.Context,
	req PolicyRequest,
	member store.ChannelMemberRecord,
	actorDeptIDs []string,
	chain []ResourcePolicyDto,
) (PolicyDecision, error) {
	dec := PolicyDecision{Allowed: true, Effect: "allow", Trace: []PolicyTraceStep{}}
	agent, err := s.perms.GetAgentProfile(ctx, req.ChannelID, req.AgentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			dec.Allowed = false
			dec.Effect = "deny"
			dec.ReasonCode = "agent_not_found"
			dec.MatchedLayer = "agent_policy"
			dec.Explanation = "Agent profile not found."
			dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "agent_policy", Matched: true, Effect: "deny", Detail: dec.Explanation})
			return dec, nil
		}
		return dec, err
	}
	if agent.State == protocol.AgentStateDisabled {
		dec.Allowed = false
		dec.Effect = "deny"
		dec.ReasonCode = "agent_disabled"
		dec.MatchedLayer = "agent_policy"
		dec.Explanation = "Agent is disabled."
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "agent_policy", Matched: true, Effect: "deny", Detail: dec.Explanation})
		return dec, nil
	}

	pol, hasPol := s.getAgentPolicyRaw(ctx, req.ChannelID, req.AgentID)
	if !hasPol {
		return dec, nil
	}

	// Visibility scope check (Owner always retains access)
	if req.ActorUserID != agent.OwnerUserID && !IsAdminRole(member.BaseRole) {
		switch pol.VisibilityScope {
		case "private_owner":
			dec.Allowed = false
			dec.Effect = "deny"
			dec.ReasonCode = "agent_private_to_owner"
			dec.MatchedLayer = "agent_policy"
			dec.Explanation = "Agent is restricted to its owner only."
			dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "agent_policy", Matched: true, Effect: "deny", Detail: dec.Explanation})
			return dec, nil
		case "specific_subjects":
			matched := slices.Contains(pol.AllowedUserIDs, req.ActorUserID)
			if !matched {
				for _, rt := range member.RoleTagIDs {
					if slices.Contains(pol.AllowedRoleTagIDs, rt) {
						matched = true
						break
					}
				}
			}
			if !matched {
				for _, d := range actorDeptIDs {
					if slices.Contains(pol.AllowedDepartmentIDs, d) {
						matched = true
						break
					}
				}
			}
			if !matched {
				dec.Allowed = false
				dec.Effect = "deny"
				dec.ReasonCode = "agent_not_shared_with_actor"
				dec.MatchedLayer = "agent_policy"
				dec.Explanation = "Agent is only shared with specific users, roles, or departments."
				dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "agent_policy", Matched: true, Effect: "deny", Detail: dec.Explanation})
				return dec, nil
			}
		}
	}

	// Secret rotation owner-only guard
	if strings.EqualFold(req.Action, "secret.rotate") && pol.SecretRotationOnlyOwner && req.ActorUserID != agent.OwnerUserID && !IsAdminRole(member.BaseRole) {
		dec.Allowed = false
		dec.Effect = "deny"
		dec.ReasonCode = "secret_rotation_owner_only"
		dec.MatchedLayer = "agent_policy"
		dec.Explanation = "Only the agent owner or space admin may rotate this agent's secrets."
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "agent_policy", Matched: true, Effect: "deny", Detail: dec.Explanation})
		return dec, nil
	}

	// Dual boundary on private projects (actor ∈ project AND agent.owner ∈ project)
	projectID := resolveProjectID(req, chain)
	if projectID != "" {
		if pol.MemoryScopeMode == "project_isolated" && len(pol.AllowedProjectIDs) > 0 && !slices.Contains(pol.AllowedProjectIDs, projectID) {
			dec.Allowed = false
			dec.Effect = "deny"
			dec.ReasonCode = "agent_memory_project_isolated"
			dec.MatchedLayer = "dual_boundary"
			dec.Explanation = "Agent memory scope is isolated away from this project."
			dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "dual_boundary", Matched: true, Effect: "deny", Detail: dec.Explanation})
			return dec, nil
		}
		if pol.EnforceDualBoundary && isPrivateChain(chain) && agent.OwnerUserID != "" && agent.OwnerUserID != req.ActorUserID {
			ownerOK := s.userCanReadPrivateProject(ctx, req.ChannelID, projectID, agent.OwnerUserID)
			if !ownerOK {
				dec.Allowed = false
				dec.Effect = "deny"
				dec.ReasonCode = "dual_boundary_owner_missing"
				dec.MatchedLayer = "dual_boundary"
				dec.Explanation = "Dual boundary enforced: the agent owner is not a member of this private project."
				dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "dual_boundary", Matched: true, Effect: "deny", Detail: dec.Explanation})
				return dec, nil
			}
		}
	}

	// Tool ACL checks
	if req.Action != "" {
		normAct := normalizeActionToken(req.Action)
		for _, dt := range pol.DeniedTools {
			if matchToolOrAction(normAct, dt) {
				dec.Allowed = false
				dec.Effect = "deny"
				dec.ReasonCode = "agent_tool_denied"
				dec.MatchedLayer = "agent_policy"
				dec.Explanation = fmt.Sprintf("Tool/action %q is denied by agent policy.", req.Action)
				dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "agent_policy", Matched: true, Effect: "deny", Detail: dec.Explanation})
				return dec, nil
			}
		}
		for _, rt := range pol.RequireApprovalTools {
			if matchToolOrAction(normAct, rt) {
				dec.RequiresApproval = true
			}
		}
		if len(pol.AllowedTools) > 0 && strings.Contains(normAct, ".") {
			allowed := false
			for _, at := range pol.AllowedTools {
				if matchToolOrAction(normAct, at) {
					allowed = true
					break
				}
			}
			if !allowed && !isMetaAction(normAct) {
				dec.Allowed = false
				dec.Effect = "deny"
				dec.ReasonCode = "agent_tool_not_allowlisted"
				dec.MatchedLayer = "agent_policy"
				dec.Explanation = fmt.Sprintf("Tool/action %q is not in agent policy allowlist.", req.Action)
				dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "agent_policy", Matched: true, Effect: "deny", Detail: dec.Explanation})
				return dec, nil
			}
		}
	}

	// Token / cost budget hard circuit breaker
	periodKey := time.UnixMilli(s.clock()).UTC().Format("2006-01-02")
	usedTokens := pol.TokensUsedToday
	if pol.BudgetPeriodKey != periodKey {
		usedTokens = 0
	}
	if pol.DailyBudgetTokens > 0 && usedTokens+req.EstimatedToken > pol.DailyBudgetTokens {
		dec.Allowed = false
		dec.Effect = "deny"
		dec.ReasonCode = "agent_daily_token_budget_exceeded"
		dec.MatchedLayer = "budget_gate"
		dec.Explanation = fmt.Sprintf("Agent daily token budget exceeded (%d/%d).", usedTokens+req.EstimatedToken, pol.DailyBudgetTokens)
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "budget_gate", Matched: true, Effect: "deny", Detail: dec.Explanation})
		return dec, nil
	}
	if pol.MonthlyBudgetCents > 0 && pol.SpendUsedMonthCents+req.EstimatedCents > pol.MonthlyBudgetCents {
		dec.Allowed = false
		dec.Effect = "deny"
		dec.ReasonCode = "agent_monthly_cost_budget_exceeded"
		dec.MatchedLayer = "budget_gate"
		dec.Explanation = fmt.Sprintf("Agent monthly cost budget exceeded (%d/%d cents).", pol.SpendUsedMonthCents+req.EstimatedCents, pol.MonthlyBudgetCents)
		dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "budget_gate", Matched: true, Effect: "deny", Detail: dec.Explanation})
		return dec, nil
	}

	dec.Trace = append(dec.Trace, PolicyTraceStep{Layer: "agent_policy", Matched: false, Detail: "agent visibility, dual boundary, tools & budget passed"})
	return dec, nil
}

// --- Internal helpers ---

func (s *Service) loadPolicyChain(ctx context.Context, channelID, kind, id, hintParentKind, hintParentID string) []ResourcePolicyDto {
	h := s.orgDBHandle()
	if h == nil || id == "" {
		return nil
	}
	var chain []ResourcePolicyDto
	seen := map[string]bool{}
	curKind, curID := kind, id
	for depth := 0; depth < 6 && curID != ""; depth++ {
		key := curKind + ":" + curID
		if seen[key] {
			break
		}
		seen[key] = true
		p, ok := s.getResourcePolicyRaw(ctx, channelID, curKind, curID)
		if !ok {
			if depth == 0 && hintParentID != "" {
				curKind, curID = hintParentKind, hintParentID
				continue
			}
			break
		}
		chain = append(chain, p)
		if !p.InheritParent {
			break
		}
		if p.ParentID != "" {
			curKind, curID = p.ParentKind, p.ParentID
		} else if depth == 0 && hintParentID != "" {
			curKind, curID = hintParentKind, hintParentID
		} else {
			break
		}
	}
	return chain
}

func sanctionSeverity(kind string) int {
	switch kind {
	case "ban":
		return 4
	case "readonly":
		return 3
	case "mute":
		return 2
	case "slowmode":
		return 1
	default:
		return 0
	}
}

func (s *Service) findActiveSanction(ctx context.Context, channelID, userID, resKind, resID string, chain []ResourcePolicyDto, nowMs int64) *MemberSanctionDto {
	h := s.orgDBHandle()
	if h == nil {
		return nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, user_id, scope_kind, scope_id, kind, reason, expires_at, created_by, created_at, revoked_at
		FROM perm_member_sanctions
		WHERE channel_id = ? AND user_id = ? AND revoked_at = 0 AND (expires_at = 0 OR expires_at > ?)
		ORDER BY created_at DESC`), channelID, userID, nowMs)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var best *MemberSanctionDto
	bestSev := -1
	for rows.Next() {
		var dto MemberSanctionDto
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.UserID, &dto.ScopeKind, &dto.ScopeID, &dto.Kind, &dto.Reason, &dto.ExpiresAt, &dto.CreatedBy, &dto.CreatedAt, &dto.RevokedAt) != nil {
			continue
		}
		matched := dto.ScopeKind == "space" || dto.ScopeID == "" || (dto.ScopeKind == resKind && dto.ScopeID == resID)
		if !matched {
			for _, p := range chain {
				if dto.ScopeKind == p.ResourceKind && dto.ScopeID == p.ResourceID {
					matched = true
					break
				}
			}
		}
		if matched {
			sev := sanctionSeverity(dto.Kind)
			if sev > bestSev {
				copyDTO := dto
				best = &copyDTO
				bestSev = sev
			}
		}
	}
	return best
}

func (s *Service) loadOverridesForChain(ctx context.Context, channelID string, chain []ResourcePolicyDto, reqKind, reqID string, nowMs int64) []ResourceOverrideDto {
	h := s.orgDBHandle()
	if h == nil {
		return nil
	}
	type pair struct{ kind, id string }
	pairs := []pair{{reqKind, reqID}}
	for _, p := range chain {
		if p.ResourceKind != reqKind || p.ResourceID != reqID {
			pairs = append(pairs, pair{p.ResourceKind, p.ResourceID})
		}
	}
	var out []ResourceOverrideDto
	for _, pr := range pairs {
		rows, err := h.db.QueryContext(ctx, h.q(`
			SELECT id, channel_id, resource_kind, resource_id, subject_kind, subject_id, action, effect, access_level, conditions_json, expires_at, created_by, created_at, updated_at
			FROM perm_resource_overrides
			WHERE channel_id = ? AND resource_kind = ? AND resource_id = ? AND (expires_at = 0 OR expires_at > ?)
			ORDER BY updated_at DESC`), channelID, pr.kind, pr.id, nowMs)
		if err != nil {
			continue
		}
		for rows.Next() {
			var dto ResourceOverrideDto
			var condRaw string
			if rows.Scan(&dto.ID, &dto.ChannelID, &dto.ResourceKind, &dto.ResourceID, &dto.SubjectKind, &dto.SubjectID, &dto.Action, &dto.Effect, &dto.AccessLevel, &condRaw, &dto.ExpiresAt, &dto.CreatedBy, &dto.CreatedAt, &dto.UpdatedAt) == nil {
				dto.Conditions = unmarshalJSONMap(condRaw)
				out = append(out, dto)
			}
		}
		_ = rows.Close()
	}
	return out
}

func (s *Service) actorDepartmentIDs(ctx context.Context, channelID, userID string) []string {
	h := s.orgDBHandle()
	if h == nil {
		return nil
	}
	if err := s.EnsureOrgSchema(ctx); err != nil {
		return nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`SELECT department_id FROM department_members WHERE channel_id = ? AND user_id = ?`), channelID, userID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Service) evalProjectScheme(ctx context.Context, channelID, projectID, userID string, member store.ChannelMemberRecord, actorDeptIDs []string, action string) (allowed, matched bool, detail string) {
	if err := s.EnsureOrgSchema(ctx); err != nil {
		return false, false, ""
	}
	binding, err := s.GetProjectPermissionBinding(ctx, channelID, userID, projectID)
	if err != nil || binding.SchemeID == "" {
		return false, false, ""
	}
	if len(binding.RoleBindings) == 0 {
		return false, false, ""
	}
	// Resolve matched project roles for this user
	var roles []protocol.ProjectRoleKey
	for _, rb := range binding.RoleBindings {
		if (rb.SubjectKind == "user" && rb.SubjectID == userID) ||
			(rb.SubjectKind == "department" && slices.Contains(actorDeptIDs, rb.SubjectID)) ||
			(rb.SubjectKind == "role_tag" && slices.Contains(member.RoleTagIDs, rb.SubjectID)) {
			roles = append(roles, rb.RoleKey)
		}
	}
	schemes, err := s.ListPermissionSchemes(ctx, channelID, userID)
	if err != nil {
		return false, false, ""
	}
	var scheme *protocol.PermissionSchemeDto
	for i := range schemes.Items {
		if schemes.Items[i].ID == binding.SchemeID {
			scheme = &schemes.Items[i]
			break
		}
	}
	if scheme == nil {
		return false, false, ""
	}
	if len(roles) == 0 {
		if scheme.Key == "confidential_dept" {
			return false, true, "Confidential department permission scheme requires explicit project role binding."
		}
		return false, false, ""
	}
	for _, rule := range scheme.RoleRules {
		if !slices.Contains(roles, rule.RoleKey) {
			continue
		}
		for _, act := range rule.Actions {
			if act == "*" || act == action || matchToolOrAction(normalizeActionToken(action), act) {
				return true, true, fmt.Sprintf("Allowed by permission scheme %q (role: %s).", scheme.Name, rule.RoleKey)
			}
		}
	}
	return false, true, fmt.Sprintf("Action %q not granted by project permission scheme %q.", action, scheme.Name)
}

func (s *Service) checkDelegatedAdmin(ctx context.Context, channelID, userID, resKind, resID, action string) (bool, string, string) {
	roles, err := s.ListDelegatedAdminRoles(ctx, channelID, userID)
	if err != nil {
		return false, "", ""
	}
	for _, r := range roles.Items {
		if !slices.Contains(r.MemberUserIds, userID) {
			continue
		}
		if resKind == "department" && len(r.ScopeDepartmentIds) > 0 && !slices.Contains(r.ScopeDepartmentIds, resID) {
			if !r.IncludeSubDepartments {
				continue
			}
		}
		for _, capKey := range r.Capabilities {
			if strings.Contains(string(capKey), "manage") || strings.EqualFold(string(capKey), action) {
				return true, r.ID, fmt.Sprintf("Allowed by delegated admin role %q (%s).", r.Name, capKey)
			}
		}
	}
	return false, "", ""
}

func (s *Service) applyApprovalChainIfAny(ctx context.Context, req PolicyRequest, dec PolicyDecision) PolicyDecision {
	h := s.orgDBHandle()
	if h == nil || !dec.Allowed {
		return dec
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, resource_kind, action_pattern, steps_json
		FROM perm_approval_chains
		WHERE channel_id = ? AND enabled = 1`), req.ChannelID)
	if err != nil {
		return dec
	}
	defer rows.Close()
	for rows.Next() {
		var id, rk, ap, stepsRaw string
		if rows.Scan(&id, &rk, &ap, &stepsRaw) != nil {
			continue
		}
		if (rk == "*" || rk == req.ResourceKind) && (ap == "*" || matchToolOrAction(normalizeActionToken(req.Action), ap)) {
			dec.RequiresApproval = true
			dec.MatchedRuleID = id
			dec.ApproverCount = countMinApprovals(stepsRaw)
			return dec
		}
	}
	return dec
}

func (s *Service) userCanReadPrivateProject(ctx context.Context, channelID, projectID, userID string) bool {
	m, err := s.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		return false
	}
	if IsAdminRole(m.BaseRole) {
		return true
	}
	dec, err := s.EvaluatePolicy(ctx, PolicyRequest{
		ChannelID:    channelID,
		ActorUserID:  userID,
		ResourceKind: "project",
		ResourceID:   projectID,
		Action:       "project.read",
	})
	return err == nil && dec.Allowed
}

func overrideMatchesSubject(ov ResourceOverrideDto, member store.ChannelMemberRecord, actorDeptIDs []string, agentID string) bool {
	switch ov.SubjectKind {
	case "everyone_member":
		return member.BaseRole != protocol.BaseRoleGuest
	case "everyone":
		return true
	case "user":
		return ov.SubjectID == member.UserID
	case "role_tag":
		return slices.Contains(member.RoleTagIDs, ov.SubjectID)
	case "department":
		return slices.Contains(actorDeptIDs, ov.SubjectID)
	case "agent":
		return agentID != "" && ov.SubjectID == agentID
	default:
		return false
	}
}

func overrideMatchesAction(ruleAction, reqAction string) bool {
	ra := normalizeActionToken(ruleAction)
	qa := normalizeActionToken(reqAction)
	if ra == "" || ra == "*" {
		return true
	}
	if ra == qa {
		return true
	}
	if strings.HasSuffix(ra, ".*") {
		prefix := strings.TrimSuffix(ra, "*")
		return strings.HasPrefix(qa, prefix)
	}
	return canonicalActionFamily(ra) == canonicalActionFamily(qa)
}

func isWriteAction(action string) bool {
	a := strings.ToLower(action)
	for _, tok := range []string{"write", "edit", "create", "update", "delete", "patch", "post", "send", "promote", "transition", "admin", "manage"} {
		if strings.Contains(a, tok) {
			return true
		}
	}
	return false
}

func isMessageAction(action string) bool {
	a := strings.ToLower(action)
	return strings.Contains(a, "message") || strings.Contains(a, "post") || strings.Contains(a, "send") || strings.Contains(a, "comment")
}

func isAdminAction(action string) bool {
	a := strings.ToLower(action)
	return strings.Contains(a, "admin") || strings.Contains(a, "manage") || strings.Contains(a, "delete") || strings.Contains(a, "rotate")
}

func isMetaAction(norm string) bool {
	return norm == "agent.invoke" || norm == "project.read" || norm == "conversation.read"
}

func inferTierForAction(action string) AccessTier {
	a := strings.ToLower(action)
	switch {
	case isAdminAction(a):
		return AccessAdmin
	case strings.Contains(a, "suggest"):
		return AccessSuggest
	case strings.Contains(a, "comment"):
		return AccessComment
	case isWriteAction(a):
		return AccessEdit
	default:
		return AccessView
	}
}

func requiredAccessTier(action, explicit string) AccessTier {
	if explicit != "" && ValidAccessTier(explicit) {
		return AccessTier(explicit)
	}
	return inferTierForAction(action)
}

func resolveProjectID(req PolicyRequest, chain []ResourcePolicyDto) string {
	if req.ResourceKind == "project" {
		return req.ResourceID
	}
	if req.ParentKind == "project" && req.ParentID != "" {
		return req.ParentID
	}
	for _, p := range chain {
		if p.ResourceKind == "project" {
			return p.ResourceID
		}
		if p.ParentKind == "project" && p.ParentID != "" {
			return p.ParentID
		}
	}
	return ""
}

func isPrivateChain(chain []ResourcePolicyDto) bool {
	for _, p := range chain {
		if p.IsPrivate {
			return true
		}
	}
	return false
}

func countMinApprovals(stepsRaw string) int {
	var steps []ApprovalChainStep
	if unmarshalSteps := jsonUnmarshalSteps(stepsRaw); len(unmarshalSteps) > 0 {
		steps = unmarshalSteps
		total := 0
		for _, st := range steps {
			if st.MinApprovals > 0 {
				total += st.MinApprovals
			} else {
				total++
			}
		}
		return total
	}
	return 1
}

func (s *Service) getResourcePolicyRaw(ctx context.Context, channelID, kind, id string) (ResourcePolicyDto, bool) {
	h := s.orgDBHandle()
	if h == nil {
		return ResourcePolicyDto{}, false
	}
	var dto ResourcePolicyDto
	var inherit, priv, locked, prot, wm, exp, ev int
	var condRaw string
	err := h.db.QueryRowContext(ctx, h.q(`
		SELECT channel_id, resource_kind, resource_id, parent_kind, parent_id, inherit_parent, is_private, is_locked,
		       security_level, default_access_level, protected_content, watermark_enabled, allow_export,
		       slowmode_seconds, allow_everyone_mention, owner_user_id, conditions_json, updated_by, updated_at
		FROM perm_resource_policies
		WHERE channel_id = ? AND resource_kind = ? AND resource_id = ?`), channelID, kind, id).Scan(
		&dto.ChannelID, &dto.ResourceKind, &dto.ResourceID, &dto.ParentKind, &dto.ParentID,
		&inherit, &priv, &locked, &dto.SecurityLevel, &dto.DefaultAccessLevel,
		&prot, &wm, &exp, &dto.SlowmodeSeconds, &ev, &dto.OwnerUserID, &condRaw, &dto.UpdatedBy, &dto.UpdatedAt,
	)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return ResourcePolicyDto{}, false
		}
		return ResourcePolicyDto{}, false
	}
	dto.InheritParent = inherit != 0
	dto.IsPrivate = priv != 0
	dto.IsLocked = locked != 0
	dto.ProtectedContent = prot != 0
	dto.WatermarkEnabled = wm != 0
	dto.AllowExport = exp != 0
	dto.AllowEveryoneMention = ev != 0
	dto.Conditions = unmarshalJSONMap(condRaw)
	return dto, true
}

func (s *Service) getAgentPolicyRaw(ctx context.Context, channelID, agentID string) (AgentPolicyDto, bool) {
	h := s.orgDBHandle()
	if h == nil {
		return AgentPolicyDto{}, false
	}
	var dto AgentPolicyDto
	var uRaw, rRaw, dRaw, pRaw, atRaw, dtRaw, raRaw string
	var dual, wt, sr int
	err := h.db.QueryRowContext(ctx, h.q(`
		SELECT channel_id, agent_id, visibility_scope, allowed_user_ids_json, allowed_role_tag_ids_json,
		       allowed_department_ids_json, enforce_dual_boundary, memory_scope_mode, allowed_project_ids_json,
		       allowed_tools_json, denied_tools_json, require_approval_tools_json, worktree_isolated,
		       secret_rotation_only_owner, daily_budget_tokens, monthly_budget_cents, tokens_used_today,
		       spend_used_month_cents, budget_period_key, updated_by, updated_at
		FROM perm_agent_policies
		WHERE channel_id = ? AND agent_id = ?`), channelID, agentID).Scan(
		&dto.ChannelID, &dto.AgentID, &dto.VisibilityScope, &uRaw, &rRaw, &dRaw,
		&dual, &dto.MemoryScopeMode, &pRaw, &atRaw, &dtRaw, &raRaw,
		&wt, &sr, &dto.DailyBudgetTokens, &dto.MonthlyBudgetCents, &dto.TokensUsedToday,
		&dto.SpendUsedMonthCents, &dto.BudgetPeriodKey, &dto.UpdatedBy, &dto.UpdatedAt,
	)
	if err != nil {
		return AgentPolicyDto{}, false
	}
	dto.AllowedUserIDs = unmarshalStringSlice(uRaw)
	dto.AllowedRoleTagIDs = unmarshalStringSlice(rRaw)
	dto.AllowedDepartmentIDs = unmarshalStringSlice(dRaw)
	dto.AllowedProjectIDs = unmarshalStringSlice(pRaw)
	dto.AllowedTools = unmarshalStringSlice(atRaw)
	dto.DeniedTools = unmarshalStringSlice(dtRaw)
	dto.RequireApprovalTools = unmarshalStringSlice(raRaw)
	dto.EnforceDualBoundary = dual != 0
	dto.WorktreeIsolated = wt != 0
	dto.SecretRotationOnlyOwner = sr != 0
	return dto, true
}
