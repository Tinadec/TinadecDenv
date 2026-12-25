package perm

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

func jsonUnmarshalSteps(raw string) []ApprovalChainStep {
	if strings.TrimSpace(raw) == "" {
		return []ApprovalChainStep{}
	}
	var out []ApprovalChainStep
	if json.Unmarshal([]byte(raw), &out) != nil || out == nil {
		return []ApprovalChainStep{}
	}
	return out
}

func jsonUnmarshalReviewItems(raw string) []AccessReviewItem {
	if strings.TrimSpace(raw) == "" {
		return []AccessReviewItem{}
	}
	var out []AccessReviewItem
	if json.Unmarshal([]byte(raw), &out) != nil || out == nil {
		return []AccessReviewItem{}
	}
	return out
}

func (s *Service) requireAdminForPolicy(ctx context.Context, channelID, actorID string) error {
	ok, err := s.eval.CanManageRoles(ctx, channelID, actorID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrForbidden
	}
	return nil
}

// --- P0/P1: Resource Policies ---

func (s *Service) GetResourcePolicy(ctx context.Context, channelID, actorID, kind, id string) (ResourcePolicyDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return ResourcePolicyDto{}, err
	}
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		return ResourcePolicyDto{}, ErrForbidden
	}
	if p, ok := s.getResourcePolicyRaw(ctx, channelID, kind, id); ok {
		return p, nil
	}
	return ResourcePolicyDto{
		ChannelID:            channelID,
		ResourceKind:         kind,
		ResourceID:           id,
		InheritParent:        true,
		SecurityLevel:        "internal",
		DefaultAccessLevel:   string(AccessEdit),
		AllowExport:          true,
		AllowEveryoneMention: true,
		Conditions:           map[string]any{},
	}, nil
}

func (s *Service) PutResourcePolicy(ctx context.Context, channelID, actorID string, dto ResourcePolicyDto) (ResourcePolicyDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return ResourcePolicyDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return ResourcePolicyDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return ResourcePolicyDto{}, err
	}
	if strings.TrimSpace(dto.ResourceKind) == "" || strings.TrimSpace(dto.ResourceID) == "" {
		return ResourcePolicyDto{}, newPermError(400, "invalid_request", "resource_kind and resource_id are required", nil)
	}
	if !ValidAccessTier(dto.DefaultAccessLevel) {
		return ResourcePolicyDto{}, newPermError(400, "invalid_request", "invalid default_access_level", nil)
	}
	if dto.DefaultAccessLevel == "" {
		dto.DefaultAccessLevel = string(AccessEdit)
	}
	if dto.SecurityLevel == "" {
		dto.SecurityLevel = "internal"
	}
	if dto.SlowmodeSeconds < 0 {
		dto.SlowmodeSeconds = 0
	}
	h := s.orgDBHandle()
	if h == nil {
		return ResourcePolicyDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	nowMs := s.clock()
	dto.ChannelID = channelID
	dto.UpdatedBy = actorID
	dto.UpdatedAt = nowMs
	if dto.Conditions == nil {
		dto.Conditions = map[string]any{}
	}
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_resource_policies (
			channel_id, resource_kind, resource_id, parent_kind, parent_id, inherit_parent,
			is_private, is_locked, security_level, default_access_level,
			protected_content, watermark_enabled, allow_export, slowmode_seconds,
			allow_everyone_mention, owner_user_id, conditions_json, updated_by, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (channel_id, resource_kind, resource_id) DO UPDATE SET
			parent_kind = EXCLUDED.parent_kind,
			parent_id = EXCLUDED.parent_id,
			inherit_parent = EXCLUDED.inherit_parent,
			is_private = EXCLUDED.is_private,
			is_locked = EXCLUDED.is_locked,
			security_level = EXCLUDED.security_level,
			default_access_level = EXCLUDED.default_access_level,
			protected_content = EXCLUDED.protected_content,
			watermark_enabled = EXCLUDED.watermark_enabled,
			allow_export = EXCLUDED.allow_export,
			slowmode_seconds = EXCLUDED.slowmode_seconds,
			allow_everyone_mention = EXCLUDED.allow_everyone_mention,
			owner_user_id = EXCLUDED.owner_user_id,
			conditions_json = EXCLUDED.conditions_json,
			updated_by = EXCLUDED.updated_by,
			updated_at = EXCLUDED.updated_at`),
		channelID, dto.ResourceKind, dto.ResourceID, dto.ParentKind, dto.ParentID, boolToInt(dto.InheritParent),
		boolToInt(dto.IsPrivate), boolToInt(dto.IsLocked), dto.SecurityLevel, dto.DefaultAccessLevel,
		boolToInt(dto.ProtectedContent), boolToInt(dto.WatermarkEnabled), boolToInt(dto.AllowExport),
		dto.SlowmodeSeconds, boolToInt(dto.AllowEveryoneMention), dto.OwnerUserID,
		marshalJSONMap(dto.Conditions), actorID, nowMs,
	)
	if err != nil {
		return ResourcePolicyDto{}, err
	}
	return dto, nil
}

// --- P1: 3-State Resource Overrides (Allow / Deny / Inherit) ---

func (s *Service) ListResourceOverrides(ctx context.Context, channelID, actorID, kind, id string) ([]ResourceOverrideDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		return nil, ErrForbidden
	}
	h := s.orgDBHandle()
	if h == nil {
		return []ResourceOverrideDto{}, nil
	}
	q := `SELECT id, channel_id, resource_kind, resource_id, subject_kind, subject_id, action, effect, access_level, conditions_json, expires_at, created_by, created_at, updated_at
	      FROM perm_resource_overrides WHERE channel_id = ?`
	args := []any{channelID}
	if kind != "" {
		q += ` AND resource_kind = ?`
		args = append(args, kind)
	}
	if id != "" {
		q += ` AND resource_id = ?`
		args = append(args, id)
	}
	q += ` ORDER BY updated_at DESC`
	rows, err := h.db.QueryContext(ctx, h.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ResourceOverrideDto{}
	for rows.Next() {
		var dto ResourceOverrideDto
		var condRaw string
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.ResourceKind, &dto.ResourceID, &dto.SubjectKind, &dto.SubjectID, &dto.Action, &dto.Effect, &dto.AccessLevel, &condRaw, &dto.ExpiresAt, &dto.CreatedBy, &dto.CreatedAt, &dto.UpdatedAt) == nil {
			dto.Conditions = unmarshalJSONMap(condRaw)
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Service) PutResourceOverride(ctx context.Context, channelID, actorID string, dto ResourceOverrideDto) (ResourceOverrideDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return ResourceOverrideDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return ResourceOverrideDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return ResourceOverrideDto{}, err
	}
	if dto.ResourceKind == "" || dto.ResourceID == "" || dto.SubjectKind == "" || dto.SubjectID == "" {
		return ResourceOverrideDto{}, newPermError(400, "invalid_request", "resource and subject fields are required", nil)
	}
	if dto.Effect != "allow" && dto.Effect != "deny" && dto.Effect != "inherit" {
		return ResourceOverrideDto{}, newPermError(400, "invalid_request", "effect must be allow, deny, or inherit", nil)
	}
	if !ValidAccessTier(dto.AccessLevel) {
		return ResourceOverrideDto{}, newPermError(400, "invalid_request", "invalid access_level", nil)
	}
	if dto.Action == "" {
		dto.Action = "*"
	}
	h := s.orgDBHandle()
	if h == nil {
		return ResourceOverrideDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	// If "inherit", remove any existing matching override cleanly
	if dto.Effect == "inherit" {
		_, err := h.db.ExecContext(ctx, h.q(`
			DELETE FROM perm_resource_overrides
			WHERE channel_id = ? AND resource_kind = ? AND resource_id = ? AND subject_kind = ? AND subject_id = ? AND action = ?`),
			channelID, dto.ResourceKind, dto.ResourceID, dto.SubjectKind, dto.SubjectID, dto.Action,
		)
		if err != nil {
			return ResourceOverrideDto{}, err
		}
		dto.ChannelID = channelID
		return dto, nil
	}
	nowMs := s.clock()
	if dto.ID == "" {
		dto.ID = newPolicyID("ovr")
	}
	dto.ChannelID = channelID
	dto.CreatedBy = actorID
	dto.CreatedAt = nowMs
	dto.UpdatedAt = nowMs
	if dto.Conditions == nil {
		dto.Conditions = map[string]any{}
	}
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_resource_overrides (
			id, channel_id, resource_kind, resource_id, subject_kind, subject_id,
			action, effect, access_level, conditions_json, expires_at, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			action = EXCLUDED.action,
			effect = EXCLUDED.effect,
			access_level = EXCLUDED.access_level,
			conditions_json = EXCLUDED.conditions_json,
			expires_at = EXCLUDED.expires_at,
			updated_at = EXCLUDED.updated_at`),
		dto.ID, channelID, dto.ResourceKind, dto.ResourceID, dto.SubjectKind, dto.SubjectID,
		dto.Action, dto.Effect, dto.AccessLevel, marshalJSONMap(dto.Conditions), dto.ExpiresAt,
		actorID, nowMs, nowMs,
	)
	if err != nil {
		return ResourceOverrideDto{}, err
	}
	return dto, nil
}

