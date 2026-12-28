package shared

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/work"
)

var serverOfficeBridges sync.Map // map[*Server]*officebridge.Service

// OfficeBridge returns the Office Node Bridge service attached to this Server, if initialized.
func (s *Server) OfficeBridge() *officebridge.Service {
	if s == nil {
		return nil
	}
	if v, ok := serverOfficeBridges.Load(s); ok {
		if svc, ok2 := v.(*officebridge.Service); ok2 {
			return svc
		}
	}
	return nil
}

type sqliteDBProvider interface {
	DB() *sql.DB
}

type pgPoolProvider interface {
	Pool() *pgxpool.Pool
}

// initOfficeBridge initializes the shared SQLite- or PostgreSQL-backed Office Node Bridge service,
// attaches it to s, and hooks its background heartbeat sweeper & clean shutdown into s.onStart / s.onClose.
// Fails loudly on unsupported non-SQLite/non-PostgreSQL stores instead of silently splitting state into
// a per-instance local file (Denv P1-7).
func initOfficeBridge(ctx context.Context, s *Server) (*officebridge.Service, error) {
	if s == nil {
		return nil, fmt.Errorf("officebridge: nil server")
	}
	if existing := s.OfficeBridge(); existing != nil {
		return existing, nil
	}

	var bridgeStore *officebridge.Store
	var err error
	switch prov := s.store.(type) {
	case sqliteDBProvider:
		if prov.DB() == nil {
			return nil, fmt.Errorf("%w: SQLite store returned nil DB()", officebridge.ErrUnsupportedStoreDriver)
		}
		bridgeStore, err = officebridge.NewStoreFromDB(ctx, prov.DB())
	case pgPoolProvider:
		if prov.Pool() == nil {
			return nil, fmt.Errorf("%w: PostgreSQL store returned nil Pool()", officebridge.ErrUnsupportedStoreDriver)
		}
		bridgeStore, err = officebridge.NewStoreFromPGPool(ctx, prov.Pool())
	default:
		return nil, fmt.Errorf("%w: store type %T does not expose shared SQLite DB() or PostgreSQL Pool()", officebridge.ErrUnsupportedStoreDriver, s.store)
	}
	if err != nil {
		return nil, err
	}

	svc, err := officebridge.NewService(officebridge.Config{
		Store:          bridgeStore,
		AppStore:       s.store,
		Broadcaster:    s.hub,
		DMBroadcaster:  s.hub,
		PublicBaseURL:  s.issuerURL,
		OriginPatterns: s.OriginPatterns(),
		Clock:          s.clock,
		SessionValidator: func(vCtx context.Context, _ string, sessionID string, sessionVersion int) error {
			if strings.TrimSpace(sessionID) == "" {
				return nil
			}
			type sessionValidator interface {
				ValidateSession(ctx context.Context, sessionID string, sessionVersion int) error
			}
			if sv, ok := any(s.authMW).(sessionValidator); ok {
				return sv.ValidateSession(vCtx, sessionID, sessionVersion)
			}
			if sv, ok := any(s.AuthProvider()).(sessionValidator); ok {
				return sv.ValidateSession(vCtx, sessionID, sessionVersion)
			}
			return nil
		},
		SpaceMemberChecker: func(mCtx context.Context, channelID, _ string, userID string) error {
			if strings.TrimSpace(userID) == "" || strings.TrimSpace(channelID) == "" {
				return officebridge.ErrSpaceAccessDenied
			}
			if _, mErr := s.store.GetChannelMember(mCtx, channelID, userID); mErr != nil {
				return officebridge.ErrSpaceAccessDenied
			}
			return nil
		},
	})
	if err != nil {
		_ = bridgeStore.Close()
		return nil, err
	}

	serverOfficeBridges.Store(s, svc)
	s.onStart = append(s.onStart, func(runCtx context.Context) {
		svc.Start(runCtx)
	})
	s.onClose = append(s.onClose, func() error {
		serverOfficeBridges.Delete(s)
		return svc.Close()
	})
	return svc, nil
}

