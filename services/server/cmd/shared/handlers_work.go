package shared

import (
	"net/http"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/work"
)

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
		dto, err := s.workSvc.GetWorkItem(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("id"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("GET /api/v1/work/items/{id}/comments", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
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