func (s *Service) DeleteResourceOverride(ctx context.Context, channelID, actorID, overrideID string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DeleteResult{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM perm_resource_overrides WHERE channel_id = ? AND id = ?`), channelID, overrideID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: overrideID}, nil
}

// --- P1: IM Categories ---

func (s *Service) ListCategories(ctx context.Context, channelID, actorID string) ([]CategoryDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		return nil, ErrForbidden
	}
	h := s.orgDBHandle()
	if h == nil {
		return []CategoryDto{}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, name, sort_order, is_private, member_ids_json, role_tag_ids_json, created_at, updated_at
		FROM perm_categories WHERE channel_id = ? ORDER BY sort_order ASC, created_at ASC`), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CategoryDto{}
	for rows.Next() {
		var dto CategoryDto
		var priv int
		var mRaw, rRaw string
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.Name, &dto.SortOrder, &priv, &mRaw, &rRaw, &dto.CreatedAt, &dto.UpdatedAt) == nil {
			dto.IsPrivate = priv != 0
			dto.MemberIDs = unmarshalStringSlice(mRaw)
			dto.RoleTagIDs = unmarshalStringSlice(rRaw)
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Service) SaveCategory(ctx context.Context, channelID, actorID string, dto CategoryDto) (CategoryDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return CategoryDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return CategoryDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return CategoryDto{}, err
	}
	dto.Name = strings.TrimSpace(dto.Name)
	if dto.Name == "" {
		return CategoryDto{}, newPermError(400, "invalid_request", "category name is required", nil)
	}
	h := s.orgDBHandle()
	if h == nil {
		return CategoryDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	nowMs := s.clock()
	if dto.ID == "" {
		dto.ID = newPolicyID("cat")
	}
	dto.ChannelID = channelID
	dto.CreatedAt = nowMs
	dto.UpdatedAt = nowMs
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_categories (id, channel_id, name, sort_order, is_private, member_ids_json, role_tag_ids_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			name = EXCLUDED.name,
			sort_order = EXCLUDED.sort_order,
			is_private = EXCLUDED.is_private,
			member_ids_json = EXCLUDED.member_ids_json,
			role_tag_ids_json = EXCLUDED.role_tag_ids_json,
			updated_at = EXCLUDED.updated_at`),
		dto.ID, channelID, dto.Name, dto.SortOrder, boolToInt(dto.IsPrivate),
		marshalStringSlice(dto.MemberIDs), marshalStringSlice(dto.RoleTagIDs), nowMs, nowMs,
	)
	if err != nil {
		return CategoryDto{}, err
	}
	return dto, nil
}

func (s *Service) DeleteCategory(ctx context.Context, channelID, actorID, id string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DeleteResult{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM perm_categories WHERE channel_id = ? AND id = ?`), channelID, id)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: id}, nil
}

// --- P1: Expiring Sanctions (Telegram/Discord) ---

