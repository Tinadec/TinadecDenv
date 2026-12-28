package shared

import (
	"context"
	"net/http"
	"strings"

	"tinadec.dev/denv/server/internal/perm"
)

// enforcePolicy evaluates the unified 9-layer policy engine and writes a structured 403 Problem
// with the full decision trace when access is denied. Returns true if allowed.
func (s *Server) enforcePolicy(w http.ResponseWriter, r *http.Request, cctx ChannelContext, req perm.PolicyRequest) bool {
	req.ChannelID = cctx.ChannelID
	req.ActorUserID = cctx.Principal.UserID
	dec, err := s.permSvc.EvaluatePolicy(r.Context(), req)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return false
	}
	if !dec.Allowed {
		WriteProblem(w, http.StatusForbidden, dec.ReasonCode, dec.Explanation, GetRequestID(r.Context()), map[string]any{
			"decision": dec,
		})
		return false
	}
	return true
}

func (s *Server) canAccessResource(ctx context.Context, channelID, userID, kind, id, action, parentKind, parentID string) bool {
	dec, err := s.permSvc.EvaluatePolicy(ctx, perm.PolicyRequest{
		ChannelID:    channelID,
		ActorUserID:  userID,
		ResourceKind: kind,
		ResourceID:   id,
		Action:       action,
		ParentKind:   parentKind,
		ParentID:     parentID,
	})
	return err == nil && dec.Allowed
}

