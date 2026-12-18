package shared

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/netbridge"
	"tinadec.dev/denv/server/internal/protocol"
)

type netBridgeBundle struct {
	registry *netbridge.Registry
	ladder   *netbridge.ConnectivityLadder
	broker   *netbridge.P2pSignalingBroker
	wizard   *netbridge.SetupWizard
}

var serverNetBridges sync.Map // map[*Server]*netBridgeBundle

// NetBridge returns the ConnectivityLadder, P2pSignalingBroker, and SetupWizard attached to s.
func (s *Server) NetBridge() (*netbridge.ConnectivityLadder, *netbridge.P2pSignalingBroker, *netbridge.SetupWizard) {
	if s == nil {
		return nil, nil, nil
	}
	if v, ok := serverNetBridges.Load(s); ok {
		if b, ok2 := v.(*netBridgeBundle); ok2 && b != nil {
			return b.ladder, b.broker, b.wizard
		}
	}
	return nil, nil, nil
}

func initNetBridge(s *Server) *netBridgeBundle {
	if s == nil {
		return nil
	}
	if v, ok := serverNetBridges.Load(s); ok {
		if b, ok2 := v.(*netBridgeBundle); ok2 {
			return b
		}
	}
	reg := netbridge.DefaultRegistry()
	ladder := netbridge.NewConnectivityLadder(reg)
	nowFn := func() time.Time { return time.UnixMilli(s.clock()) }
	broker := netbridge.NewP2pSignalingBroker(nil, nowFn)
	wizard := netbridge.NewSetupWizard(ladder)

	b := &netBridgeBundle{
		registry: reg,
		ladder:   ladder,
		broker:   broker,
		wizard:   wizard,
	}
	serverNetBridges.Store(s, b)
	s.onClose = append(s.onClose, func() error {
		serverNetBridges.Delete(s)
		return reg.CloseAll()
	})
	return b
}

func registerNetBridgeRoutes(mux *http.ServeMux, s *Server) {
	if mux == nil || s == nil {
		return
	}

	// GET /api/v1/netbridge/status
	mux.HandleFunc("GET /api/v1/netbridge/status", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests have zero visibility into network bridge status", GetRequestID(r.Context()), nil)
			return
		}
		ladder, _, wizard := s.NetBridge()
		if ladder == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "netbridge_unavailable", "NetBridge is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		snap := ladder.Snapshot(r.Context())
		resp := map[string]any{
			"ladder": snap,
		}
		if wizard != nil {
			resp["wizard"] = wizard.State()
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// GET /api/v1/netbridge/wizard
	mux.HandleFunc("GET /api/v1/netbridge/wizard", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusForbidden, "forbidden", "guests have zero visibility into network setup wizard", GetRequestID(r.Context()), nil)
			return
		}
		_, _, wizard := s.NetBridge()
		if wizard == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "netbridge_unavailable", "NetBridge wizard is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		WriteJSON(w, http.StatusOK, wizard.State())
	}))

	// POST /api/v1/netbridge/wizard/goal
	mux.HandleFunc("POST /api/v1/netbridge/wizard/goal", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		_, _, wizard := s.NetBridge()
		if wizard == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "netbridge_unavailable", "NetBridge wizard is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			Goal netbridge.SetupGoal `json:"goal"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		snap, err := wizard.SelectGoal(req.Goal)
		if err != nil {
			writeNetBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, snap)
	}))

	// POST /api/v1/netbridge/wizard/config
	mux.HandleFunc("POST /api/v1/netbridge/wizard/config", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		_, _, wizard := s.NetBridge()
		if wizard == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "netbridge_unavailable", "NetBridge wizard is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req netbridge.WizardConfigSubmission
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		snap, err := wizard.SubmitConfig(r.Context(), req)
		if err != nil {
			writeNetBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, snap)
	}))

	// POST /api/v1/netbridge/wizard/poll-auth
	mux.HandleFunc("POST /api/v1/netbridge/wizard/poll-auth", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		_, _, wizard := s.NetBridge()
		if wizard == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "netbridge_unavailable", "NetBridge wizard is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		snap, err := wizard.PollAuth(r.Context())
		if err != nil {
			writeNetBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, snap)
	}))

	// POST /api/v1/netbridge/wizard/verify
	mux.HandleFunc("POST /api/v1/netbridge/wizard/verify", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		_, _, wizard := s.NetBridge()
		if wizard == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "netbridge_unavailable", "NetBridge wizard is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		snap, err := wizard.Verify(r.Context())
		if err != nil {
			writeNetBridgeError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, snap)
	}))

	// POST /api/v1/netbridge/wizard/reset
	mux.HandleFunc("POST /api/v1/netbridge/wizard/reset", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		_, _, wizard := s.NetBridge()
		if wizard == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "netbridge_unavailable", "NetBridge wizard is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		WriteJSON(w, http.StatusOK, wizard.Reset())
	}))
}

func writeNetBridgeError(w http.ResponseWriter, r *http.Request, err error) {
	reqID := GetRequestID(r.Context())
	switch {
	case errors.Is(err, netbridge.ErrInvalidWizardStep), errors.Is(err, netbridge.ErrInvalidConfig), errors.Is(err, netbridge.ErrInvalidSignalingInput):
		WriteProblem(w, http.StatusBadRequest, "netbridge_validation_error", err.Error(), reqID, nil)
	case errors.Is(err, netbridge.ErrNoAvailableTransport):
		WriteProblem(w, http.StatusServiceUnavailable, "no_available_transport", err.Error(), reqID, nil)
	case errors.Is(err, netbridge.ErrProviderNotFound), errors.Is(err, netbridge.ErrSessionNotFound):
		WriteProblem(w, http.StatusNotFound, "netbridge_not_found", err.Error(), reqID, nil)
	default:
		WriteProblem(w, http.StatusInternalServerError, "netbridge_error", err.Error(), reqID, nil)
	}
}

var _ = context.Background