func (s *Service) ListSanctions(ctx context.Context, channelID, actorID, userID string, includeRevoked bool) ([]MemberSanctionDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	if actorID != userID {
		if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
			return nil, err
		}
	}
	h := s.orgDBHandle()
	if h == nil {
		return []MemberSanctionDto{}, nil
	}
	q := `SELECT id, channel_id, user_id, scope_kind, scope_id, kind, reason, expires_at, created_by, created_at, revoked_at
	      FROM perm_member_sanctions WHERE channel_id = ?`
	args := []any{channelID}
	if userID != "" {
		q += ` AND user_id = ?`
		args = append(args, userID)
	}
	if !includeRevoked {
		q += ` AND revoked_at = 0`
	}
	q += ` ORDER BY created_at DESC`
	rows, err := h.db.QueryContext(ctx, h.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MemberSanctionDto{}
	for rows.Next() {
		var dto MemberSanctionDto
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.UserID, &dto.ScopeKind, &dto.ScopeID, &dto.Kind, &dto.Reason, &dto.ExpiresAt, &dto.CreatedBy, &dto.CreatedAt, &dto.RevokedAt) == nil {
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Service) CreateSanction(ctx context.Context, channelID, actorID string, dto MemberSanctionDto) (MemberSanctionDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return MemberSanctionDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return MemberSanctionDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		if !s.HasGranularAdminCap(ctx, channelID, actorID, "mute_users") && !s.HasGranularAdminCap(ctx, channelID, actorID, "ban_users") {
			return MemberSanctionDto{}, err
		}
	}
	if dto.UserID == "" || !slices.Contains([]string{"mute", "ban", "readonly", "slowmode"}, dto.Kind) {
		return MemberSanctionDto{}, newPermError(400, "invalid_request", "valid user_id and kind (mute|ban|readonly|slowmode) are required", nil)
	}
	if dto.ScopeKind == "" {
		dto.ScopeKind = "space"
	}
	h := s.orgDBHandle()
	if h == nil {
		return MemberSanctionDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	nowMs := s.clock()
	dto.ID = newPolicyID("snc")
	dto.ChannelID = channelID
	dto.CreatedBy = actorID
	dto.CreatedAt = nowMs
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_member_sanctions (id, channel_id, user_id, scope_kind, scope_id, kind, reason, expires_at, created_by, created_at, revoked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`),
		dto.ID, channelID, dto.UserID, dto.ScopeKind, dto.ScopeID, dto.Kind, dto.Reason, dto.ExpiresAt, actorID, nowMs,
	)
	if err != nil {
		return MemberSanctionDto{}, err
	}
	return dto, nil
}

func (s *Service) RevokeSanction(ctx context.Context, channelID, actorID, id string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DeleteResult{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	res, err := h.db.ExecContext(ctx, h.q(`UPDATE perm_member_sanctions SET revoked_at = ? WHERE channel_id = ? AND id = ? AND revoked_at = 0`), s.clock(), channelID, id)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: id}, nil
}

// --- P1: Telegram-style Granular Admin Capabilities ---

func (s *Service) HasGranularAdminCap(ctx context.Context, channelID, userID, capKey string) bool {
	if member, err := s.channels.GetChannelMember(ctx, channelID, userID); err == nil && member.BaseRole == protocol.BaseRoleOwner {
		return true
	}
	dto, err := s.GetAdminCapabilities(ctx, channelID, userID)
	if err != nil {
		return false
	}
	return slices.Contains(dto.Capabilities, "*") || slices.Contains(dto.Capabilities, capKey)
}

func (s *Service) GetAdminCapabilities(ctx context.Context, channelID, userID string) (AdminCapabilitiesDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return AdminCapabilitiesDto{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return AdminCapabilitiesDto{ChannelID: channelID, UserID: userID, Capabilities: []string{}}, nil
	}
	var dto AdminCapabilitiesDto
	var raw string
	var anon int
	err := h.db.QueryRowContext(ctx, h.q(`
		SELECT channel_id, user_id, capabilities_json, is_anonymous_admin, updated_by, updated_at
		FROM perm_admin_capabilities WHERE channel_id = ? AND user_id = ?`), channelID, userID).Scan(
		&dto.ChannelID, &dto.UserID, &raw, &anon, &dto.UpdatedBy, &dto.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AdminCapabilitiesDto{ChannelID: channelID, UserID: userID, Capabilities: []string{}}, nil
		}
		return AdminCapabilitiesDto{}, err
	}
	dto.Capabilities = unmarshalStringSlice(raw)
	dto.IsAnonymousAdmin = anon != 0
	return dto, nil
}

func (s *Service) PutAdminCapabilities(ctx context.Context, channelID, actorID string, dto AdminCapabilitiesDto) (AdminCapabilitiesDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return AdminCapabilitiesDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return AdminCapabilitiesDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return AdminCapabilitiesDto{}, err
	}
	if dto.UserID == "" {
		return AdminCapabilitiesDto{}, newPermError(400, "invalid_request", "user_id is required", nil)
	}
	h := s.orgDBHandle()
	if h == nil {
		return AdminCapabilitiesDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	nowMs := s.clock()
	dto.ChannelID = channelID
	dto.UpdatedBy = actorID
	dto.UpdatedAt = nowMs
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_admin_capabilities (channel_id, user_id, capabilities_json, is_anonymous_admin, updated_by, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (channel_id, user_id) DO UPDATE SET
			capabilities_json = EXCLUDED.capabilities_json,
			is_anonymous_admin = EXCLUDED.is_anonymous_admin,
			updated_by = EXCLUDED.updated_by,
			updated_at = EXCLUDED.updated_at`),
		channelID, dto.UserID, marshalStringSlice(dto.Capabilities), boolToInt(dto.IsAnonymousAdmin), actorID, nowMs,
	)
	if err != nil {
		return AdminCapabilitiesDto{}, err
	}
	return dto, nil
}

// --- P0: AI Agent Governance Policies & Budget Recording ---

func (s *Service) GetAgentPolicy(ctx context.Context, channelID, actorID, agentID string) (AgentPolicyDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return AgentPolicyDto{}, err
	}
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		return AgentPolicyDto{}, ErrForbidden
	}
	if dto, ok := s.getAgentPolicyRaw(ctx, channelID, agentID); ok {
		return dto, nil
	}
	return AgentPolicyDto{
		ChannelID:               channelID,
		AgentID:                 agentID,
		VisibilityScope:         "workspace",
		AllowedUserIDs:          []string{},
		AllowedRoleTagIDs:       []string{},
		AllowedDepartmentIDs:    []string{},
		EnforceDualBoundary:     true,
		MemoryScopeMode:         "project_isolated",
		AllowedProjectIDs:       []string{},
		AllowedTools:            []string{},
		DeniedTools:             []string{},
		RequireApprovalTools:    []string{},
		WorktreeIsolated:        true,
		SecretRotationOnlyOwner: true,
	}, nil
}

