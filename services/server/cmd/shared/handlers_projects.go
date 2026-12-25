package shared

import (
	"io"
	"net/http"
	"strings"

	"tinadec.dev/denv/server/internal/perm"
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
		if len(resp.Items) > 0 {
			visible := make([]protocol.ProjectDto, 0, len(resp.Items))
			for _, pr := range resp.Items {
				if s.canAccessResource(r.Context(), cctx.ChannelID, cctx.Principal.UserID, "project", pr.ID, "project.read", "", "") {
					visible = append(visible, pr)
				}
			}
			resp.Items = visible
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

	// --- Doc 07: Acceptance Review Loop, Issue Wakeups, Context Pack, Knowledge Cards, Assets, Squads & Trackers ---
	mux.HandleFunc("POST /api/v1/work/items/{id}/acceptance", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.WorkItemAcceptanceRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.workSvc.SubmitWorkItemAcceptance(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("GET /api/v1/work/items/{id}/wakeups", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.workSvc.ListWorkItemWakeups(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/work/items/{id}/wakeups", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateWorkItemWakeupRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.CreateWorkItemWakeup(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/work/items/{id}/wakeups/{wakeupId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		wakeupID := r.PathValue("wakeupId")
		if _, err := s.workSvc.CancelWorkItemWakeup(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), wakeupID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, protocol.DeleteResult{Deleted: true, ID: wakeupID})
	}))

	mux.HandleFunc("GET /api/v1/work/items/{id}/context-pack", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.workSvc.BuildDispatchContextPack(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("GET /api/v1/projects/{projectId}/knowledge-cards", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pid := r.PathValue("projectId")
		if !s.enforcePolicy(w, r, cctx, perm.PolicyRequest{ResourceKind: "knowledge_card", ResourceID: pid, Action: "doc.read", ParentKind: "project", ParentID: pid}) {
			return
		}
		resp, err := s.workSvc.ListProjectKnowledgeCards(r.Context(), cctx.ChannelID, cctx.Principal.UserID, pid)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/knowledge-cards", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pid := r.PathValue("projectId")
		if !s.enforcePolicy(w, r, cctx, perm.PolicyRequest{ResourceKind: "knowledge_card", ResourceID: pid, Action: "doc.write", ParentKind: "project", ParentID: pid}) {
			return
		}
		var req protocol.CreateProjectKnowledgeCardRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.CreateProjectKnowledgeCard(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/projects/{projectId}/knowledge-cards/{cardId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pid, cid := r.PathValue("projectId"), r.PathValue("cardId")
		if !s.enforcePolicy(w, r, cctx, perm.PolicyRequest{ResourceKind: "knowledge_card", ResourceID: cid, Action: "doc.write", ParentKind: "project", ParentID: pid}) {
			return
		}
		var req protocol.PatchProjectKnowledgeCardRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.PatchProjectKnowledgeCard(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), r.PathValue("cardId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/projects/{projectId}/knowledge-cards/{cardId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pid, cardID := r.PathValue("projectId"), r.PathValue("cardId")
		if !s.enforcePolicy(w, r, cctx, perm.PolicyRequest{ResourceKind: "knowledge_card", ResourceID: cardID, Action: "doc.delete", ParentKind: "project", ParentID: pid}) {
			return
		}
		if err := s.workSvc.DeleteProjectKnowledgeCard(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), cardID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, protocol.DeleteResult{Deleted: true, ID: cardID})
	}))

	mux.HandleFunc("GET /api/v1/projects/{projectId}/assets", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pid := r.PathValue("projectId")
		if !s.enforcePolicy(w, r, cctx, perm.PolicyRequest{ResourceKind: "asset", ResourceID: pid, Action: "asset.read", ParentKind: "project", ParentID: pid}) {
			return
		}
		resp, err := s.workSvc.ListProjectAssets(r.Context(), cctx.ChannelID, cctx.Principal.UserID, pid)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/assets", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pid := r.PathValue("projectId")
		if !s.enforcePolicy(w, r, cctx, perm.PolicyRequest{ResourceKind: "asset", ResourceID: pid, Action: "asset.write", ParentKind: "project", ParentID: pid}) {
			return
		}
		var req protocol.CreateProjectAssetRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.CreateProjectAsset(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/projects/{projectId}/assets/{assetId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pid, assetID := r.PathValue("projectId"), r.PathValue("assetId")
		if !s.enforcePolicy(w, r, cctx, perm.PolicyRequest{ResourceKind: "asset", ResourceID: assetID, Action: "asset.delete", ParentKind: "project", ParentID: pid}) {
			return
		}
		if err := s.workSvc.DeleteProjectAsset(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), assetID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, protocol.DeleteResult{Deleted: true, ID: assetID})
	}))

	mux.HandleFunc("GET /api/v1/projects/{projectId}/squads", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.workSvc.ListProjectSquads(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/squads", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateProjectSquadRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.CreateProjectSquad(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/projects/{projectId}/squads/{squadId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PatchProjectSquadRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.PatchProjectSquad(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), r.PathValue("squadId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/projects/{projectId}/squads/{squadId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		squadID := r.PathValue("squadId")
		if err := s.workSvc.DeleteProjectSquad(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), squadID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, protocol.DeleteResult{Deleted: true, ID: squadID})
	}))

	mux.HandleFunc("GET /api/v1/projects/{projectId}/assistant-digest", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.workSvc.GetProjectAssistantDigest(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("GET /api/v1/work/issue-trackers", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.workSvc.ListIssueTrackerConnectors(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// --- Doc 08: Companion Policies, 3-Tier Agent Self-Config, Live Squad Dispatch, Repo Wiki & Tracker Sync ---
	mux.HandleFunc("GET /api/v1/companions/policies", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		projectID := strings.TrimSpace(r.URL.Query().Get("project_id"))
		resp, err := s.workSvc.ListCompanionPolicies(r.Context(), cctx.ChannelID, cctx.Principal.UserID, projectID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("PUT /api/v1/companions/{companionId}/policy", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.UpsertCompanionPolicyRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.UpsertCompanionPolicy(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("companionId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/companions/{companionId}/policy", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		compID := r.PathValue("companionId")
		if err := s.workSvc.DeleteCompanionPolicy(r.Context(), cctx.ChannelID, cctx.Principal.UserID, compID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, protocol.DeleteResult{Deleted: true, ID: compID})
	}))

	mux.HandleFunc("POST /api/v1/config/agent-compile", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CompileAgentConfigRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.workSvc.CompileAgentConfig(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/config/agent-apply", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.ApplyAgentConfigRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.workSvc.ApplyAgentConfig(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/squads/{squadId}/dispatch", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.TriggerSquadDispatchRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.workSvc.TriggerProjectSquadDispatch(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), r.PathValue("squadId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, resp)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/repo-wiki/bootstrap", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.BootstrapRepoWikiRequest
		_ = decodeJSONBody(r, &req, 1<<20)
		resp, err := s.workSvc.BootstrapProjectRepoWiki(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, resp)
	}))

	mux.HandleFunc("GET /api/v1/projects/{projectId}/assistant-config", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.workSvc.GetProjectAssistantConfig(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("PATCH /api/v1/projects/{projectId}/assistant-config", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.PatchProjectAssistantConfigRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.PatchProjectAssistantConfig(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("POST /api/v1/projects/{projectId}/assistant-digest/post", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.workSvc.PostProjectAssistantDigest(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("projectId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/webhooks/issue-trackers/{provider}/{projectId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		hdrs := make(map[string]string, len(r.Header))
		for k, vals := range r.Header {
			if len(vals) > 0 {
				hdrs[k] = vals[0]
			}
		}
		resp, err := s.workSvc.HandleIssueTrackerWebhook(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("provider"), r.PathValue("projectId"), hdrs, rawBody)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))
}
