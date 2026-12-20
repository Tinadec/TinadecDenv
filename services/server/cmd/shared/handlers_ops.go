package shared

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type opsUserItem struct {
	ID            string             `json:"id"`
	Handle        string             `json:"handle"`
	Email         string             `json:"email"`
	EmailVerified bool               `json:"email_verified"`
	DisplayName   string             `json:"display_name"`
	AvatarURL     string             `json:"avatar_url"`
	StatusText    string             `json:"status_text"`
	State         protocol.UserState `json:"state"`
	GitHubLinked  bool               `json:"github_linked"`
	GitHubSubject string             `json:"github_subject,omitempty"`
	IsOpsAdmin    bool               `json:"is_ops_admin"`
	OwnedChannels int                `json:"owned_channels"`
	CreatedAt     int64              `json:"created_at"`
	UpdatedAt     int64              `json:"updated_at"`
}

type opsChannelItem struct {
	ID                string            `json:"id"`
	OwnerUserID       string            `json:"owner_user_id"`
	OwnerHandle       string            `json:"owner_handle,omitempty"`
	OwnerDisplayName  string            `json:"owner_display_name,omitempty"`
	OwnerEmail        string            `json:"owner_email,omitempty"`
	OwnerAvatarURL    string            `json:"owner_avatar_url,omitempty"`
	HostMode          protocol.HostMode `json:"host_mode"`
	Name              string            `json:"name"`
	Description       string            `json:"description"`
	EndpointURL       string            `json:"endpoint_url"`
	IsPublicListed    bool              `json:"is_public_listed"`
	InstancePubkeyHex string            `json:"instance_pubkey_hex"`
	PlanTier          protocol.PlanTier `json:"plan_tier"`
	MaxMembers        int32             `json:"max_members"`
	MaxWorkerDevices  int32             `json:"max_worker_devices"`
	RelayEnabled      bool              `json:"relay_enabled"`
	AllowLocalAuth    bool              `json:"allow_local_auth"`
	GraceDays         int32             `json:"grace_days"`
	LicenseExpiresAt  *int64            `json:"license_expires_at,omitempty"`
	ReportedMembers   int32             `json:"reported_members"`
	ReportedWorkers   int32             `json:"reported_workers"`
	LastHeartbeatAt   *int64            `json:"last_heartbeat_at,omitempty"`
	Online            bool              `json:"online"`
	CreatedAt         int64             `json:"created_at"`
	UpdatedAt         int64             `json:"updated_at"`
}

func (s *Server) isAvatarManagedByGitHub(ctx context.Context) bool {
	if s.mode == protocol.HostModeOfficialCloud {
		return s.isOfficialGitHubOnly() || s.githubAuth.Enabled()
	}
	if s.mode == protocol.HostModeSelfhost {
		return s.officialAuthRequired(ctx)
	}
	return false
}

func (s *Server) isOpsAdminIdentifierMatch(userID, handle, email string) bool {
	if s.mode != protocol.HostModeOfficialCloud || len(s.opsAdminIdentifiers) == 0 {
		return false
	}
	candidates := []string{
		strings.ToLower(strings.TrimSpace(userID)),
		strings.ToLower(strings.TrimPrefix(strings.TrimSpace(handle), "@")),
		strings.ToLower(strings.TrimSpace(email)),
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if _, ok := s.opsAdminIdentifiers[c]; ok {
			return true
		}
	}
	return false
}

func (s *Server) isOpsAdmin(ctx context.Context, p auth.Principal) bool {
	if s.mode != protocol.HostModeOfficialCloud || len(s.opsAdminIdentifiers) == 0 {
		return false
	}
	if s.isOpsAdminIdentifierMatch(p.UserID, p.Handle, "") {
		return true
	}
	if uRec, err := s.store.GetUserByID(ctx, p.UserID); err == nil {
		return s.isOpsAdminIdentifierMatch(uRec.ID, uRec.Handle, uRec.Email)
	}
	return false
}

