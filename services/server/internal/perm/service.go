package perm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

var agentHandleRegex = regexp.MustCompile(`^[a-zA-Z0-9_.-]{2,32}$`)

// LicenseWriteGate guards write operations when SelfHost is in readonly_expired state.
type LicenseWriteGate interface {
	AllowWrite(ctx context.Context) error
}

// Service implements RBAC role tags, zero-vis guest visibility, worker devices,
// agent cards, permission grants, and NL permission compilation.
type Service struct {
	channels store.ChannelStore
	perms    store.PermStore
	im       store.IMStore
	eval     *Evaluator
	gate     LicenseWriteGate
	clock    func() int64

	orgDBMu          sync.Mutex
	orgDB            *orgDBHandle
	orgSchemaOnce    sync.Once
	orgSchemaErr     error
	policySchemaOnce sync.Once
	policySchemaErr  error
}

func NewService(
	channels store.ChannelStore,
	perms store.PermStore,
	im store.IMStore,
	gate LicenseWriteGate,
	clock func() int64,
) *Service {
	if clock == nil {
		clock = func() int64 { return time.Now().UnixMilli() }
	}
	return &Service{
		channels: channels,
		perms:    perms,
		im:       im,
		eval:     NewEvaluator(channels, perms, im),
		gate:     gate,
		clock:    clock,
	}
}

func (s *Service) Evaluator() *Evaluator {
	return s.eval
}

func (s *Service) checkWrite(ctx context.Context) error {
	if s.gate == nil {
		return nil
	}
	if err := s.gate.AllowWrite(ctx); err != nil {
		if strings.Contains(err.Error(), "readonly_expired") {
			return ErrReadonlyExpired
		}
		return err
	}
	return nil
}

// ValidateRolePermissionsJSON strictly validates that permissions JSON contains only the
// 4 canonical RolePermissions branches (space_admin, chat_access, work_scm, agent_device).
func ValidateRolePermissionsJSON(raw json.RawMessage) (protocol.RolePermissions, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return protocol.RolePermissions{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "permissions object is required", nil)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return protocol.RolePermissions{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "permissions must be a JSON object", err)
	}
	for k := range obj {
		switch k {
		case "space_admin", "chat_access", "work_scm", "agent_device":
		default:
			return protocol.RolePermissions{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "unknown RolePermissions branch: "+k, nil)
		}
	}

	var perms protocol.RolePermissions
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&perms); err != nil {
		return protocol.RolePermissions{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid RolePermissions fields", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return protocol.RolePermissions{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "trailing data in RolePermissions", nil)
	}
	return store.NormalizeRolePerms(perms), nil
}

// DecodeCreateRoleRequest strictly decodes CreateRoleRequest, rejecting unknown RolePermissions branches.
func DecodeCreateRoleRequest(raw []byte) (protocol.CreateRoleRequest, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return protocol.CreateRoleRequest{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid JSON request body", err)
	}
	if _, err := ValidateRolePermissionsJSON(top["permissions"]); err != nil {
		return protocol.CreateRoleRequest{}, err
	}
	var req protocol.CreateRoleRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return protocol.CreateRoleRequest{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid CreateRoleRequest", err)
	}
	req.Permissions = store.NormalizeRolePerms(req.Permissions)
	return req, nil
}

// DecodePatchRoleRequest strictly decodes PatchRoleRequest, rejecting unknown RolePermissions branches if provided.
func DecodePatchRoleRequest(raw []byte) (protocol.PatchRoleRequest, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return protocol.PatchRoleRequest{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid JSON request body", err)
	}
	if permRaw, exists := top["permissions"]; exists && string(bytes.TrimSpace(permRaw)) != "null" {
		if _, err := ValidateRolePermissionsJSON(permRaw); err != nil {
			return protocol.PatchRoleRequest{}, err
		}
	}
	var req protocol.PatchRoleRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return protocol.PatchRoleRequest{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid PatchRoleRequest", err)
	}
	if req.Permissions != nil {
		norm := store.NormalizeRolePerms(*req.Permissions)
		req.Permissions = &norm
	}
	return req, nil
}

// --- Roles ---

func (s *Service) ListRoles(ctx context.Context, channelID, actorID string) (protocol.RoleListResponse, error) {
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.RoleListResponse{}, ErrForbidden
		}
		return protocol.RoleListResponse{}, err
	}
	items, err := s.perms.ListRoleTags(ctx, channelID)
	if err != nil {
		return protocol.RoleListResponse{}, err
	}
	return protocol.RoleListResponse{Items: items}, nil
}

