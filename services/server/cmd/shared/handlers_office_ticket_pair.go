package shared

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/store"
)

const officePairAudPrefix = "office_pair:"

func normalizeNetworkBaseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return ""
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

func registerOfficeTicketPairRoutes(mux *http.ServeMux, s *Server) {
	if mux == nil || s == nil {
		return
	}

	// Redeem an Official-signed pair_ticket JWT to bind an Office node without a manual
	// pairing code, strictly enforcing workspace membership.
	mux.HandleFunc("POST /api/v1/office-bridge/pair-with-ticket", func(w http.ResponseWriter, r *http.Request) {
		svc := s.OfficeBridge()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "office_bridge_unavailable", "Office bridge service is not initialized", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			PairTicket      string   `json:"pair_ticket"`
			NodeName        string   `json:"node_name,omitempty"`
			HostLabel       string   `json:"host_label,omitempty"`
			GatewayURL      string   `json:"gateway_url,omitempty"`
			DeviceID        string   `json:"device_id,omitempty"`
			NodeKind        string   `json:"node_kind,omitempty"`
			OS              string   `json:"os,omitempty"`
			Arch            string   `json:"arch,omitempty"`
			Version         string   `json:"version,omitempty"`
			ProtocolVersion int      `json:"protocol_version,omitempty"`
			Capabilities    []string `json:"capabilities,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ticket := strings.TrimSpace(req.PairTicket)
		if ticket == "" {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "pair_ticket is required", nil, nil))
			return
		}
		if s.jwksMgr == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "official_jwks_unavailable", "Official JWKS keys are unavailable to verify pair_ticket", GetRequestID(r.Context()), nil)
			return
		}
		keys := s.jwksMgr.Keys()
		if len(keys) == 0 {
			keys, _ = s.jwksMgr.Refresh(r.Context(), true)
		}
		if len(keys) == 0 {
			WriteProblem(w, http.StatusServiceUnavailable, "official_jwks_unavailable", "Official JWKS keys are unavailable to verify pair_ticket", GetRequestID(r.Context()), nil)
			return
		}

		selfURL := normalizeNetworkBaseURL(requestServerURL(r, s.issuerURL))
		expectedIss := strings.TrimRight(strings.TrimSpace(s.resolvedOfficialURL(r.Context())), "/")
		opts := auth.VerifyJWTOpts{
			ExpectedIss: expectedIss,
			ExpectedAud: officePairAudPrefix + selfURL,
			NowSec:      s.clock() / 1000,
			RequireExp:  true,
		}
		claims, err := auth.VerifyJWT(ticket, keys, opts)
		if err != nil && strings.Contains(err.Error(), "key id") {
			if refreshed, rErr := s.jwksMgr.Refresh(r.Context(), true); rErr == nil {
				claims, err = auth.VerifyJWT(ticket, refreshed, opts)
			}
		}
		if err != nil {
			WriteProblem(w, http.StatusUnauthorized, "invalid_pair_ticket", err.Error(), GetRequestID(r.Context()), nil)
			return
		}
		if strings.TrimSpace(claims.Sub) == "" {
			WriteProblem(w, http.StatusUnauthorized, "invalid_pair_ticket", "pair_ticket missing sub", GetRequestID(r.Context()), nil)
			return
		}

		ch, chErr := s.store.GetSingletonChannel(r.Context())
		if chErr != nil {
			if errors.Is(chErr, store.ErrNotFound) {
				WriteProblem(w, http.StatusPreconditionFailed, "server_not_initialized", "selfhost workspace is not initialized yet", GetRequestID(r.Context()), nil)
				return
			}
			WriteProblemDetails(w, r, chErr)
			return
		}
		if _, memErr := s.store.GetChannelMember(r.Context(), ch.ID, claims.Sub); memErr != nil {
			if errors.Is(memErr, store.ErrNotFound) {
				WriteProblem(w, http.StatusForbidden, "not_channel_member", "your Lincube account has not joined this workspace yet; sign in on the web first", GetRequestID(r.Context()), nil)
				return
			}
			WriteProblemDetails(w, r, memErr)
			return
		}

		pairResp, pErr := svc.PairAuthorizedNode(r.Context(), ch.ID, claims.Sub, officebridge.PairNodeRequest{
			NodeName:        req.NodeName,
			HostLabel:       req.HostLabel,
			GatewayURL:      req.GatewayURL,
			NodeKind:        req.NodeKind,
			OS:              req.OS,
			Arch:            req.Arch,
			Version:         req.Version,
			ProtocolVersion: req.ProtocolVersion,
			Capabilities:    req.Capabilities,
		}, selfURL)
		if pErr != nil {
			writeOfficeBridgeError(w, r, pErr)
			return
		}
		WriteJSON(w, http.StatusOK, pairResp)
	})
}
