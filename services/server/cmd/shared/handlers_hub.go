package shared

import (
	"net/http"
	"strconv"
	"strings"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
)

func registerHubRoutes(mux *http.ServeMux, s *Server) {
	if s.hubSvc == nil {
		return
	}

	mux.HandleFunc("GET /api/v1/friends", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		resp, err := s.hubSvc.ListFriends(r.Context(), p.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/friends/requests", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		var req protocol.FriendRequestCreateRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, dedup, err := s.hubSvc.CreateFriendRequest(r.Context(), p.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		status := http.StatusCreated
		if dedup {
			status = http.StatusOK
		}
		WriteJSON(w, status, dto)
	}))

	mux.HandleFunc("PUT /api/v1/friends/requests/{id}", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		var req protocol.FriendRequestUpdateRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.hubSvc.UpdateFriendRequest(r.Context(), p.UserID, r.PathValue("id"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, dto)
	}))

	mux.HandleFunc("GET /api/v1/dms", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		resp, err := s.hubSvc.ListDMs(r.Context(), p.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/dms", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		var body struct {
			Kind          *protocol.DmKind `json:"kind,omitempty"`
			MemberUserIds []string         `json:"member_user_ids"`
			TargetUserID  string           `json:"target_user_id,omitempty"`
		}
		if err := decodeJSONBody(r, &body, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		members := append([]string(nil), body.MemberUserIds...)
		if strings.TrimSpace(body.TargetUserID) != "" {
			members = append(members, strings.TrimSpace(body.TargetUserID))
		}
		req := protocol.CreateDmRequest{
			Kind:          body.Kind,
			MemberUserIds: members,
		}
		dto, dedup, err := s.hubSvc.CreateDM(r.Context(), p.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		status := http.StatusCreated
		if dedup {
			status = http.StatusOK
		}
		WriteJSON(w, status, dto)
	}))

	mux.HandleFunc("GET /api/v1/dms/{id}/messages", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		afterSeq, err := parseOptionalInt64Query(r, "after_seq")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		beforeSeq, err := parseOptionalInt64Query(r, "before_seq")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		limit := parseIntQuery(r, "limit", 50)
		resp, err := s.hubSvc.ListDMMessages(r.Context(), p.UserID, r.PathValue("id"), afterSeq, beforeSeq, limit)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/dms/{id}/messages", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		var rawBody struct {
			im.SendDMMessageRequest
			BodyText *string `json:"body_text,omitempty"`
		}
		if err := decodeJSONBody(r, &rawBody, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req := rawBody.SendDMMessageRequest
		if req.Body == nil && rawBody.BodyText != nil {
			req.Body = rawBody.BodyText
		}
		dto, dedup, err := s.hubSvc.SendDMMessage(r.Context(), p.UserID, r.PathValue("id"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		status := http.StatusCreated
		if dedup {
			status = http.StatusOK
		}
		WriteJSON(w, status, dto)
	}))

	mux.HandleFunc("POST /api/v1/dms/{id}/read-ack", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		var req struct {
			ReadSeq int64 `json:"read_seq"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		saved, err := s.hubSvc.UpdateDMReadAck(r.Context(), p.UserID, r.PathValue("id"), req.ReadSeq)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"dm_id":    r.PathValue("id"),
			"read_seq": saved,
		})
	}))

	if s.mode != protocol.HostModeOfficialCloud {
		return
	}

	mux.HandleFunc("POST /api/v1/registry/channels", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		var req protocol.RegisterChannelRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.hubSvc.RegisterChannel(r.Context(), p.UserID, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, resp)
	}))

	mux.HandleFunc("POST /api/v1/registry/channels/{id}/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.ChannelHeartbeatRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.hubSvc.Heartbeat(r.Context(), r.PathValue("id"), r.Header.Get("X-Channel-Secret"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("GET /api/v1/registry/channels/{id}/license-file", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		pubHex := strings.TrimSpace(r.URL.Query().Get("instance_pubkey_hex"))
		pol, err := s.hubSvc.IssueLicenseFile(r.Context(), p.UserID, r.PathValue("id"), pubHex)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, pol)
	}))

	mux.HandleFunc("GET /api/v1/directory/public", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		kind := protocol.DirectoryKind(strings.TrimSpace(q.Get("kind")))
		limit := parseIntQuery(r, "limit", 50)
		resp, err := s.hubSvc.SearchPublicDirectory(r.Context(), q.Get("q"), kind, q.Get("cursor"), limit)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	})
}

func parseOptionalInt64Query(r *http.Request, name string) (*int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, NewHTTPError(http.StatusBadRequest, "validation_error", name+" must be an integer", nil, err)
	}
	return &v, nil
}

func parseIntQuery(r *http.Request, name string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}
