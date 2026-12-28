package shared

import (
	"database/sql"
	"net/http"
	"strings"

	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type rbacCatalogEntry struct {
	Branch string `json:"branch"`
	Key    string `json:"key"`
	Label  string `json:"label"`
}

var defaultRBACCatalog = []rbacCatalogEntry{
	{Branch: "space_admin", Key: "manage_channel", Label: "Manage Space"},
	{Branch: "space_admin", Key: "manage_roles", Label: "Manage Roles"},
	{Branch: "space_admin", Key: "manage_invites", Label: "Manage Invites"},
	{Branch: "space_admin", Key: "manage_members", Label: "Manage Members"},
	{Branch: "chat_access", Key: "create_conversation", Label: "Create Groups"},
	{Branch: "chat_access", Key: "send_message", Label: "Send Messages"},
	{Branch: "chat_access", Key: "manage_messages", Label: "Moderate Messages"},
	{Branch: "work_scm", Key: "manage_work", Label: "Manage Work Items"},
	{Branch: "work_scm", Key: "manage_scm", Label: "Manage SCM"},
	{Branch: "agent_device", Key: "invoke_agent", Label: "Invoke Companions"},
	{Branch: "agent_device", Key: "manage_devices", Label: "Manage Office Nodes"},
}

func registerPermRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("GET /api/v1/roles", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.permSvc.ListRoles(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/roles", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		raw, err := readRawBody(r, 1<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req, err := perm.DecodeCreateRoleRequest(raw)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.CreateRole(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/roles/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		raw, err := readRawBody(r, 1<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req, err := perm.DecodePatchRoleRequest(raw)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.PatchRole(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("PUT /api/v1/members/{userId}/roles", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			RoleIDs []string `json:"role_ids"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		targetUserID := r.PathValue("userId")
		if err := s.permSvc.AssignMemberRoleTags(r.Context(), cctx.ChannelID, cctx.Principal.UserID, targetUserID, req.RoleIDs); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "role.assigned",
			ResourceType: "role",
			ResourceID:   targetUserID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"target_user_id": targetUserID,
				"count":          len(req.RoleIDs),
			},
		})
		roleIDs := req.RoleIDs
		if roleIDs == nil {
			roleIDs = []string{}
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"user_id":  targetUserID,
			"role_ids": roleIDs,
		})
	}))

	mux.HandleFunc("GET /api/v1/guests/{userId}/visibility", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.permSvc.GetGuestVisibility(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("userId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("PUT /api/v1/guests/{userId}/visibility", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.GuestVisibilityDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		guestID := r.PathValue("userId")
		change, err := s.permSvc.PutGuestVisibility(r.Context(), cctx.ChannelID, cctx.Principal.UserID, guestID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		for _, id := range change.Added {
			s.notifyConversationMembers(cctx.ChannelID, id, "")
		}
		for _, id := range change.Removed {
			s.notifyConversationMembers(cctx.ChannelID, id, guestID)
		}
		WriteJSON(w, http.StatusOK, change.ToDto())
	}))

	mux.HandleFunc("GET /api/v1/devices", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pol, _ := s.effectivePolicy(r.Context(), cctx.ChannelID)
		resp, err := s.permSvc.ListDevices(r.Context(), cctx.ChannelID, cctx.Principal.UserID, pol.MaxWorkerDevices)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/devices", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.RegisterWorkerDeviceRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		pol, _ := s.effectivePolicy(r.Context(), cctx.ChannelID)
		dto, err := s.permSvc.RegisterDevice(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req, pol.MaxWorkerDevices)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/devices/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		devID := r.PathValue("id")
		res, err := s.permSvc.DeleteDevice(r.Context(), cctx.ChannelID, cctx.Principal.UserID, devID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.hub != nil {
			s.hub.EvictDevice(cctx.ChannelID, devID, "device_deleted")
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("GET /api/v1/agents", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.permSvc.ListAgents(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/agents", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateAgentProfileRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.CreateAgent(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/agents/{id}/card", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PatchAgentCardRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.AvatarPetKey != nil {
			raw := strings.TrimSpace(*req.AvatarPetKey)
			if raw != "" && (strings.Contains(raw, ":") || strings.Contains(raw, "/")) {
				cleanAvatar, vErr := validateProfileAvatarURL(raw)
				if vErr != nil {
					WriteProblemDetails(w, r, vErr)
					return
				}
				req.AvatarPetKey = &cleanAvatar
			} else {
				req.AvatarPetKey = &raw
			}
		}
		dto, err := s.permSvc.PatchAgentCard(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("POST /api/v1/permissions/compile-nl", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CompileNlPermissionsRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.permSvc.CompileNL(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("GET /api/v1/permissions/grants", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		q := r.URL.Query()
		targetType := protocol.PermissionTargetType(strings.TrimSpace(q.Get("target_type")))
		targetID := strings.TrimSpace(q.Get("target_id"))
		resp, err := s.permSvc.ListGrants(r.Context(), cctx.ChannelID, cctx.Principal.UserID, targetType, targetID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("DELETE /api/v1/roles/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.DeleteRoleTag(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "role.deleted",
			ResourceType: "role",
			ResourceID:   r.PathValue("id"),
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
		})
		WriteJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("GET /api/v1/admin/rbac/matrix", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		rolesResp, err := s.permSvc.ListRoles(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		grants, err := s.store.ListPermissionGrants(r.Context(), cctx.ChannelID, nil, nil)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if grants == nil {
			grants = []protocol.PermissionGrantDto{}
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"roles":   rolesResp.Items,
			"catalog": defaultRBACCatalog,
			"grants":  grants,
		})
	}))

	mux.HandleFunc("PUT /api/v1/admin/rbac/matrix", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			Roles []struct {
				ID          string                   `json:"id"`
				Name        *string                  `json:"name,omitempty"`
				ColorHex    *string                  `json:"color_hex,omitempty"`
				SortOrder   *int32                   `json:"sort_order,omitempty"`
				Permissions protocol.RolePermissions `json:"permissions"`
			} `json:"roles"`
		}
		if err := decodeJSONBody(r, &req, 2<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		for _, item := range req.Roles {
			perms := store.NormalizeRolePerms(item.Permissions)
			if strings.TrimSpace(item.ID) == "" {
				name := "Custom Role"
				if item.Name != nil && strings.TrimSpace(*item.Name) != "" {
					name = strings.TrimSpace(*item.Name)
				}
				if _, err := s.permSvc.CreateRole(r.Context(), cctx.ChannelID, cctx.Principal.UserID, protocol.CreateRoleRequest{
					Name:        name,
					ColorHex:    item.ColorHex,
					Permissions: perms,
					SortOrder:   item.SortOrder,
				}); err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
			} else {
				if _, err := s.permSvc.PatchRole(r.Context(), cctx.ChannelID, cctx.Principal.UserID, item.ID, protocol.PatchRoleRequest{
					Name:        item.Name,
					ColorHex:    item.ColorHex,
					Permissions: &perms,
					SortOrder:   item.SortOrder,
				}); err != nil {
					WriteProblemDetails(w, r, err)
					return
				}
			}
		}
		rolesResp, err := s.permSvc.ListRoles(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		grants, err := s.store.ListPermissionGrants(r.Context(), cctx.ChannelID, nil, nil)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "rbac.matrix.updated",
			ResourceType: "role",
			ResourceID:   cctx.ChannelID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"count": len(req.Roles),
			},
		})
		if grants == nil {
			grants = []protocol.PermissionGrantDto{}
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"roles":   rolesResp.Items,
			"catalog": defaultRBACCatalog,
			"grants":  grants,
		})
	}))

	mux.HandleFunc("POST /api/v1/permissions/compile-nl/apply", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			TargetType     protocol.PermissionTargetType `json:"target_type"`
			TargetID       string                        `json:"target_id"`
			Instruction    string                        `json:"instruction"`
			ProposedGrants []protocol.PermissionGrantDto `json:"proposed_grants,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		compiled, err := s.permSvc.CompileNL(r.Context(), cctx.ChannelID, cctx.Principal.UserID, protocol.CompileNlPermissionsRequest{
			TargetType:  req.TargetType,
			TargetID:    req.TargetID,
			Instruction: req.Instruction,
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		grantsToApply := req.ProposedGrants
		if len(grantsToApply) == 0 {
			grantsToApply = compiled.ProposedGrants
		}
		src := compiled.SourcePrompt
		applied, err := s.permSvc.PutGrants(r.Context(), cctx.ChannelID, cctx.Principal.UserID, protocol.PutPermissionGrantsRequest{
			TargetType:   req.TargetType,
			TargetID:     req.TargetID,
			SourcePrompt: &src,
			Grants:       grantsToApply,
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		_ = sql.ErrNoRows // keep sql import clean
		WriteJSON(w, http.StatusOK, map[string]any{
			"compiled":       compiled,
			"applied_grants": applied.Items,
		})
	}))

	mux.HandleFunc("PUT /api/v1/permissions/grants", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PutPermissionGrantsRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.permSvc.PutGrants(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))
}