func (s *Service) PutAgentPolicy(ctx context.Context, channelID, actorID string, dto AgentPolicyDto) (AgentPolicyDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return AgentPolicyDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return AgentPolicyDto{}, err
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		return AgentPolicyDto{}, ErrForbidden
	}
	agent, err := s.perms.GetAgentProfile(ctx, channelID, dto.AgentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return AgentPolicyDto{}, ErrNotFound
		}
		return AgentPolicyDto{}, err
	}
	if !IsAdminRole(member.BaseRole) && agent.OwnerUserID != actorID {
		return AgentPolicyDto{}, ErrForbidden
	}
	if dto.VisibilityScope == "" {
		dto.VisibilityScope = "workspace"
	}
	if !slices.Contains([]string{"private_owner", "specific_subjects", "workspace"}, dto.VisibilityScope) {
		return AgentPolicyDto{}, newPermError(400, "invalid_request", "invalid visibility_scope", nil)
	}
	if dto.MemoryScopeMode == "" {
		dto.MemoryScopeMode = "project_isolated"
	}
	h := s.orgDBHandle()
	if h == nil {
		return AgentPolicyDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	nowMs := s.clock()
	periodKey := time.UnixMilli(nowMs).UTC().Format("2006-01-02")
	dto.ChannelID = channelID
	dto.BudgetPeriodKey = periodKey
	dto.UpdatedBy = actorID
	dto.UpdatedAt = nowMs
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_agent_policies (
			channel_id, agent_id, visibility_scope, allowed_user_ids_json, allowed_role_tag_ids_json,
			allowed_department_ids_json, enforce_dual_boundary, memory_scope_mode, allowed_project_ids_json,
			allowed_tools_json, denied_tools_json, require_approval_tools_json, worktree_isolated,
			secret_rotation_only_owner, daily_budget_tokens, monthly_budget_cents, tokens_used_today,
			spend_used_month_cents, budget_period_key, updated_by, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (channel_id, agent_id) DO UPDATE SET
			visibility_scope = EXCLUDED.visibility_scope,
			allowed_user_ids_json = EXCLUDED.allowed_user_ids_json,
			allowed_role_tag_ids_json = EXCLUDED.allowed_role_tag_ids_json,
			allowed_department_ids_json = EXCLUDED.allowed_department_ids_json,
			enforce_dual_boundary = EXCLUDED.enforce_dual_boundary,
			memory_scope_mode = EXCLUDED.memory_scope_mode,
			allowed_project_ids_json = EXCLUDED.allowed_project_ids_json,
			allowed_tools_json = EXCLUDED.allowed_tools_json,
			denied_tools_json = EXCLUDED.denied_tools_json,
			require_approval_tools_json = EXCLUDED.require_approval_tools_json,
			worktree_isolated = EXCLUDED.worktree_isolated,
			secret_rotation_only_owner = EXCLUDED.secret_rotation_only_owner,
			daily_budget_tokens = EXCLUDED.daily_budget_tokens,
			monthly_budget_cents = EXCLUDED.monthly_budget_cents,
			updated_by = EXCLUDED.updated_by,
			updated_at = EXCLUDED.updated_at`),
		channelID, dto.AgentID, dto.VisibilityScope,
		marshalStringSlice(dto.AllowedUserIDs), marshalStringSlice(dto.AllowedRoleTagIDs), marshalStringSlice(dto.AllowedDepartmentIDs),
		boolToInt(dto.EnforceDualBoundary), dto.MemoryScopeMode, marshalStringSlice(dto.AllowedProjectIDs),
		marshalStringSlice(dto.AllowedTools), marshalStringSlice(dto.DeniedTools), marshalStringSlice(dto.RequireApprovalTools),
		boolToInt(dto.WorktreeIsolated), boolToInt(dto.SecretRotationOnlyOwner),
		dto.DailyBudgetTokens, dto.MonthlyBudgetCents, dto.TokensUsedToday, dto.SpendUsedMonthCents,
		periodKey, actorID, nowMs,
	)
	if err != nil {
		return AgentPolicyDto{}, err
	}
	return dto, nil
}

// RecordAgentUsage atomically records tokens/cost against an agent's budget counters.
func (s *Service) RecordAgentUsage(ctx context.Context, channelID, agentID string, tokens, cents int64) error {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return err
	}
	h := s.orgDBHandle()
	if h == nil {
		return nil
	}
	periodKey := time.UnixMilli(s.clock()).UTC().Format("2006-01-02")
	_, err := h.db.ExecContext(ctx, h.q(`
		UPDATE perm_agent_policies
		SET tokens_used_today = CASE WHEN budget_period_key = ? THEN tokens_used_today + ? ELSE ? END,
		    spend_used_month_cents = spend_used_month_cents + ?,
		    budget_period_key = ?,
		    updated_at = ?
		WHERE channel_id = ? AND agent_id = ?`),
		periodKey, tokens, tokens, cents, periodKey, s.clock(), channelID, agentID,
	)
	return err
}

// --- P1: Jira/Linear Workflow Transition Guards & Field-Level Locks ---

func (s *Service) ListWorkflowGuards(ctx context.Context, channelID, actorID, projectID string) ([]WorkflowGuardDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		return nil, ErrForbidden
	}
	h := s.orgDBHandle()
	if h == nil {
		return []WorkflowGuardDto{}, nil
	}
	q := `SELECT id, channel_id, project_id, guard_kind, from_state, to_state, field_name,
	             allowed_roles_json, allowed_role_tag_ids_json, allowed_user_ids_json,
	             require_approval, approver_count, required_fields_json, enabled, created_by, created_at, updated_at
	      FROM perm_workflow_guards WHERE channel_id = ?`
	args := []any{channelID}
	if projectID != "" {
		q += ` AND (project_id = ? OR project_id = '')`
		args = append(args, projectID)
	}
	q += ` ORDER BY created_at DESC`
	rows, err := h.db.QueryContext(ctx, h.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkflowGuardDto{}
	for rows.Next() {
		var dto WorkflowGuardDto
		var rRaw, rtRaw, uRaw, rfRaw string
		var reqAppr, en int
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.ProjectID, &dto.GuardKind, &dto.FromState, &dto.ToState, &dto.FieldName,
			&rRaw, &rtRaw, &uRaw, &reqAppr, &dto.ApproverCount, &rfRaw, &en, &dto.CreatedBy, &dto.CreatedAt, &dto.UpdatedAt) == nil {
			dto.AllowedRoles = unmarshalStringSlice(rRaw)
			dto.AllowedRoleTagIDs = unmarshalStringSlice(rtRaw)
			dto.AllowedUserIDs = unmarshalStringSlice(uRaw)
			dto.RequiredFields = unmarshalStringSlice(rfRaw)
			dto.RequireApproval = reqAppr != 0
			dto.Enabled = en != 0
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Service) SaveWorkflowGuard(ctx context.Context, channelID, actorID string, dto WorkflowGuardDto) (WorkflowGuardDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return WorkflowGuardDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return WorkflowGuardDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return WorkflowGuardDto{}, err
	}
	if dto.GuardKind != "transition" && dto.GuardKind != "field_edit" {
		dto.GuardKind = "transition"
	}
	if dto.FromState == "" {
		dto.FromState = "*"
	}
	if dto.ToState == "" {
		dto.ToState = "*"
	}
	h := s.orgDBHandle()
	if h == nil {
		return WorkflowGuardDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	nowMs := s.clock()
	if dto.ID == "" {
		dto.ID = newPolicyID("wfg")
	}
	dto.ChannelID = channelID
	dto.CreatedBy = actorID
	dto.CreatedAt = nowMs
	dto.UpdatedAt = nowMs
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_workflow_guards (
			id, channel_id, project_id, guard_kind, from_state, to_state, field_name,
			allowed_roles_json, allowed_role_tag_ids_json, allowed_user_ids_json,
			require_approval, approver_count, required_fields_json, enabled, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			project_id = EXCLUDED.project_id,
			guard_kind = EXCLUDED.guard_kind,
			from_state = EXCLUDED.from_state,
			to_state = EXCLUDED.to_state,
			field_name = EXCLUDED.field_name,
			allowed_roles_json = EXCLUDED.allowed_roles_json,
			allowed_role_tag_ids_json = EXCLUDED.allowed_role_tag_ids_json,
			allowed_user_ids_json = EXCLUDED.allowed_user_ids_json,
			require_approval = EXCLUDED.require_approval,
			approver_count = EXCLUDED.approver_count,
			required_fields_json = EXCLUDED.required_fields_json,
			enabled = EXCLUDED.enabled,
			updated_at = EXCLUDED.updated_at`),
		dto.ID, channelID, dto.ProjectID, dto.GuardKind, dto.FromState, dto.ToState, dto.FieldName,
		marshalStringSlice(dto.AllowedRoles), marshalStringSlice(dto.AllowedRoleTagIDs), marshalStringSlice(dto.AllowedUserIDs),
		boolToInt(dto.RequireApproval), dto.ApproverCount, marshalStringSlice(dto.RequiredFields),
		boolToInt(dto.Enabled), actorID, nowMs, nowMs,
	)
	if err != nil {
		return WorkflowGuardDto{}, err
	}
	return dto, nil
}