func (s *Service) CreateRole(ctx context.Context, channelID, actorID string, req protocol.CreateRoleRequest) (protocol.RoleTagDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.RoleTagDto{}, err
	}
	canManage, err := s.eval.CanManageRoles(ctx, channelID, actorID)
	if err != nil {
		return protocol.RoleTagDto{}, err
	}
	if !canManage {
		return protocol.RoleTagDto{}, ErrForbidden
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return protocol.RoleTagDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "role name is required", nil)
	}
	colorHex := "#6366f1"
	if req.ColorHex != nil && strings.TrimSpace(*req.ColorHex) != "" {
		colorHex = strings.TrimSpace(*req.ColorHex)
	}
	var sortOrder int32
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}

	if err := s.enforceRoleHierarchy(ctx, channelID, actorID, sortOrder); err != nil {
		return protocol.RoleTagDto{}, err
	}
	return s.perms.CreateRoleTag(ctx, store.RoleTagRecord{
		ID:          protocol.NewID(protocol.IdPrefixRoleTag),
		ChannelID:   channelID,
		Name:        name,
		ColorHex:    colorHex,
		Permissions: store.NormalizeRolePerms(req.Permissions),
		SortOrder:   sortOrder,
		CreatedAt:   s.clock(),
	})
}

func (s *Service) PatchRole(ctx context.Context, channelID, actorID, roleID string, req protocol.PatchRoleRequest) (protocol.RoleTagDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.RoleTagDto{}, err
	}
	canManage, err := s.eval.CanManageRoles(ctx, channelID, actorID)
	if err != nil {
		return protocol.RoleTagDto{}, err
	}
	if !canManage {
		return protocol.RoleTagDto{}, ErrForbidden
	}
	if err := s.enforceRoleTargetEditable(ctx, channelID, actorID, roleID); err != nil {
		return protocol.RoleTagDto{}, err
	}
	if req.SortOrder != nil {
		if err := s.enforceRoleHierarchy(ctx, channelID, actorID, *req.SortOrder); err != nil {
			return protocol.RoleTagDto{}, err
		}
	}
	patch := store.RoleTagPatch{
		Name:      req.Name,
		ColorHex:  req.ColorHex,
		SortOrder: req.SortOrder,
	}
	if req.Permissions != nil {
		norm := store.NormalizeRolePerms(*req.Permissions)
		patch.Permissions = &norm
	}
	dto, err := s.perms.PatchRoleTag(ctx, channelID, roleID, patch)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.RoleTagDto{}, ErrNotFound
		}
		return protocol.RoleTagDto{}, err
	}
	return dto, nil
}

func (s *Service) AssignMemberRoleTags(ctx context.Context, channelID, actorID, targetUserID string, roleIDs []string) error {
	if err := s.checkWrite(ctx); err != nil {
		return err
	}
	canManage, err := s.eval.CanManageRoles(ctx, channelID, actorID)
	if err != nil {
		return err
	}
	if !canManage {
		return ErrForbidden
	}
	if _, err := s.channels.GetChannelMember(ctx, channelID, targetUserID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotFound
		}
		return err
	}
	roles, err := s.perms.ListRoleTags(ctx, channelID)
	if err != nil {
		return err
	}
	validIDs := make(map[string]struct{}, len(roles))
	for _, r := range roles {
		validIDs[r.ID] = struct{}{}
	}
	for _, rid := range roleIDs {
		if _, ok := validIDs[rid]; !ok {
			return newPermError(ErrNotFound.HTTPStatus, ErrNotFound.Code, "role_tag not found in channel: "+rid, nil)
		}
		if err := s.enforceRoleTargetEditable(ctx, channelID, actorID, rid); err != nil {
			return err
		}
	}
	return s.perms.AssignMemberRoleTags(ctx, channelID, targetUserID, roleIDs)
}