func (s *Server) requireOpsAdmin(next func(http.ResponseWriter, *http.Request, auth.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.mode != protocol.HostModeOfficialCloud {
			WriteProblem(w, http.StatusNotFound, "not_found", "Official ops endpoints are only available on denv-official", GetRequestID(r.Context()), nil)
			return
		}
		principal, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if !s.isOpsAdmin(r.Context(), principal) {
			WriteProblem(w, http.StatusForbidden, "ops_admin_required", "Super admin privilege is required for this operation", GetRequestID(r.Context()), nil)
			return
		}
		next(w, r, principal)
	}
}

func (s *Server) licensePubkeyHex() string {
	if len(s.licensePrivKey) == ed25519.PrivateKeySize {
		if pub, ok := s.licensePrivKey.Public().(ed25519.PublicKey); ok {
			return hex.EncodeToString(pub)
		}
	}
	return ""
}

func registerOpsRoutes(mux *http.ServeMux, s *Server) {
	if s.mode != protocol.HostModeOfficialCloud {
		return
	}

	// Authenticated Official user: list my own registered selfhost/cloud instances.
	mux.HandleFunc("GET /api/v1/official/my-channels", func(w http.ResponseWriter, r *http.Request) {
		principal, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		items, err := s.listOfficialChannels(r.Context(), principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"channels": items,
		})
	})

	// Super Admin: platform overview KPIs and signing metadata.
	mux.HandleFunc("GET /api/v1/ops/overview", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		users, err := s.listOfficialUsers(r.Context(), "")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		channels, err := s.listOfficialChannels(r.Context(), "")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		activeUsers := 0
		suspendedUsers := 0
		opsAdminUsers := 0
		for _, u := range users {
			if u.State == protocol.UserStateActive {
				activeUsers++
			} else {
				suspendedUsers++
			}
			if u.IsOpsAdmin {
				opsAdminUsers++
			}
		}

		selfhostChannels := 0
		onlineChannels := 0
		paidChannels := 0
		for _, ch := range channels {
			if ch.HostMode == protocol.HostModeSelfhost {
				selfhostChannels++
			}
			if ch.Online {
				onlineChannels++
			}
			if ch.PlanTier != "" && ch.PlanTier != protocol.PlanTierFree {
				paidChannels++
			}
		}

		var adminDto protocol.UserDto
		if uRec, uErr := s.store.GetUserByID(r.Context(), p.UserID); uErr == nil {
			adminDto = uRec.ToDto()
		} else {
			adminDto = protocol.UserDto{
				ID:          p.UserID,
				Handle:      p.Handle,
				DisplayName: p.DisplayName,
				AvatarURL:   p.AvatarURL,
				State:       protocol.UserStateActive,
			}
		}

		WriteJSON(w, http.StatusOK, map[string]any{
			"service":               s.serviceName,
			"issuer_url":            requestServerURL(r, s.issuerURL),
			"official_auth_mode":    s.resolvedOfficialAuthMode(),
			"github_auth_enabled":   s.githubAuth.Enabled(),
			"avatar_locked":         s.isAvatarManagedByGitHub(r.Context()),
			"license_pubkey_hex":    s.licensePubkeyHex(),
			"license_key_id":        s.licenseKeyID,
			"ops_admins_configured": len(s.opsAdminIdentifiers),
			"current_admin":         adminDto,
			"stats": map[string]any{
				"total_users":       len(users),
				"active_users":      activeUsers,
				"suspended_users":   suspendedUsers,
				"ops_admin_users":   opsAdminUsers,
				"total_channels":    len(channels),
				"selfhost_channels": selfhostChannels,
				"online_channels":   onlineChannels,
				"paid_channels":     paidChannels,
			},
		})
	}))

	// Super Admin: list all Official accounts.
	mux.HandleFunc("GET /api/v1/ops/users", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		users, err := s.listOfficialUsers(r.Context(), q)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"users": users,
		})
	}))

	// Super Admin: suspend or reactivate an Official account.
	mux.HandleFunc("PATCH /api/v1/ops/users/{id}/state", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		targetID := strings.TrimSpace(r.PathValue("id"))
		if targetID == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "user id is required", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			State protocol.UserState `json:"state"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.State != protocol.UserStateActive && req.State != protocol.UserStateSuspended {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "state must be 'active' or 'suspended'", GetRequestID(r.Context()), nil)
			return
		}
		if targetID == p.UserID && req.State != protocol.UserStateActive {
			WriteProblem(w, http.StatusConflict, "cannot_suspend_self", "You cannot suspend your own super admin account", GetRequestID(r.Context()), nil)
			return
		}
		updated, err := s.updateOfficialUserState(r.Context(), targetID, req.State)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"user": updated,
		})
	}))

	// Super Admin: list all registered selfhost/cloud channels.
	mux.HandleFunc("GET /api/v1/ops/channels", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		items, err := s.listOfficialChannels(r.Context(), "")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"channels": items,
		})
	}))

	// Super Admin: update plan entitlement for any registered channel.
	mux.HandleFunc("PUT /api/v1/ops/channels/{id}/entitlement", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		channelID := strings.TrimSpace(r.PathValue("id"))
		if channelID == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "channel id is required", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			PlanTier         protocol.PlanTier `json:"plan_tier"`
			MaxMembers       int32             `json:"max_members"`
			MaxWorkerDevices int32             `json:"max_worker_devices"`
			RelayEnabled     bool              `json:"relay_enabled"`
			AllowLocalAuth   bool              `json:"allow_local_auth"`
			GraceDays        int32             `json:"grace_days"`
			LicenseExpiresAt *int64            `json:"license_expires_at,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		switch strings.ToLower(strings.TrimSpace(string(req.PlanTier))) {
		case "pro":
			req.PlanTier = protocol.PlanTierProExpanded
		case "enterprise":
			req.PlanTier = protocol.PlanTierEnterpriseCustom
		}
		if !req.PlanTier.Valid() {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "plan_tier must be free, pro_expanded, or enterprise_custom", GetRequestID(r.Context()), nil)
			return
		}
		if req.MaxMembers <= 0 {
			req.MaxMembers = license.DefaultFreeMaxMembers
		}
		if req.MaxWorkerDevices <= 0 {
			req.MaxWorkerDevices = license.DefaultFreeMaxWorkerDevices
		}
		if req.GraceDays <= 0 {
			req.GraceDays = license.DefaultGraceDays
		}

		updated, err := s.store.EntitleRegisteredChannel(
			r.Context(),
			channelID,
			req.PlanTier,
			req.MaxMembers,
			req.MaxWorkerDevices,
			req.RelayEnabled,
			req.AllowLocalAuth,
			req.GraceDays,
			req.LicenseExpiresAt,
			s.clock(),
		)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"channel": s.toOpsChannelItem(updated, "", "", "", ""),
		})
	}))

	// Super Admin: issue signed offline .denv-license JSON for an entitled channel.
	mux.HandleFunc("POST /api/v1/ops/channels/{id}/license-file", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		channelID := strings.TrimSpace(r.PathValue("id"))
		if channelID == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "channel id is required", GetRequestID(r.Context()), nil)
			return
		}
		if len(s.licensePrivKey) != ed25519.PrivateKeySize {
			WriteProblem(w, http.StatusServiceUnavailable, "license_key_not_configured", "Official Ed25519 license signing key is not configured", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			InstancePubkeyHex string `json:"instance_pubkey_hex,omitempty"`
		}
		_ = decodeJSONBody(r, &req, 64<<10)

		reg, err := s.store.GetRegisteredChannel(r.Context(), channelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		pol, err := license.IssueOfflineLicenseFile(reg, strings.TrimSpace(req.InstancePubkeyHex), s.clock(), s.licensePrivKey, s.licenseKeyID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, pol)
	}))
}