func registerPolicyRoutes(mux *http.ServeMux, s *Server) {
	if mux == nil || s == nil {
		return
	}

	// --- Explainability & Impact Preview ---
	mux.HandleFunc("POST /api/v1/permissions/explain", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.PolicyRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.ChannelID = cctx.ChannelID
		if strings.TrimSpace(req.ActorUserID) == "" {
			req.ActorUserID = cctx.Principal.UserID
		}
		dec, err := s.permSvc.EvaluatePolicy(r.Context(), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dec)
	}))

	mux.HandleFunc("POST /api/v1/permissions/impact-preview", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			ResourceKind   string `json:"resource_kind"`
			ResourceID     string `json:"resource_id"`
			Action         string `json:"action"`
			ProposedEffect string `json:"proposed_effect"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.Action == "" {
			req.Action = "project.read"
		}
		resp, err := s.permSvc.PreviewPolicyImpact(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req.ResourceKind, req.ResourceID, req.Action, req.ProposedEffect)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// --- Resource Policies (Privacy, Inheritance, Locks, Security Level, Protected Content, Slowmode) ---
	mux.HandleFunc("GET /api/v1/permissions/resources/{kind}/{id}/policy", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.permSvc.GetResourcePolicy(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("kind"), r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("PUT /api/v1/permissions/resources/{kind}/{id}/policy", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.ResourcePolicyDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.ResourceKind = r.PathValue("kind")
		req.ResourceID = r.PathValue("id")
		dto, err := s.permSvc.PutResourcePolicy(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "policy.resource.updated",
			ResourceType: req.ResourceKind,
			ResourceID:   req.ResourceID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"resource_kind": req.ResourceKind,
				"resource_id":   req.ResourceID,
			},
		})
		WriteJSON(w, http.StatusOK, dto)
	}))

	// --- 3-State Overrides (Allow / Deny / Inherit + Notion 5-tier access_level) ---
	mux.HandleFunc("GET /api/v1/permissions/overrides", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		q := r.URL.Query()
		items, err := s.permSvc.ListResourceOverrides(r.Context(), cctx.ChannelID, cctx.Principal.UserID, strings.TrimSpace(q.Get("resource_kind")), strings.TrimSpace(q.Get("resource_id")))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("PUT /api/v1/permissions/overrides", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.ResourceOverrideDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.PutResourceOverride(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/permissions/overrides/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.DeleteResourceOverride(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	// --- P1: IM Categories ---
	mux.HandleFunc("GET /api/v1/permissions/categories", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.permSvc.ListCategories(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/permissions/categories", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.CategoryDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.SaveCategory(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/permissions/categories/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.DeleteCategory(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	// --- P1: Expiring Member Sanctions (Telegram/Discord) ---
	mux.HandleFunc("GET /api/v1/permissions/sanctions", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		q := r.URL.Query()
		items, err := s.permSvc.ListSanctions(r.Context(), cctx.ChannelID, cctx.Principal.UserID, strings.TrimSpace(q.Get("user_id")), q.Get("include_revoked") == "true")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/permissions/sanctions", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if cctx.Member.BaseRole == "admin" && !s.adminHasCapOrUnrestricted(r.Context(), cctx, "ban_users") {
			WriteProblem(w, http.StatusForbidden, "admin_capability_required", "missing granular admin capability: ban_users", GetRequestID(r.Context()), nil)
			return
		}
		var req perm.MemberSanctionDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.CreateSanction(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "member.sanction.created",
			ResourceType: "member",
			ResourceID:   dto.UserID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"target_user_id": dto.UserID,
				"sanction_kind":  dto.Kind,
				"resource_kind":  dto.ScopeKind,
				"resource_id":    dto.ScopeID,
				"reason":         dto.Reason,
			},
		})
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/permissions/sanctions/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.RevokeSanction(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "member.sanction.revoked",
			ResourceType: "member",
			ResourceID:   r.PathValue("id"),
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
		})
		WriteJSON(w, http.StatusOK, res)
	}))

	// --- P1: Granular Per-Admin Capabilities (Telegram) ---
	mux.HandleFunc("GET /api/v1/permissions/admin-caps/{userId}", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.permSvc.GetAdminCapabilities(r.Context(), cctx.ChannelID, r.PathValue("userId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("PUT /api/v1/permissions/admin-caps/{userId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.AdminCapabilitiesDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.UserID = r.PathValue("userId")
		dto, err := s.permSvc.PutAdminCapabilities(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	// --- P0: AI Agent Governance (Visibility, Dual Boundary, Memory Isolation, Budget Circuit Breaker) ---
	mux.HandleFunc("GET /api/v1/permissions/agents/{agentId}/policy", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		dto, err := s.permSvc.GetAgentPolicy(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("agentId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("PUT /api/v1/permissions/agents/{agentId}/policy", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.AgentPolicyDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.AgentID = r.PathValue("agentId")
		dto, err := s.permSvc.PutAgentPolicy(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("POST /api/v1/permissions/agents/{agentId}/check", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.PolicyRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.ChannelID = cctx.ChannelID
		req.ActorUserID = cctx.Principal.UserID
		req.AgentID = r.PathValue("agentId")
		if req.ResourceKind == "" {
			req.ResourceKind = "agent"
			req.ResourceID = req.AgentID
		}
		dec, err := s.permSvc.EvaluatePolicy(r.Context(), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dec)
	}))

	// --- P1: Jira/Linear Workflow Transition Guards & Field-Level Locks ---
	mux.HandleFunc("GET /api/v1/permissions/workflow-guards", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.permSvc.ListWorkflowGuards(r.Context(), cctx.ChannelID, cctx.Principal.UserID, strings.TrimSpace(r.URL.Query().Get("project_id")))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/permissions/workflow-guards", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.WorkflowGuardDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.SaveWorkflowGuard(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/permissions/workflow-guards/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.DeleteWorkflowGuard(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	// --- P1: Notion/Lark External Share Links ---
	mux.HandleFunc("GET /api/v1/permissions/share-links", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		q := r.URL.Query()
		items, err := s.permSvc.ListShareLinks(r.Context(), cctx.ChannelID, cctx.Principal.UserID, strings.TrimSpace(q.Get("resource_kind")), strings.TrimSpace(q.Get("resource_id")))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/permissions/share-links", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			perm.ShareLinkDto
			Password string `json:"password,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, plainToken, err := s.permSvc.CreateShareLink(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req.ShareLinkDto, req.Password)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, map[string]any{"link": dto, "token": plainToken})
	}))

	mux.HandleFunc("DELETE /api/v1/permissions/share-links/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.RevokeShareLink(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("POST /api/v1/share-links/verify", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Token    string `json:"token"`
			Password string `json:"password"`
		}
		if err := decodeJSONBody(r, &req, 1<<16); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.VerifyShareLink(r.Context(), req.Token, req.Password)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	})

	// --- P2: Service Principals & Scoped PATs ---
	mux.HandleFunc("GET /api/v1/permissions/service-principals", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.permSvc.ListServicePrincipals(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/permissions/service-principals", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.ServicePrincipalDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, plain, err := s.permSvc.CreateServicePrincipal(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, map[string]any{"principal": dto, "token": plain})
	}))

	mux.HandleFunc("DELETE /api/v1/permissions/service-principals/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.RevokeServicePrincipal(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("GET /api/v1/permissions/api-tokens", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.permSvc.ListApiTokens(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/permissions/api-tokens", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.ApiTokenDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, plain, err := s.permSvc.CreateApiToken(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, map[string]any{"api_token": dto, "token": plain})
	}))

	mux.HandleFunc("DELETE /api/v1/permissions/api-tokens/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.permSvc.RevokeApiToken(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	// --- P2: Multi-Step Approval Chains & Temporary Delegation ---
	mux.HandleFunc("GET /api/v1/permissions/approval-chains", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.permSvc.ListApprovalChains(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/permissions/approval-chains", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req perm.ApprovalChainDto
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.SaveApprovalChain(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	// --- P2: One-Click Offboarding ---
	mux.HandleFunc("GET /api/v1/org/offboard", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.permSvc.ListOffboardingEvents(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/org/offboard", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			TargetUserID     string `json:"target_user_id"`
			ReassignToUserID string `json:"reassign_to_user_id"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ev, err := s.permSvc.ExecuteOffboarding(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req.TargetUserID, req.ReassignToUserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, ev)
	}))

	// --- P2: Periodic Access Review Campaigns ---
	mux.HandleFunc("GET /api/v1/org/access-reviews", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.permSvc.ListAccessReviews(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/org/access-reviews", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			Title     string `json:"title"`
			ScopeKind string `json:"scope_kind"`
			DueAt     int64  `json:"due_at"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.CreateAccessReview(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req.Title, req.ScopeKind, req.DueAt)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("POST /api/v1/org/access-reviews/{reviewId}/items/{itemId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			Decision string `json:"decision"`
		}
		if err := decodeJSONBody(r, &req, 1<<16); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.permSvc.DecideAccessReviewItem(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("reviewId"), r.PathValue("itemId"), req.Decision)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))
}
