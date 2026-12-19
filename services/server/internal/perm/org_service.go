package perm

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

var deptSlugCleanRegex = regexp.MustCompile(`[^a-z0-9-]+`)

func allDelegatedCapabilities() []protocol.DelegatedCapability {
	return []protocol.DelegatedCapability{
		protocol.DelegatedCapabilityDeptManageMembers,
		protocol.DelegatedCapabilityDeptManageStructure,
		protocol.DelegatedCapabilityDeptDelegatePermissions,
		protocol.DelegatedCapabilityDeptManageProjects,
		protocol.DelegatedCapabilityDeptManageAgentsNodes,
		protocol.DelegatedCapabilityDeptApproveGates,
		protocol.DelegatedCapabilityDeptPublishPreview,
	}
}

func (s *Service) requireMemberNonGuest(ctx context.Context, channelID, actorID string) (store.ChannelMemberRecord, error) {
	m, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.ChannelMemberRecord{}, ErrForbidden
		}
		return store.ChannelMemberRecord{}, err
	}
	if m.BaseRole == protocol.BaseRoleGuest {
		return store.ChannelMemberRecord{}, ErrForbidden
	}
	return m, nil
}

// --- Tree & Subtree Helpers ---

func (s *Service) listAllDepartmentsRaw(ctx context.Context, channelID string) ([]protocol.DepartmentDto, error) {
	if err := s.EnsureOrgSchema(ctx); err != nil {
		return nil, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return []protocol.DepartmentDto{}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, parent_id, name, slug, description, visibility_mode, allow_parent_lead_inherit, sort_order, created_at, updated_at
		FROM departments
		WHERE channel_id = ?
		ORDER BY sort_order ASC, created_at ASC`), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	depts := make([]protocol.DepartmentDto, 0)
	byID := make(map[string]int)
	for rows.Next() {
		var d protocol.DepartmentDto
		var parentID, visMode string
		var allowInherit int
		if err := rows.Scan(
			&d.ID, &d.ChannelID, &parentID, &d.Name, &d.Slug, &d.Description,
			&visMode, &allowInherit, &d.SortOrder, &d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if strings.TrimSpace(parentID) != "" {
			v := strings.TrimSpace(parentID)
			d.ParentID = &v
		}
		d.VisibilityMode = protocol.DepartmentVisibilityMode(visMode)
		if !d.VisibilityMode.Valid() {
			d.VisibilityMode = protocol.DepartmentVisibilityModeStandard
		}
		d.AllowParentLeadInherit = allowInherit != 0
		d.HeadUserIds = []string{}
		d.Members = []protocol.DepartmentMemberDto{}
		byID[d.ID] = len(depts)
		depts = append(depts, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	mRows, err := h.db.QueryContext(ctx, h.q(`
		SELECT department_id, user_id, role, is_primary, title, joined_at
		FROM department_members
		WHERE channel_id = ?
		ORDER BY is_primary DESC, joined_at ASC`), channelID)
	if err != nil {
		return nil, err
	}
	defer mRows.Close()
	for mRows.Next() {
		var m protocol.DepartmentMemberDto
		var roleStr string
		var isPrim int
		if err := mRows.Scan(&m.DepartmentID, &m.UserID, &roleStr, &isPrim, &m.Title, &m.JoinedAt); err != nil {
			return nil, err
		}
		m.Role = protocol.DepartmentMemberRole(roleStr)
		if !m.Role.Valid() {
			m.Role = protocol.DepartmentMemberRoleMember
		}
		m.IsPrimary = isPrim != 0
		if idx, ok := byID[m.DepartmentID]; ok {
			depts[idx].Members = append(depts[idx].Members, m)
			if m.Role == protocol.DepartmentMemberRoleHead {
				depts[idx].HeadUserIds = append(depts[idx].HeadUserIds, m.UserID)
			}
		}
	}
	return depts, mRows.Err()
}

// expandDepartmentScope computes the full set of department IDs covered by rootIDs.
// When includeSub is true, traverses children respecting `allow_parent_lead_inherit`.
func expandDepartmentScope(depts []protocol.DepartmentDto, rootIDs []string, includeSub bool) map[string]struct{} {
	children := make(map[string][]protocol.DepartmentDto, len(depts))
	exists := make(map[string]struct{}, len(depts))
	for _, d := range depts {
		exists[d.ID] = struct{}{}
		if d.ParentID != nil && *d.ParentID != "" {
			children[*d.ParentID] = append(children[*d.ParentID], d)
		}
	}
	covered := make(map[string]struct{}, len(rootIDs))
	queue := make([]string, 0, len(rootIDs))
	for _, id := range rootIDs {
		id = strings.TrimSpace(id)
		if _, ok := exists[id]; ok {
			if _, seen := covered[id]; !seen {
				covered[id] = struct{}{}
				queue = append(queue, id)
			}
		}
	}
	if !includeSub {
		return covered
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range children[cur] {
			// Confidential sub-department can opt out of automatic parent-lead penetration.
			if !child.AllowParentLeadInherit {
				continue
			}
			if _, seen := covered[child.ID]; !seen {
				covered[child.ID] = struct{}{}
				queue = append(queue, child.ID)
			}
		}
	}
	return covered
}

func detectDepartmentCycle(depts []protocol.DepartmentDto, targetID, candidateParentID string) bool {
	if candidateParentID == "" {
		return false
	}
	if candidateParentID == targetID {
		return true
	}
	parentMap := make(map[string]string, len(depts))
	for _, d := range depts {
		if d.ParentID != nil {
			parentMap[d.ID] = *d.ParentID
		}
	}
	visited := map[string]struct{}{targetID: {}}
	cur := candidateParentID
	for depth := 0; depth < 64 && cur != ""; depth++ {
		if _, seen := visited[cur]; seen {
			return true
		}
		visited[cur] = struct{}{}
		cur = parentMap[cur]
	}
	return false
}

// --- Capability & Effective Permissions Resolution ---

func (s *Service) listAllDelegatedRolesRaw(ctx context.Context, channelID string) ([]protocol.DelegatedAdminRoleDto, error) {
	if err := s.EnsureOrgSchema(ctx); err != nil {
		return nil, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return []protocol.DelegatedAdminRoleDto{}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, name, description, parent_role_id, capabilities_json,
		       scope_department_ids_json, include_sub_departments, member_user_ids_json,
		       created_by, created_at, updated_at
		FROM delegated_admin_roles
		WHERE channel_id = ?
		ORDER BY created_at ASC`), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]protocol.DelegatedAdminRoleDto, 0)
	for rows.Next() {
		dto, err := scanDelegatedAdminRole(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, rows.Err()
}

func scanDelegatedAdminRole(sc orgRowScanner) (protocol.DelegatedAdminRoleDto, error) {
	var dto protocol.DelegatedAdminRoleDto
	var parentRoleID, capsJSON, scopeJSON, membersJSON string
	var incSub int
	if err := sc.Scan(
		&dto.ID, &dto.ChannelID, &dto.Name, &dto.Description, &parentRoleID,
		&capsJSON, &scopeJSON, &incSub, &membersJSON, &dto.CreatedBy, &dto.CreatedAt, &dto.UpdatedAt,
	); err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}
	if strings.TrimSpace(parentRoleID) != "" {
		v := strings.TrimSpace(parentRoleID)
		dto.ParentRoleID = &v
	}
	dto.IncludeSubDepartments = incSub != 0
	var caps []protocol.DelegatedCapability
	_ = json.Unmarshal([]byte(capsJSON), &caps)
	if caps == nil {
		caps = []protocol.DelegatedCapability{}
	}
	dto.Capabilities = caps
	dto.ScopeDepartmentIds = unmarshalStrSlice(scopeJSON)
	dto.MemberUserIds = unmarshalStrSlice(membersJSON)
	return dto, nil
}

