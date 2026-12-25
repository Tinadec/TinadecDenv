package shared

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/canvas"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

var serverCanvases sync.Map // map[*Server]*canvas.Coordinator

// Canvas returns the multiplayer Spatial Canvas Coordinator attached to this Server, if initialized.
func (s *Server) Canvas() *canvas.Coordinator {
	if s == nil {
		return nil
	}
	if v, ok := serverCanvases.Load(s); ok {
		if coord, ok2 := v.(*canvas.Coordinator); ok2 {
			return coord
		}
	}
	return nil
}

func initCanvas(ctx context.Context, s *Server) (*canvas.Coordinator, error) {
	if s == nil {
		return nil, fmt.Errorf("canvas: nil server")
	}
	if existing := s.Canvas(); existing != nil {
		return existing, nil
	}

	var cStore *canvas.Store
	var err error
	switch prov := s.store.(type) {
	case sqliteDBProvider:
		if prov.DB() != nil {
			cStore, err = canvas.NewStoreFromDB(ctx, prov.DB())
		}
	case pgPoolProvider:
		if prov.Pool() != nil {
			cStore, err = canvas.NewStoreFromPGPool(ctx, prov.Pool())
		}
	}
	if err != nil {
		return nil, err
	}
	if cStore == nil {
		return nil, nil
	}

	nowFn := func() time.Time { return time.UnixMilli(s.clock()) }
	coord := canvas.NewCoordinator(cStore, canvas.NewPresenceHub(nowFn), nowFn)
	serverCanvases.Store(s, coord)
	s.onClose = append(s.onClose, func() error {
		serverCanvases.Delete(s)
		return cStore.Close()
	})
	return coord, nil
}