func (s *Server) toOpsChannelItem(rec store.RegisteredChannelRecord, ownerHandle, ownerDisplayName, ownerEmail, ownerAvatar string) opsChannelItem {
	nowMs := s.clock()
	online := false
	if rec.LastHeartbeatAt != nil && nowMs-*rec.LastHeartbeatAt <= (15*time.Minute).Milliseconds() {
		online = true
	}
	return opsChannelItem{
		ID:                rec.ID,
		OwnerUserID:       rec.OwnerUserID,
		OwnerHandle:       ownerHandle,
		OwnerDisplayName:  ownerDisplayName,
		OwnerEmail:        ownerEmail,
		OwnerAvatarURL:    ownerAvatar,
		HostMode:          rec.HostMode,
		Name:              rec.Name,
		Description:       rec.Description,
		EndpointURL:       rec.EndpointURL,
		IsPublicListed:    rec.IsPublicListed,
		InstancePubkeyHex: rec.InstancePubkeyHex,
		PlanTier:          rec.PlanTier,
		MaxMembers:        rec.MaxMembers,
		MaxWorkerDevices:  rec.MaxWorkerDevices,
		RelayEnabled:      rec.RelayEnabled,
		AllowLocalAuth:    rec.AllowLocalAuth,
		GraceDays:         rec.GraceDays,
		LicenseExpiresAt:  rec.LicenseExpiresAt,
		ReportedMembers:   rec.ReportedMembers,
		ReportedWorkers:   rec.ReportedWorkers,
		LastHeartbeatAt:   rec.LastHeartbeatAt,
		Online:            online,
		CreatedAt:         rec.CreatedAt,
		UpdatedAt:         rec.UpdatedAt,
	}
}

