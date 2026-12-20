package shared

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	officialHandoffTTL       = 2 * time.Minute
	officialIntentSetup      = "setup_bind"
	officialIntentLogin      = "channel_login"
	officialIntentWebLogin   = "web_login"
	officialIntentDesktop    = "desktop_login"
	kvKeyOfficialURLMirror   = "selfhost_official_url"
)

func isValidOfficialHandoffIntent(intent string) bool {
	switch strings.TrimSpace(intent) {
	case officialIntentSetup, officialIntentLogin, officialIntentWebLogin, officialIntentDesktop:
		return true
	default:
		return false
	}
}

type officialHandoffRecord struct {
	Code              string
	Intent            string
	UserID            string
	ReturnTo          string
	ChannelID         string
	InstancePubkeyHex string
	ExpiresAt         int64
}

type officialHandoffStore struct {
	mu    sync.Mutex
	items map[string]officialHandoffRecord
}

func newOfficialHandoffStore() *officialHandoffStore {
	return &officialHandoffStore{
		items: make(map[string]officialHandoffRecord),
	}
}

func (st *officialHandoffStore) Create(rec officialHandoffRecord, nowMs int64) (officialHandoffRecord, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return officialHandoffRecord{}, err
	}
	rec.Code = "ohc_" + hex.EncodeToString(buf)
	rec.ExpiresAt = nowMs + officialHandoffTTL.Milliseconds()

	st.mu.Lock()
	defer st.mu.Unlock()
	for k, v := range st.items {
		if nowMs > v.ExpiresAt {
			delete(st.items, k)
		}
	}
	st.items[rec.Code] = rec
	return rec, nil
}

