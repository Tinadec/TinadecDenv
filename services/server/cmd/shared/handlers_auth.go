package shared

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	maxProfileDisplayNameRunes = 80
	maxProfileStatusTextRunes  = 200
	maxProfileAvatarDataBytes  = 256 * 1024
	maxProfileAvatarURLLength  = 2048
)

var vectorAvatarPattern = regexp.MustCompile(`^vector:[a-zA-Z0-9_-]{1,32}:[a-zA-Z0-9#_-]{1,32}$`)

func validateProfileAvatarURL(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if strings.ContainsAny(v, "\r\n\x00") {
		return "", NewHTTPError(http.StatusBadRequest, "validation_error", "avatar_url contains invalid control characters", nil, nil)
	}
	if strings.HasPrefix(v, "/api/v1/media/avatars/") {
		if !mediaAvatarURLPathPattern.MatchString(v) {
			return "", NewHTTPError(http.StatusBadRequest, "validation_error", "invalid internal media avatar_url path", nil, nil)
		}
		return v, nil
	}
	if strings.HasPrefix(v, "vector:") {
		if !vectorAvatarPattern.MatchString(v) {
			return "", NewHTTPError(http.StatusBadRequest, "validation_error", "invalid vector avatar_url format", nil, nil)
		}
		return v, nil
	}
	lower := strings.ToLower(v)
	if strings.HasPrefix(lower, "data:") {
		if len(v) > maxProfileAvatarDataBytes {
			return "", NewHTTPError(http.StatusBadRequest, "validation_error", "avatar_url data URI exceeds 256KB limit", nil, nil)
		}
		allowedPrefixes := []string{
			"data:image/png;base64,",
			"data:image/jpeg;base64,",
			"data:image/webp;base64,",
			"data:image/gif;base64,",
		}
		matchedPrefix := ""
		for _, pref := range allowedPrefixes {
			if strings.HasPrefix(lower, pref) {
				matchedPrefix = pref
				break
			}
		}
		if matchedPrefix == "" {
			return "", NewHTTPError(http.StatusBadRequest, "validation_error", "avatar_url data URI must be base64 png, jpeg, webp, or gif", nil, nil)
		}
		b64Payload := v[len(matchedPrefix):]
		if b64Payload == "" || strings.ContainsAny(b64Payload, " \t") {
			return "", NewHTTPError(http.StatusBadRequest, "validation_error", "avatar_url data URI contains invalid base64 payload", nil, nil)
		}
		decoded, err := base64.StdEncoding.DecodeString(b64Payload)
		if err != nil || len(decoded) == 0 || len(decoded) > maxProfileAvatarDataBytes {
			return "", NewHTTPError(http.StatusBadRequest, "validation_error", "avatar_url data URI base64 payload is invalid or exceeds 256KB", nil, err)
		}
		return v, nil
	}
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if len(v) > maxProfileAvatarURLLength {
			return "", NewHTTPError(http.StatusBadRequest, "validation_error", "avatar_url exceeds maximum URL length", nil, nil)
		}
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
			return "", NewHTTPError(http.StatusBadRequest, "validation_error", "avatar_url must be a valid http(s) URL", nil, err)
		}
		return v, nil
	}
	return "", NewHTTPError(http.StatusBadRequest, "validation_error", "unsupported avatar_url scheme", nil, nil)
}

func (s *Server) localSecurityDisabled(ctx context.Context) bool {
	if !s.allowLocalAuth(ctx) {
		return true
	}
	mode := strings.ToLower(strings.TrimSpace(s.officialAuthMode))
	return s.mode == protocol.HostModeOfficialCloud && (mode == "logto_only" || mode == "github_only")
}

func (s *Server) authenticateMePrincipal(r *http.Request) (auth.Principal, string, error) {
	tok, ok := extractBearerToken(r)
	if !ok {
		return auth.Principal{}, "", auth.ErrUnauthorized
	}
	if p, err := s.authProv.AuthenticateAccessToken(r.Context(), tok); err == nil {
		cid := p.ChannelID
		if cid == "" && s.mode == protocol.HostModeSelfhost && s.gate != nil {
			cid = s.gate.BoundChannelID(r.Context())
		}
		return p, cid, nil
	} else if s.mode == protocol.HostModeSelfhost && s.gate != nil {
		boundCID := s.gate.BoundChannelID(r.Context())
		if boundCID != "" {
			if pt, tErr := s.authProv.AuthenticateChannelTicket(r.Context(), tok, boundCID); tErr == nil {
				return pt, boundCID, nil
			}
		}
		return auth.Principal{}, "", err
	} else {
		return auth.Principal{}, "", err
	}
}