func (s *Server) listOfficialUsers(ctx context.Context, query string) ([]opsUserItem, error) {
	items := []opsUserItem{}
	pattern := "%" + strings.ToLower(strings.TrimSpace(query)) + "%"

	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT
				u.id, u.handle, u.email, u.email_verified, u.display_name, u.avatar_url, u.status_text, u.state,
				u.created_at, u.updated_at,
				COALESCE((SELECT s.subject FROM user_sso_identities s WHERE s.user_id = u.id AND s.provider = 'github' LIMIT 1), '') AS github_subject,
				(SELECT COUNT(*) FROM registered_channels rc WHERE rc.owner_user_id = u.id) AS owned_channels
			FROM users u
			WHERE ($1 = '%%' OR LOWER(u.handle) LIKE $1 OR LOWER(u.display_name) LIKE $1 OR LOWER(u.email) LIKE $1 OR LOWER(u.id) LIKE $1)
			ORDER BY u.created_at DESC
			LIMIT 500`, pattern)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var it opsUserItem
			var state string
			if err := rows.Scan(
				&it.ID, &it.Handle, &it.Email, &it.EmailVerified, &it.DisplayName, &it.AvatarURL, &it.StatusText, &state,
				&it.CreatedAt, &it.UpdatedAt, &it.GitHubSubject, &it.OwnedChannels,
			); err != nil {
				return nil, err
			}
			it.State = protocol.UserState(state)
			it.GitHubLinked = strings.TrimSpace(it.GitHubSubject) != ""
			it.IsOpsAdmin = s.isOpsAdminIdentifierMatch(it.ID, it.Handle, it.Email)
			items = append(items, it)
		}
		return items, rows.Err()
	}

	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT
				u.id, u.handle, u.email, u.email_verified, u.display_name, u.avatar_url, u.status_text, u.state,
				u.created_at, u.updated_at,
				COALESCE((SELECT s.subject FROM local_user_sso_identities s WHERE s.user_id = u.id AND s.provider = 'github' LIMIT 1), '') AS github_subject,
				(SELECT COUNT(*) FROM registered_channels rc WHERE rc.owner_user_id = u.id) AS owned_channels
			FROM local_users u
			WHERE (? = '%%' OR LOWER(u.handle) LIKE ? OR LOWER(u.display_name) LIKE ? OR LOWER(u.email) LIKE ? OR LOWER(u.id) LIKE ?)
			ORDER BY u.created_at DESC
			LIMIT 500`, pattern, pattern, pattern, pattern, pattern)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var it opsUserItem
			var emailVerifiedInt int
			var state string
			if err := rows.Scan(
				&it.ID, &it.Handle, &it.Email, &emailVerifiedInt, &it.DisplayName, &it.AvatarURL, &it.StatusText, &state,
				&it.CreatedAt, &it.UpdatedAt, &it.GitHubSubject, &it.OwnedChannels,
			); err != nil {
				return nil, err
			}
			it.EmailVerified = emailVerifiedInt != 0
			it.State = protocol.UserState(state)
			it.GitHubLinked = strings.TrimSpace(it.GitHubSubject) != ""
			it.IsOpsAdmin = s.isOpsAdminIdentifierMatch(it.ID, it.Handle, it.Email)
			items = append(items, it)
		}
		return items, rows.Err()
	}

	return items, nil
}