// DeleteRoleTag deletes a role_tag on both SQLite and PostgreSQL with anti-escalation checks.
func (s *Service) DeleteRoleTag(ctx context.Context, channelID, actorID, roleID string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	canManage, err := s.eval.CanManageRoles(ctx, channelID, actorID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	if !canManage {
		return protocol.DeleteResult{}, ErrForbidden
	}
	if err := s.enforceRoleTargetEditable(ctx, channelID, actorID, roleID); err != nil {
		return protocol.DeleteResult{}, err
	}
	h := s.orgDBHandle()
	if h == nil {
		return protocol.DeleteResult{}, newPermError(500, "store_unsupported", "SQLite or PostgreSQL store required", nil)
	}
	_, _ = h.db.ExecContext(ctx, h.q(`DELETE FROM member_role_tags WHERE channel_id = ? AND role_id = ?`), channelID, roleID)
	res, err := h.db.ExecContext(ctx, h.q(`DELETE FROM role_tags WHERE channel_id = ? AND id = ?`), channelID, roleID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return protocol.DeleteResult{}, ErrNotFound
	}
	return protocol.DeleteResult{Deleted: true, ID: roleID}, nil
}

// enforceRoleHierarchy prevents non-owner members from creating/promoting roles above their own highest tag.
func (s *Service) enforceRoleHierarchy(ctx context.Context, channelID, actorID string, targetOrder int32) error {
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		return ErrForbidden
	}
	if member.BaseRole == protocol.BaseRoleOwner || member.BaseRole == protocol.BaseRoleAdmin {
		return nil
	}
	if len(member.RoleTagIDs) == 0 {
		return ErrForbidden
	}
	roles, err := s.perms.ListRoleTags(ctx, channelID)
	if err != nil {
		return err
	}
	actorTop := int32(-1 << 30)
	for _, r := range roles {
		if slices.Contains(member.RoleTagIDs, r.ID) && r.SortOrder > actorTop {
			actorTop = r.SortOrder
		}
	}
	if targetOrder >= actorTop {
		return newPermError(ErrForbidden.HTTPStatus, "role_hierarchy_violation", "cannot manage or place role at or above your own highest role position", nil)
	}
	return nil
}

func (s *Service) enforceRoleTargetEditable(ctx context.Context, channelID, actorID, roleID string) error {
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		return ErrForbidden
	}
	if member.BaseRole == protocol.BaseRoleOwner || member.BaseRole == protocol.BaseRoleAdmin {
		return nil
	}
	roles, err := s.perms.ListRoleTags(ctx, channelID)
	if err != nil {
		return err
	}
	var target *protocol.RoleTagDto
	for i := range roles {
		if roles[i].ID == roleID {
			target = &roles[i]
			break
		}
	}
	if target == nil {
		return ErrNotFound
	}
	return s.enforceRoleHierarchy(ctx, channelID, actorID, target.SortOrder)
}

// --- Zero-Visibility Guests ---

func (s *Service) GetGuestVisibility(ctx context.Context, channelID, actorID, guestUserID string) (protocol.GuestVisibilityDto, error) {
	if actorID != guestUserID {
		canManage, err := s.eval.CanManageRoles(ctx, channelID, actorID)
		if err != nil {
			return protocol.GuestVisibilityDto{}, err
		}
		if !canManage {
			return protocol.GuestVisibilityDto{}, ErrForbidden
		}
	}
	target, err := s.channels.GetChannelMember(ctx, channelID, guestUserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.GuestVisibilityDto{}, ErrNotFound
		}
		return protocol.GuestVisibilityDto{}, err
	}
	if target.BaseRole != protocol.BaseRoleGuest {
		return protocol.GuestVisibilityDto{}, newPermError(ErrConflict.HTTPStatus, ErrConflict.Code, "target user is not a guest", nil)
	}
	rec, err := s.perms.GetGuestVisibility(ctx, channelID, guestUserID)
	if err != nil {
		return protocol.GuestVisibilityDto{}, err
	}
	if actorID != guestUserID {
		rec.ConversationIDs = append(rec.ConversationIDs, rec.UnavailableConversationIDs...)
	}
	return rec.ToDto(), nil
}

