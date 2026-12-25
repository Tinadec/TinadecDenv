package shared

import (
	"net/http"
	"slices"
	"strings"

	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/work"
)

func workProjectID(item *protocol.WorkItemDto) string {
	if item.ProjectID != nil {
		return *item.ProjectID
	}
	return ""
}

// Reading a comment or mutating a task must never bypass its visibility policy.
func (s *Server) workItemForAction(w http.ResponseWriter, r *http.Request, cctx ChannelContext, action string) (protocol.WorkItemDto, bool) {
	item, err := s.workSvc.GetWorkItem(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
	if err != nil {
		WriteProblemDetails(w, r, err)
		return protocol.WorkItemDto{}, false
	}
	req := perm.PolicyRequest{
		ResourceKind: "work_item", ResourceID: item.ID, Action: "issue.read",
		ParentKind: "project", ParentID: workProjectID(&item),
	}
	if !s.enforcePolicy(w, r, cctx, req) {
		return protocol.WorkItemDto{}, false
	}
	if action != req.Action {
		req.Action = action
		if !s.enforcePolicy(w, r, cctx, req) {
			return protocol.WorkItemDto{}, false
		}
	}
	return item, true
}

func registerWorkRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("GET /api/v1/work/views/query", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		q := r.URL.Query()
		var params work.QueryViewsParams
		if raw := strings.TrimSpace(q.Get("status")); raw != "" {
			st := protocol.WorkItemStatus(raw)
			params.Status = &st
		}
		if raw := strings.TrimSpace(q.Get("assignee_id")); raw != "" {
			params.AssigneeID = &raw
		}
		if raw := strings.TrimSpace(q.Get("milestone_id")); raw != "" {
			params.MilestoneID = &raw
		}
		if raw := strings.TrimSpace(q.Get("project_id")); raw != "" {
			params.ProjectID = &raw
		}
		if raw := strings.TrimSpace(q.Get("label")); raw != "" {
			params.Label = &raw
		}
		fromTS, err := parseOptionalInt64Query(r, "from_ts")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		toTS, err := parseOptionalInt64Query(r, "to_ts")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		params.FromTS = fromTS
		params.ToTS = toTS

		resp, err := s.workSvc.QueryViews(r.Context(), cctx.ChannelID, cctx.Principal.UserID, params)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var visible map[string]bool
		if len(resp.Dependencies) > 0 || len(resp.SCMLinks) > 0 {
			visible = make(map[string]bool, len(resp.Items))
		}
		resp.Items = slices.DeleteFunc(resp.Items, func(it protocol.WorkItemDto) bool {
			allowed := s.canAccessResource(r.Context(), cctx.ChannelID, cctx.Principal.UserID, "work_item", it.ID, "issue.read", "project", workProjectID(&it))
			if allowed && visible != nil {
				visible[it.ID] = true
			}
			return !allowed
		})
		resp.Dependencies = slices.DeleteFunc(resp.Dependencies, func(d protocol.WorkItemDependencyDto) bool {
			return !visible[d.PredecessorID] || !visible[d.SuccessorID]
		})
		resp.SCMLinks = slices.DeleteFunc(resp.SCMLinks, func(link protocol.ScmWorkLinkDto) bool {
			return !visible[link.WorkItemID]
		})
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/work/items", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		raw, err := readRawBody(r, 2<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req, err := work.DecodeCreateWorkItemRequest(raw)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.CreateWorkItem(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("GET /api/v1/work/items/{id}", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if item, ok := s.workItemForAction(w, r, cctx, "issue.read"); ok {
			WriteJSON(w, http.StatusOK, item)
		}
	}))

	mux.HandleFunc("GET /api/v1/work/items/{id}/comments", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if _, ok := s.workItemForAction(w, r, cctx, "issue.read"); !ok {
			return
		}
		items, err := s.workSvc.ListWorkItemComments(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/work/items/{id}/comments", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req struct {
			ClientMsgID string `json:"client_msg_id"`
			Body        string `json:"body"`
		}
		if err := decodeJSONBody(r, &req, 128<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if _, ok := s.workItemForAction(w, r, cctx, "issue.comment"); !ok {
			return
		}
		item, err := s.workSvc.AddWorkItemComment(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), req.ClientMsgID, req.Body)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, item)
	}))

	mux.HandleFunc("PATCH /api/v1/work/items/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		raw, err := readRawBody(r, 2<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req, err := work.DecodePatchWorkItemRequest(raw)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		existing, ok := s.workItemForAction(w, r, cctx, "issue.write")
		if !ok {
			return
		}
		projID := workProjectID(&existing)
		if req.Status != nil && *req.Status != existing.Status {
			presentFields := []string{}
			if req.Title != nil || existing.Title != "" {
				presentFields = append(presentFields, "title")
			}
			assignee := existing.AssigneeID
			if req.AssigneeID != nil {
				assignee = req.AssigneeID
			}
			if assignee != nil && strings.TrimSpace(*assignee) != "" {
				presentFields = append(presentFields, "assignee_id")
			}
			if req.Priority != nil || existing.Priority != "" {
				presentFields = append(presentFields, "priority")
			}
			if req.DueAt != nil || existing.DueAt != nil {
				presentFields = append(presentFields, "due_at")
			}
			dec := s.permSvc.CheckWorkflowTransition(r.Context(), cctx.ChannelID, cctx.Principal.UserID, projID, string(existing.Status), string(*req.Status), presentFields)
			if !dec.Allowed {
				WriteProblem(w, http.StatusForbidden, dec.ReasonCode, dec.Explanation, GetRequestID(r.Context()), map[string]any{"decision": dec})
				return
			}
			if dec.RequiresApproval {
				WriteProblem(w, http.StatusForbidden, "workflow_approval_required", "This transition requires approval.", GetRequestID(r.Context()), map[string]any{"decision": dec})
				return
			}
		}
		for _, field := range []struct {
			name   string
			edited bool
		}{
			{"priority", req.Priority != nil},
			{"assignee_id", req.AssigneeID != nil || req.AssigneeKind != nil},
			{"due_at", req.DueAt != nil},
		} {
			if !field.edited {
				continue
			}
			if dec := s.permSvc.CheckFieldEditAllowed(r.Context(), cctx.ChannelID, cctx.Principal.UserID, projID, field.name); !dec.Allowed {
				WriteProblem(w, http.StatusForbidden, dec.ReasonCode, dec.Explanation, GetRequestID(r.Context()), map[string]any{"decision": dec})
				return
			}
		}
		dto, err := s.workSvc.PatchWorkItem(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("POST /api/v1/work/dependencies", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateWorkDependencyRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.CreateDependency(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/work/dependencies/{id}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		res, err := s.workSvc.DeleteDependency(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("GET /api/v1/work/milestones", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		resp, err := s.workSvc.ListMilestones(r.Context(), cctx.ChannelID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/work/milestones", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var req protocol.CreateWorkMilestoneRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.workSvc.CreateMilestone(r.Context(), cctx.ChannelID, cctx.Principal.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("POST /api/v1/exec/approvals/{id}/decision", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		var payload protocol.ExecApprovalDecidedPayload
		if err := decodeJSONBody(r, &payload, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		payload.ApprovalID = r.PathValue("id")
		if strings.TrimSpace(payload.IdempotencyKey) == "" {
			if hdrKey := strings.TrimSpace(r.Header.Get("Idempotency-Key")); hdrKey != "" {
				payload.IdempotencyKey = hdrKey
			} else {
				payload.IdempotencyKey = protocol.NewID("idem_")
			}
		}
		out, _, err := s.workSvc.DecideApproval(r.Context(), cctx.ChannelID, cctx.Principal.UserID, payload)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, out)
	}))
}