func (s *Service) DeleteWorkflowGuard(ctx context.Context, channelID, actorID, id string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DeleteResult{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM perm_workflow_guards WHERE channel_id = ? AND id = ?`), channelID, id)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: id}, nil
}

// CheckWorkflowTransition enforces Jira/Linear state transition guards & field edit locks.
func (s *Service) CheckWorkflowTransition(ctx context.Context, channelID, actorID, projectID, fromState, toState string, presentFields []string) PolicyDecision {
	dec := PolicyDecision{Allowed: true, Effect: "allow", ReasonCode: "no_guard_matched", MatchedLayer: "workflow_guard"}
	guards, err := s.ListWorkflowGuards(ctx, channelID, actorID, projectID)
	if err != nil {
		return dec
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		return PolicyDecision{Allowed: false, Effect: "deny", ReasonCode: "not_space_member", MatchedLayer: "workflow_guard"}
	}
	for _, g := range guards {
		if !g.Enabled || g.GuardKind != "transition" {
			continue
		}
		if (g.FromState != "*" && !strings.EqualFold(g.FromState, fromState)) ||
			(g.ToState != "*" && !strings.EqualFold(g.ToState, toState)) {
			continue
		}
		for _, rf := range g.RequiredFields {
			if !slices.Contains(presentFields, rf) {
				return PolicyDecision{
					Allowed: false, Effect: "deny", ReasonCode: "missing_required_field",
					MatchedLayer: "workflow_guard", MatchedRuleID: g.ID,
					Explanation: fmt.Sprintf("Transition %s -> %s requires field %q.", fromState, toState, rf),
				}
			}
		}
		if !actorMatchesGuard(g, member) {
			return PolicyDecision{
				Allowed: false, Effect: "deny", ReasonCode: "workflow_transition_forbidden",
				MatchedLayer: "workflow_guard", MatchedRuleID: g.ID,
				Explanation: fmt.Sprintf("Role %s cannot transition %s -> %s.", member.BaseRole, fromState, toState),
			}
		}
		if g.RequireApproval {
			dec.RequiresApproval = true
			dec.ApproverCount = g.ApproverCount
			dec.MatchedRuleID = g.ID
		}
	}
	return dec
}

// CheckFieldEditAllowed checks Jira/Linear field-level edit locks.
func (s *Service) CheckFieldEditAllowed(ctx context.Context, channelID, actorID, projectID, fieldName string) PolicyDecision {
	dec := PolicyDecision{Allowed: true, Effect: "allow", ReasonCode: "no_field_lock", MatchedLayer: "field_guard"}
	guards, err := s.ListWorkflowGuards(ctx, channelID, actorID, projectID)
	if err != nil {
		return dec
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		return PolicyDecision{Allowed: false, Effect: "deny", ReasonCode: "not_space_member", MatchedLayer: "field_guard"}
	}
	for _, g := range guards {
		if !g.Enabled || g.GuardKind != "field_edit" {
			continue
		}
		if !strings.EqualFold(g.FieldName, fieldName) {
			continue
		}
		if !actorMatchesGuard(g, member) {
			return PolicyDecision{
				Allowed: false, Effect: "deny", ReasonCode: "field_edit_locked",
				MatchedLayer: "field_guard", MatchedRuleID: g.ID,
				Explanation: fmt.Sprintf("Field %q is locked for role %s.", fieldName, member.BaseRole),
			}
		}
	}
	return dec
}

func actorMatchesGuard(g WorkflowGuardDto, member store.ChannelMemberRecord) bool {
	if len(g.AllowedRoles) == 0 && len(g.AllowedRoleTagIDs) == 0 && len(g.AllowedUserIDs) == 0 {
		return true
	}
	if member.BaseRole == protocol.BaseRoleOwner || slices.Contains(g.AllowedRoles, string(member.BaseRole)) {
		return true
	}
	if slices.Contains(g.AllowedUserIDs, member.UserID) {
		return true
	}
	for _, rt := range member.RoleTagIDs {
		if slices.Contains(g.AllowedRoleTagIDs, rt) {
			return true
		}
	}
	return false
}

// --- P1: Notion/Lark External Share Links ---

func (s *Service) ListShareLinks(ctx context.Context, channelID, actorID, kind, id string) ([]ShareLinkDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		return nil, ErrForbidden
	}
	h := s.orgDBHandle()
	if h == nil {
		return []ShareLinkDto{}, nil
	}
	q := `SELECT id, channel_id, resource_kind, resource_id, label, access_level, password_hash, allow_download, watermark_enabled, no_index, max_uses, use_count, expires_at, revoked_at, created_by, created_at
	      FROM perm_share_links WHERE channel_id = ?`
	args := []any{channelID}
	if kind != "" {
		q += ` AND resource_kind = ?`
		args = append(args, kind)
	}
	if id != "" {
		q += ` AND resource_id = ?`
		args = append(args, id)
	}
	q += ` ORDER BY created_at DESC`
	rows, err := h.db.QueryContext(ctx, h.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ShareLinkDto{}
	for rows.Next() {
		var dto ShareLinkDto
		var pwHash string
		var dl, wm, ni int
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.ResourceKind, &dto.ResourceID, &dto.Label, &dto.AccessLevel,
			&pwHash, &dl, &wm, &ni, &dto.MaxUses, &dto.UseCount, &dto.ExpiresAt, &dto.RevokedAt, &dto.CreatedBy, &dto.CreatedAt) == nil {
			dto.HasPassword = pwHash != ""
			dto.AllowDownload = dl != 0
			dto.WatermarkEnabled = wm != 0
			dto.NoIndex = ni != 0
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Service) CreateShareLink(ctx context.Context, channelID, actorID string, dto ShareLinkDto, password string) (ShareLinkDto, string, error) {
	if err := s.checkWrite(ctx); err != nil {
		return ShareLinkDto{}, "", err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return ShareLinkDto{}, "", err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return ShareLinkDto{}, "", err
	}
	if dto.ResourceKind == "" || dto.ResourceID == "" {
		return ShareLinkDto{}, "", newPermError(400, "invalid_request", "resource_kind and resource_id are required", nil)
	}
	if dto.AccessLevel == "" {
		dto.AccessLevel = string(AccessView)
	}
	h := s.orgDBHandle()
	if h == nil {
		return ShareLinkDto{}, "", newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	plainToken, _, tokenHash := newOpaqueToken("shr")
	salt, pwHash := hashSecretWithSalt(password)
	nowMs := s.clock()
	dto.ID = newPolicyID("lnk")
	dto.ChannelID = channelID
	dto.HasPassword = pwHash != ""
	dto.CreatedBy = actorID
	dto.CreatedAt = nowMs
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_share_links (
			id, channel_id, resource_kind, resource_id, token_hash, label, access_level,
			password_salt, password_hash, allow_download, watermark_enabled, no_index,
			max_uses, use_count, expires_at, revoked_at, created_by, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, 0, ?, ?)`),
		dto.ID, channelID, dto.ResourceKind, dto.ResourceID, tokenHash, dto.Label, dto.AccessLevel,
		salt, pwHash, boolToInt(dto.AllowDownload), boolToInt(dto.WatermarkEnabled), boolToInt(dto.NoIndex),
		dto.MaxUses, dto.ExpiresAt, actorID, nowMs,
	)
	if err != nil {
		return ShareLinkDto{}, "", err
	}
	return dto, plainToken, nil
}