func (s *Service) PutGuestVisibility(ctx context.Context, channelID, actorID, guestUserID string, req protocol.GuestVisibilityDto) (protocol.GuestVisibilityDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.GuestVisibilityDto{}, err
	}
	canManage, err := s.eval.CanManageRoles(ctx, channelID, actorID)
	if err != nil {
		return protocol.GuestVisibilityDto{}, err
	}
	if !canManage {
		return protocol.GuestVisibilityDto{}, ErrForbidden
	}
	target, err := s.channels.GetChannelMember(ctx, channelID, guestUserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.GuestVisibilityDto{}, ErrNotFound
		}
		return protocol.GuestVisibilityDto{}, err
	}
	if target.BaseRole != protocol.BaseRoleGuest {
		return protocol.GuestVisibilityDto{}, newPermError(ErrConflict.HTTPStatus, ErrConflict.Code, "guest visibility can only be set for guest members", nil)
	}

	if req.UserID != nil && *req.UserID != guestUserID {
		return protocol.GuestVisibilityDto{}, ErrValidation
	}
	nowMs := s.clock()
	if err := s.perms.ReplaceGuestVisibility(ctx, channelID, guestUserID, req.ConversationIds, req.WorkItemIds, req.MilestoneIds, actorID, nowMs); err != nil {
		if errors.Is(err, store.ErrConversationMemberDenied) {
			return protocol.GuestVisibilityDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "guest access requires an available group or announcement in this channel", nil)
		}
		return protocol.GuestVisibilityDto{}, err
	}
	rec, err := s.perms.GetGuestVisibility(ctx, channelID, guestUserID)
	if err != nil {
		return protocol.GuestVisibilityDto{}, err
	}
	return rec.ToDto(), nil
}

// --- Worker Devices ---

func (s *Service) ListDevices(ctx context.Context, channelID, actorID string, maxWorkerDevices int32) (protocol.WorkerDevicesListResponse, error) {
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkerDevicesListResponse{}, ErrForbidden
		}
		return protocol.WorkerDevicesListResponse{}, err
	}
	items, err := s.perms.ListWorkerDevices(ctx, channelID)
	if err != nil {
		return protocol.WorkerDevicesListResponse{}, err
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		agents, err := s.ListAgents(ctx, channelID, actorID)
		if err != nil {
			return protocol.WorkerDevicesListResponse{}, err
		}
		visible := make(map[string]bool, len(agents.Items))
		for _, agent := range agents.Items {
			visible[agent.WorkerDeviceID] = true
		}
		items = slices.DeleteFunc(items, func(device protocol.WorkerDeviceDto) bool {
			return device.OwnerUserID != actorID && !visible[device.ID]
		})
	}
	if maxWorkerDevices <= 0 {
		maxWorkerDevices = 3
	}
	return protocol.WorkerDevicesListResponse{
		Items:            items,
		MaxWorkerDevices: maxWorkerDevices,
	}, nil
}

func (s *Service) RegisterDevice(ctx context.Context, channelID, actorID string, req protocol.RegisterWorkerDeviceRequest, maxWorkerDevices int32) (protocol.WorkerDeviceDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.WorkerDeviceDto{}, err
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.WorkerDeviceDto{}, ErrForbidden
		}
		return protocol.WorkerDeviceDto{}, err
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		return protocol.WorkerDeviceDto{}, ErrForbidden
	}
	if strings.TrimSpace(req.DisplayName) == "" || strings.TrimSpace(req.OSPlatform) == "" {
		return protocol.WorkerDeviceDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "display_name and os_platform are required", nil)
	}
	devID := ""
	if req.ID != nil && strings.TrimSpace(*req.ID) != "" {
		devID = strings.TrimSpace(*req.ID)
	} else {
		devID = protocol.NewID(protocol.IdPrefixWorkerDevice)
	}
	// maxWorkerDevices <= 0 means unlimited (open-source free self-host imposes no device cap).
	nowMs := s.clock()
	dto, err := s.perms.RegisterWorkerDeviceWithQuotaCheck(ctx, store.WorkerDeviceRecord{
		ID:           devID,
		ChannelID:    channelID,
		OwnerUserID:  actorID,
		DisplayName:  strings.TrimSpace(req.DisplayName),
		OSPlatform:   strings.TrimSpace(req.OSPlatform),
		RoleLabels:   store.NormalizeStringsSet(req.RoleLabels),
		Capabilities: store.NormalizeRawMap(req.Capabilities),
		BuddyAgentID: req.BuddyAgentID,
		LastSeenAt:   &nowMs,
		IsOnline:     true,
		CreatedAt:    nowMs,
	}, maxWorkerDevices)
	if err != nil {
		if errors.Is(err, store.ErrWorkerQuotaExceeded) {
			return protocol.WorkerDeviceDto{}, ErrWorkerQuotaExceeded
		}
		return protocol.WorkerDeviceDto{}, err
	}
	return dto, nil
}