func registerOfficeBridgeRoutes(mux *http.ServeMux, s *Server) {
	if mux == nil || s == nil {
		return
	}

	// Persistent Office Node WebSocket (strict Origin validation in ServeNodeWS — Denv P2-12)
	mux.HandleFunc("GET /ws/v1/office-bridge", func(w http.ResponseWriter, r *http.Request) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		svc.ServeNodeWS(w, r)
	})

	// Public pairing code redemption called by TinadecOffice Core (rate limited + failure lockout — Denv P1-6)
	mux.HandleFunc("POST /api/v1/office-bridge/pair", func(w http.ResponseWriter, r *http.Request) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req officebridge.PairNodeRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := svc.RedeemPairingCodeWithIP(r.Context(), extractClientIP(r), req, derivePublicBaseURL(r))
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	})

	// Pairing code generation (authed member or admin; strict channel/space ownership — Denv P1-1)
	handleCreatePairingCode := func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			SpaceID    string `json:"space_id,omitempty"`
			Label      string `json:"label,omitempty"`
			TTLSeconds int    `json:"ttl_seconds,omitempty"`
		}
		_ = decodeJSONBody(r, &req, 1<<20)
		spaceID := strings.TrimSpace(req.SpaceID)
		if spaceID == "" {
			spaceID = cctx.ChannelID
		}
		if err := svc.ValidateSpaceBelongsToChannel(r.Context(), cctx.ChannelID, spaceID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		dto, err := svc.GeneratePairingCode(r.Context(), spaceID, cctx.Principal.UserID, req.Label, req.TTLSeconds, derivePublicBaseURL(r))
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, dto)
	}
	mux.HandleFunc("POST /api/v1/office-bridge/pairing-codes", s.authMW.authenticateChannel(handleCreatePairingCode))
	mux.HandleFunc("POST /api/v1/admin/office-bridge/pairing-codes", s.authMW.requireAdmin(handleCreatePairingCode))

	// List bound Office nodes (member view; strictly scoped to cctx.ChannelID — Denv P1-1)
	mux.HandleFunc("GET /api/v1/office-bridge/nodes", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []officebridge.OfficeNodeDto{}})
			return
		}
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		includeCompanions := r.URL.Query().Get("include_companions") == "true" || r.URL.Query().Get("include_companions") == "1"
		items, err := svc.ListNodesForChannel(r.Context(), cctx.ChannelID, spaceID, includeCompanions)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	// List bound Office nodes with nested companions (admin view; strictly scoped to cctx.ChannelID — Denv P1-1 & P1-4)
	mux.HandleFunc("GET /api/v1/admin/office-bridge/nodes", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []officebridge.OfficeNodeDto{}})
			return
		}
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		items, err := svc.ListNodesForChannel(r.Context(), cctx.ChannelID, spaceID, true)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	// List synced AI companions (strictly scoped to cctx.ChannelID — Denv P1-1)
	mux.HandleFunc("GET /api/v1/office-bridge/companions", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []officebridge.SyncedCompanionDto{}})
			return
		}
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		nodeID := strings.TrimSpace(r.URL.Query().Get("node_id"))
		includeOffline := r.URL.Query().Get("include_offline") != "false" && r.URL.Query().Get("include_offline") != "0"
		includeDisabled := r.URL.Query().Get("include_disabled") == "true" || r.URL.Query().Get("include_disabled") == "1"
		items, err := svc.ListCompanionsForChannel(r.Context(), cctx.ChannelID, spaceID, nodeID, includeOffline, includeDisabled)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	// Remote delegated companion creation on a bound Office node (verifies node belongs to cctx.ChannelID — Denv P1-1/P1-4)
	mux.HandleFunc("POST /api/v1/office-bridge/nodes/{nodeId}/companions", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		nodeID := strings.TrimSpace(r.PathValue("nodeId"))
		if _, err := svc.VerifyNodeBelongsToChannel(r.Context(), cctx.ChannelID, nodeID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		var req officebridge.RemoteCreateCompanionRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		comp, err := svc.CreateCompanionRemote(r.Context(), nodeID, cctx.Principal.UserID, req)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, map[string]any{"companion": comp})
	}))

	// Direct message dispatch to a synced companion (strict channel/space & conversation validation — Denv P1-1 & P1-2)
	mux.HandleFunc("POST /api/v1/office-bridge/dispatch", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req officebridge.DispatchInput
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.ChannelID = cctx.ChannelID
		if strings.TrimSpace(req.SpaceID) == "" {
			req.SpaceID = cctx.ChannelID
		}
		if err := svc.ValidateSpaceBelongsToChannel(r.Context(), cctx.ChannelID, req.SpaceID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		req.SenderUserID = cctx.Principal.UserID
		if strings.TrimSpace(req.SenderName) == "" {
			req.SenderName = cctx.Member.DisplayName
			if req.SenderName == "" {
				req.SenderName = cctx.Member.Handle
			}
		}
		if !req.QueueIfOffline {
			req.QueueIfOffline = true
		}
		res, err := svc.RouteMessageToCompanion(r.Context(), req)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusAccepted, res)
	}))

	// Bidirectional Local Partner Group <-> Denv Channel Bridges
	mux.HandleFunc("GET /api/v1/office-bridge/channel-bridges", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		if spaceID == "" {
			spaceID = cctx.ChannelID
		}
		if err := svc.ValidateSpaceBelongsToChannel(r.Context(), cctx.ChannelID, spaceID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": svc.ListChannelBridges(spaceID)})
	}))

	mux.HandleFunc("GET /api/v1/office-bridge/channel-bridges/{bridgeId}/messages", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		bridgeID := strings.TrimSpace(r.PathValue("bridgeId"))
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		if spaceID == "" {
			spaceID = cctx.ChannelID
		}
		if err := svc.ValidateSpaceBelongsToChannel(r.Context(), cctx.ChannelID, spaceID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": svc.ListChannelBridgeMessages(spaceID, bridgeID)})
	}))

	mux.HandleFunc("POST /api/v1/office-bridge/channel-bridges/{bridgeId}/messages", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		bridgeID := strings.TrimSpace(r.PathValue("bridgeId"))
		var req struct {
			SpaceID string `json:"space_id"`
			TopicID string `json:"topic_id"`
			Body    string `json:"body"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		spaceID := strings.TrimSpace(req.SpaceID)
		if spaceID == "" {
			spaceID = cctx.ChannelID
		}
		if err := svc.ValidateSpaceBelongsToChannel(r.Context(), cctx.ChannelID, spaceID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		authorName := cctx.Member.DisplayName
		if authorName == "" {
			authorName = cctx.Member.Handle
		}
		msg, err := svc.PostChannelBridgeMessageFromDenv(r.Context(), spaceID, bridgeID, authorName, req.Body, req.TopicID)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, map[string]any{"message": msg})
	}))

	// Opt-in Live2D model bundle metadata for synced Office companions
	mux.HandleFunc("GET /api/v1/office-bridge/companions/{companionId}/live2d", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		companionID := strings.TrimSpace(r.PathValue("companionId"))
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		if spaceID == "" {
			spaceID = cctx.ChannelID
		}
		if err := svc.ValidateSpaceBelongsToChannel(r.Context(), cctx.ChannelID, spaceID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		bundle, ok := svc.GetCompanionLive2dBundle(spaceID, companionID)
		if !ok {
			WriteJSON(w, http.StatusOK, map[string]any{"synced": false, "bundle": nil})
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"synced": bundle.SyncModelBundle, "bundle": bundle})
	}))

	// Recruitment Approve/Reject/Undo decision proxy to Office node (strict channel/node/event/companion check — Denv P1-3)
	mux.HandleFunc("POST /api/v1/office-bridge/recruitment-events/{eventId}/decision", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req officebridge.RecruitmentDecisionRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.ChannelID = cctx.ChannelID
		req.EventID = strings.TrimSpace(r.PathValue("eventId"))
		req.ActorUserID = cctx.Principal.UserID
		ev, err := svc.SendRecruitmentDecision(r.Context(), req)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "event": ev})
	}))

	// Admin pause/resume node (strict channel ownership check — Denv P1-4)
	handlePauseNode := func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		nodeID := strings.TrimSpace(r.PathValue("nodeId"))
		if _, err := svc.VerifyNodeBelongsToChannel(r.Context(), cctx.ChannelID, nodeID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		var req struct {
			Paused bool `json:"paused"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		node, err := svc.SetNodePaused(r.Context(), nodeID, req.Paused)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"node": node})
	}
	mux.HandleFunc("POST /api/v1/admin/office-bridge/nodes/{nodeId}/pause", s.authMW.requireAdmin(handlePauseNode))
	mux.HandleFunc("POST /api/v1/office-bridge/nodes/{nodeId}/pause", s.authMW.requireAdmin(handlePauseNode))

	// Admin revoke node credentials (immediate WS disconnect + blocks reconnect — #385 Track C #2)
	handleRevokeNode := func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		nodeID := strings.TrimSpace(r.PathValue("nodeId"))
		if _, err := svc.VerifyNodeBelongsToChannel(r.Context(), cctx.ChannelID, nodeID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		node, err := svc.RevokeNode(r.Context(), nodeID)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"node": node})
	}
	mux.HandleFunc("POST /api/v1/admin/office-bridge/nodes/{nodeId}/revoke", s.authMW.requireAdmin(handleRevokeNode))
	mux.HandleFunc("POST /api/v1/office-bridge/nodes/{nodeId}/revoke", s.authMW.requireAdmin(handleRevokeNode))

	// Admin unbind node (strict channel ownership check — Denv P1-4)
	handleUnbindNode := func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		nodeID := strings.TrimSpace(r.PathValue("nodeId"))
		if _, err := svc.VerifyNodeBelongsToChannel(r.Context(), cctx.ChannelID, nodeID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		if err := svc.UnbindNode(r.Context(), nodeID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "node_id": nodeID})
	}
	mux.HandleFunc("DELETE /api/v1/admin/office-bridge/nodes/{nodeId}", s.authMW.requireAdmin(handleUnbindNode))
	mux.HandleFunc("DELETE /api/v1/office-bridge/nodes/{nodeId}", s.authMW.requireAdmin(handleUnbindNode))

	// Admin pause/resume synced companion (strict channel + node ownership check — Denv P1-4)
	handlePauseCompanion := func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		nodeID := strings.TrimSpace(r.PathValue("nodeId"))
		if _, err := svc.VerifyNodeBelongsToChannel(r.Context(), cctx.ChannelID, nodeID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		compID := strings.TrimSpace(r.PathValue("companionId"))
		var req struct {
			Paused bool `json:"paused"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		comp, err := svc.SetCompanionPaused(r.Context(), nodeID, compID, req.Paused)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"companion": comp})
	}
	mux.HandleFunc("POST /api/v1/admin/office-bridge/nodes/{nodeId}/companions/{companionId}/pause", s.authMW.requireAdmin(handlePauseCompanion))
	mux.HandleFunc("POST /api/v1/office-bridge/nodes/{nodeId}/companions/{companionId}/pause", s.authMW.requireAdmin(handlePauseCompanion))

	// One-click dispatch cancellation (Phase 2 Pillar 5.1: initiator OR space/channel admin; drops stale deltas)
	handleCancelDispatch := func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		spaceID := strings.TrimSpace(r.PathValue("spaceId"))
		if spaceID == "" {
			spaceID = strings.TrimSpace(r.URL.Query().Get("space_id"))
		}
		if spaceID == "" {
			spaceID = cctx.ChannelID
		}
		dispatchID := strings.TrimSpace(r.PathValue("dispatchId"))
		var req struct {
			Reason string `json:"reason,omitempty"`
		}
		_ = decodeJSONBody(r, &req, 1<<20)
		isAdmin := cctx.Member != nil && (cctx.Member.BaseRole == protocol.BaseRoleOwner || cctx.Member.BaseRole == protocol.BaseRoleAdmin)
		res, err := svc.CancelDispatch(r.Context(), cctx.ChannelID, spaceID, dispatchID, cctx.Principal.UserID, isAdmin, req.Reason)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}
	mux.HandleFunc("POST /api/v1/spaces/{spaceId}/companions/dispatches/{dispatchId}/cancel", s.authMW.authenticateChannel(handleCancelDispatch))
	mux.HandleFunc("POST /api/v1/office-bridge/dispatches/{dispatchId}/cancel", s.authMW.authenticateChannel(handleCancelDispatch))

	// Anti-TOCTOU Inline Diff Approvals (Phase 2 Pillar 5.1)
	mux.HandleFunc("GET /api/v1/spaces/{spaceId}/diff-approvals", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []officebridge.DiffApprovalDto{}})
			return
		}
		spaceID := strings.TrimSpace(r.PathValue("spaceId"))
		status := strings.TrimSpace(r.URL.Query().Get("status"))
		convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		items, err := svc.ListDiffApprovals(r.Context(), cctx.ChannelID, spaceID, status, convID, limit)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("GET /api/v1/spaces/{spaceId}/diff-approvals/{approvalId}", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		spaceID := strings.TrimSpace(r.PathValue("spaceId"))
		approvalID := strings.TrimSpace(r.PathValue("approvalId"))
		item, err := svc.GetDiffApproval(r.Context(), cctx.ChannelID, spaceID, approvalID)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"approval": item})
	}))

	mux.HandleFunc("POST /api/v1/spaces/{spaceId}/diff-approvals/{approvalId}/decision", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req officebridge.DiffDecisionRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		req.ChannelID = cctx.ChannelID
		req.SpaceID = strings.TrimSpace(r.PathValue("spaceId"))
		req.ApprovalID = strings.TrimSpace(r.PathValue("approvalId"))
		req.ActorUserID = cctx.Principal.UserID
		res, err := svc.DecideDiffApproval(r.Context(), req)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, res)
	}))

	// Unified Node Bus v4: Space Catalog, Collapsible Work Threads & Interaction Gates (Doc 02)
	mux.HandleFunc("GET /api/v1/office-bridge/spaces/{spaceId}/catalog", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		isGuest := cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest
		resp, err := svc.GetSpaceCatalog(r.Context(), cctx.ChannelID, r.PathValue("spaceId"), isGuest)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("GET /api/v1/conversations/{convId}/work-threads", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteJSON(w, http.StatusOK, protocol.WorkThreadsListResponse{Items: []protocol.WorkThreadDto{}})
			return
		}
		var archivedFilter *bool
		if raw := strings.TrimSpace(r.URL.Query().Get("archived")); raw != "" {
			v := raw == "true" || raw == "1"
			archivedFilter = &v
		}
		isGuest := cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest
		resp, err := svc.ListWorkThreads(r.Context(), cctx.ChannelID, r.PathValue("convId"), archivedFilter, isGuest)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/conversations/{convId}/work-threads", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req protocol.CreateWorkThreadRequest
		if err := decodeJSONBody(r, &req, 2<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		isGuest := cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest
		resp, err := svc.CreateWorkThreadAndDispatch(r.Context(), cctx.ChannelID, r.PathValue("convId"), cctx.Principal.UserID, isGuest, req)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, resp)
	}))

	mux.HandleFunc("POST /api/v1/conversations/{convId}/work-threads/{threadId}/archive", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		isGuest := cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest
		resp, err := svc.ArchiveWorkThread(r.Context(), cctx.ChannelID, r.PathValue("convId"), r.PathValue("threadId"), cctx.Principal.UserID, isGuest, true)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/conversations/{convId}/work-threads/{threadId}/unarchive", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		isGuest := cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest
		resp, err := svc.ArchiveWorkThread(r.Context(), cctx.ChannelID, r.PathValue("convId"), r.PathValue("threadId"), cctx.Principal.UserID, isGuest, false)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/conversations/{convId}/work-threads/{threadId}/steer", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			Guidance string `json:"guidance"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		isGuest := cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest
		if err := svc.SteerWorkThread(r.Context(), cctx.ChannelID, r.PathValue("convId"), r.PathValue("threadId"), cctx.Principal.UserID, isGuest, req.Guidance); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/v1/conversations/{convId}/work-threads/{threadId}/cancel", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			Reason string `json:"reason,omitempty"`
		}
		_ = decodeJSONBody(r, &req, 1<<20)
		isAdmin := cctx.Member != nil && (cctx.Member.BaseRole == protocol.BaseRoleOwner || cctx.Member.BaseRole == protocol.BaseRoleAdmin)
		isGuest := cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest
		if err := svc.CancelWorkThread(r.Context(), cctx.ChannelID, r.PathValue("convId"), r.PathValue("threadId"), cctx.Principal.UserID, isAdmin, isGuest, req.Reason); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("GET /api/v1/office-bridge/gates", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []protocol.InteractionGateDto{}})
			return
		}
		isGuest := cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		decision := strings.TrimSpace(r.URL.Query().Get("decision"))
		convID := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		items, err := svc.ListInteractionGates(r.Context(), cctx.ChannelID, spaceID, decision, convID, limit, isGuest)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/office-bridge/gates/{gateId}/decide", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req protocol.DecideInteractionGateRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if strings.TrimSpace(req.IdempotencyKey) == "" {
			if hdr := strings.TrimSpace(r.Header.Get("Idempotency-Key")); hdr != "" {
				req.IdempotencyKey = hdr
			}
		}
		isGuest := cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest
		resp, err := svc.DecideInteractionGate(r.Context(), cctx.ChannelID, r.PathValue("gateId"), cctx.Principal.UserID, isGuest, req)
		if err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// Single-use short-lived SSE ticket endpoint for browser EventSource clients (Denv P2-11 + Phase 2 Pillar 5.1)
	mux.HandleFunc("POST /api/v1/office-bridge/events/ticket", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			SpaceID string `json:"space_id,omitempty"`
			Scope   string `json:"scope,omitempty"`
		}
		_ = decodeJSONBody(r, &req, 1<<20)
		spaceID := strings.TrimSpace(req.SpaceID)
		if err := svc.ValidateSpaceMember(r.Context(), cctx.ChannelID, spaceID, cctx.Principal.UserID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		dto := svc.IssueSSETicketWithSession(
			cctx.ChannelID,
			cctx.Principal.UserID,
			spaceID,
			cctx.Principal.SessionID,
			cctx.Principal.SessionVersion,
			req.Scope,
		)
		WriteJSON(w, http.StatusCreated, dto)
	}))

	// Live SSE stream for Denv Web & Admin clients (Denv P1-1, P2-11 & Phase 2 Pillar 5.1):
	// Strictly rejects `?token=<jwt>` in URL query; accepts Authorization: Bearer header OR single-use `?ticket=`.
	// Re-verifies live non-revoked session + live channel/space membership on subscribe and supports Last-Event-ID replay.
	mux.HandleFunc("GET /api/v1/office-bridge/events", func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.URL.Query().Get("token")) != "" {
			writeOfficeBridgeError(w, r, officebridge.ErrTokenQueryForbidden)
			return
		}
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}

		var channelID, userID, sessionID string
		var sessionVersion int
		requestedSpaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		if ticket := strings.TrimSpace(r.URL.Query().Get("ticket")); ticket != "" {
			info, err := svc.ConsumeSSETicketRecord(ticket)
			if err != nil {
				writeOfficeBridgeError(w, r, err)
				return
			}
			channelID = info.ChannelID
			userID = info.UserID
			sessionID = info.SessionID
			sessionVersion = info.SessionVersion
			if info.SpaceID != "" {
				if requestedSpaceID != "" && requestedSpaceID != info.SpaceID {
					writeOfficeBridgeError(w, r, officebridge.ErrSpaceAccessDenied)
					return
				}
				requestedSpaceID = info.SpaceID
			}
		} else {
			cctx, err := s.authMW.resolveChannelAuth(r, true)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			channelID = cctx.ChannelID
			userID = cctx.Principal.UserID
			sessionID = cctx.Principal.SessionID
			sessionVersion = cctx.Principal.SessionVersion
		}

		// Re-verify live non-revoked session AND live channel/space membership at subscribe time.
		if err := svc.ValidateActiveSession(r.Context(), userID, sessionID, sessionVersion); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}
		if err := svc.ValidateSpaceMember(r.Context(), channelID, requestedSpaceID, userID); err != nil {
			writeOfficeBridgeError(w, r, err)
			return
		}

		var allowedSpaces []string
		if requestedSpaceID != "" {
			allowedSpaces = []string{requestedSpaceID}
		} else {
			var err error
			allowedSpaces, err = svc.ResolveChannelSpaceIDs(r.Context(), channelID)
			if err != nil {
				writeOfficeBridgeError(w, r, err)
				return
			}
		}

		lastEventID := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
		if lastEventID == "" {
			lastEventID = strings.TrimSpace(r.URL.Query().Get("last_event_id"))
		}

		flusher, ok := w.(http.Flusher)
		if !ok {
			WriteProblem(w, http.StatusInternalServerError, "streaming_unsupported", "Streaming unsupported", GetRequestID(r.Context()), nil)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		ch, cancel := svc.SubscribeEventsForSpacesWithOptions(officebridge.SSESubscribeOptions{
			SpaceIDs:    allowedSpaces,
			UserID:      userID,
			SessionID:   sessionID,
			LastEventID: lastEventID,
		})
		defer cancel()

		_, _ = fmt.Fprintf(w, ": connected\n\n")
		flusher.Flush()

		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				if err := svc.ValidateActiveSession(r.Context(), userID, sessionID, sessionVersion); err != nil {
					return
				}
				_, _ = fmt.Fprintf(w, ": heartbeat\n\n")
				flusher.Flush()
			case ev, open := <-ch:
				if !open {
					return
				}
				raw, mErr := officebridge.MarshalSSEEventData(ev)
				if mErr != nil {
					continue
				}
				if ev.EventID != "" {
					_, _ = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", ev.EventID, ev.Event, raw)
				} else {
					_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Event, raw)
				}
				flusher.Flush()
			}
		}
	})
}