func (s *Service) VerifyShareLink(ctx context.Context, rawToken, password string) (ShareLinkDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return ShareLinkDto{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return ShareLinkDto{}, ErrNotFound
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawToken)))
	th := hex.EncodeToString(sum[:])
	var dto ShareLinkDto
	var salt, pwHash string
	var dl, wm, ni int
	err := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, channel_id, resource_kind, resource_id, label, access_level,
		       password_salt, password_hash, allow_download, watermark_enabled, no_index,
		       max_uses, use_count, expires_at, revoked_at, created_by, created_at
		FROM perm_share_links WHERE token_hash = ?`), th).Scan(
		&dto.ID, &dto.ChannelID, &dto.ResourceKind, &dto.ResourceID, &dto.Label, &dto.AccessLevel,
		&salt, &pwHash, &dl, &wm, &ni, &dto.MaxUses, &dto.UseCount, &dto.ExpiresAt, &dto.RevokedAt, &dto.CreatedBy, &dto.CreatedAt,
	)
	if err != nil {
		return ShareLinkDto{}, ErrNotFound
	}
	if dto.RevokedAt > 0 {
		return ShareLinkDto{}, newPermError(403, "share_link_revoked", "share link has been revoked", nil)
	}
	if dto.ExpiresAt > 0 && s.clock() > dto.ExpiresAt {
		return ShareLinkDto{}, newPermError(403, "share_link_expired", "share link has expired", nil)
	}
	if dto.MaxUses > 0 && dto.UseCount >= dto.MaxUses {
		return ShareLinkDto{}, newPermError(403, "share_link_limit", "share link usage limit reached", nil)
	}
	if !verifySecretWithSalt(password, salt, pwHash) {
		return ShareLinkDto{}, newPermError(403, "share_link_password_invalid", "invalid share link password", nil)
	}
	_, _ = h.db.ExecContext(ctx, h.q(`UPDATE perm_share_links SET use_count = use_count + 1 WHERE id = ?`), dto.ID)
	dto.UseCount++
	dto.HasPassword = pwHash != ""
	dto.AllowDownload = dl != 0
	dto.WatermarkEnabled = wm != 0
	dto.NoIndex = ni != 0
	return dto, nil
}

func (s *Service) RevokeShareLink(ctx context.Context, channelID, actorID, id string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DeleteResult{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	res, err := h.db.ExecContext(ctx, h.q(`UPDATE perm_share_links SET revoked_at = ? WHERE channel_id = ? AND id = ? AND revoked_at = 0`), s.clock(), channelID, id)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: id}, nil
}

// --- P2: Service Principals (Autopilot / Webhook) & Scoped PATs ---

func (s *Service) ListServicePrincipals(ctx context.Context, channelID, actorID string) ([]ServicePrincipalDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return nil, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return []ServicePrincipalDto{}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, name, kind, token_prefix, scopes_json, allowed_project_ids_json,
		       owner_user_id, rate_limit_per_min, budget_cap_tokens, expires_at, last_used_at, revoked_at, created_at
		FROM perm_service_principals WHERE channel_id = ? ORDER BY created_at DESC`), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServicePrincipalDto{}
	for rows.Next() {
		var dto ServicePrincipalDto
		var sRaw, pRaw string
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.Name, &dto.Kind, &dto.TokenPrefix, &sRaw, &pRaw,
			&dto.OwnerUserID, &dto.RateLimitPerMin, &dto.BudgetCapTokens, &dto.ExpiresAt, &dto.LastUsedAt, &dto.RevokedAt, &dto.CreatedAt) == nil {
			dto.Scopes = unmarshalStringSlice(sRaw)
			dto.AllowedProjectIDs = unmarshalStringSlice(pRaw)
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Service) CreateServicePrincipal(ctx context.Context, channelID, actorID string, dto ServicePrincipalDto) (ServicePrincipalDto, string, error) {
	if err := s.checkWrite(ctx); err != nil {
		return ServicePrincipalDto{}, "", err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return ServicePrincipalDto{}, "", err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return ServicePrincipalDto{}, "", err
	}
	dto.Name = strings.TrimSpace(dto.Name)
	if dto.Name == "" || len(dto.Scopes) == 0 {
		return ServicePrincipalDto{}, "", newPermError(400, "invalid_request", "name and at least one scope are required", nil)
	}
	if dto.Kind == "" {
		dto.Kind = "autopilot"
	}
	if dto.RateLimitPerMin <= 0 {
		dto.RateLimitPerMin = 60
	}
	h := s.orgDBHandle()
	if h == nil {
		return ServicePrincipalDto{}, "", newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	plain, prefix, hash := newOpaqueToken("dsp")
	nowMs := s.clock()
	dto.ID = newPolicyID("sp")
	dto.ChannelID = channelID
	dto.TokenPrefix = prefix
	dto.OwnerUserID = actorID
	dto.CreatedAt = nowMs
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_service_principals (
			id, channel_id, name, kind, token_prefix, token_hash, scopes_json, allowed_project_ids_json,
			owner_user_id, rate_limit_per_min, budget_cap_tokens, expires_at, last_used_at, revoked_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?)`),
		dto.ID, channelID, dto.Name, dto.Kind, prefix, hash,
		marshalStringSlice(dto.Scopes), marshalStringSlice(dto.AllowedProjectIDs),
		actorID, dto.RateLimitPerMin, dto.BudgetCapTokens, dto.ExpiresAt, nowMs,
	)
	if err != nil {
		return ServicePrincipalDto{}, "", err
	}
	return dto, plain, nil
}

func (s *Service) RevokeServicePrincipal(ctx context.Context, channelID, actorID, id string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DeleteResult{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	res, err := h.db.ExecContext(ctx, h.q(`UPDATE perm_service_principals SET revoked_at = ? WHERE channel_id = ? AND id = ? AND revoked_at = 0`), s.clock(), channelID, id)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: id}, nil
}

func (s *Service) ListApiTokens(ctx context.Context, channelID, actorID string) ([]ApiTokenDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return []ApiTokenDto{}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, user_id, name, token_prefix, scopes_json, allowed_project_ids_json, expires_at, last_used_at, revoked_at, created_at
		FROM perm_api_tokens WHERE channel_id = ? AND user_id = ? ORDER BY created_at DESC`), channelID, actorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ApiTokenDto{}
	for rows.Next() {
		var dto ApiTokenDto
		var sRaw, pRaw string
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.UserID, &dto.Name, &dto.TokenPrefix, &sRaw, &pRaw, &dto.ExpiresAt, &dto.LastUsedAt, &dto.RevokedAt, &dto.CreatedAt) == nil {
			dto.Scopes = unmarshalStringSlice(sRaw)
			dto.AllowedProjectIDs = unmarshalStringSlice(pRaw)
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Service) CreateApiToken(ctx context.Context, channelID, actorID string, dto ApiTokenDto) (ApiTokenDto, string, error) {
	if err := s.checkWrite(ctx); err != nil {
		return ApiTokenDto{}, "", err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return ApiTokenDto{}, "", err
	}
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		return ApiTokenDto{}, "", ErrForbidden
	}
	dto.Name = strings.TrimSpace(dto.Name)
	if dto.Name == "" || len(dto.Scopes) == 0 {
		return ApiTokenDto{}, "", newPermError(400, "invalid_request", "name and at least one scope are required", nil)
	}
	h := s.orgDBHandle()
	if h == nil {
		return ApiTokenDto{}, "", newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	plain, prefix, hash := newOpaqueToken("dpat")
	nowMs := s.clock()
	dto.ID = newPolicyID("pat")
	dto.ChannelID = channelID
	dto.UserID = actorID
	dto.TokenPrefix = prefix
	dto.CreatedAt = nowMs
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_api_tokens (
			id, channel_id, user_id, name, token_prefix, token_hash, scopes_json, allowed_project_ids_json, expires_at, last_used_at, revoked_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?)`),
		dto.ID, channelID, actorID, dto.Name, prefix, hash,
		marshalStringSlice(dto.Scopes), marshalStringSlice(dto.AllowedProjectIDs), dto.ExpiresAt, nowMs,
	)
	if err != nil {
		return ApiTokenDto{}, "", err
	}
	return dto, plain, nil
}

func (s *Service) RevokeApiToken(ctx context.Context, channelID, actorID, id string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DeleteResult{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	isAdmin, _ := s.eval.CanManageRoles(ctx, channelID, actorID)
	var res sql.Result
	var err error
	if isAdmin {
		res, err = h.db.ExecContext(ctx, h.q(`UPDATE perm_api_tokens SET revoked_at = ? WHERE channel_id = ? AND id = ? AND revoked_at = 0`), s.clock(), channelID, id)
	} else {
		res, err = h.db.ExecContext(ctx, h.q(`UPDATE perm_api_tokens SET revoked_at = ? WHERE channel_id = ? AND user_id = ? AND id = ? AND revoked_at = 0`), s.clock(), channelID, actorID, id)
	}
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: id}, nil
}

// --- P2: Multi-Step Approval Chains & Temporary Delegation ---

func (s *Service) ListApprovalChains(ctx context.Context, channelID, actorID string) ([]ApprovalChainDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		return nil, ErrForbidden
	}
	h := s.orgDBHandle()
	if h == nil {
		return []ApprovalChainDto{}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, rule_key, name, resource_kind, action_pattern, steps_json,
		       delegate_from_user_id, delegate_to_user_id, delegate_until, enabled, created_by, created_at, updated_at
		FROM perm_approval_chains WHERE channel_id = ? ORDER BY created_at DESC`), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ApprovalChainDto{}
	for rows.Next() {
		var dto ApprovalChainDto
		var stepsRaw string
		var en int
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.RuleKey, &dto.Name, &dto.ResourceKind, &dto.ActionPattern, &stepsRaw,
			&dto.DelegateFromUserID, &dto.DelegateToUserID, &dto.DelegateUntil, &en, &dto.CreatedBy, &dto.CreatedAt, &dto.UpdatedAt) == nil {
			dto.Steps = jsonUnmarshalSteps(stepsRaw)
			dto.Enabled = en != 0
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Service) SaveApprovalChain(ctx context.Context, channelID, actorID string, dto ApprovalChainDto) (ApprovalChainDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return ApprovalChainDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return ApprovalChainDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return ApprovalChainDto{}, err
	}
	if strings.TrimSpace(dto.Name) == "" {
		return ApprovalChainDto{}, newPermError(400, "invalid_request", "name is required", nil)
	}
	if dto.RuleKey == "" {
		dto.RuleKey = strings.ToLower(strings.ReplaceAll(dto.Name, " ", "_"))
	}
	if dto.ResourceKind == "" {
		dto.ResourceKind = "*"
	}
	if dto.ActionPattern == "" {
		dto.ActionPattern = "*"
	}
	h := s.orgDBHandle()
	if h == nil {
		return ApprovalChainDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	nowMs := s.clock()
	if dto.ID == "" {
		dto.ID = newPolicyID("ach")
	}
	dto.ChannelID = channelID
	dto.CreatedBy = actorID
	dto.CreatedAt = nowMs
	dto.UpdatedAt = nowMs
	stepsRaw, _ := json.Marshal(dto.Steps)
	if len(dto.Steps) == 0 {
		stepsRaw = []byte("[]")
	}
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_approval_chains (
			id, channel_id, rule_key, name, resource_kind, action_pattern, steps_json,
			delegate_from_user_id, delegate_to_user_id, delegate_until, enabled, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			rule_key = EXCLUDED.rule_key,
			name = EXCLUDED.name,
			resource_kind = EXCLUDED.resource_kind,
			action_pattern = EXCLUDED.action_pattern,
			steps_json = EXCLUDED.steps_json,
			delegate_from_user_id = EXCLUDED.delegate_from_user_id,
			delegate_to_user_id = EXCLUDED.delegate_to_user_id,
			delegate_until = EXCLUDED.delegate_until,
			enabled = EXCLUDED.enabled,
			updated_at = EXCLUDED.updated_at`),
		dto.ID, channelID, dto.RuleKey, dto.Name, dto.ResourceKind, dto.ActionPattern, string(stepsRaw),
		dto.DelegateFromUserID, dto.DelegateToUserID, dto.DelegateUntil, boolToInt(dto.Enabled), actorID, nowMs, nowMs,
	)
	if err != nil {
		return ApprovalChainDto{}, err
	}
	return dto, nil
}

// --- P2: One-Click Offboarding (Lark Enterprise) ---

func (s *Service) ExecuteOffboarding(ctx context.Context, channelID, actorID, targetUserID, reassignToUserID string) (OffboardingEventDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return OffboardingEventDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return OffboardingEventDto{}, err
	}
	if err := s.EnsureOrgSchema(ctx); err != nil {
		return OffboardingEventDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return OffboardingEventDto{}, err
	}
	if targetUserID == "" || targetUserID == actorID {
		return OffboardingEventDto{}, newPermError(400, "invalid_request", "valid target_user_id (different from actor) is required", nil)
	}
	h := s.orgDBHandle()
	if h == nil {
		return OffboardingEventDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	nowMs := s.clock()
	summary := map[string]any{}

	// 1. Revoke all PATs owned by target user
	if res, err := h.db.ExecContext(ctx, h.q(`UPDATE perm_api_tokens SET revoked_at = ? WHERE channel_id = ? AND user_id = ? AND revoked_at = 0`), nowMs, channelID, targetUserID); err == nil {
		n, _ := res.RowsAffected()
		summary["revoked_api_tokens"] = n
	}
	// 2. Revoke exclusively owned service principals
	if res, err := h.db.ExecContext(ctx, h.q(`UPDATE perm_service_principals SET revoked_at = ? WHERE channel_id = ? AND owner_user_id = ? AND revoked_at = 0`), nowMs, channelID, targetUserID); err == nil {
		n, _ := res.RowsAffected()
		summary["revoked_service_principals"] = n
	}
	// 3. Reassign resource ownership if specified
	if reassignToUserID != "" {
		if res, err := h.db.ExecContext(ctx, h.q(`UPDATE perm_resource_policies SET owner_user_id = ?, updated_at = ? WHERE channel_id = ? AND owner_user_id = ?`), reassignToUserID, nowMs, channelID, targetUserID); err == nil {
			n, _ := res.RowsAffected()
			summary["reassigned_resources"] = n
		}
		if res, err := h.db.ExecContext(ctx, h.q(`UPDATE agent_profiles SET owner_user_id = ? WHERE channel_id = ? AND owner_user_id = ?`), reassignToUserID, channelID, targetUserID); err == nil {
			n, _ := res.RowsAffected()
			summary["reassigned_agents"] = n
		}
	}
	// 4. Strip role tags & remove from departments
	if res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM member_role_tags WHERE channel_id = ? AND user_id = ?`), channelID, targetUserID); err == nil {
		n, _ := res.RowsAffected()
		summary["stripped_role_tags"] = n
	}
	if res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM department_members WHERE channel_id = ? AND user_id = ?`), channelID, targetUserID); err == nil {
		n, _ := res.RowsAffected()
		summary["removed_departments"] = n
	}
	// 5. Place permanent ban sanction so all access is immediately halted
	if _, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_member_sanctions (id, channel_id, user_id, scope_kind, scope_id, kind, reason, expires_at, created_by, created_at, revoked_at)
		VALUES (?, ?, ?, 'space', '', 'ban', 'offboarded', 0, ?, ?, 0)`),
		newPolicyID("snc"), channelID, targetUserID, actorID, nowMs,
	); err == nil {
		summary["space_ban_applied"] = true
	}

	ev := OffboardingEventDto{
		ID:               newPolicyID("off"),
		ChannelID:        channelID,
		TargetUserID:     targetUserID,
		ReassignToUserID: reassignToUserID,
		ExecutedBy:       actorID,
		Summary:          summary,
		CreatedAt:        nowMs,
	}
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_offboarding_events (id, channel_id, target_user_id, reassign_to_user_id, executed_by, summary_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`),
		ev.ID, channelID, targetUserID, reassignToUserID, actorID, marshalJSONMap(summary), nowMs,
	)
	if err != nil {
		return OffboardingEventDto{}, err
	}
	return ev, nil
}

func (s *Service) ListOffboardingEvents(ctx context.Context, channelID, actorID string) ([]OffboardingEventDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return nil, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return []OffboardingEventDto{}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, target_user_id, reassign_to_user_id, executed_by, summary_json, created_at
		FROM perm_offboarding_events WHERE channel_id = ? ORDER BY created_at DESC LIMIT 50`), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OffboardingEventDto{}
	for rows.Next() {
		var dto OffboardingEventDto
		var raw string
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.TargetUserID, &dto.ReassignToUserID, &dto.ExecutedBy, &raw, &dto.CreatedAt) == nil {
			dto.Summary = unmarshalJSONMap(raw)
			out = append(out, dto)
		}
	}
	return out, nil
}