func unmarshalStrSlice(raw string) []string {
	var out []string
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	if out == nil {
		return []string{}
	}
	return out
}

// CanPerformDeptCapability evaluates whether actorID holds `cap` over `targetDeptID`:
//   - Owner / Admin: always allowed.
//   - Member: allowed if assigned a DelegatedAdminRole granting `cap` whose expanded
//     department scope covers `targetDeptID`.
func (s *Service) CanPerformDeptCapability(ctx context.Context, channelID, actorID, targetDeptID string, cap protocol.DelegatedCapability) (bool, error) {
	m, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if IsAdminRole(m.BaseRole) {
		return true, nil
	}
	if m.BaseRole == protocol.BaseRoleGuest {
		return false, nil
	}
	targetDeptID = strings.TrimSpace(targetDeptID)
	if targetDeptID == "" {
		return false, nil
	}
	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return false, err
	}
	roles, err := s.listAllDelegatedRolesRaw(ctx, channelID)
	if err != nil {
		return false, err
	}
	for _, r := range roles {
		if !slices.Contains(r.MemberUserIds, actorID) || !slices.Contains(r.Capabilities, cap) {
			continue
		}
		covered := expandDepartmentScope(depts, r.ScopeDepartmentIds, r.IncludeSubDepartments)
		if _, ok := covered[targetDeptID]; ok {
			return true, nil
		}
	}
	return false, nil
}

// GetEffectivePermissions computes the transparent effective-permission audit trail for targetUserID.
func (s *Service) GetEffectivePermissions(ctx context.Context, channelID, actorID, targetUserID string) (protocol.EffectivePermissionsSummaryResponse, error) {
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.EffectivePermissionsSummaryResponse{}, err
	}
	uid := strings.TrimSpace(targetUserID)
	if uid == "" {
		uid = actorID
	}
	if uid != actorID && !IsAdminRole(actor.BaseRole) {
		// Allow delegated admins to inspect members inside their governed subtree only.
		depts, err := s.listAllDepartmentsRaw(ctx, channelID)
		if err != nil {
			return protocol.EffectivePermissionsSummaryResponse{}, err
		}
		actorEff, err := s.computeEffectivePermissionsRaw(ctx, channelID, actor, depts)
		if err != nil {
			return protocol.EffectivePermissionsSummaryResponse{}, err
		}
		inScope := false
		for _, d := range depts {
			if !slices.Contains(actorEff.GovernedDepartmentIds, d.ID) {
				continue
			}
			for _, dm := range d.Members {
				if dm.UserID == uid {
					inScope = true
					break
				}
			}
		}
		if !inScope {
			return protocol.EffectivePermissionsSummaryResponse{}, ErrForbidden
		}
	}
	targetMember, err := s.channels.GetChannelMember(ctx, channelID, uid)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.EffectivePermissionsSummaryResponse{}, ErrNotFound
		}
		return protocol.EffectivePermissionsSummaryResponse{}, err
	}
	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return protocol.EffectivePermissionsSummaryResponse{}, err
	}
	return s.computeEffectivePermissionsRaw(ctx, channelID, targetMember, depts)
}

func (s *Service) computeEffectivePermissionsRaw(ctx context.Context, channelID string, member store.ChannelMemberRecord, depts []protocol.DepartmentDto) (protocol.EffectivePermissionsSummaryResponse, error) {
	roles, err := s.listAllDelegatedRolesRaw(ctx, channelID)
	if err != nil {
		return protocol.EffectivePermissionsSummaryResponse{}, err
	}
	memberDepts := make([]string, 0)
	headDepts := make([]string, 0)
	allDeptIDs := make([]string, 0, len(depts))
	for _, d := range depts {
		allDeptIDs = append(allDeptIDs, d.ID)
		for _, dm := range d.Members {
			if dm.UserID == member.UserID {
				memberDepts = append(memberDepts, d.ID)
				if dm.Role == protocol.DepartmentMemberRoleHead {
					headDepts = append(headDepts, d.ID)
				}
			}
		}
	}

	isOrgAdmin := IsAdminRole(member.BaseRole)
	govSet := make(map[string]struct{})
	capSet := make(map[protocol.DelegatedCapability]struct{})
	grants := make([]protocol.EffectiveDelegatedGrantDto, 0)

	if isOrgAdmin {
		for _, id := range allDeptIDs {
			govSet[id] = struct{}{}
		}
		for _, c := range allDelegatedCapabilities() {
			capSet[c] = struct{}{}
		}
	}

	for _, r := range roles {
		if !slices.Contains(r.MemberUserIds, member.UserID) {
			continue
		}
		covered := expandDepartmentScope(depts, r.ScopeDepartmentIds, r.IncludeSubDepartments)
		govList := mapKeysSorted(covered)
		for _, gid := range govList {
			govSet[gid] = struct{}{}
		}
		for _, c := range r.Capabilities {
			capSet[c] = struct{}{}
		}
		grants = append(grants, protocol.EffectiveDelegatedGrantDto{
			SourceRoleID:          r.ID,
			SourceRoleName:        r.Name,
			Capabilities:          r.Capabilities,
			GovernedDepartmentIds: govList,
		})
	}

	effCaps := make([]protocol.DelegatedCapability, 0, len(capSet))
	for c := range capSet {
		effCaps = append(effCaps, c)
	}
	sort.Slice(effCaps, func(i, j int) bool { return effCaps[i] < effCaps[j] })

	return protocol.EffectivePermissionsSummaryResponse{
		UserID:                member.UserID,
		BaseRole:              member.BaseRole,
		IsOrgAdmin:            isOrgAdmin,
		MemberDepartmentIds:   memberDepts,
		HeadDepartmentIds:     headDepts,
		GovernedDepartmentIds: mapKeysSorted(govSet),
		EffectiveCapabilities: effCaps,
		DelegatedGrants:       grants,
	}, nil
}