func registerCanvasRoutes(mux *http.ServeMux, s *Server) {
	if mux == nil || s == nil {
		return
	}

	// List boards in a space/project
	mux.HandleFunc("GET /api/v1/canvas/boards", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		coord := s.Canvas()
		if coord == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []canvas.BoardRecord{}})
			return
		}
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests have zero visibility into canvas boards", GetRequestID(r.Context()), nil)
			return
		}
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		if spaceID == "" {
			spaceID = cctx.ChannelID
		}
		projectID := strings.TrimSpace(r.URL.Query().Get("project_id"))
		includeArchived := r.URL.Query().Get("include_archived") == "true" || r.URL.Query().Get("include_archived") == "1"
		items, err := coord.ListBoards(r.Context(), spaceID, projectID, includeArchived)
		if err != nil {
			writeCanvasError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	// Create first-class Spatial Canvas board keyed by board_id
	mux.HandleFunc("POST /api/v1/canvas/boards", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		coord := s.Canvas()
		if coord == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "canvas_unavailable", "Canvas coordinator is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot create canvas boards", GetRequestID(r.Context()), nil)
			return
		}
		var req canvas.CreateBoardRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if strings.TrimSpace(req.SpaceID) == "" {
			req.SpaceID = cctx.ChannelID
		}
		if strings.TrimSpace(req.ChannelID) == "" {
			req.ChannelID = cctx.ChannelID
		}
		req.OwnerUserID = cctx.Principal.UserID
		rec, err := coord.CreateBoard(r.Context(), req)
		if err != nil {
			writeCanvasError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, rec)
	}))

	// GET /api/v1/canvas/boards/{boardId} (CanvasBoardGet -> BoardDocument)
	mux.HandleFunc("GET /api/v1/canvas/boards/{boardId}", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		coord := s.Canvas()
		if coord == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "canvas_unavailable", "Canvas coordinator is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests have zero visibility into canvas boards", GetRequestID(r.Context()), nil)
			return
		}
		boardID := strings.TrimSpace(r.PathValue("boardId"))
		includeDeleted := r.URL.Query().Get("include_deleted") == "true" || r.URL.Query().Get("include_deleted") == "1"
		snap, err := coord.GetSnapshot(r.Context(), boardID, includeDeleted)
		if errors.Is(err, canvas.ErrBoardNotFound) && (r.URL.Query().Get("auto_create") == "true" || r.URL.Query().Get("auto_create") == "1") {
			title := strings.TrimSpace(r.URL.Query().Get("title"))
			if title == "" {
				title = "Spatial Board"
			}
			_, createErr := coord.CreateBoard(r.Context(), canvas.CreateBoardRequest{
				BoardID:     boardID,
				SpaceID:     cctx.ChannelID,
				ChannelID:   cctx.ChannelID,
				ProjectID:   strings.TrimSpace(r.URL.Query().Get("project_id")),
				Title:       title,
				OwnerUserID: cctx.Principal.UserID,
			})
			if createErr == nil || errors.Is(createErr, canvas.ErrBoardAlreadyExist) {
				snap, err = coord.GetSnapshot(r.Context(), boardID, includeDeleted)
			}
		}
		if err != nil {
			writeCanvasError(w, r, err)
			return
		}
		if snap.ChannelID != "" && snap.ChannelID != cctx.ChannelID {
			WriteProblem(w, http.StatusForbidden, "forbidden", "board does not belong to this channel", GetRequestID(r.Context()), nil)
			return
		}
		if !s.enforcePolicy(w, r, cctx, perm.PolicyRequest{
			ResourceKind: "canvas_board",
			ResourceID:   snap.BoardID,
			Action:       "board.read",
			ParentKind:   "project",
			ParentID:     snap.ProjectID,
		}) {
			return
		}
		WriteJSON(w, http.StatusOK, snap)
	}))

	// POST /api/v1/canvas/boards/{boardId}/ops (CanvasBoardApplyOps -> CanvasOpsResponse)
	mux.HandleFunc("POST /api/v1/canvas/boards/{boardId}/ops", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		coord := s.Canvas()
		if coord == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "canvas_unavailable", "Canvas coordinator is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot mutate canvas boards", GetRequestID(r.Context()), nil)
			return
		}
		boardID := strings.TrimSpace(r.PathValue("boardId"))
		if !s.enforcePolicy(w, r, cctx, perm.PolicyRequest{
			ResourceKind: "canvas_board",
			ResourceID:   boardID,
			Action:       "board.edit",
		}) {
			return
		}
		var req canvas.OpsRequest
		if err := decodeJSONBody(r, &req, 4<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if strings.TrimSpace(req.ClientID) == "" {
			req.ClientID = cctx.Principal.UserID
		}
		snap, err := coord.GetSnapshot(r.Context(), boardID, false)
		if err != nil {
			writeCanvasError(w, r, err)
			return
		}
		if snap.ChannelID != "" && snap.ChannelID != cctx.ChannelID {
			WriteProblem(w, http.StatusForbidden, "forbidden", "board does not belong to this channel", GetRequestID(r.Context()), nil)
			return
		}
		resp, err := coord.ApplyOps(r.Context(), boardID, req, "")
		if err != nil {
			writeCanvasError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// GET /api/v1/canvas/boards/{boardId}/presence
	mux.HandleFunc("GET /api/v1/canvas/boards/{boardId}/presence", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		coord := s.Canvas()
		if coord == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"board_id": r.PathValue("boardId"), "collaborators": []canvas.Collaborator{}})
			return
		}
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests have zero visibility into canvas presence", GetRequestID(r.Context()), nil)
			return
		}
		boardID := strings.TrimSpace(r.PathValue("boardId"))
		WriteJSON(w, http.StatusOK, map[string]any{
			"board_id":      boardID,
			"collaborators": coord.Presence().GetCollaborators(boardID),
		})
	}))

	// POST /api/v1/canvas/boards/{boardId}/presence (stateless HTTP presence/drag-lock update)
	mux.HandleFunc("POST /api/v1/canvas/boards/{boardId}/presence", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		coord := s.Canvas()
		if coord == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "canvas_unavailable", "Canvas coordinator is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot publish canvas presence", GetRequestID(r.Context()), nil)
			return
		}
		boardID := strings.TrimSpace(r.PathValue("boardId"))
		var patch canvas.PresencePatch
		if err := decodeJSONBody(r, &patch, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		clientID := strings.TrimSpace(patch.ClientID)
		if clientID == "" {
			clientID = cctx.Principal.UserID
		}
		displayName := strings.TrimSpace(patch.DisplayName)
		if displayName == "" && cctx.Member != nil {
			displayName = cctx.Member.DisplayName
			if displayName == "" {
				displayName = cctx.Member.Handle
			}
		}
		if patch.HasDraggingObjectIDs || patch.DraggingObjectIDs != nil {
			coord.Presence().SetHumanDragLocks(boardID, clientID, displayName, patch.DraggingObjectIDs, 15*time.Second)
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"board_id":      boardID,
			"client_id":     clientID,
			"collaborators": coord.Presence().GetCollaborators(boardID),
		})
	}))

	// POST /api/v1/canvas/boards/{boardId}/comments
	mux.HandleFunc("POST /api/v1/canvas/boards/{boardId}/comments", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		coord := s.Canvas()
		if coord == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "canvas_unavailable", "Canvas coordinator is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot comment on canvas boards", GetRequestID(r.Context()), nil)
			return
		}
		var req canvas.CreateCommentRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if strings.TrimSpace(req.AuthorID) == "" {
			req.AuthorID = cctx.Principal.UserID
		}
		if strings.TrimSpace(req.AuthorName) == "" && cctx.Member != nil {
			req.AuthorName = cctx.Member.DisplayName
		}
		pin, err := coord.CreateComment(r.Context(), r.PathValue("boardId"), req)
		if err != nil {
			writeCanvasError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, pin)
	}))

	// POST /api/v1/canvas/boards/{boardId}/proposals/{objectId}/promote
	mux.HandleFunc("POST /api/v1/canvas/boards/{boardId}/proposals/{objectId}/promote", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		coord := s.Canvas()
		if coord == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "canvas_unavailable", "Canvas coordinator is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot promote AI canvas proposals", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			Accept bool `json:"accept"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := coord.PromoteProposal(r.Context(), r.PathValue("boardId"), r.PathValue("objectId"), cctx.Principal.UserID, req.Accept)
		if err != nil {
			writeCanvasError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// GET /ws/v1/canvas/boards/{boardId} (real-time presence + ops WebSocket)
	mux.HandleFunc("GET /ws/v1/canvas/boards/{boardId}", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		coord := s.Canvas()
		if coord == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "canvas_unavailable", "Canvas coordinator is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests cannot join canvas presence", GetRequestID(r.Context()), nil)
			return
		}
		boardID := strings.TrimSpace(r.PathValue("boardId"))
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			OriginPatterns: s.OriginPatterns(),
		})
		if err != nil {
			return
		}
		defer ws.Close(websocket.StatusNormalClosure, "closed")

		displayName := cctx.Principal.UserID
		if cctx.Member != nil && cctx.Member.DisplayName != "" {
			displayName = cctx.Member.DisplayName
		}
		role := strings.TrimSpace(r.URL.Query().Get("role"))
		peer := coord.Presence().RegisterPeer(boardID, cctx.Principal.UserID, displayName, role, "", nil)
		defer coord.Presence().UnregisterPeer(boardID, peer.ConnectionID)

		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		go func() {
			for frame := range peer.Send {
				wCtx, wCancel := context.WithTimeout(ctx, 10*time.Second)
				wErr := ws.Write(wCtx, websocket.MessageText, frame)
				wCancel()
				if wErr != nil {
					cancel()
					return
				}
			}
		}()

		for {
			_, data, rErr := ws.Read(ctx)
			if rErr != nil {
				return
			}
			var msg struct {
				Type     string          `json:"type"`
				Presence json.RawMessage `json:"presence,omitempty"`
				Ops      json.RawMessage `json:"ops,omitempty"`
			}
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "canvas.presence", "presence":
				var patch canvas.PresencePatch
				target := msg.Presence
				if len(target) == 0 {
					target = data
				}
				if json.Unmarshal(target, &patch) == nil {
					coord.Presence().UpdatePresence(boardID, peer.ConnectionID, patch)
				}
			case "canvas.op", "ops":
				var req canvas.OpsRequest
				target := msg.Ops
				if len(target) == 0 {
					target = data
				}
				if json.Unmarshal(target, &req) == nil {
					if req.ClientID == "" {
						req.ClientID = cctx.Principal.UserID
					}
					_, _ = coord.ApplyOps(ctx, boardID, req, peer.ConnectionID)
				}
			}
		}
	}))
}

func writeCanvasError(w http.ResponseWriter, r *http.Request, err error) {
	reqID := GetRequestID(r.Context())
	if ve, ok := canvas.AsValidationError(err); ok {
		WriteProblem(w, http.StatusBadRequest, ve.Code, ve.Message, reqID, nil)
		return
	}
	switch {
	case errors.Is(err, canvas.ErrBoardNotFound), errors.Is(err, canvas.ErrCommentNotFound), errors.Is(err, canvas.ErrObjectNotFound):
		WriteProblem(w, http.StatusNotFound, canvas.CodeBoardNotFound, err.Error(), reqID, nil)
	case errors.Is(err, canvas.ErrBoardAlreadyExist):
		WriteProblem(w, http.StatusConflict, "board_already_exists", err.Error(), reqID, nil)
	case errors.Is(err, canvas.ErrInvalidInput):
		WriteProblem(w, http.StatusBadRequest, canvas.CodeValidationError, err.Error(), reqID, nil)
	default:
		WriteProblemDetails(w, r, err)
	}
}