func (s *Server) updateOfficialUserState(ctx context.Context, userID string, nextState protocol.UserState) (opsUserItem, error) {
	nowMs := s.clock()
	if pool := s.pgPool(); pool != nil {
		tag, err := pool.Exec(ctx, `UPDATE users SET state = $1, updated_at = $2 WHERE id = $3`, string(nextState), nowMs, userID)
		if err != nil {
			return opsUserItem{}, err
		}
		if tag.RowsAffected() == 0 {
			return opsUserItem{}, store.ErrNotFound
		}
	} else if db := s.sqlDB(); db != nil {
		res, err := db.ExecContext(ctx, `UPDATE local_users SET state = ?, updated_at = ? WHERE id = ?`, string(nextState), nowMs, userID)
		if err != nil {
			return opsUserItem{}, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return opsUserItem{}, store.ErrNotFound
		}
	} else {
		return opsUserItem{}, store.ErrNotFound
	}

	users, err := s.listOfficialUsers(ctx, userID)
	if err != nil {
		return opsUserItem{}, err
	}
	for _, u := range users {
		if u.ID == userID {
			return u, nil
		}
	}
	return opsUserItem{}, errors.New("updated user not found")
}

func (s *Server) listOfficialChannels(ctx context.Context, ownerUserID string) ([]opsChannelItem, error) {
	items := []opsChannelItem{}
	ownerFilter := strings.TrimSpace(ownerUserID)

	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT
				rc.id, rc.owner_user_id, rc.host_mode, rc.name, rc.description, rc.endpoint_url, rc.is_public_listed,
				rc.instance_pubkey_hex, rc.plan_tier, rc.max_members, rc.max_worker_devices,
				rc.relay_enabled, rc.allow_local_auth, rc.grace_days, rc.license_expires_at,
				rc.reported_members, rc.reported_workers, rc.last_heartbeat_at, rc.created_at, rc.updated_at,
				COALESCE(u.handle, ''), COALESCE(u.display_name, ''), COALESCE(u.email, ''), COALESCE(u.avatar_url, '')
			FROM registered_channels rc
			LEFT JOIN users u ON u.id = rc.owner_user_id
			WHERE ($1 = '' OR rc.owner_user_id = $1)
			ORDER BY rc.created_at DESC
			LIMIT 500`, ownerFilter)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				rec                                                 store.RegisteredChannelRecord
				hostMode, planTier                                  string
				licenseExpiresAt, lastHeartbeatAt                   sql.NullInt64
				ownerHandle, ownerDisplayName, ownerEmail, ownerAva string
			)
			if err := rows.Scan(
				&rec.ID, &rec.OwnerUserID, &hostMode, &rec.Name, &rec.Description, &rec.EndpointURL, &rec.IsPublicListed,
				&rec.InstancePubkeyHex, &planTier, &rec.MaxMembers, &rec.MaxWorkerDevices,
				&rec.RelayEnabled, &rec.AllowLocalAuth, &rec.GraceDays, &licenseExpiresAt,
				&rec.ReportedMembers, &rec.ReportedWorkers, &lastHeartbeatAt, &rec.CreatedAt, &rec.UpdatedAt,
				&ownerHandle, &ownerDisplayName, &ownerEmail, &ownerAva,
			); err != nil {
				return nil, err
			}
			rec.HostMode = protocol.HostMode(hostMode)
			rec.PlanTier = protocol.PlanTier(planTier)
			if licenseExpiresAt.Valid {
				v := licenseExpiresAt.Int64
				rec.LicenseExpiresAt = &v
			}
			if lastHeartbeatAt.Valid {
				v := lastHeartbeatAt.Int64
				rec.LastHeartbeatAt = &v
			}
			items = append(items, s.toOpsChannelItem(rec, ownerHandle, ownerDisplayName, ownerEmail, ownerAva))
		}
		return items, rows.Err()
	}

	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT
				rc.id, rc.owner_user_id, rc.host_mode, rc.name, rc.description, rc.endpoint_url, rc.is_public_listed,
				rc.instance_pubkey_hex, rc.plan_tier, rc.max_members, rc.max_worker_devices,
				rc.relay_enabled, rc.allow_local_auth, rc.grace_days, rc.license_expires_at,
				rc.reported_members, rc.reported_workers, rc.last_heartbeat_at, rc.created_at, rc.updated_at,
				COALESCE(u.handle, ''), COALESCE(u.display_name, ''), COALESCE(u.email, ''), COALESCE(u.avatar_url, '')
			FROM registered_channels rc
			LEFT JOIN local_users u ON u.id = rc.owner_user_id
			WHERE (? = '' OR rc.owner_user_id = ?)
			ORDER BY rc.created_at DESC
			LIMIT 500`, ownerFilter, ownerFilter)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				rec                                                 store.RegisteredChannelRecord
				hostMode, planTier                                  string
				isPublicInt, relayInt, allowLocalInt                int
				licenseExpiresAt, lastHeartbeatAt                   sql.NullInt64
				ownerHandle, ownerDisplayName, ownerEmail, ownerAva string
			)
			if err := rows.Scan(
				&rec.ID, &rec.OwnerUserID, &hostMode, &rec.Name, &rec.Description, &rec.EndpointURL, &isPublicInt,
				&rec.InstancePubkeyHex, &planTier, &rec.MaxMembers, &rec.MaxWorkerDevices,
				&relayInt, &allowLocalInt, &rec.GraceDays, &licenseExpiresAt,
				&rec.ReportedMembers, &rec.ReportedWorkers, &lastHeartbeatAt, &rec.CreatedAt, &rec.UpdatedAt,
				&ownerHandle, &ownerDisplayName, &ownerEmail, &ownerAva,
			); err != nil {
				return nil, err
			}
			rec.HostMode = protocol.HostMode(hostMode)
			rec.PlanTier = protocol.PlanTier(planTier)
			rec.IsPublicListed = isPublicInt != 0
			rec.RelayEnabled = relayInt != 0
			rec.AllowLocalAuth = allowLocalInt != 0
			if licenseExpiresAt.Valid {
				v := licenseExpiresAt.Int64
				rec.LicenseExpiresAt = &v
			}
			if lastHeartbeatAt.Valid {
				v := lastHeartbeatAt.Int64
				rec.LastHeartbeatAt = &v
			}
			items = append(items, s.toOpsChannelItem(rec, ownerHandle, ownerDisplayName, ownerEmail, ownerAva))
		}
		return items, rows.Err()
	}

	return items, nil
}
