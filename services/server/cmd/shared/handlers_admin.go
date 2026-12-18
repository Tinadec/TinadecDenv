package shared

import (
	"net/http"
)

func registerAdminRoutes(mux *http.ServeMux, s *Server) {
	// Verify authenticated admin/owner session for /admin console.
	mux.HandleFunc("GET /api/v1/admin/session", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pol, err := s.effectivePolicy(r.Context(), cctx.ChannelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"authenticated": true,
			"service":       s.serviceName,
			"mode":          s.mode,
			"channel_id":    cctx.ChannelID,
			"user_id":       cctx.Principal.UserID,
			"handle":        cctx.Member.Handle,
			"display_name":  cctx.Member.DisplayName,
			"base_role":     cctx.Member.BaseRole,
			"policy":        pol,
		})
	}))

	// Server, ticket JWKS, license quota, and worker health diagnostics (owner/admin only).
	mux.HandleFunc("GET /api/v1/admin/diagnostics", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		pol, err := s.effectivePolicy(r.Context(), cctx.ChannelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		devices, _ := s.store.ListWorkerDevices(r.Context(), cctx.ChannelID)
		onlineWorkers := 0
		for _, d := range devices {
			if d.IsOnline {
				onlineWorkers++
			}
		}
		agents, _ := s.store.ListAgentProfiles(r.Context(), cctx.ChannelID)
		members, _ := s.store.ListChannelMembers(r.Context(), cctx.ChannelID)
		roleCounts := map[string]int{
			"owner":  0,
			"admin":  0,
			"member": 0,
			"guest":  0,
		}
		for _, m := range members {
			roleCounts[string(m.BaseRole)]++
		}
		convs, _ := s.store.ListConversations(r.Context(), cctx.ChannelID, cctx.Principal.UserID)

		jwksEnabled := false
		jwksKeyCount := 0
		if s.jwksMgr != nil {
			jwksEnabled = s.jwksMgr.Enabled()
			jwksKeyCount = len(s.jwksMgr.Keys())
		}
		instancePubkey := ""
		if s.gate != nil {
			instancePubkey = s.gate.InstancePubkeyHex()
		}

		WriteJSON(w, http.StatusOK, map[string]any{
			"status":              "ok",
			"service":             s.serviceName,
			"mode":                s.mode,
			"issuer_url":          s.issuerURL,
			"server_time":         s.clock(),
			"channel_id":          cctx.ChannelID,
			"instance_pubkey_hex": instancePubkey,
			"ticket_auth": map[string]any{
				"official_jwks_enabled": jwksEnabled,
				"cached_key_count":      jwksKeyCount,
				"allow_local_auth":      pol.AllowLocalAuth,
			},
			"policy": pol,
			"counts": map[string]any{
				"members":        len(members),
				"members_by_role": roleCounts,
				"workers_total":  len(devices),
				"workers_online": onlineWorkers,
				"agents":         len(agents),
				"conversations":  len(convs),
			},
		})
	}))
}