func mapKeysSorted(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// --- 1. Department Tree CRUD ---

func (s *Service) ListDepartments(ctx context.Context, channelID, actorID string) (protocol.DepartmentsListResponse, error) {
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DepartmentsListResponse{}, err
	}
	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return protocol.DepartmentsListResponse{}, err
	}
	if IsAdminRole(actor.BaseRole) {
		return protocol.DepartmentsListResponse{Items: depts}, nil
	}
	eff, err := s.computeEffectivePermissionsRaw(ctx, channelID, actor, depts)
	if err != nil {
		return protocol.DepartmentsListResponse{}, err
	}
	// Filter confidential departments unless actor is a member or governs that department.
	visible := make([]protocol.DepartmentDto, 0, len(depts))
	for _, d := range depts {
		if d.VisibilityMode == protocol.DepartmentVisibilityModeConfidential {
			if !slices.Contains(eff.MemberDepartmentIds, d.ID) && !slices.Contains(eff.GovernedDepartmentIds, d.ID) {
				continue
			}
		}
		visible = append(visible, d)
	}
	return protocol.DepartmentsListResponse{Items: visible}, nil
}

func (s *Service) CreateDepartment(ctx context.Context, channelID, actorID string, req protocol.CreateDepartmentRequest) (protocol.DepartmentDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DepartmentDto{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return protocol.DepartmentDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "department name is required", nil)
	}
	parentID := ""
	if req.ParentID != nil {
		parentID = strings.TrimSpace(*req.ParentID)
	}
	if !IsAdminRole(actor.BaseRole) {
		if parentID == "" {
			return protocol.DepartmentDto{}, ErrForbidden
		}
		ok, err := s.CanPerformDeptCapability(ctx, channelID, actorID, parentID, protocol.DelegatedCapabilityDeptManageStructure)
		if err != nil {
			return protocol.DepartmentDto{}, err
		}
		if !ok {
			return protocol.DepartmentDto{}, ErrForbidden
		}
	}

	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	if parentID != "" {
		foundParent := false
		for _, d := range depts {
			if d.ID == parentID {
				foundParent = true
				break
			}
		}
		if !foundParent {
			return protocol.DepartmentDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "parent department not found", nil)
		}
	}

	visMode := protocol.DepartmentVisibilityModeStandard
	if req.VisibilityMode != nil {
		if !req.VisibilityMode.Valid() {
			return protocol.DepartmentDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid visibility_mode", nil)
		}
		visMode = *req.VisibilityMode
	}
	allowInherit := true
	if req.AllowParentLeadInherit != nil {
		allowInherit = *req.AllowParentLeadInherit
	}
	var sortOrder int32
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	desc := ""
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
	}
	id := protocol.NewID(protocol.IdPrefixDepartment)
	slug := ""
	if req.Slug != nil {
		slug = strings.ToLower(strings.TrimSpace(*req.Slug))
	}
	if slug == "" {
		clean := strings.Trim(deptSlugCleanRegex.ReplaceAllString(strings.ToLower(name), "-"), "-")
		if clean == "" {
			clean = id
		}
		slug = clean + "-" + id[len(id)-6:]
	}

	nowMs := s.clock()
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DepartmentDto{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	aiInt := 0
	if allowInherit {
		aiInt = 1
	}
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO departments (
			id, channel_id, parent_id, name, slug, description, visibility_mode,
			allow_parent_lead_inherit, sort_order, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, channelID, parentID, name, slug, desc, string(visMode), aiInt, sortOrder, nowMs, nowMs,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return protocol.DepartmentDto{}, ErrConflict
		}
		return protocol.DepartmentDto{}, err
	}
	return s.getDepartmentByIDRaw(ctx, channelID, id)
}

func (s *Service) PatchDepartment(ctx context.Context, channelID, actorID, departmentID string, req protocol.PatchDepartmentRequest) (protocol.DepartmentDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DepartmentDto{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	if !IsAdminRole(actor.BaseRole) {
		ok, err := s.CanPerformDeptCapability(ctx, channelID, actorID, departmentID, protocol.DelegatedCapabilityDeptManageStructure)
		if err != nil {
			return protocol.DepartmentDto{}, err
		}
		if !ok {
			return protocol.DepartmentDto{}, ErrForbidden
		}
	}
	cur, err := s.getDepartmentByIDRaw(ctx, channelID, departmentID)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}

	parentID := ""
	if cur.ParentID != nil {
		parentID = *cur.ParentID
	}
	if req.ParentID != nil {
		cand := strings.TrimSpace(*req.ParentID)
		if cand != "" {
			if detectDepartmentCycle(depts, cur.ID, cand) {
				return protocol.DepartmentDto{}, ErrConflict
			}
			// Non-admin cannot reparent outside their governed subtree.
			if !IsAdminRole(actor.BaseRole) {
				ok, err := s.CanPerformDeptCapability(ctx, channelID, actorID, cand, protocol.DelegatedCapabilityDeptManageStructure)
				if err != nil {
					return protocol.DepartmentDto{}, err
				}
				if !ok {
					return protocol.DepartmentDto{}, ErrForbidden
				}
			}
		}
		parentID = cand
	}
	name := cur.Name
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return protocol.DepartmentDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "name cannot be empty", nil)
		}
		name = n
	}
	desc := cur.Description
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
	}
	visMode := cur.VisibilityMode
	if req.VisibilityMode != nil {
		if !req.VisibilityMode.Valid() {
			return protocol.DepartmentDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid visibility_mode", nil)
		}
		visMode = *req.VisibilityMode
	}
	allowInherit := cur.AllowParentLeadInherit
	if req.AllowParentLeadInherit != nil {
		allowInherit = *req.AllowParentLeadInherit
	}
	sortOrder := cur.SortOrder
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	aiInt := 0
	if allowInherit {
		aiInt = 1
	}
	h := s.orgDBHandle()
	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE departments
		SET parent_id = ?, name = ?, description = ?, visibility_mode = ?,
		    allow_parent_lead_inherit = ?, sort_order = ?, updated_at = ?
		WHERE channel_id = ? AND id = ?`),
		parentID, name, desc, string(visMode), aiInt, sortOrder, s.clock(), channelID, cur.ID,
	)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	return s.getDepartmentByIDRaw(ctx, channelID, cur.ID)
}

func (s *Service) DeleteDepartment(ctx context.Context, channelID, actorID, departmentID string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if !IsAdminRole(actor.BaseRole) {
		ok, err := s.CanPerformDeptCapability(ctx, channelID, actorID, departmentID, protocol.DelegatedCapabilityDeptManageStructure)
		if err != nil {
			return protocol.DeleteResult{}, err
		}
		if !ok {
			return protocol.DeleteResult{}, ErrForbidden
		}
	}
	cur, err := s.getDepartmentByIDRaw(ctx, channelID, departmentID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	// Re-parent direct children up to cur.ParentID so sub-departments are never orphaned.
	newParent := ""
	if cur.ParentID != nil {
		newParent = *cur.ParentID
	}
	_, _ = h.db.ExecContext(ctx, h.q(`UPDATE departments SET parent_id = ? WHERE channel_id = ? AND parent_id = ?`), newParent, channelID, cur.ID)
	_, _ = h.db.ExecContext(ctx, h.q(`DELETE FROM department_members WHERE channel_id = ? AND department_id = ?`), channelID, cur.ID)
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM departments WHERE channel_id = ? AND id = ?`), channelID, cur.ID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: cur.ID}, nil
}