func writeOfficeBridgeError(w http.ResponseWriter, r *http.Request, err error) {
	if be, ok := officebridge.AsBridgeError(err); ok {
		if be.HTTPStatus == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "60")
		}
		WriteProblem(w, be.HTTPStatus, be.Code, be.Message, GetRequestID(r.Context()), nil)
		return
	}
	WriteProblemDetails(w, r, err)
}

func extractClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		if len(parts) > 0 && strings.TrimSpace(parts[0]) != "" {
			return strings.TrimSpace(parts[0])
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	return r.RemoteAddr
}

func derivePublicBaseURL(r *http.Request) string {
	if r == nil {
		return ""
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		return ""
	}
	return scheme + "://" + host
}

// officeRuntimeAdapter bridges officebridge.Service to work.RuntimeNodeSource for the unified Runtime Panel.
type officeRuntimeAdapter struct {
	ob *officebridge.Service
}

func (a officeRuntimeAdapter) ListRuntimeNodes(ctx context.Context, channelID, spaceID string) ([]work.RuntimeNodeSummary, error) {
	if a.ob == nil {
		return nil, nil
	}
	nodes, err := a.ob.ListNodesForChannel(ctx, channelID, spaceID, false)
	if err != nil {
		return nil, err
	}
	out := make([]work.RuntimeNodeSummary, 0, len(nodes))
	for _, n := range nodes {
		ring := n.Ring
		if ring == "" {
			ring = string(protocol.NodeRingOffice)
		}
		out = append(out, work.RuntimeNodeSummary{
			NodeID:               n.NodeID,
			NodeName:             n.NodeName,
			SpaceID:              n.SpaceID,
			Ring:                 ring,
			Online:               n.Online,
			Paused:               n.Paused,
			ProviderProxyEnabled: n.ProviderProxyEnabled,
			LastSeenAt:           n.LastSeenAt,
		})
	}
	return out, nil
}