func decodeJSONBody(r *http.Request, dst any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return NewHTTPError(http.StatusBadRequest, "validation_error", "failed to read request body", nil, err)
	}
	if int64(len(raw)) > maxBytes {
		return NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "request body too large", nil, nil)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return NewHTTPError(http.StatusBadRequest, "validation_error", "request body is required", nil, nil)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return NewHTTPError(http.StatusBadRequest, "validation_error", "invalid JSON request body", nil, err)
	}
	return nil
}

func readRawBody(r *http.Request, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, NewHTTPError(http.StatusBadRequest, "validation_error", "failed to read request body", nil, err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "request body too large", nil, nil)
	}
	return raw, nil
}

func peekJWTSessionID(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var obj struct {
		SID string `json:"sid"`
	}
	if err := json.Unmarshal(payloadBytes, &obj); err != nil {
		return ""
	}
	return strings.TrimSpace(obj.SID)
}

func detectDeviceNameFromUA(ua string) string {
	lower := strings.ToLower(ua)
	browser := "Browser"
	switch {
	case strings.Contains(lower, "edga") || strings.Contains(lower, "edgios") || strings.Contains(lower, "edg/"):
		browser = "Edge"
	case (strings.Contains(lower, "crios") || strings.Contains(lower, "chrome/")) && !strings.Contains(lower, "opr/"):
		browser = "Chrome"
	case strings.Contains(lower, "fxios") || strings.Contains(lower, "firefox/"):
		browser = "Firefox"
	case strings.Contains(lower, "safari/") && !strings.Contains(lower, "chrome/"):
		browser = "Safari"
	case strings.Contains(lower, "micromessenger"):
		browser = "WeChat"
	}
	switch {
	case strings.Contains(lower, "iphone"):
		return "iPhone · " + browser
	case strings.Contains(lower, "ipad"):
		return "iPad · " + browser
	case strings.Contains(lower, "android") && strings.Contains(lower, "mobile"):
		return "Android 手机 · " + browser
	case strings.Contains(lower, "android"):
		return "Android 平板 · " + browser
	case strings.Contains(lower, "windows nt"):
		return "Windows · " + browser
	case strings.Contains(lower, "macintosh") || strings.Contains(lower, "mac os x"):
		return "macOS · " + browser
	case strings.Contains(lower, "linux"):
		return "Linux · " + browser
	default:
		return "Web · " + browser
	}
}

func (s *Server) recordSessionClientInfo(r *http.Request, accessToken string) {
	sid := peekJWTSessionID(accessToken)
	if sid == "" {
		return
	}
	gov := s.ensureSecurityGovernance(r.Context())
	if gov.sessions != nil {
		gov.sessions.UpdateClientMetadata(r.Context(), sid, s.ClientIPString(r), r.UserAgent())
	}
}