func (s *Service) AssignDepartmentMember(ctx context.Context, channelID, actorID, departmentID string, req protocol.AssignDepartmentMemberRequest) (protocol.DepartmentDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DepartmentDto{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	if !IsAdminRole(actor.BaseRole) {
		ok, err := s.CanPerformDeptCapability(ctx, channelID, actorID, departmentID, protocol.DelegatedCapabilityDeptManageMembers)
		if err != nil {
			return protocol.DepartmentDto{}, err
		}
		if !ok {
			return protocol.DepartmentDto{}, ErrForbidden
		}
	}
	if _, err := s.getDepartmentByIDRaw(ctx, channelID, departmentID); err != nil {
		return protocol.DepartmentDto{}, err
	}
	uid := strings.TrimSpace(req.UserID)
	if uid == "" {
		return protocol.DepartmentDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "user_id is required", nil)
	}
	role := protocol.DepartmentMemberRoleMember
	if req.Role != nil {
		if !req.Role.Valid() {
			return protocol.DepartmentDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid department member role", nil)
		}
		role = *req.Role
	}
	isPrimary := req.IsPrimary != nil && *req.IsPrimary
	title := ""
	if req.Title != nil {
		title = strings.TrimSpace(*req.Title)
	}

	h := s.orgDBHandle()
	if isPrimary {
		_, _ = h.db.ExecContext(ctx, h.q(`UPDATE department_members SET is_primary = 0 WHERE channel_id = ? AND user_id = ?`), channelID, uid)
	}
	primInt := 0
	if isPrimary {
		primInt = 1
	}
	nowMs := s.clock()
	res, err := h.db.ExecContext(ctx, h.q(`
		UPDATE department_members
		SET role = ?, is_primary = ?, title = ?
		WHERE channel_id = ? AND department_id = ? AND user_id = ?`),
		string(role), primInt, title, channelID, departmentID, uid,
	)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = h.db.ExecContext(ctx, h.q(`
			INSERT INTO department_members (channel_id, department_id, user_id, role, is_primary, title, joined_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`),
			channelID, departmentID, uid, string(role), primInt, title, nowMs,
		)
		if err != nil {
			return protocol.DepartmentDto{}, err
		}
	}
	return s.getDepartmentByIDRaw(ctx, channelID, departmentID)
}

func (s *Service) RemoveDepartmentMember(ctx context.Context, channelID, actorID, departmentID, targetUserID string) (protocol.DepartmentDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DepartmentDto{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	if !IsAdminRole(actor.BaseRole) {
		ok, err := s.CanPerformDeptCapability(ctx, channelID, actorID, departmentID, protocol.DelegatedCapabilityDeptManageMembers)
		if err != nil {
			return protocol.DepartmentDto{}, err
		}
		if !ok {
			return protocol.DepartmentDto{}, ErrForbidden
		}
	}
	if _, err := s.getDepartmentByIDRaw(ctx, channelID, departmentID); err != nil {
		return protocol.DepartmentDto{}, err
	}
	h := s.orgDBHandle()
	_, err = h.db.ExecContext(ctx, h.q(`
		DELETE FROM department_members WHERE channel_id = ? AND department_id = ? AND user_id = ?`),
		channelID, departmentID, strings.TrimSpace(targetUserID),
	)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	return s.getDepartmentByIDRaw(ctx, channelID, departmentID)
}

func (s *Service) getDepartmentByIDRaw(ctx context.Context, channelID, departmentID string) (protocol.DepartmentDto, error) {
	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return protocol.DepartmentDto{}, err
	}
	for _, d := range depts {
		if d.ID == strings.TrimSpace(departmentID) {
			return d, nil
		}
	}
	return protocol.DepartmentDto{}, ErrNotFound
}

// --- 2. Feishu-Style Delegated Admin Roles with Strict Attenuation (只收窄不放大) ---

func (s *Service) ListDelegatedAdminRoles(ctx context.Context, channelID, actorID string) (protocol.DelegatedAdminRolesListResponse, error) {
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DelegatedAdminRolesListResponse{}, err
	}
	roles, err := s.listAllDelegatedRolesRaw(ctx, channelID)
	if err != nil {
		return protocol.DelegatedAdminRolesListResponse{}, err
	}
	if IsAdminRole(actor.BaseRole) {
		return protocol.DelegatedAdminRolesListResponse{Items: roles}, nil
	}
	// Delegated admins only see roles they belong to or created within their subtree.
	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return protocol.DelegatedAdminRolesListResponse{}, err
	}
	eff, err := s.computeEffectivePermissionsRaw(ctx, channelID, actor, depts)
	if err != nil {
		return protocol.DelegatedAdminRolesListResponse{}, err
	}
	out := make([]protocol.DelegatedAdminRoleDto, 0)
	for _, r := range roles {
		if slices.Contains(r.MemberUserIds, actorID) || r.CreatedBy == actorID {
			out = append(out, r)
			continue
		}
		allInside := len(r.ScopeDepartmentIds) > 0
		for _, sid := range r.ScopeDepartmentIds {
			if !slices.Contains(eff.GovernedDepartmentIds, sid) {
				allInside = false
				break
			}
		}
		if allInside {
			out = append(out, r)
		}
	}
	return protocol.DelegatedAdminRolesListResponse{Items: out}, nil
}

// validateDelegationAttenuation enforces the Doc 09 hard security invariant:
// A non-admin delegator MUST hold `dept.delegate_permissions`, every delegated capability
// MUST be a subset of the delegator's own capabilities, and every scoped department MUST
// lie inside the delegator's governed subtree (never widening or crossing sibling departments).
func (s *Service) validateDelegationAttenuation(
	ctx context.Context,
	channelID, actorID string,
	actor store.ChannelMemberRecord,
	parentRoleID string,
	caps []protocol.DelegatedCapability,
	scopeDeptIDs []string,
) error {
	if IsAdminRole(actor.BaseRole) {
		return nil
	}
	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return err
	}
	roles, err := s.listAllDelegatedRolesRaw(ctx, channelID)
	if err != nil {
		return err
	}

	// Find candidate authorizing parent roles owned/held by actor that include dept.delegate_permissions.
	var parentCandidates []protocol.DelegatedAdminRoleDto
	for _, r := range roles {
		if !slices.Contains(r.MemberUserIds, actorID) {
			continue
		}
		if !slices.Contains(r.Capabilities, protocol.DelegatedCapabilityDeptDelegatePermissions) {
			continue
		}
		if parentRoleID != "" && r.ID != parentRoleID {
			continue
		}
		parentCandidates = append(parentCandidates, r)
	}
	if len(parentCandidates) == 0 {
		return ErrForbidden
	}

	// Verify there exists an authorizing role (or explicit parent role) that strictly covers
	// every requested capability AND every requested department!
	for _, parent := range parentCandidates {
		parentScope := expandDepartmentScope(depts, parent.ScopeDepartmentIds, parent.IncludeSubDepartments)
		capsOK := true
		for _, wantCap := range caps {
			if !slices.Contains(parent.Capabilities, wantCap) {
				capsOK = false
				break
			}
		}
		if !capsOK {
			continue
		}
		scopeOK := true
		for _, deptID := range scopeDeptIDs {
			if _, ok := parentScope[deptID]; !ok {
				scopeOK = false
				break
			}
		}
		if scopeOK {
			return nil
		}
	}
	return ErrForbidden
}