func (s *Service) DeleteDevice(ctx context.Context, channelID, actorID, deviceID string) (protocol.DeleteResult, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.DeleteResult{}, err
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.DeleteResult{}, ErrForbidden
		}
		return protocol.DeleteResult{}, err
	}
	devices, err := s.perms.ListWorkerDevices(ctx, channelID)
	if err != nil {
		return protocol.DeleteResult{}, err
	}
	var target *protocol.WorkerDeviceDto
	for i := range devices {
		if devices[i].ID == deviceID {
			target = &devices[i]
			break
		}
	}
	if target == nil {
		return protocol.DeleteResult{}, ErrNotFound
	}
	if !IsAdminRole(member.BaseRole) && target.OwnerUserID != actorID {
		return protocol.DeleteResult{}, ErrForbidden
	}
	if err := s.perms.DeleteWorkerDevice(ctx, channelID, deviceID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.DeleteResult{}, ErrNotFound
		}
		return protocol.DeleteResult{}, err
	}
	return protocol.DeleteResult{Deleted: true, ID: deviceID}, nil
}

// --- Agents ---

func (s *Service) ListAgents(ctx context.Context, channelID, actorID string) (protocol.AgentProfilesListResponse, error) {
	if _, err := s.channels.GetChannelMember(ctx, channelID, actorID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentProfilesListResponse{}, ErrForbidden
		}
		return protocol.AgentProfilesListResponse{}, err
	}
	agents, err := s.perms.ListAgentProfiles(ctx, channelID)
	if err != nil {
		return protocol.AgentProfilesListResponse{}, err
	}
	visible, err := s.eval.FilterVisibleAgents(ctx, channelID, actorID, agents)
	if err != nil {
		return protocol.AgentProfilesListResponse{}, err
	}
	return protocol.AgentProfilesListResponse{Items: visible}, nil
}

func (s *Service) CreateAgent(ctx context.Context, channelID, actorID string, req protocol.CreateAgentProfileRequest) (protocol.AgentProfileDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.AgentProfileDto{}, err
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentProfileDto{}, ErrForbidden
		}
		return protocol.AgentProfileDto{}, err
	}
	if member.BaseRole == protocol.BaseRoleGuest {
		return protocol.AgentProfileDto{}, ErrForbidden
	}
	if strings.TrimSpace(req.WorkerDeviceID) == "" || strings.TrimSpace(req.CoreAgentSlug) == "" ||
		strings.TrimSpace(req.Handle) == "" || strings.TrimSpace(req.DisplayName) == "" {
		return protocol.AgentProfileDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "worker_device_id, core_agent_slug, handle, and display_name are required", nil)
	}

	devices, err := s.perms.ListWorkerDevices(ctx, channelID)
	if err != nil {
		return protocol.AgentProfileDto{}, err
	}
	var dev *protocol.WorkerDeviceDto
	for i := range devices {
		if devices[i].ID == req.WorkerDeviceID {
			dev = &devices[i]
			break
		}
	}
	if dev == nil {
		return protocol.AgentProfileDto{}, newPermError(ErrNotFound.HTTPStatus, ErrNotFound.Code, "worker_device not found", nil)
	}
	if !IsAdminRole(member.BaseRole) && dev.OwnerUserID != actorID {
		return protocol.AgentProfileDto{}, ErrForbidden
	}

	handle := strings.TrimSpace(req.Handle)
	if !agentHandleRegex.MatchString(handle) {
		return protocol.AgentProfileDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "handle must match ^[a-zA-Z0-9_.-]{2,32}$", nil)
	}
	if _, err := s.perms.GetAgentProfileByHandle(ctx, channelID, handle); err == nil {
		return protocol.AgentProfileDto{}, newPermError(ErrConflict.HTTPStatus, ErrConflict.Code, "agent handle already exists in channel", nil)
	} else if !errors.Is(err, store.ErrNotFound) {
		return protocol.AgentProfileDto{}, err
	}

	petKey := "default"
	if req.AvatarPetKey != nil && strings.TrimSpace(*req.AvatarPetKey) != "" {
		petKey = strings.TrimSpace(*req.AvatarPetKey)
	}
	replyMode := protocol.AgentReplyModeMentionOnly
	if req.DefaultReplyMode != nil {
		if !req.DefaultReplyMode.Valid() {
			return protocol.AgentProfileDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid default_reply_mode", nil)
		}
		replyMode = *req.DefaultReplyMode
	}
	approvalTarget := protocol.ApprovalTargetOwner
	if req.ApprovalTarget != nil {
		if !req.ApprovalTarget.Valid() {
			return protocol.AgentProfileDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid approval_target", nil)
		}
		approvalTarget = *req.ApprovalTarget
	}

	nowMs := s.clock()
	dto, err := s.perms.CreateAgentProfile(ctx, store.AgentProfileRecord{
		ID:               protocol.NewID(protocol.IdPrefixAgentProfile),
		ChannelID:        channelID,
		OwnerUserID:      actorID,
		WorkerDeviceID:   req.WorkerDeviceID,
		CoreAgentSlug:    strings.TrimSpace(req.CoreAgentSlug),
		Handle:           handle,
		DisplayName:      strings.TrimSpace(req.DisplayName),
		AvatarPetKey:     petKey,
		BioCard:          store.NormalizeRawMap(req.BioCard),
		DefaultReplyMode: replyMode,
		ApprovalTarget:   approvalTarget,
		State:            protocol.AgentStateActive,
		TrustedPeerIDs:   []string{},
		CreatedAt:        nowMs,
		UpdatedAt:        nowMs,
	})
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) || errors.Is(err, store.ErrConflict) {
			return protocol.AgentProfileDto{}, ErrConflict
		}
		return protocol.AgentProfileDto{}, err
	}
	return dto, nil
}