// --- P2: Periodic Access Review Campaigns ---

func (s *Service) CreateAccessReview(ctx context.Context, channelID, actorID, title, scopeKind string, dueAt int64) (AccessReviewDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return AccessReviewDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return AccessReviewDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return AccessReviewDto{}, err
	}
	if strings.TrimSpace(title) == "" {
		return AccessReviewDto{}, newPermError(400, "invalid_request", "title is required", nil)
	}
	if scopeKind == "" {
		scopeKind = "all"
	}
	items := []AccessReviewItem{}
	if ovs, err := s.ListResourceOverrides(ctx, channelID, actorID, "", ""); err == nil {
		for _, ov := range ovs {
			items = append(items, AccessReviewItem{
				ID:           ov.ID,
				SubjectKind:  ov.SubjectKind,
				SubjectID:    ov.SubjectID,
				ResourceKind: ov.ResourceKind,
				ResourceID:   ov.ResourceID,
				Detail:       fmt.Sprintf("%s %s (%s)", ov.Effect, ov.Action, ov.AccessLevel),
				Decision:     "pending",
			})
		}
	}
	nowMs := s.clock()
	dto := AccessReviewDto{
		ID:        newPolicyID("rev"),
		ChannelID: channelID,
		Title:     title,
		Status:    "open",
		ScopeKind: scopeKind,
		Items:     items,
		DueAt:     dueAt,
		CreatedBy: actorID,
		CreatedAt: nowMs,
	}
	h := s.orgDBHandle()
	if h == nil {
		return AccessReviewDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	raw, _ := json.Marshal(items)
	_, err := h.db.ExecContext(ctx, h.q(`
		INSERT INTO perm_access_reviews (id, channel_id, title, status, scope_kind, items_json, due_at, created_by, created_at, completed_at)
		VALUES (?, ?, ?, 'open', ?, ?, ?, ?, ?, 0)`),
		dto.ID, channelID, title, scopeKind, string(raw), dueAt, actorID, nowMs,
	)
	if err != nil {
		return AccessReviewDto{}, err
	}
	return dto, nil
}