func (s *Service) CreateDelegatedAdminRole(ctx context.Context, channelID, actorID string, req protocol.CreateDelegatedAdminRoleRequest) (protocol.DelegatedAdminRoleDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return protocol.DelegatedAdminRoleDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "role name is required", nil)
	}
	if len(req.Capabilities) == 0 || len(req.ScopeDepartmentIds) == 0 {
		return protocol.DelegatedAdminRoleDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "capabilities and scope_department_ids are required", nil)
	}
	caps := make([]protocol.DelegatedCapability, 0, len(req.Capabilities))
	for _, c := range req.Capabilities {
		if !c.Valid() {
			return protocol.DelegatedAdminRoleDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid capability: "+string(c), nil)
		}
		if !slices.Contains(caps, c) {
			caps = append(caps, c)
		}
	}
	scopeIDs := store.NormalizeStringsSet(req.ScopeDepartmentIds)
	if len(scopeIDs) == 0 {
		return protocol.DelegatedAdminRoleDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "scope_department_ids cannot be empty", nil)
	}
	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}
	deptExists := make(map[string]struct{}, len(depts))
	for _, d := range depts {
		deptExists[d.ID] = struct{}{}
	}
	for _, sid := range scopeIDs {
		if _, ok := deptExists[sid]; !ok {
			return protocol.DelegatedAdminRoleDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "department not found: "+sid, nil)
		}
	}

	parentRoleID := ""
	if req.ParentRoleID != nil {
		parentRoleID = strings.TrimSpace(*req.ParentRoleID)
	}
	if err := s.validateDelegationAttenuation(ctx, channelID, actorID, actor, parentRoleID, caps, scopeIDs); err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}

	incSub := true
	if req.IncludeSubDepartments != nil {
		incSub = *req.IncludeSubDepartments
	}
	desc := ""
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
	}
	members := store.NormalizeStringsSet(req.MemberUserIds)
	if members == nil {
		members = []string{}
	}

	nowMs := s.clock()
	id := protocol.NewID(protocol.IdPrefixDelegatedAdminRole)
	capsJSON, _ := json.Marshal(caps)
	scopeJSON, _ := json.Marshal(scopeIDs)
	memJSON, _ := json.Marshal(members)
	incInt := 0
	if incSub {
		incInt = 1
	}

	h := s.orgDBHandle()
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO delegated_admin_roles (
			id, channel_id, name, description, parent_role_id, capabilities_json,
			scope_department_ids_json, include_sub_departments, member_user_ids_json,
			created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, channelID, name, desc, parentRoleID, string(capsJSON), string(scopeJSON), incInt, string(memJSON), actorID, nowMs, nowMs,
	)
	if err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}
	return s.getDelegatedRoleByIDRaw(ctx, channelID, id)
}

func (s *Service) PatchDelegatedAdminRole(ctx context.Context, channelID, actorID, roleID string, req protocol.PatchDelegatedAdminRoleRequest) (protocol.DelegatedAdminRoleDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}
	cur, err := s.getDelegatedRoleByIDRaw(ctx, channelID, roleID)
	if err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}

	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return protocol.DelegatedAdminRoleDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "name cannot be empty", nil)
		}
		cur.Name = n
	}
	if req.Description != nil {
		cur.Description = strings.TrimSpace(*req.Description)
	}
	if req.Capabilities != nil {
		caps := make([]protocol.DelegatedCapability, 0, len(req.Capabilities))
		for _, c := range req.Capabilities {
			if !c.Valid() {
				return protocol.DelegatedAdminRoleDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid capability", nil)
			}
			if !slices.Contains(caps, c) {
				caps = append(caps, c)
			}
		}
		cur.Capabilities = caps
	}
	if req.ScopeDepartmentIds != nil {
		cur.ScopeDepartmentIds = store.NormalizeStringsSet(req.ScopeDepartmentIds)
	}
	if req.IncludeSubDepartments != nil {
		cur.IncludeSubDepartments = *req.IncludeSubDepartments
	}
	if req.MemberUserIds != nil {
		cur.MemberUserIds = store.NormalizeStringsSet(req.MemberUserIds)
		if cur.MemberUserIds == nil {
			cur.MemberUserIds = []string{}
		}
	}

	parentRoleID := ""
	if cur.ParentRoleID != nil {
		parentRoleID = *cur.ParentRoleID
	}
	if err := s.validateDelegationAttenuation(ctx, channelID, actorID, actor, parentRoleID, cur.Capabilities, cur.ScopeDepartmentIds); err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}

	cur.UpdatedAt = s.clock()
	capsJSON, _ := json.Marshal(cur.Capabilities)
	scopeJSON, _ := json.Marshal(cur.ScopeDepartmentIds)
	memJSON, _ := json.Marshal(cur.MemberUserIds)
	incInt := 0
	if cur.IncludeSubDepartments {
		incInt = 1
	}
	h := s.orgDBHandle()
	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE delegated_admin_roles
		SET name = ?, description = ?, capabilities_json = ?, scope_department_ids_json = ?,
		    include_sub_departments = ?, member_user_ids_json = ?, updated_at = ?
		WHERE channel_id = ? AND id = ?`),
		cur.Name, cur.Description, string(capsJSON), string(scopeJSON), incInt, string(memJSON), cur.UpdatedAt, channelID, cur.ID,
	)
	if err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}
	return cur, nil
}

func (s *Service) DeleteDelegatedAdminRole(ctx context.Context, channelID, actorID, roleID string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	cur, err := s.getDelegatedRoleByIDRaw(ctx, channelID, roleID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	parentRoleID := ""
	if cur.ParentRoleID != nil {
		parentRoleID = *cur.ParentRoleID
	}
	if err := s.validateDelegationAttenuation(ctx, channelID, actorID, actor, parentRoleID, cur.Capabilities, cur.ScopeDepartmentIds); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM delegated_admin_roles WHERE channel_id = ? AND id = ?`), channelID, cur.ID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: cur.ID}, nil
}