func (a officeRuntimeAdapter) ListRuntimeActiveThreads(ctx context.Context, channelID, spaceID string) ([]work.RuntimeThreadSummary, error) {
	if a.ob == nil {
		return nil, nil
	}
	threads, err := a.ob.ListActiveWorkThreadsForChannel(ctx, channelID, spaceID)
	if err != nil {
		return nil, err
	}
	out := make([]work.RuntimeThreadSummary, 0, len(threads))
	for _, t := range threads {
		var execKind, modeSlug, extAgent string
		if t.ExecutorKind != nil {
			execKind = string(*t.ExecutorKind)
		}
		if t.ModeSlug != nil {
			modeSlug = *t.ModeSlug
		}
		if t.ExternalAgentID != nil {
			extAgent = *t.ExternalAgentID
		}
		out = append(out, work.RuntimeThreadSummary{
			ThreadID:             t.ThreadID,
			SpaceID:              t.SpaceID,
			ParentConversationID: t.ParentConversationID,
			Title:                t.Title,
			NodeID:               t.NodeID,
			ProjectID:            t.ProjectID,
			ExecutorKind:         execKind,
			ModeSlug:             modeSlug,
			ExternalAgentID:      extAgent,
			Status:               string(t.Status),
			UpdatedAt:            t.UpdatedAt,
		})
	}
	return out, nil
}