func (s *Service) PatchAgentCard(ctx context.Context, channelID, actorID, agentID string, req protocol.PatchAgentCardRequest) (protocol.AgentProfileDto, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.AgentProfileDto{}, err
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentProfileDto{}, ErrForbidden
		}
		return protocol.AgentProfileDto{}, err
	}
	ag, err := s.perms.GetAgentProfile(ctx, channelID, agentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentProfileDto{}, ErrAgentNotFound
		}
		return protocol.AgentProfileDto{}, err
	}
	if !IsAdminRole(member.BaseRole) && ag.OwnerUserID != actorID {
		return protocol.AgentProfileDto{}, ErrForbidden
	}
	if req.DefaultReplyMode != nil && !req.DefaultReplyMode.Valid() {
		return protocol.AgentProfileDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid default_reply_mode", nil)
	}
	if req.ApprovalTarget != nil && !req.ApprovalTarget.Valid() {
		return protocol.AgentProfileDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid approval_target", nil)
	}
	if req.State != nil && !req.State.Valid() {
		return protocol.AgentProfileDto{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid state", nil)
	}

	patch := store.AgentProfilePatch{
		DisplayName:      req.DisplayName,
		AvatarPetKey:     req.AvatarPetKey,
		BioCard:          req.BioCard,
		DefaultReplyMode: req.DefaultReplyMode,
		ApprovalTarget:   req.ApprovalTarget,
		State:            req.State,
	}
	if req.TrustedPeerIds != nil {
		peers := store.NormalizeStringsSet(req.TrustedPeerIds)
		patch.TrustedPeerIDs = &peers
	}
	return s.perms.PatchAgentProfile(ctx, channelID, agentID, patch, s.clock())
}

// --- Permission Grants ---

func (s *Service) ensureTargetExistsAndAuthorized(ctx context.Context, channelID, actorID string, targetType protocol.PermissionTargetType, targetID string, requireWriteAuth bool) error {
	member, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrForbidden
		}
		return err
	}
	switch targetType {
	case protocol.PermissionTargetTypeAgent:
		ag, err := s.perms.GetAgentProfile(ctx, channelID, targetID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ErrAgentNotFound
			}
			return err
		}
		if requireWriteAuth && !IsAdminRole(member.BaseRole) && ag.OwnerUserID != actorID {
			return ErrForbidden
		}
		return nil
	case protocol.PermissionTargetTypeRoleTag:
		roles, err := s.perms.ListRoleTags(ctx, channelID)
		if err != nil {
			return err
		}
		found := slices.ContainsFunc(roles, func(r protocol.RoleTagDto) bool { return r.ID == targetID })
		if !found {
			return ErrNotFound
		}
		if requireWriteAuth && !IsAdminRole(member.BaseRole) {
			canManage, err := s.eval.CanManageRoles(ctx, channelID, actorID)
			if err != nil {
				return err
			}
			if !canManage {
				return ErrForbidden
			}
		}
		return nil
	default:
		return newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid target_type", nil)
	}
}