func (s *Service) getDelegatedRoleByIDRaw(ctx context.Context, channelID, roleID string) (protocol.DelegatedAdminRoleDto, error) {
	if err := s.EnsureOrgSchema(ctx); err != nil {
		return protocol.DelegatedAdminRoleDto{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DelegatedAdminRoleDto{}, ErrNotFound
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, channel_id, name, description, parent_role_id, capabilities_json,
		       scope_department_ids_json, include_sub_departments, member_user_ids_json,
		       created_by, created_at, updated_at
		FROM delegated_admin_roles
		WHERE channel_id = ? AND id = ?`), channelID, strings.TrimSpace(roleID))
	dto, err := scanDelegatedAdminRole(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.DelegatedAdminRoleDto{}, ErrNotFound
	}
	return dto, err
}

// --- 3. Jira / QwenWork Standard Permission Schemes & Project Bindings ---

func (s *Service) ListPermissionSchemes(ctx context.Context, channelID, actorID string) (protocol.PermissionSchemesListResponse, error) {
	if _, err := s.requireMemberNonGuest(ctx, channelID, actorID); err != nil {
		return protocol.PermissionSchemesListResponse{}, err
	}
	if err := s.ensureBuiltinSchemes(ctx, channelID); err != nil {
		return protocol.PermissionSchemesListResponse{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.PermissionSchemesListResponse{Items: []protocol.PermissionSchemeDto{}}, nil
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, channel_id, scheme_key, name, description, is_builtin, role_rules_json, created_at, updated_at
		FROM permission_schemes
		WHERE channel_id = ?
		ORDER BY is_builtin DESC, created_at ASC`), channelID)
	if err != nil {
		return protocol.PermissionSchemesListResponse{}, err
	}
	defer rows.Close()
	out := make([]protocol.PermissionSchemeDto, 0)
	for rows.Next() {
		dto, err := scanPermissionScheme(rows)
		if err != nil {
			return protocol.PermissionSchemesListResponse{}, err
		}
		out = append(out, dto)
	}
	return protocol.PermissionSchemesListResponse{Items: out}, rows.Err()
}

func scanPermissionScheme(sc orgRowScanner) (protocol.PermissionSchemeDto, error) {
	var dto protocol.PermissionSchemeDto
	var isBuiltin int
	var rulesJSON string
	if err := sc.Scan(
		&dto.ID, &dto.ChannelID, &dto.Key, &dto.Name, &dto.Description, &isBuiltin, &rulesJSON, &dto.CreatedAt, &dto.UpdatedAt,
	); err != nil {
		return protocol.PermissionSchemeDto{}, err
	}
	dto.IsBuiltin = isBuiltin != 0
	var rules []protocol.PermissionSchemeRoleRuleDto
	_ = json.Unmarshal([]byte(rulesJSON), &rules)
	if rules == nil {
		rules = []protocol.PermissionSchemeRoleRuleDto{}
	}
	dto.RoleRules = rules
	return dto, nil
}

func (s *Service) CreatePermissionScheme(ctx context.Context, channelID, actorID string, req protocol.CreatePermissionSchemeRequest) (protocol.PermissionSchemeDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.PermissionSchemeDto{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.PermissionSchemeDto{}, err
	}
	if !IsAdminRole(actor.BaseRole) {
		return protocol.PermissionSchemeDto{}, ErrForbidden
	}
	if err := s.ensureBuiltinSchemes(ctx, channelID); err != nil {
		return protocol.PermissionSchemeDto{}, err
	}
	key := strings.ToLower(strings.TrimSpace(req.Key))
	name := strings.TrimSpace(req.Name)
	if key == "" || name == "" {
		return protocol.PermissionSchemeDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "key and name are required", nil)
	}
	for _, r := range req.RoleRules {
		if !r.RoleKey.Valid() {
			return protocol.PermissionSchemeDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid project role_key", nil)
		}
	}
	desc := ""
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
	}
	nowMs := s.clock()
	id := protocol.NewID(protocol.IdPrefixPermissionScheme)
	rulesJSON, _ := json.Marshal(req.RoleRules)
	h := s.orgDBHandle()
	_, err = h.db.ExecContext(ctx, h.q(`
		INSERT INTO permission_schemes (
			id, channel_id, scheme_key, name, description, is_builtin, role_rules_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?)`),
		id, channelID, key, name, desc, string(rulesJSON), nowMs, nowMs,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return protocol.PermissionSchemeDto{}, ErrConflict
		}
		return protocol.PermissionSchemeDto{}, err
	}
	return s.getPermissionSchemeByIDRaw(ctx, channelID, id)
}

func (s *Service) PatchPermissionScheme(ctx context.Context, channelID, actorID, schemeID string, req protocol.PatchPermissionSchemeRequest) (protocol.PermissionSchemeDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.PermissionSchemeDto{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.PermissionSchemeDto{}, err
	}
	if !IsAdminRole(actor.BaseRole) {
		return protocol.PermissionSchemeDto{}, ErrForbidden
	}
	cur, err := s.getPermissionSchemeByIDRaw(ctx, channelID, schemeID)
	if err != nil {
		return protocol.PermissionSchemeDto{}, err
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		cur.Name = strings.TrimSpace(*req.Name)
	}
	if req.Description != nil {
		cur.Description = strings.TrimSpace(*req.Description)
	}
	if req.RoleRules != nil {
		for _, r := range req.RoleRules {
			if !r.RoleKey.Valid() {
				return protocol.PermissionSchemeDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid project role_key", nil)
			}
		}
		cur.RoleRules = req.RoleRules
	}
	cur.UpdatedAt = s.clock()
	rulesJSON, _ := json.Marshal(cur.RoleRules)
	h := s.orgDBHandle()
	_, err = h.db.ExecContext(ctx, h.q(`
		UPDATE permission_schemes SET name = ?, description = ?, role_rules_json = ?, updated_at = ?
		WHERE channel_id = ? AND id = ?`),
		cur.Name, cur.Description, string(rulesJSON), cur.UpdatedAt, channelID, cur.ID,
	)
	if err != nil {
		return protocol.PermissionSchemeDto{}, err
	}
	return cur, nil
}

