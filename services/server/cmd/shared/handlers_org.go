package shared

import (
	"net/http"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
)

func registerOrgRoutes(mux *http.ServeMux, s *Server) {
	if mux == nil || s == nil {
		return
	}

	// --- Doc 09: Department Tree CRUD ---
	mux.HandleFunc("GET /api/v1/org/departments", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.permSvc.ListDepartments(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp.Items = s.permSvc.FilterVisibleDepartments(r.Context(), cctx.ChannelID, cctx.Principal.UserID, resp.Items)
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/org/departments", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateDepartmentRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.CreateDepartment(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/org/departments/{departmentId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PatchDepartmentRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.PatchDepartment(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("departmentId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/org/departments/{departmentId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.DeleteDepartment(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("departmentId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("PUT /api/v1/org/departments/{departmentId}/members", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.AssignDepartmentMemberRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.AssignDepartmentMember(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("departmentId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/org/departments/{departmentId}/members/{userId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.permSvc.RemoveDepartmentMember(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("departmentId"), r.PathValue("userId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	// --- Doc 09: Feishu-Style Delegated Admin Roles (Scoped Subtree Attenuation) ---
	mux.HandleFunc("GET /api/v1/org/delegated-roles", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.permSvc.ListDelegatedAdminRoles(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/org/delegated-roles", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateDelegatedAdminRoleRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.CreateDelegatedAdminRole(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/org/delegated-roles/{roleId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PatchDelegatedAdminRoleRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.PatchDelegatedAdminRole(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("roleId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/org/delegated-roles/{roleId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.DeleteDelegatedAdminRole(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("roleId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	// --- Doc 09: Jira / QwenWork Standard Permission Schemes & Project Bindings ---
	mux.HandleFunc("GET /api/v1/org/permission-schemes", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.permSvc.ListPermissionSchemes(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/org/permission-schemes", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreatePermissionSchemeRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.CreatePermissionScheme(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/org/permission-schemes/{schemeId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PatchPermissionSchemeRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.PatchPermissionScheme(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("schemeId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/org/permission-schemes/{schemeId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.DeletePermissionScheme(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("schemeId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("GET /api/v1/projects/{projectId}/permission-binding", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.permSvc.GetProjectPermissionBinding(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("PUT /api/v1/projects/{projectId}/permission-binding", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PutProjectPermissionBindingRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.PutProjectPermissionBinding(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	// --- Doc 09: Effective Permissions Audit & Natural-Language Org Delegation ---
	mux.HandleFunc("GET /api/v1/org/effective-permissions", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		targetUserID := strings.TrimSpace(r.URL.Query().Get("user_id"))
		resp, err := s.permSvc.GetEffectivePermissions(r.Context(), cctx.ChannelID, cctx.Principal.UserID, targetUserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/org/nl-compile", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CompileOrgDelegationRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.permSvc.CompileOrgDelegation(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/org/nl-apply", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.ApplyOrgDelegationRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.permSvc.ApplyOrgDelegation(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))
}