func (s *Service) ListAccessReviews(ctx context.Context, channelID, actorID string) ([]AccessReviewDto, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return nil, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return nil, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return []AccessReviewDto{}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, title, status, scope_kind, items_json, due_at, created_by, created_at, completed_at
		FROM perm_access_reviews WHERE channel_id = ? ORDER BY created_at DESC`), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AccessReviewDto{}
	for rows.Next() {
		var dto AccessReviewDto
		var raw string
		if rows.Scan(&dto.ID, &dto.ChannelID, &dto.Title, &dto.Status, &dto.ScopeKind, &raw, &dto.DueAt, &dto.CreatedBy, &dto.CreatedAt, &dto.CompletedAt) == nil {
			dto.Items = jsonUnmarshalReviewItems(raw)
			out = append(out, dto)
		}
	}
	return out, nil
}

func (s *Service) DecideAccessReviewItem(ctx context.Context, channelID, actorID, reviewID, itemID, decision string) (AccessReviewDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return AccessReviewDto{}, err
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return AccessReviewDto{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return AccessReviewDto{}, err
	}
	if decision != "keep" && decision != "revoke" {
		return AccessReviewDto{}, newPermError(400, "invalid_request", "decision must be keep or revoke", nil)
	}
	reviews, err := s.ListAccessReviews(ctx, channelID, actorID)
	if err != nil {
		return AccessReviewDto{}, err
	}
	var target *AccessReviewDto
	for i := range reviews {
		if reviews[i].ID == reviewID {
			target = &reviews[i]
			break
		}
	}
	if target == nil {
		return AccessReviewDto{}, ErrNotFound
	}
	nowMs := s.clock()
	found := false
	allDone := true
	for i := range target.Items {
		if target.Items[i].ID == itemID {
			target.Items[i].Decision = decision
			target.Items[i].ReviewedBy = actorID
			target.Items[i].ReviewedAt = nowMs
			found = true
			if decision == "revoke" {
				_, _ = s.DeleteResourceOverride(ctx, channelID, actorID, itemID)
			}
		}
		if target.Items[i].Decision == "pending" {
			allDone = false
		}
	}
	if !found {
		return AccessReviewDto{}, ErrNotFound
	}
	if allDone {
		target.Status = "completed"
		target.CompletedAt = nowMs
	}
	raw, _ := json.Marshal(target.Items)
	h := s.orgDBHandle()
	_, err = h.db.ExecContext(ctx, h.q(`UPDATE perm_access_reviews SET items_json = ?, status = ?, completed_at = ? WHERE channel_id = ? AND id = ?`),
		string(raw), target.Status, target.CompletedAt, channelID, reviewID)
	if err != nil {
		return AccessReviewDto{}, err
	}
	return *target, nil
}

// --- P2: Department Visibility Enforcement & Impact Preview ---

// FilterVisibleDepartments filters hidden/leader_only/executive_protected departments for non-admins.
func (s *Service) FilterVisibleDepartments(ctx context.Context, channelID, actorID string, depts []protocol.DepartmentDto) []protocol.DepartmentDto {
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err == nil && IsAdminRole(member.BaseRole) {
		return depts
	}
	actorDeptIDs := s.actorDepartmentIDs(ctx, channelID, actorID)
	out := make([]protocol.DepartmentDto, 0, len(depts))
	for _, d := range depts {
		mode := string(d.VisibilityMode)
		if mode == "" || mode == "standard" {
			out = append(out, d)
			continue
		}
		if slices.Contains(actorDeptIDs, d.ID) {
			out = append(out, d)
			continue
		}
	}
	return out
}

// PreviewPolicyImpact computes blast radius before applying a private/deny change.
func (s *Service) PreviewPolicyImpact(ctx context.Context, channelID, actorID string, resKind, resID, action, proposedEffect string) (ImpactPreviewResponse, error) {
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return ImpactPreviewResponse{}, err
	}
	if err := s.requireAdminForPolicy(ctx, channelID, actorID); err != nil {
		return ImpactPreviewResponse{}, err
	}
	members, err := s.channels.ListChannelMembers(ctx, channelID)
	if err != nil {
		return ImpactPreviewResponse{}, err
	}
	resp := ImpactPreviewResponse{
		ResourceKind:   resKind,
		ResourceID:     resID,
		ProposedEffect: proposedEffect,
		WillGainAccess: []string{},
		WillLoseAccess: []string{},
		Warnings:       []string{},
	}
	for _, m := range members {
		dec, err := s.EvaluatePolicy(ctx, PolicyRequest{
			ChannelID:    channelID,
			ActorUserID:  m.UserID,
			ResourceKind: resKind,
			ResourceID:   resID,
			Action:       action,
		})
		if err != nil {
			continue
		}
		if proposedEffect == "deny" || proposedEffect == "private" {
			if dec.Allowed && !IsAdminRole(m.BaseRole) {
				resp.WillLoseAccess = append(resp.WillLoseAccess, m.UserID)
			}
		} else if proposedEffect == "allow" || proposedEffect == "public" {
			if !dec.Allowed {
				resp.WillGainAccess = append(resp.WillGainAccess, m.UserID)
			}
		}
	}
	if len(resp.WillLoseAccess) > 5 {
		resp.Warnings = append(resp.Warnings, fmt.Sprintf("High impact: %d members would lose access.", len(resp.WillLoseAccess)))
	}
	return resp, nil
}