func (s *Service) DeletePermissionScheme(ctx context.Context, channelID, actorID, schemeID string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if !IsAdminRole(actor.BaseRole) {
		return protocol.DeleteResult{}, ErrForbidden
	}
	cur, err := s.getPermissionSchemeByIDRaw(ctx, channelID, schemeID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if cur.IsBuiltin {
		return protocol.DeleteResult{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "built-in permission schemes cannot be deleted", nil)
	}
	h := s.orgDBHandle()
	_, err = h.db.ExecContext(ctx, h.q(`DELETE FROM permission_schemes WHERE channel_id = ? AND id = ?`), channelID, cur.ID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	return protocol.DeleteResult{Deleted: true, ID: cur.ID}, nil
}

func (s *Service) getPermissionSchemeByIDRaw(ctx context.Context, channelID, schemeID string) (protocol.PermissionSchemeDto, error) {
	if err := s.ensureBuiltinSchemes(ctx, channelID); err != nil {
		return protocol.PermissionSchemeDto{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.PermissionSchemeDto{}, ErrNotFound
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT id, channel_id, scheme_key, name, description, is_builtin, role_rules_json, created_at, updated_at
		FROM permission_schemes
		WHERE channel_id = ? AND (id = ? OR scheme_key = ?)`), channelID, strings.TrimSpace(schemeID), strings.TrimSpace(schemeID))
	dto, err := scanPermissionScheme(row)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.PermissionSchemeDto{}, ErrNotFound
	}
	return dto, err
}

func (s *Service) GetProjectPermissionBinding(ctx context.Context, channelID, actorID, projectID string) (protocol.ProjectPermissionBindingDto, error) {
	if _, err := s.requireMemberNonGuest(ctx, channelID, actorID); err != nil {
		return protocol.ProjectPermissionBindingDto{}, err
	}
	if err := s.ensureBuiltinSchemes(ctx, channelID); err != nil {
		return protocol.ProjectPermissionBindingDto{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.ProjectPermissionBindingDto{
			ProjectID:    projectID,
			ChannelID:    channelID,
			SchemeID:     "standard_internal",
			RoleBindings: []protocol.ProjectRoleBindingDto{},
		}, nil
	}
	row := h.db.QueryRowContext(ctx, h.q(`
		SELECT project_id, channel_id, department_id, scheme_id, role_bindings_json, updated_at
		FROM project_permission_bindings
		WHERE channel_id = ? AND project_id = ?`), channelID, strings.TrimSpace(projectID))
	var dto protocol.ProjectPermissionBindingDto
	var deptID, rbJSON string
	err := row.Scan(&dto.ProjectID, &dto.ChannelID, &deptID, &dto.SchemeID, &rbJSON, &dto.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		defScheme, _ := s.getPermissionSchemeByIDRaw(ctx, channelID, "standard_internal")
		return protocol.ProjectPermissionBindingDto{
			ProjectID:    strings.TrimSpace(projectID),
			ChannelID:    channelID,
			SchemeID:     defScheme.ID,
			RoleBindings: []protocol.ProjectRoleBindingDto{},
			UpdatedAt:    s.clock(),
		}, nil
	}
	if err != nil {
		return protocol.ProjectPermissionBindingDto{}, err
	}
	if strings.TrimSpace(deptID) != "" {
		v := strings.TrimSpace(deptID)
		dto.DepartmentID = &v
	}
	var bindings []protocol.ProjectRoleBindingDto
	_ = json.Unmarshal([]byte(rbJSON), &bindings)
	if bindings == nil {
		bindings = []protocol.ProjectRoleBindingDto{}
	}
	dto.RoleBindings = bindings
	return dto, nil
}

func (s *Service) PutProjectPermissionBinding(ctx context.Context, channelID, actorID, projectID string, req protocol.PutProjectPermissionBindingRequest) (protocol.ProjectPermissionBindingDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.ProjectPermissionBindingDto{}, err
	}
	actor, err := s.requireMemberNonGuest(ctx, channelID, actorID)
	if err != nil {
		return protocol.ProjectPermissionBindingDto{}, err
	}
	deptID := ""
	if req.DepartmentID != nil {
		deptID = strings.TrimSpace(*req.DepartmentID)
	}
	if !IsAdminRole(actor.BaseRole) {
		if deptID == "" {
			return protocol.ProjectPermissionBindingDto{}, ErrForbidden
		}
		ok, err := s.CanPerformDeptCapability(ctx, channelID, actorID, deptID, protocol.DelegatedCapabilityDeptManageProjects)
		if err != nil {
			return protocol.ProjectPermissionBindingDto{}, err
		}
		if !ok {
			return protocol.ProjectPermissionBindingDto{}, ErrForbidden
		}
	}
	scheme, err := s.getPermissionSchemeByIDRaw(ctx, channelID, req.SchemeID)
	if err != nil {
		return protocol.ProjectPermissionBindingDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "permission scheme not found", err)
	}
	for _, b := range req.RoleBindings {
		if !b.RoleKey.Valid() || !b.SubjectKind.Valid() || strings.TrimSpace(b.SubjectID) == "" {
			return protocol.ProjectPermissionBindingDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid project role binding", nil)
		}
	}
	pid := strings.TrimSpace(projectID)
	nowMs := s.clock()
	rbJSON, _ := json.Marshal(req.RoleBindings)
	h := s.orgDBHandle()
	res, err := h.db.ExecContext(ctx, h.q(`
		UPDATE project_permission_bindings
		SET department_id = ?, scheme_id = ?, role_bindings_json = ?, updated_at = ?
		WHERE channel_id = ? AND project_id = ?`),
		deptID, scheme.ID, string(rbJSON), nowMs, channelID, pid,
	)
	if err != nil {
		return protocol.ProjectPermissionBindingDto{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = h.db.ExecContext(ctx, h.q(`
			INSERT INTO project_permission_bindings (project_id, channel_id, department_id, scheme_id, role_bindings_json, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)`),
			pid, channelID, deptID, scheme.ID, string(rbJSON), nowMs,
		)
		if err != nil {
			return protocol.ProjectPermissionBindingDto{}, err
		}
	}
	return s.GetProjectPermissionBinding(ctx, channelID, actorID, pid)
}

// --- 4. Natural-Language Org Delegation Compiler (Doc 09 Tier 2) ---

// CompileOrgDelegation deterministically compiles Chinese/English organizational delegation
// instructions into a previewable diff (DelegatedAdminRole + Confidential department switches).
func (s *Service) CompileOrgDelegation(ctx context.Context, channelID, actorID string, req protocol.CompileOrgDelegationRequest) (protocol.CompileOrgDelegationResponse, error) {
	if _, err := s.requireMemberNonGuest(ctx, channelID, actorID); err != nil {
		return protocol.CompileOrgDelegationResponse{}, err
	}
	text := strings.TrimSpace(req.Instruction)
	if text == "" {
		return protocol.CompileOrgDelegationResponse{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "instruction is required", nil)
	}
	lower := strings.ToLower(text)

	depts, err := s.listAllDepartmentsRaw(ctx, channelID)
	if err != nil {
		return protocol.CompileOrgDelegationResponse{}, err
	}
	members, err := s.channels.ListChannelMembers(ctx, channelID)
	if err != nil {
		return protocol.CompileOrgDelegationResponse{}, err
	}

	// Match departments mentioned by name or slug.
	matchedDepts := make([]protocol.DepartmentDto, 0)
	for _, d := range depts {
		if strings.Contains(lower, strings.ToLower(d.Name)) || strings.Contains(lower, strings.ToLower(d.Slug)) || strings.Contains(text, d.ID) {
			matchedDepts = append(matchedDepts, d)
		}
	}

	// Match @handles or display names.
	matchedUsers := make([]string, 0)
	for _, m := range mentionRegex.FindAllStringSubmatch(text, -1) {
		handle := strings.ToLower(m[1])
		for _, cm := range members {
			if strings.EqualFold(cm.Handle, handle) || strings.EqualFold(cm.DisplayName, handle) || cm.UserID == m[1] {
				if !slices.Contains(matchedUsers, cm.UserID) {
					matchedUsers = append(matchedUsers, cm.UserID)
				}
			}
		}
	}
	for _, cm := range members {
		if cm.DisplayName != "" && strings.Contains(text, cm.DisplayName) {
			if !slices.Contains(matchedUsers, cm.UserID) {
				matchedUsers = append(matchedUsers, cm.UserID)
			}
		}
	}

	// Detect requested delegated capabilities.
	caps := make([]protocol.DelegatedCapability, 0)
	addCap := func(c protocol.DelegatedCapability) {
		if !slices.Contains(caps, c) {
			caps = append(caps, c)
		}
	}
	if strings.Contains(lower, "成员") || strings.Contains(lower, "加人") || strings.Contains(lower, "member") {
		addCap(protocol.DelegatedCapabilityDeptManageMembers)
	}
	if strings.Contains(lower, "子部门") || strings.Contains(lower, "架构") || strings.Contains(lower, "建组") || strings.Contains(lower, "structure") {
		addCap(protocol.DelegatedCapabilityDeptManageStructure)
	}
	if strings.Contains(lower, "再分权") || strings.Contains(lower, "下放") || strings.Contains(lower, "分权") || strings.Contains(lower, "delegate") {
		addCap(protocol.DelegatedCapabilityDeptDelegatePermissions)
	}
	if strings.Contains(lower, "项目") || strings.Contains(lower, "project") {
		addCap(protocol.DelegatedCapabilityDeptManageProjects)
	}
	if strings.Contains(lower, "节点") || strings.Contains(lower, "伙伴") || strings.Contains(lower, "agent") || strings.Contains(lower, "node") {
		addCap(protocol.DelegatedCapabilityDeptManageAgentsNodes)
	}
	if strings.Contains(lower, "审批") || strings.Contains(lower, "门控") || strings.Contains(lower, "approve") || strings.Contains(lower, "gate") {
		addCap(protocol.DelegatedCapabilityDeptApproveGates)
	}
	if strings.Contains(lower, "预览") || strings.Contains(lower, "发布") || strings.Contains(lower, "preview") || strings.Contains(lower, "publish") {
		addCap(protocol.DelegatedCapabilityDeptPublishPreview)
	}

	// Detect confidential departments ("机密" / "保密" / "confidential").
	confDeptIDs := make([]string, 0)
	if strings.Contains(lower, "机密") || strings.Contains(lower, "保密") || strings.Contains(lower, "confidential") {
		for _, d := range matchedDepts {
			// Check if confidential keyword sits near this department's clause, or if only 1 dept matched.
			if len(matchedDepts) == 1 || strings.Contains(lower, strings.ToLower(d.Name)+"设为机密") || strings.Contains(lower, strings.ToLower(d.Name)+"机密") || strings.Contains(lower, "confidential "+strings.ToLower(d.Name)) {
				confDeptIDs = append(confDeptIDs, d.ID)
			}
		}
		if len(confDeptIDs) == 0 && len(matchedDepts) > 0 {
			confDeptIDs = append(confDeptIDs, matchedDepts[len(matchedDepts)-1].ID)
		}
	}

	diffs := make([]protocol.PermissionDiffEntry, 0)
	warnings := make([]string, 0)
	var proposedRole *protocol.CreateDelegatedAdminRoleRequest

	scopeIDs := make([]string, 0, len(matchedDepts))
	for _, d := range matchedDepts {
		if !slices.Contains(confDeptIDs, d.ID) || len(matchedDepts) == 1 {
			scopeIDs = append(scopeIDs, d.ID)
		}
	}
	if len(scopeIDs) == 0 && len(matchedDepts) > 0 {
		scopeIDs = append(scopeIDs, matchedDepts[0].ID)
	}

	if len(caps) > 0 && len(scopeIDs) > 0 {
		incSub := !strings.Contains(lower, "不含子部门") && !strings.Contains(lower, "exclude sub")
		roleName := "Scoped Dept Admin"
		if len(matchedDepts) > 0 {
			roleName = matchedDepts[0].Name + " Delegated Admin"
		}
		capStrs := make([]string, 0, len(caps))
		for _, c := range caps {
			capStrs = append(capStrs, string(c))
		}
		proposedRole = &protocol.CreateDelegatedAdminRoleRequest{
			Name:                  roleName,
			Capabilities:          caps,
			ScopeDepartmentIds:    scopeIDs,
			IncludeSubDepartments: &incSub,
			MemberUserIds:         matchedUsers,
		}
		diffs = append(diffs, protocol.PermissionDiffEntry{
			Op:           protocol.PermissionDiffOpAdd,
			SubjectKind:  "department_subtree",
			SubjectID:    strings.Join(scopeIDs, ","),
			ResourceKind: "department",
			ResourceID:   strings.Join(matchedUsers, ","),
			AfterActions: capStrs,
			Summary:      fmt.Sprintf("Create delegated admin role '%s' covering %d dept(s) with %d capabilities", roleName, len(scopeIDs), len(caps)),
		})
	} else if len(confDeptIDs) == 0 {
		warnings = append(warnings, "Could not match a known department name or capability; please include an existing department name.")
	}

	for _, cid := range confDeptIDs {
		diffs = append(diffs, protocol.PermissionDiffEntry{
			Op:           protocol.PermissionDiffOpModify,
			SubjectKind:  "department",
			SubjectID:    cid,
			ResourceKind: "department",
			ResourceID:   cid,
			AfterActions: []string{"visibility_mode=confidential"},
			Summary:      fmt.Sprintf("Mark department %s as confidential (isolated from sibling departments)", cid),
		})
	}

	var sb strings.Builder
	sb.WriteString("### Compiled Organization Delegation Plan\n")
	for _, d := range diffs {
		fmt.Fprintf(&sb, "- [%s] %s\n", d.Op, d.Summary)
	}
	if len(warnings) > 0 {
		sb.WriteString("\n**Warnings:**\n- " + strings.Join(warnings, "\n- "))
	}

	return protocol.CompileOrgDelegationResponse{
		PlanID:                    protocol.NewID(protocol.IdPrefixConfigPlan),
		SummaryMD:                 strings.TrimSpace(sb.String()),
		DiffSummary:               diffs,
		Warnings:                  warnings,
		ProposedRole:              proposedRole,
		ConfidentialDepartmentIds: confDeptIDs,
	}, nil
}

// ApplyOrgDelegation applies a confirmed Tier-2 Org Delegation Plan under strict attenuation checks.
func (s *Service) ApplyOrgDelegation(ctx context.Context, channelID, actorID string, req protocol.ApplyOrgDelegationRequest) (protocol.ApplyOrgDelegationResponse, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.ApplyOrgDelegationResponse{}, err
	}
	resp := protocol.ApplyOrgDelegationResponse{
		Ok:                               true,
		UpdatedConfidentialDepartmentIds: []string{},
	}
	if req.ProposedRole != nil {
		created, err := s.CreateDelegatedAdminRole(ctx, channelID, actorID, *req.ProposedRole)
		if err != nil {
			return protocol.ApplyOrgDelegationResponse{}, err
		}
		resp.CreatedRole = &created
	}
	for _, deptID := range req.ConfidentialDepartmentIds {
		vis := protocol.DepartmentVisibilityModeConfidential
		if _, err := s.PatchDepartment(ctx, channelID, actorID, deptID, protocol.PatchDepartmentRequest{
			VisibilityMode: &vis,
		}); err != nil {
			return protocol.ApplyOrgDelegationResponse{}, err
		}
		resp.UpdatedConfidentialDepartmentIds = append(resp.UpdatedConfidentialDepartmentIds, deptID)
	}
	return resp, nil
}