func (s *Service) ListGrants(ctx context.Context, channelID, actorID string, targetType protocol.PermissionTargetType, targetID string) (protocol.PermissionGrantsResponse, error) {
	if err := s.ensureTargetExistsAndAuthorized(ctx, channelID, actorID, targetType, targetID, false); err != nil {
		return protocol.PermissionGrantsResponse{}, err
	}
	allGrants, err := s.perms.ListPermissionGrants(ctx, channelID, nil, nil)
	if err != nil {
		return protocol.PermissionGrantsResponse{}, err
	}
	out := make([]protocol.PermissionGrantDto, 0)
	for _, g := range allGrants {
		switch targetType {
		case protocol.PermissionTargetTypeAgent:
			if (g.ResourceKind == protocol.PermissionResourceKindAgent && g.ResourceID == targetID) ||
				(g.SubjectKind == protocol.PermissionSubjectKindAgent && g.SubjectID == targetID) {
				out = append(out, g)
			}
		case protocol.PermissionTargetTypeRoleTag:
			if g.SubjectKind == protocol.PermissionSubjectKindRoleTag && g.SubjectID == targetID {
				out = append(out, g)
			}
		}
	}
	return protocol.PermissionGrantsResponse{Items: out}, nil
}

func (s *Service) PutGrants(ctx context.Context, channelID, actorID string, req protocol.PutPermissionGrantsRequest) (protocol.PermissionGrantsResponse, error) {
	if err := s.checkWrite(ctx); err != nil {
		return protocol.PermissionGrantsResponse{}, err
	}
	if !req.TargetType.Valid() || strings.TrimSpace(req.TargetID) == "" {
		return protocol.PermissionGrantsResponse{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "target_type and target_id are required", nil)
	}
	if err := s.ensureTargetExistsAndAuthorized(ctx, channelID, actorID, req.TargetType, req.TargetID, true); err != nil {
		return protocol.PermissionGrantsResponse{}, err
	}
	actor, err := s.channels.GetChannelMember(ctx, channelID, actorID)
	if err != nil {
		return protocol.PermissionGrantsResponse{}, err
	}

	nowMs := s.clock()
	records := make([]store.PermissionGrantRecord, 0, len(req.Grants))
	for _, g := range req.Grants {
		if req.TargetType == protocol.PermissionTargetTypeRoleTag {
			if g.SubjectKind != protocol.PermissionSubjectKindRoleTag || g.SubjectID != req.TargetID {
				return protocol.PermissionGrantsResponse{}, ErrForbidden
			}
		} else if g.ResourceKind != protocol.PermissionResourceKindAgent || g.ResourceID != req.TargetID {
			if !IsAdminRole(actor.BaseRole) || g.SubjectKind != protocol.PermissionSubjectKindAgent || g.SubjectID != req.TargetID {
				return protocol.PermissionGrantsResponse{}, ErrForbidden
			}
		}
		if !g.SubjectKind.Valid() || !g.ResourceKind.Valid() || strings.TrimSpace(g.SubjectID) == "" || strings.TrimSpace(g.ResourceID) == "" {
			return protocol.PermissionGrantsResponse{}, newPermError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid grant subject or resource", nil)
		}
		srcPrompt := g.SourcePrompt
		if srcPrompt == nil {
			srcPrompt = req.SourcePrompt
		}
		records = append(records, store.PermissionGrantRecord{
			ID:           protocol.NewID(protocol.IdPrefixPermissionGrant),
			ChannelID:    channelID,
			SubjectKind:  g.SubjectKind,
			SubjectID:    g.SubjectID,
			ResourceKind: g.ResourceKind,
			ResourceID:   g.ResourceID,
			Actions:      store.NormalizeStringsSet(g.Actions),
			Constraints:  store.NormalizeRawMap(g.Constraints),
			SourcePrompt: srcPrompt,
			CreatedBy:    actorID,
			CreatedAt:    nowMs,
		})
	}

	items, err := s.perms.ReplacePermissionGrants(ctx, channelID, req.TargetType, req.TargetID, req.SourcePrompt, records, actorID, nowMs)
	if err != nil {
		return protocol.PermissionGrantsResponse{}, err
	}
	return protocol.PermissionGrantsResponse{Items: items}, nil
}
