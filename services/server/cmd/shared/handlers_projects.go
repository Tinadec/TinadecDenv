package shared

import (
	"net/http"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/work"
)

func registerProjectRoutes(mux *http.ServeMux, s *Server) {
	if mux == nil || s == nil {
		return
	}

	// First-class Projects CRUD (Doc 06 / contracts routes.ts)
	mux.HandleFunc("GET /api/v1/projects", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		includeArchived := r.URL.Query().Get("include_archived") == "true" || r.URL.Query().Get("include_archived") == "1"
		resp, err := s.workSvc.ListProjects(r.Context(), cctx.ChannelID, cctx.Principal.UserID, spaceID, includeArchived)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/projects", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateProjectRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.CreateProject(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("GET /api/v1/projects/{projectId}", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.workSvc.GetProject(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/projects/{projectId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PatchProjectRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.PatchProject(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/projects/{projectId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.workSvc.DeleteProject(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	// Project SCM Bindings CRUD (GitHub, CNB cnb.cool, Gitee, GitLab)
	mux.HandleFunc("GET /api/v1/projects/{projectId}/scm-bindings", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.workSvc.ListProjectScmBindings(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/scm-bindings", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateProjectScmBindingRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.workSvc.CreateProjectScmBinding(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, resp)
	}))

	mux.HandleFunc("PATCH /api/v1/projects/{projectId}/scm-bindings/{bindingId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PatchProjectScmBindingRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.PatchProjectScmBinding(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), r.PathValue("bindingId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/projects/{projectId}/scm-bindings/{bindingId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.workSvc.DeleteProjectScmBinding(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), r.PathValue("bindingId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	// Project Autopilot Rules CRUD
	mux.HandleFunc("GET /api/v1/projects/{projectId}/autopilot-rules", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.workSvc.ListProjectAutopilotRules(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/autopilot-rules", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateProjectAutopilotRuleRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.CreateProjectAutopilotRule(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/projects/{projectId}/autopilot-rules/{ruleId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PatchProjectAutopilotRuleRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.PatchProjectAutopilotRule(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), r.PathValue("ruleId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/projects/{projectId}/autopilot-rules/{ruleId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.workSvc.DeleteProjectAutopilotRule(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), r.PathValue("ruleId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	// Project Dispatch Queue & Unified Runtime Panel (Doc 06)
	mux.HandleFunc("GET /api/v1/projects/{projectId}/dispatches", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var stFilter *protocol.DispatchLifecycleStatus
		if raw := strings.TrimSpace(r.URL.Query().Get("status")); raw != "" {
			st := protocol.DispatchLifecycleStatus(raw)
			stFilter = &st
		}
		items, err := s.workSvc.ListDispatches(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), stFilter)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/dispatches", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req work.EnqueueDispatchRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.ProjectID = r.PathValue("projectId")
		rec, err := s.workSvc.EnqueueDispatch(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, rec)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/dispatches/{dispatchId}/retry", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		rec, err := s.workSvc.RetryDispatch(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("dispatchId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, rec)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/dispatches/{dispatchId}/transition", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot mutate dispatches", GetRequestID(r.Context()), nil)
			return
		}
		var req work.TransitionDispatchRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		rec, err := s.workSvc.TransitionDispatch(r.Context(), cctx.ChannelID, r.PathValue("dispatchId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, rec)
	}))

	mux.HandleFunc("GET /api/v1/runtime/panel", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		snap, err := s.workSvc.GetRuntimePanel(r.Context(), cctx.ChannelID, cctx.Principal.UserID, spaceID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, snap)
	}))
}