func registerAuthRoutes(mux *http.ServeMux, s *Server) {
	s.initSecurityGovernance(context.Background())

	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, protocol.ServerHealthResponse{
			Status:          "ok",
			Service:         s.serviceName,
			Mode:            s.mode,
			Time:            s.clock(),
			ServerVersion:   ResolvedServerVersion(),
			ProtocolVersion: ProtocolVersion(),
		})
	})

	mux.HandleFunc("POST /api/v1/auth/register", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			protocol.RegisterRequest
			InviteCode string `json:"invite_code,omitempty"`
			Note       string `json:"note,omitempty"`
		}
		if err := decodeJSONBody(r, &body, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if s.mode == protocol.HostModeSelfhost {
			if handled := s.handleSelfhostPolicyRegister(w, r, body.RegisterRequest, strings.TrimSpace(body.InviteCode), strings.TrimSpace(body.Note)); handled {
				return
			}
		}
		resp, err := s.authProv.Register(r.Context(), body.RegisterRequest)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.recordSessionClientInfo(r, resp.AccessToken)
		WriteJSON(w, http.StatusCreated, resp)
	})

	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		raw, err := readRawBody(r, 1<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req protocol.LoginRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid login JSON", nil, err))
			return
		}
		var extra struct {
			TOTPCode string `json:"totp_code"`
		}
		_ = json.Unmarshal(raw, &extra)
		if strings.TrimSpace(req.DeviceID) == "" {
			req.DeviceID = "dev_web"
		}
		if strings.TrimSpace(req.DeviceName) == "" || strings.TrimSpace(req.DeviceName) == "Web Browser" || strings.TrimSpace(req.DeviceName) == "TinadecDenv Web" {
			req.DeviceName = detectDeviceNameFromUA(r.UserAgent())
		}
		if req.ClientKind == "" {
			req.ClientKind = protocol.ClientKindPwaWasm
		}
		resp, err := s.authProv.Login(r.Context(), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if totpErr := s.verifyLoginTOTP(r.Context(), resp.User.ID, extra.TOTPCode); totpErr != nil {
			if p, pErr := s.authProv.AuthenticateAccessToken(r.Context(), resp.AccessToken); pErr == nil {
				_, _ = s.authProv.Logout(r.Context(), &p, protocol.LogoutRequest{RefreshToken: &resp.RefreshToken})
			}
			WriteProblemDetails(w, r, totpErr)
			return
		}
		s.recordSessionClientInfo(r, resp.AccessToken)
		WriteJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("GET /api/v1/auth/me", func(w http.ResponseWriter, r *http.Request) {
		principal, channelID, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		var userDto protocol.UserDto
		if uRec, err := s.store.GetUserByID(r.Context(), principal.UserID); err == nil {
			userDto = uRec.ToDto()
		} else {
			userDto = protocol.UserDto{
				ID:          principal.UserID,
				Handle:      principal.Handle,
				DisplayName: principal.DisplayName,
				AvatarURL:   principal.AvatarURL,
				State:       protocol.UserStateActive,
			}
		}

		baseRole := protocol.BaseRoleMember
		roleTagIDs := []string{}
		var channelDto *protocol.ChannelDto
		if channelID != "" {
			if mem, err := s.store.GetChannelMember(r.Context(), channelID, principal.UserID); err == nil {
				baseRole = mem.BaseRole
				if mem.RoleTagIDs != nil {
					roleTagIDs = mem.RoleTagIDs
				}
			} else if !errors.Is(err, store.ErrNotFound) {
				WriteProblemDetails(w, r, err)
				return
			}
			if ch, err := s.store.GetChannel(r.Context(), channelID); err == nil {
				dto := ch.ToDto()
				channelDto = &dto
			}
		}

		WriteJSON(w, http.StatusOK, map[string]any{
			"user":          userDto,
			"channel_id":    channelID,
			"base_role":     baseRole,
			"role_tag_ids":  roleTagIDs,
			"status":        string(userDto.State),
			"channel":       channelDto,
			"avatar_locked": s.officialAuthRequired(r.Context()),
		})
	})

	mux.HandleFunc("PATCH /api/v1/auth/me/profile", func(w http.ResponseWriter, r *http.Request) {
		principal, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req protocol.UpdateMyProfileRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		var patch store.UserProfilePatch
		if req.DisplayName != nil {
			dn := strings.TrimSpace(*req.DisplayName)
			if dn == "" {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "display_name must not be empty", nil, nil))
				return
			}
			if utf8.RuneCountInString(dn) > maxProfileDisplayNameRunes {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "display_name exceeds 80 characters", nil, nil))
				return
			}
			patch.DisplayName = &dn
		}
		if req.StatusText != nil {
			st := strings.TrimSpace(*req.StatusText)
			if utf8.RuneCountInString(st) > maxProfileStatusTextRunes {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "status_text exceeds 200 characters", nil, nil))
				return
			}
			patch.StatusText = &st
		}
		if req.AvatarURL != nil {
			if s.officialAuthRequired(r.Context()) {
				existingAvatar := ""
				if uRec, uErr := s.store.GetUserByID(r.Context(), principal.UserID); uErr == nil {
					existingAvatar = strings.TrimSpace(uRec.AvatarURL)
				}
				requestedAvatar := strings.TrimSpace(*req.AvatarURL)
				if (req.DisplayName == nil && req.StatusText == nil) || requestedAvatar != existingAvatar {
					WriteProblem(w, http.StatusForbidden, "avatar_managed_by_github", "Avatar is managed by GitHub and cannot be customized manually", GetRequestID(r.Context()), nil)
					return
				}
			} else {
				cleanAvatar, vErr := validateProfileAvatarURL(*req.AvatarURL)
				if vErr != nil {
					WriteProblemDetails(w, r, vErr)
					return
				}
				patch.AvatarURL = &cleanAvatar
			}
		}

		updated, err := s.store.UpdateUserProfile(r.Context(), principal.UserID, patch, s.clock())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, protocol.UpdateMyProfileResponse{
			User: updated.ToDto(),
		})
	})

	mux.HandleFunc("GET /api/v1/auth/me/sessions", func(w http.ResponseWriter, r *http.Request) {
		principal, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		gov := s.ensureSecurityGovernance(r.Context())
		if gov.sessions == nil {
			WriteJSON(w, http.StatusOK, map[string]any{
				"current_session_id": principal.SessionID,
				"sessions":           []UserSessionRecord{},
			})
			return
		}
		if principal.SessionID != "" {
			gov.sessions.UpdateClientMetadata(r.Context(), principal.SessionID, s.ClientIPString(r), r.UserAgent())
		}
		sessions, err := gov.sessions.ListActiveByUser(r.Context(), principal.UserID, principal.SessionID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"current_session_id": principal.SessionID,
			"sessions":           sessions,
		})
	})

	mux.HandleFunc("DELETE /api/v1/auth/me/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		principal, channelID, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		targetID := strings.TrimSpace(r.PathValue("id"))
		if targetID == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "session id is required", GetRequestID(r.Context()), nil)
			return
		}
		gov := s.ensureSecurityGovernance(r.Context())
		if gov.sessions == nil {
			WriteProblem(w, http.StatusNotFound, "not_found", "session not found", GetRequestID(r.Context()), nil)
			return
		}

		sess, found, err := gov.sessions.GetByID(r.Context(), targetID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if !found {
			// Fallback lookup in authStore for pre-existing sessions.
			if aSess, aErr := s.store.GetAuthSessionByID(r.Context(), targetID); aErr == nil {
				found = true
				sess = UserSessionRecord{
					ID:       aSess.ID,
					UserID:   aSess.UserID,
					DeviceID: aSess.DeviceID,
				}
			}
		}
		if !found {
			WriteProblem(w, http.StatusNotFound, "not_found", "session not found", GetRequestID(r.Context()), nil)
			return
		}
		if sess.UserID != principal.UserID {
			WriteProblem(w, http.StatusForbidden, "forbidden", "cannot revoke another user's session", GetRequestID(r.Context()), nil)
			return
		}

		if err := gov.sessions.RevokeSession(r.Context(), targetID, ""); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		evicted := 0
		if s.hub != nil {
			evicted = s.hub.EvictSession(targetID, "session_revoked")
		}
		gov.sessions.fireEvictSession(targetID)

		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    channelID,
			ActorUserID:  principal.UserID,
			ActorHandle:  principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "auth.session.revoked",
			ResourceType: "user_session",
			ResourceID:   targetID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"target_session_id": targetID,
				"target_device_id":  sess.DeviceID,
				"evicted_count":     evicted,
			},
		})

		WriteJSON(w, http.StatusOK, map[string]any{
			"revoked":             true,
			"session_id":          targetID,
			"evicted_connections": evicted,
		})
	})

	mux.HandleFunc("POST /api/v1/auth/me/sessions/revoke-others", func(w http.ResponseWriter, r *http.Request) {
		principal, channelID, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if strings.TrimSpace(principal.SessionID) == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "current session id is required to revoke other sessions", GetRequestID(r.Context()), nil)
			return
		}
		gov := s.ensureSecurityGovernance(r.Context())
		if gov.sessions == nil {
			WriteJSON(w, http.StatusOK, map[string]any{
				"current_session_id":  principal.SessionID,
				"revoked_count":       0,
				"revoked_session_ids": []string{},
			})
			return
		}
		revokedIDs, err := gov.sessions.RevokeOtherSessions(r.Context(), principal.UserID, principal.SessionID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		totalEvicted := 0
		for _, sid := range revokedIDs {
			if s.hub != nil {
				totalEvicted += s.hub.EvictSession(sid, "session_revoked")
			}
			gov.sessions.fireEvictSession(sid)
		}

		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    channelID,
			ActorUserID:  principal.UserID,
			ActorHandle:  principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "auth.sessions.revoke_others",
			ResourceType: "user_session",
			ResourceID:   principal.UserID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"revoked_count": len(revokedIDs),
				"evicted_count": totalEvicted,
			},
		})

		WriteJSON(w, http.StatusOK, map[string]any{
			"current_session_id":  principal.SessionID,
			"revoked_count":       len(revokedIDs),
			"revoked_session_ids": revokedIDs,
		})
	})

	mux.HandleFunc("POST /api/v1/auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.RefreshRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.authProv.Refresh(r.Context(), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.recordSessionClientInfo(r, resp.AccessToken)
		WriteJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		var principalPtr *auth.Principal
		if tok, ok := extractBearerToken(r); ok {
			p, err := s.authProv.AuthenticateAccessToken(r.Context(), tok)
			if err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			principalPtr = &p
		}
		raw, err := readRawBody(r, 1<<20)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req protocol.LogoutRequest
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid LogoutRequest JSON", nil, err))
				return
			}
		}
		if principalPtr == nil && (req.RefreshToken == nil || strings.TrimSpace(*req.RefreshToken) == "") &&
			(req.SessionID == nil || strings.TrimSpace(*req.SessionID) == "") {
			WriteProblemDetails(w, r, auth.ErrUnauthorized)
			return
		}
		resp, err := s.authProv.Logout(r.Context(), principalPtr, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		evictSID := ""
		if req.SessionID != nil && strings.TrimSpace(*req.SessionID) != "" {
			evictSID = strings.TrimSpace(*req.SessionID)
		} else if principalPtr != nil && principalPtr.SessionID != "" {
			evictSID = principalPtr.SessionID
		}
		if evictSID != "" {
			gov := s.ensureSecurityGovernance(r.Context())
			if gov.sessions != nil {
				_ = gov.sessions.RevokeSession(r.Context(), evictSID, "")
				gov.sessions.fireEvictSession(evictSID)
			}
			if s.hub != nil {
				s.hub.EvictSession(evictSID, "logout")
			}
		}
		WriteJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("GET /api/v1/auth/sso/providers", func(w http.ResponseWriter, r *http.Request) {
		oidcProv := s.getOIDCProvider()
		if oidcProv == nil {
			WriteJSON(w, http.StatusOK, protocol.SsoProvidersResponse{Providers: []protocol.SsoProviderDto{}})
			return
		}
		WriteJSON(w, http.StatusOK, oidcProv.ListProviders(r.Context()))
	})

	mux.HandleFunc("GET /api/v1/auth/sso/{provider}/authorize", func(w http.ResponseWriter, r *http.Request) {
		oidcProv := s.getOIDCProvider()
		if oidcProv == nil {
			WriteProblemDetails(w, r, auth.ErrSSOProviderNotFound)
			return
		}
		provider := r.PathValue("provider")
		q := r.URL.Query()
		resp, err := oidcProv.Authorize(
			r.Context(),
			provider,
			q.Get("state"),
			q.Get("code_challenge"),
			q.Get("code_challenge_method"),
			q.Get("redirect_uri"),
		)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /api/v1/auth/sso/{provider}/callback", func(w http.ResponseWriter, r *http.Request) {
		oidcProv := s.getOIDCProvider()
		if oidcProv == nil {
			WriteProblemDetails(w, r, auth.ErrSSOProviderNotFound)
			return
		}
		provider := r.PathValue("provider")
		var req protocol.SsoCallbackRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := oidcProv.Callback(r.Context(), provider, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.recordSessionClientInfo(r, resp.AccessToken)
		WriteJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		resp, err := s.authProv.JWKS(r.Context())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /api/v1/auth/channel-ticket", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if s.mode != protocol.HostModeOfficialCloud {
			WriteProblem(w, http.StatusNotFound, "not_found", "channel-ticket endpoint is only available on denv-official", GetRequestID(r.Context()), nil)
			return
		}
		var req protocol.ChannelTicketRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := s.authProv.MintChannelTicket(r.Context(), p, req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))
}