// officeNodeDispatcherAdapter bridges work.NodeSessionDispatcher to officebridge.Service
// so DispatchQueue, Wakeups, Acceptance re-runs, Squad dispatches, and Repo Wiki scans
// push real session.dispatch frames onto the Unified Node Bus (Doc 08).
type officeNodeDispatcherAdapter struct {
	ob *officebridge.Service
}

func (a officeNodeDispatcherAdapter) IsWorkSessionActive(ctx context.Context, threadID, id string) (bool, error) {
	return a.ob.IsWorkSessionActive(ctx, threadID, id)
}

func (a officeNodeDispatcherAdapter) DispatchWorkSession(ctx context.Context, req work.NodeDispatchRequest) (work.NodeDispatchResult, error) {
	if a.ob == nil {
		return work.NodeDispatchResult{}, fmt.Errorf("officebridge unavailable")
	}
	createReq := protocol.CreateWorkThreadRequest{
		NodeID: req.NodeID, ProjectID: req.ProjectID, Text: req.PromptMD,
	}
	if req.ExecutorKind != "" {
		createReq.ExecutorKind = &req.ExecutorKind
	}
	if strings.TrimSpace(req.Title) != "" {
		t := strings.TrimSpace(req.Title)
		createReq.Title = &t
	}
	if strings.TrimSpace(req.ModeSlug) != "" {
		m := strings.TrimSpace(req.ModeSlug)
		createReq.ModeSlug = &m
	}
	if strings.TrimSpace(req.ExternalAgentID) != "" {
		e := strings.TrimSpace(req.ExternalAgentID)
		createReq.ExternalAgentID = &e
	}
	if strings.TrimSpace(req.ActorCompanionID) != "" {
		c := strings.TrimSpace(req.ActorCompanionID)
		createReq.ActorCompanionID = &c
	}
	res, err := a.ob.DispatchWorkThreadSession(ctx, req.ChannelID, req.ConversationID, req.ActorUserID, req.ThreadID, createReq, req.BeforeSend)
	if err != nil {
		return work.NodeDispatchResult{}, err
	}
	return work.NodeDispatchResult{
		ThreadID:   res.Thread.ThreadID,
		DispatchID: res.DispatchID,
		NodeID:     res.Thread.NodeID,
	}, nil
}