func (st *officialHandoffStore) Consume(code string, nowMs int64) (officialHandoffRecord, bool) {
	code = strings.TrimSpace(code)
	if code == "" {
		return officialHandoffRecord{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.items[code]
	if !ok {
		return officialHandoffRecord{}, false
	}
	delete(st.items, code)
	if nowMs > rec.ExpiresAt {
		return officialHandoffRecord{}, false
	}
	return rec, true
}

func (s *Server) resolvedOfficialURL(ctx context.Context) string {
	if s.mode == protocol.HostModeOfficialCloud {
		return strings.TrimRight(strings.TrimSpace(s.issuerURL), "/")
	}
	if s.officialURL != "" {
		return s.officialURL
	}
	if s.store != nil {
		if v, err := s.store.GetInstanceKV(ctx, kvKeyOfficialURLMirror); err == nil && strings.TrimSpace(v) != "" {
			return strings.TrimRight(strings.TrimSpace(v), "/")
		}
	}
	return ""
}

func (s *Server) allowLocalAuth(ctx context.Context) bool {
	if s.mode == protocol.HostModeOfficialCloud {
		return true
	}
	if s.gate != nil {
		if _, err := s.store.GetSingletonChannel(ctx); err == nil {
			return s.gate.AllowLocalAuth(ctx)
		}
	}
	return !s.enforceOfficialAuth
}

func (s *Server) officialAuthRequired(ctx context.Context) bool {
	if s.mode != protocol.HostModeSelfhost {
		return false
	}
	if s.allowLocalAuth(ctx) {
		return false
	}
	return s.enforceOfficialAuth || s.resolvedOfficialURL(ctx) != ""
}

type officialHandoffExchangeRequest struct {
	Code              string              `json:"code"`
	Intent            string              `json:"intent"`
	ChannelID         string              `json:"channel_id,omitempty"`
	InstancePubkeyHex string              `json:"instance_pubkey_hex,omitempty"`
	WorkspaceName     string              `json:"workspace_name,omitempty"`
	Description       string              `json:"description,omitempty"`
	EndpointURL       string              `json:"endpoint_url,omitempty"`
	DeviceID          string              `json:"device_id,omitempty"`
	DeviceName        string              `json:"device_name,omitempty"`
	ClientKind        protocol.ClientKind `json:"client_kind,omitempty"`
}

type officialHandoffExchangeResponse struct {
	User           protocol.UserDto                 `json:"user"`
	OfficialIssuer string                           `json:"official_issuer"`
	AccessToken    string                           `json:"access_token,omitempty"`
	RefreshToken   string                           `json:"refresh_token,omitempty"`
	ExpiresIn      int64                            `json:"expires_in,omitempty"`
	ChannelID      string                           `json:"channel_id,omitempty"`
	ChannelTicket  string                           `json:"channel_ticket,omitempty"`
	Channel        *protocol.RegisteredChannelDto   `json:"channel,omitempty"`
	ChannelSecret  string                           `json:"channel_secret,omitempty"`
	QuotaTokenJWT  string                           `json:"quota_token_jwt,omitempty"`
	Policy         *protocol.EffectivePolicy        `json:"policy,omitempty"`
}

func validateHandoffReturnURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || strings.ContainsAny(trimmed, "\r\n\x00") {
		return nil, NewHTTPError(http.StatusBadRequest, "validation_error", "valid return_to http(s) URL is required", nil, nil)
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return nil, NewHTTPError(http.StatusBadRequest, "validation_error", "return_to must be an http:// or https:// URL", nil, err)
	}
	return u, nil
}

func registerOfficialSSORoutes(mux *http.ServeMux, s *Server) {
	// Official Cloud discovery & one-time handoff endpoints.
	mux.HandleFunc("GET /api/v1/official/discovery", func(w http.ResponseWriter, r *http.Request) {
		if s.mode != protocol.HostModeOfficialCloud {
			WriteProblem(w, http.StatusNotFound, "not_found", "official discovery is only available on denv-official", GetRequestID(r.Context()), nil)
			return
		}
		issuer := strings.TrimRight(strings.TrimSpace(requestServerURL(r, s.issuerURL)), "/")
		pubHex := ""
		if len(s.licensePrivKey) == ed25519.PrivateKeySize {
			if pub, ok := s.licensePrivKey.Public().(ed25519.PublicKey); ok {
				pubHex = hex.EncodeToString(pub)
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"service":               s.serviceName,
			"mode":                  s.mode,
			"issuer_url":            s.issuerURL,
			"public_url":            issuer,
			"jwks_url":              issuer + "/.well-known/jwks.json",
			"license_pubkey_hex":    pubHex,
			"license_key_id":        s.licenseKeyID,
			"official_auth_mode":    s.resolvedOfficialAuthMode(),
			"auth_methods":          s.officialAuthMethods(),
			"github_auth_enabled":   s.githubAuth.Enabled(),
			"github_auth_start_url": issuer + "/api/v1/auth/github/start",
		})
	})

	mux.HandleFunc("POST /api/v1/official/handoff/create", s.authMW.authenticateHub(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if s.mode != protocol.HostModeOfficialCloud {
			WriteProblem(w, http.StatusNotFound, "not_found", "official handoff is only available on denv-official", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			Intent            string `json:"intent"`
			ReturnTo          string `json:"return_to"`
			ChannelID         string `json:"channel_id,omitempty"`
			InstancePubkeyHex string `json:"instance_pubkey_hex,omitempty"`
			InviteCode        string `json:"invite_code,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		intent := strings.TrimSpace(req.Intent)
		if !isValidOfficialHandoffIntent(intent) {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "intent must be setup_bind, channel_login, web_login, or desktop_login", nil, nil))
			return
		}
		returnURL, err := validateHandoffReturnURL(req.ReturnTo)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		rec, err := s.officialHandoff.Create(officialHandoffRecord{
			Intent:            intent,
			UserID:            p.UserID,
			ReturnTo:          returnURL.String(),
			ChannelID:         strings.TrimSpace(req.ChannelID),
			InstancePubkeyHex: strings.TrimSpace(req.InstancePubkeyHex),
		}, s.clock())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		q := returnURL.Query()
		q.Set("official_code", rec.Code)
		q.Set("official_intent", rec.Intent)
		if code := strings.TrimSpace(req.InviteCode); code != "" {
			q.Set("invite", code)
		}
		returnURL.RawQuery = q.Encode()

		WriteJSON(w, http.StatusCreated, map[string]any{
			"code":       rec.Code,
			"intent":     rec.Intent,
			"expires_at": rec.ExpiresAt,
			"return_url": returnURL.String(),
		})
	}))

	mux.HandleFunc("POST /api/v1/official/handoff/exchange", func(w http.ResponseWriter, r *http.Request) {
		if s.mode != protocol.HostModeOfficialCloud {
			WriteProblem(w, http.StatusNotFound, "not_found", "official handoff exchange is only available on denv-official", GetRequestID(r.Context()), nil)
			return
		}
		var req officialHandoffExchangeRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		rec, ok := s.officialHandoff.Consume(req.Code, s.clock())
		if !ok {
			WriteProblem(w, http.StatusUnauthorized, "invalid_handoff_code", "official authorization code is invalid or expired", GetRequestID(r.Context()), nil)
			return
		}
		intent := strings.TrimSpace(req.Intent)
		if intent == "" {
			intent = rec.Intent
		}
		if intent != rec.Intent {
			WriteProblem(w, http.StatusForbidden, "handoff_intent_mismatch", "official authorization code intent does not match", GetRequestID(r.Context()), nil)
			return
		}
		userRec, err := s.store.GetUserByID(r.Context(), rec.UserID)
		if err != nil {
			WriteProblemDetails(w, r, auth.ErrUnauthorized)
			return
		}
		if userRec.State == protocol.UserStateSuspended {
			WriteProblem(w, http.StatusForbidden, "user_suspended", "official account is suspended", GetRequestID(r.Context()), nil)
			return
		}

		principal := auth.Principal{
			UserID:      userRec.ID,
			Handle:      userRec.Handle,
			DisplayName: userRec.DisplayName,
			AvatarURL:   userRec.AvatarURL,
		}

		if intent == officialIntentSetup {
			wsName := strings.TrimSpace(req.WorkspaceName)
			if wsName == "" {
				wsName = "Tinadec Workspace"
			}
			desc := strings.TrimSpace(req.Description)
			endpointURL := strings.TrimSpace(req.EndpointURL)
			regResp, regErr := s.hubSvc.RegisterChannel(r.Context(), userRec.ID, protocol.RegisterChannelRequest{
				Name:        wsName,
				Description: &desc,
				HostMode:    protocol.HostModeSelfhost,
				EndpointURL: &endpointURL,
			})
			if regErr != nil {
				WriteProblemDetails(w, r, regErr)
				return
			}

			quotaJWT := regResp.QuotaTokenJWT
			var pol *protocol.EffectivePolicy
			instPub := strings.TrimSpace(req.InstancePubkeyHex)
			if instPub == "" {
				instPub = rec.InstancePubkeyHex
			}
			if instPub != "" && len(s.licensePrivKey) == ed25519.PrivateKeySize {
				hbResp, hbErr := s.hubSvc.Heartbeat(r.Context(), regResp.Channel.ID, regResp.ChannelSecret, protocol.ChannelHeartbeatRequest{
					InstancePubkeyHex: instPub,
					InstanceVersion:   ResolvedServerVersion(),
					ReportedMembers:   1,
					ReportedWorkers:   0,
				})
				if hbErr != nil {
					WriteProblemDetails(w, r, hbErr)
					return
				}
				quotaJWT = hbResp.QuotaTokenJWT
				pCopy := hbResp.Policy
				pol = &pCopy
			}

			ticketResp, tErr := s.authProv.MintChannelTicket(r.Context(), principal, protocol.ChannelTicketRequest{
				ChannelID: regResp.Channel.ID,
			})
			if tErr != nil {
				WriteProblemDetails(w, r, tErr)
				return
			}
			chCopy := regResp.Channel
			WriteJSON(w, http.StatusOK, officialHandoffExchangeResponse{
				User:           userRec.ToDto(),
				OfficialIssuer: s.issuerURL,
				ChannelID:      regResp.Channel.ID,
				ChannelTicket:  ticketResp.TicketJWT,
				Channel:        &chCopy,
				ChannelSecret:  regResp.ChannelSecret,
				QuotaTokenJWT:  quotaJWT,
				Policy:         pol,
			})
			return
		}

		if intent == officialIntentWebLogin || intent == officialIntentDesktop {
			devID := strings.TrimSpace(req.DeviceID)
			devName := strings.TrimSpace(req.DeviceName)
			clientKind := req.ClientKind
			if intent == officialIntentDesktop {
				if devID == "" {
					devID = "dev_office_desktop"
				}
				if devName == "" {
					devName = "TinadecOffice Desktop"
				}
				if !clientKind.Valid() {
					clientKind = protocol.ClientKindDesktopAot
				}
			}
			authResp, aErr := s.builtInAuth.IssueOfficialSSOSession(r.Context(), userRec, devID, devName, clientKind, "")
			if aErr != nil {
				WriteProblemDetails(w, r, aErr)
				return
			}
			s.recordSessionClientInfo(r, authResp.AccessToken)
			WriteJSON(w, http.StatusOK, officialHandoffExchangeResponse{
				User:           authResp.User,
				OfficialIssuer: s.issuerURL,
				AccessToken:    authResp.AccessToken,
				RefreshToken:   authResp.RefreshToken,
				ExpiresIn:      authResp.ExpiresIn,
			})
			return
		}

		// intent == channel_login
		channelID := strings.TrimSpace(req.ChannelID)
		if channelID == "" {
			channelID = rec.ChannelID
		}
		if channelID == "" {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "channel_id is required for channel_login", nil, nil))
			return
		}
		if rec.ChannelID != "" && rec.ChannelID != channelID {
			WriteProblem(w, http.StatusForbidden, "channel_mismatch", "official authorization code was issued for a different channel", GetRequestID(r.Context()), nil)
			return
		}

		ticketResp, tErr := s.authProv.MintChannelTicket(r.Context(), principal, protocol.ChannelTicketRequest{
			ChannelID: channelID,
		})
		if tErr != nil {
			WriteProblemDetails(w, r, tErr)
			return
		}
		WriteJSON(w, http.StatusOK, officialHandoffExchangeResponse{
			User:           userRec.ToDto(),
			OfficialIssuer: s.issuerURL,
			ChannelID:      channelID,
			ChannelTicket:  ticketResp.TicketJWT,
		})
	})

	// SelfHost official-account binding & unified login routes.
	mux.HandleFunc("POST /api/v1/setup/official-bind", func(w http.ResponseWriter, r *http.Request) {
		s.handleSelfhostOfficialBind(w, r)
	})

	mux.HandleFunc("POST /api/v1/auth/official/exchange", func(w http.ResponseWriter, r *http.Request) {
		s.handleSelfhostOfficialExchange(w, r)
	})
}

func (s *Server) callOfficialHandoffExchange(ctx context.Context, officialURL string, payload officialHandoffExchangeRequest) (officialHandoffExchangeResponse, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(officialURL), "/") + "/api/v1/official/handoff/exchange"
	raw, err := json.Marshal(payload)
	if err != nil {
		return officialHandoffExchangeResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return officialHandoffExchangeResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(httpReq)
	if err != nil {
		return officialHandoffExchangeResponse{}, NewHTTPError(http.StatusBadGateway, "official_unreachable", "failed to contact Tinadec Official server", nil, err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var problem struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
			Title  string `json:"title"`
		}
		_ = json.Unmarshal(bodyBytes, &problem)
		code := strings.TrimSpace(problem.Code)
		if code == "" {
			code = "official_exchange_failed"
		}
		msg := strings.TrimSpace(firstNonEmpty(problem.Detail, problem.Title))
		if msg == "" {
			msg = fmt.Sprintf("official server rejected authorization (HTTP %d)", resp.StatusCode)
		}
		status := http.StatusUnauthorized
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			status = resp.StatusCode
		}
		return officialHandoffExchangeResponse{}, NewHTTPError(status, code, msg, nil, nil)
	}

	var out officialHandoffExchangeResponse
	if err := json.Unmarshal(bodyBytes, &out); err != nil {
		return officialHandoffExchangeResponse{}, NewHTTPError(http.StatusBadGateway, "official_invalid_response", "invalid JSON from Tinadec Official server", nil, err)
	}
	if strings.TrimSpace(out.User.ID) == "" || strings.TrimSpace(out.ChannelTicket) == "" {
		return officialHandoffExchangeResponse{}, NewHTTPError(http.StatusBadGateway, "official_invalid_response", "incomplete official exchange payload", nil, nil)
	}
	return out, nil
}

func (s *Server) upsertOfficialLocalUser(ctx context.Context, dto protocol.UserDto, active bool) (store.UserRecord, error) {
	nowMs := s.clock()
	handle := strings.TrimSpace(dto.Handle)
	if handle == "" {
		handle = dto.ID
	}
	displayName := strings.TrimSpace(dto.DisplayName)
	if displayName == "" {
		displayName = handle
	}
	avatarURL := strings.TrimSpace(dto.AvatarURL)
	email := strings.ToLower(strings.TrimSpace(dto.Email))
	if email == "" {
		email = fmt.Sprintf("%s@official.tinadec.invalid", dto.ID)
	}
	desiredState := protocol.UserStateActive
	if !active {
		desiredState = protocol.UserStateSuspended
	}

	if existing, err := s.store.GetUserByID(ctx, dto.ID); err == nil {
		patch := store.UserProfilePatch{
			DisplayName: &displayName,
		}
		if avatarURL != "" {
			patch.AvatarURL = &avatarURL
		}
		if updated, uErr := s.store.UpdateUserProfile(ctx, existing.ID, patch, nowMs); uErr == nil {
			existing = updated
		}
		if active && existing.State == protocol.UserStateSuspended {
			if db := s.sqlDB(); db != nil {
				_, _ = db.ExecContext(ctx, `UPDATE local_users SET state = 'active', updated_at = ? WHERE id = ?`, nowMs, existing.ID)
				existing.State = protocol.UserStateActive
			}
		}
		return existing, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.UserRecord{}, err
	}

	rec := store.UserRecord{
		ID:            dto.ID,
		Handle:        handle,
		Email:         email,
		EmailVerified: true,
		PasswordHash:  "", // Federated Tinadec Official account: no local password stored.
		DisplayName:   displayName,
		AvatarURL:     avatarURL,
		State:         desiredState,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	}
	created, err := s.store.CreateUser(ctx, rec)
	if err != nil {
		if errors.Is(err, store.ErrDuplicate) || errors.Is(err, store.ErrConflict) {
			// Handle/email collision with another local record: disambiguate local handle/email while preserving global Official usr_* ID.
			suffix := dto.ID
			if len(suffix) > 8 {
				suffix = suffix[len(suffix)-8:]
			}
			rec.Handle = handle + "_" + suffix
			rec.Email = fmt.Sprintf("%s@official.tinadec.invalid", dto.ID)
			return s.store.CreateUser(ctx, rec)
		}
		return store.UserRecord{}, err
	}
	return created, nil
}

func (s *Server) handleSelfhostOfficialBind(w http.ResponseWriter, r *http.Request) {
	if s.mode != protocol.HostModeSelfhost {
		WriteProblem(w, http.StatusNotFound, "not_found", "setup/official-bind is only available on denv-selfhost", GetRequestID(r.Context()), nil)
		return
	}
	ctx := r.Context()
	if _, err := s.store.GetSingletonChannel(ctx); err == nil {
		WriteProblem(w, http.StatusConflict, "singleton_channel_locked", "server is already initialized", GetRequestID(ctx), nil)
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		WriteProblemDetails(w, r, err)
		return
	}

	officialURL := s.resolvedOfficialURL(ctx)
	if officialURL == "" {
		WriteProblem(w, http.StatusBadRequest, "official_url_not_configured", "DENV_OFFICIAL_URL is not configured on this selfhost instance", GetRequestID(ctx), nil)
		return
	}

	var req struct {
		Code               string              `json:"code"`
		WorkspaceName      string              `json:"workspace_name"`
		Description        string              `json:"description"`
		RegistrationPolicy string              `json:"registration_policy"`
		DeviceID           string              `json:"device_id"`
		DeviceName         string              `json:"device_name"`
		ClientKind         protocol.ClientKind `json:"client_kind"`
	}
	if err := decodeJSONBody(r, &req, 1<<20); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "official authorization code is required", nil, nil))
		return
	}
	wsName := strings.TrimSpace(req.WorkspaceName)
	if wsName == "" {
		wsName = "Tinadec Workspace"
	}
	regPolicy := strings.TrimSpace(req.RegistrationPolicy)
	if regPolicy == "" {
		regPolicy = "open"
	}
	if !isValidRegistrationPolicy(regPolicy) {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "registration_policy must be open, invite_only, or approval_required", nil, nil))
		return
	}

	instPub := ""
	if s.gate != nil {
		instPub = s.gate.InstancePubkeyHex()
	}

	exResp, err := s.callOfficialHandoffExchange(ctx, officialURL, officialHandoffExchangeRequest{
		Code:              strings.TrimSpace(req.Code),
		Intent:            officialIntentSetup,
		InstancePubkeyHex: instPub,
		WorkspaceName:     wsName,
		Description:       strings.TrimSpace(req.Description),
		EndpointURL:       requestServerURL(r, s.issuerURL),
	})
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	if exResp.Channel == nil || strings.TrimSpace(exResp.Channel.ID) == "" || strings.TrimSpace(exResp.ChannelSecret) == "" {
		WriteProblem(w, http.StatusBadGateway, "official_bind_failed", "official server did not return registered channel credentials", GetRequestID(ctx), nil)
		return
	}

	// Refresh Official JWKS and cryptographically verify the official-issued ChannelTicket.
	if s.jwksMgr != nil {
		_, _ = s.jwksMgr.Refresh(ctx, true)
	}
	principal, err := s.authProv.AuthenticateChannelTicket(ctx, exResp.ChannelTicket, exResp.Channel.ID)
	if err != nil || principal.UserID != exResp.User.ID {
		WriteProblem(w, http.StatusUnauthorized, "official_ticket_invalid", "failed to verify Official ChannelTicket signature", GetRequestID(ctx), nil)
		return
	}

	userRec, err := s.upsertOfficialLocalUser(ctx, exResp.User, true)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	desc := strings.TrimSpace(req.Description)
	chID := exResp.Channel.ID
	chSecret := exResp.ChannelSecret
	actResp, err := s.gate.SetupActivate(ctx, userRec.ID, protocol.SetupActivateRequest{
		Mode:          protocol.SetupActivateModeOfficialBind,
		ChannelID:     &chID,
		ChannelSecret: &chSecret,
		OfficialURL:   &officialURL,
		Name:          &wsName,
		Description:   &desc,
	})
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	nowMs := s.clock()
	_ = s.store.SetInstanceKV(ctx, kvKeyRegistrationPolicy, regPolicy, nowMs)
	if db := s.sqlDB(); db != nil {
		_, _ = db.ExecContext(ctx,
			`UPDATE channel_members SET handle = ?, display_name = ?, avatar_url = ?, updated_at = ? WHERE channel_id = ? AND user_id = ?`,
			userRec.Handle, userRec.DisplayName, userRec.AvatarURL, nowMs, actResp.Channel.ID, userRec.ID,
		)
	}

	authResp, err := s.builtInAuth.IssueOfficialSSOSession(ctx, userRec, req.DeviceID, req.DeviceName, req.ClientKind, actResp.Channel.ID)
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	s.recordSessionClientInfo(r, authResp.AccessToken)

	WriteJSON(w, http.StatusCreated, map[string]any{
		"access_token":        authResp.AccessToken,
		"refresh_token":       authResp.RefreshToken,
		"expires_in":          authResp.ExpiresIn,
		"user":                authResp.User,
		"channel":             actResp.Channel,
		"policy":              actResp.Policy,
		"registration_policy": regPolicy,
		"official_url":        officialURL,
		"space_id":            actResp.Channel.ID,
	})
}

func (s *Server) handleSelfhostOfficialExchange(w http.ResponseWriter, r *http.Request) {
	if s.mode != protocol.HostModeSelfhost {
		WriteProblem(w, http.StatusNotFound, "not_found", "auth/official/exchange is only available on denv-selfhost", GetRequestID(r.Context()), nil)
		return
	}
	ctx := r.Context()
	ch, err := s.store.GetSingletonChannel(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			WriteProblem(w, http.StatusPreconditionFailed, "server_not_initialized", "selfhost workspace must be bound to an official account first", GetRequestID(ctx), nil)
			return
		}
		WriteProblemDetails(w, r, err)
		return
	}

	officialURL := s.resolvedOfficialURL(ctx)
	if officialURL == "" {
		WriteProblem(w, http.StatusBadRequest, "official_url_not_configured", "DENV_OFFICIAL_URL is not configured on this selfhost instance", GetRequestID(ctx), nil)
		return
	}

	var req struct {
		Code       string              `json:"code"`
		InviteCode string              `json:"invite_code,omitempty"`
		Note       string              `json:"note,omitempty"`
		DeviceID   string              `json:"device_id,omitempty"`
		DeviceName string              `json:"device_name,omitempty"`
		ClientKind protocol.ClientKind `json:"client_kind,omitempty"`
	}
	if err := decodeJSONBody(r, &req, 1<<20); err != nil {
		WriteProblemDetails(w, r, err)
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "official authorization code is required", nil, nil))
		return
	}

	exResp, err := s.callOfficialHandoffExchange(ctx, officialURL, officialHandoffExchangeRequest{
		Code:      strings.TrimSpace(req.Code),
		Intent:    officialIntentLogin,
		ChannelID: ch.ID,
	})
	if err != nil {
		WriteProblemDetails(w, r, err)
		return
	}

	principal, err := s.authProv.AuthenticateChannelTicket(ctx, exResp.ChannelTicket, ch.ID)
	if err != nil && s.jwksMgr != nil {
		_, _ = s.jwksMgr.Refresh(ctx, true)
		principal, err = s.authProv.AuthenticateChannelTicket(ctx, exResp.ChannelTicket, ch.ID)
	}
	if err != nil || principal.UserID != exResp.User.ID {
		WriteProblem(w, http.StatusUnauthorized, "official_ticket_invalid", "failed to verify Official ChannelTicket signature", GetRequestID(ctx), nil)
		return
	}

	// Check if user is already a member of this workspace.
	if _, memErr := s.store.GetChannelMember(ctx, ch.ID, exResp.User.ID); memErr == nil {
		userRec, uErr := s.upsertOfficialLocalUser(ctx, exResp.User, true)
		if uErr != nil {
			WriteProblemDetails(w, r, uErr)
			return
		}
		authResp, aErr := s.builtInAuth.IssueOfficialSSOSession(ctx, userRec, req.DeviceID, req.DeviceName, req.ClientKind, ch.ID)
		if aErr != nil {
			WriteProblemDetails(w, r, aErr)
			return
		}
		s.recordSessionClientInfo(r, authResp.AccessToken)
		WriteJSON(w, http.StatusOK, map[string]any{
			"access_token":  authResp.AccessToken,
			"refresh_token": authResp.RefreshToken,
			"expires_in":    authResp.ExpiresIn,
			"user":          authResp.User,
			"channel":       ch.ToDto(),
			"space_id":      ch.ID,
			"official_url":  officialURL,
		})
		return
	} else if !errors.Is(memErr, store.ErrNotFound) {
		WriteProblemDetails(w, r, memErr)
		return
	}

	// New member joining this workspace using their Tinadec Official account.
	inviteCode := strings.TrimSpace(req.InviteCode)
	note := strings.TrimSpace(req.Note)
	regPolicy := s.getRegistrationPolicy(ctx)
	nowMs := s.clock()

	targetRole := protocol.BaseRoleMember
	var inviteID string
	var inviteCodePtr *string
	requireApproval := false

	if inviteCode != "" {
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "invites require SQL store", GetRequestID(ctx), nil)
			return
		}
		var (
			invID          string
			invRole        string
			invMaxUses     sql.NullInt64
			invUsesCount   int
			invExpiresAt   *int64
			invRevokedAt   *int64
			invReqApproval int
		)
		rowErr := db.QueryRowContext(ctx, `
			SELECT id, default_role, max_uses, uses_count, expires_at, revoked_at, require_approval
			FROM invites
			WHERE channel_id = ? AND (code = ? OR token = ?)`,
			ch.ID, inviteCode, inviteCode,
		).Scan(&invID, &invRole, &invMaxUses, &invUsesCount, &invExpiresAt, &invRevokedAt, &invReqApproval)
		if rowErr != nil {
			WriteProblem(w, http.StatusNotFound, "invite_not_found", "invite code is invalid", GetRequestID(ctx), nil)
			return
		}
		if invRevokedAt != nil && *invRevokedAt > 0 {
			WriteProblem(w, http.StatusGone, "invite_revoked", "invite code has been revoked", GetRequestID(ctx), nil)
			return
		}
		if invExpiresAt != nil && *invExpiresAt > 0 && nowMs > *invExpiresAt {
			WriteProblem(w, http.StatusGone, "invite_expired", "invite code has expired", GetRequestID(ctx), nil)
			return
		}
		if invMaxUses.Valid && invMaxUses.Int64 > 0 && int64(invUsesCount) >= invMaxUses.Int64 {
			WriteProblem(w, http.StatusGone, "invite_exhausted", "invite code has reached its usage limit", GetRequestID(ctx), nil)
			return
		}
		inviteID = invID
		inviteCodePtr = &inviteCode
		if invRole == "guest" {
			targetRole = protocol.BaseRoleGuest
		} else if invRole == "admin" {
			targetRole = protocol.BaseRoleAdmin
		}
		requireApproval = invReqApproval != 0
	} else {
		switch regPolicy {
		case "invite_only":
			WriteProblem(w, http.StatusForbidden, "invite_required", "this workspace requires an invite link or 6-digit invite code to join", GetRequestID(ctx), nil)
			return
		case "approval_required":
			requireApproval = true
		}
	}

	if requireApproval {
		userRec, uErr := s.upsertOfficialLocalUser(ctx, exResp.User, false)
		if uErr != nil {
			WriteProblemDetails(w, r, uErr)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "admissions require SQL store", GetRequestID(ctx), nil)
			return
		}
		admID := protocol.NewID("adm_")
		var invIDPtr *string
		if inviteID != "" {
			invIDPtr = &inviteID
		}
		_, insErr := db.ExecContext(ctx, `
			INSERT INTO member_admissions (
				id, channel_id, space_id, user_id, handle, email, display_name,
				invite_id, invite_code, requested_role, note, status, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`,
			admID, ch.ID, ch.ID, userRec.ID, userRec.Handle, userRec.Email, userRec.DisplayName,
			invIDPtr, inviteCodePtr, string(targetRole), note, nowMs,
		)
		if insErr != nil {
			WriteProblemDetails(w, r, insErr)
			return
		}
		if inviteID != "" {
			redID := protocol.NewID("ird_")
			_, _ = db.ExecContext(ctx, `
				INSERT INTO invite_redemptions (
					id, invite_id, channel_id, user_id, user_handle, user_display_name, status, admission_id, redeemed_at
				) VALUES (?, ?, ?, ?, ?, ?, 'pending_approval', ?, ?)`,
				redID, inviteID, ch.ID, userRec.ID, userRec.Handle, userRec.DisplayName, admID, nowMs,
			)
			_, _ = db.ExecContext(ctx, `UPDATE invites SET uses_count = uses_count + 1 WHERE id = ?`, inviteID)
		}
		WriteJSON(w, http.StatusAccepted, map[string]any{
			"status":  "pending_approval",
			"user_id": userRec.ID,
			"admission": AdmissionDTO{
				ID:            admID,
				ChannelID:     ch.ID,
				SpaceID:       ch.ID,
				UserID:        userRec.ID,
				Handle:        userRec.Handle,
				Email:         userRec.Email,
				DisplayName:   userRec.DisplayName,
				InviteID:      invIDPtr,
				InviteCode:    inviteCodePtr,
				RequestedRole: string(targetRole),
				Note:          note,
				Status:        "pending",
				CreatedAt:     nowMs,
			},
		})
		return
	}

	// Admitted immediately: upsert Official user and enroll in channel with quota check.
	userRec, uErr := s.upsertOfficialLocalUser(ctx, exResp.User, true)
	if uErr != nil {
		WriteProblemDetails(w, r, uErr)
		return
	}
	maxMembers := int32(0)
	if s.gate != nil {
		maxMembers = s.gate.MaxMembers(ctx)
	}
	if _, _, joinErr := s.store.JoinChannelWithQuotaCheck(ctx, ch.ID, "", store.ChannelMemberRecord{
		ChannelID:   ch.ID,
		UserID:      userRec.ID,
		Handle:      userRec.Handle,
		DisplayName: userRec.DisplayName,
		AvatarURL:   userRec.AvatarURL,
		BaseRole:    targetRole,
		JoinedAt:    nowMs,
		UpdatedAt:   nowMs,
	}, maxMembers, nowMs); joinErr != nil {
		WriteProblemDetails(w, r, joinErr)
		return
	}
	if inviteID != "" {
		if db := s.sqlDB(); db != nil {
			redID := protocol.NewID("ird_")
			_, _ = db.ExecContext(ctx, `
				INSERT INTO invite_redemptions (
					id, invite_id, channel_id, user_id, user_handle, user_display_name, status, redeemed_at
				) VALUES (?, ?, ?, ?, ?, ?, 'joined', ?)`,
				redID, inviteID, ch.ID, userRec.ID, userRec.Handle, userRec.DisplayName, nowMs,
			)
			_, _ = db.ExecContext(ctx, `UPDATE invites SET uses_count = uses_count + 1 WHERE id = ?`, inviteID)
		}
	}

	authResp, aErr := s.builtInAuth.IssueOfficialSSOSession(ctx, userRec, req.DeviceID, req.DeviceName, req.ClientKind, ch.ID)
	if aErr != nil {
		WriteProblemDetails(w, r, aErr)
		return
	}
	s.recordSessionClientInfo(r, authResp.AccessToken)
	WriteJSON(w, http.StatusOK, map[string]any{
		"access_token":  authResp.AccessToken,
		"refresh_token": authResp.RefreshToken,
		"expires_in":    authResp.ExpiresIn,
		"user":          authResp.User,
		"channel":       ch.ToDto(),
		"space_id":      ch.ID,
		"official_url":  officialURL,
	})
}
