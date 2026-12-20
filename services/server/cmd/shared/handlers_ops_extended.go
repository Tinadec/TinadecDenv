package shared

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// ---- Persistent Ops & Developer Portal Models ----

type cloudHostingPolicy struct {
	FreeCloudWorkspacesPerUser   int   `json:"free_cloud_workspaces_per_user"`
	DefaultMaxMembers            int32 `json:"default_max_members"`
	DefaultMaxWorkers            int32 `json:"default_max_workers"`
	AllowPublicDirectorySelfList bool  `json:"allow_public_directory_self_list"`
}

type authFederationPolicy struct {
	AllowedCallbackDomains []string `json:"allowed_callback_domains"`
	EnforceGitHubAvatar    bool     `json:"enforce_github_avatar"`
}

type networkInfraConfig struct {
	RelayEnabled           bool     `json:"relay_enabled"`
	RelayURL               string   `json:"relay_url"`
	TurnURLs               []string `json:"turn_urls"`
	SfuProvider            string   `json:"sfu_provider"`
	SfuURL                 string   `json:"sfu_url"`
	CloudflareTunnelPreset string   `json:"cloudflare_tunnel_preset"`
	TailscalePreset        string   `json:"tailscale_preset"`
}

type storageMailPushConfig struct {
	BlobDriver            string `json:"blob_driver"`
	S3Endpoint            string `json:"s3_endpoint"`
	S3Bucket              string `json:"s3_bucket"`
	S3Region              string `json:"s3_region"`
	S3AccessKeyHint       string `json:"s3_access_key_hint"`
	SmtpHost              string `json:"smtp_host"`
	SmtpPort              int    `json:"smtp_port"`
	SmtpFrom              string `json:"smtp_from"`
	SmtpUser              string `json:"smtp_user"`
	WebPushEnabled        bool   `json:"webpush_enabled"`
	WebPushVapidPublicKey string `json:"webpush_vapid_public_key"`
}

type releaseArtifactItem struct {
	Component    string `json:"component"`
	Version      string `json:"version"`
	ReleaseNotes string `json:"release_notes"`
	DownloadURL  string `json:"download_url"`
	PublishedAt  int64  `json:"published_at"`
}

type releaseChannelsConfig struct {
	Channel   string                `json:"channel"`
	Artifacts []releaseArtifactItem `json:"artifacts"`
}

type billingCouponItem struct {
	Code             string `json:"code"`
	PlanTier         string `json:"plan_tier"`
	MaxMembers       int32  `json:"max_members"`
	MaxWorkerDevices int32  `json:"max_worker_devices"`
	DurationDays     int    `json:"duration_days"`
	MaxUses          int    `json:"max_uses"`
	UsedCount        int    `json:"used_count"`
	Enabled          bool   `json:"enabled"`
}

type billingPlatformConfig struct {
	BillingEnabled bool                `json:"billing_enabled"`
	WebhookURL     string              `json:"webhook_url"`
	Coupons        []billingCouponItem `json:"coupons"`
}

type opsAuditLogItem struct {
	ID          string `json:"id"`
	ActorUserID string `json:"actor_user_id"`
	ActorHandle string `json:"actor_handle"`
	ActorIP     string `json:"actor_ip"`
	Action      string `json:"action"`
	TargetKind  string `json:"target_kind"`
	TargetID    string `json:"target_id"`
	BeforeJSON  string `json:"before_json"`
	AfterJSON   string `json:"after_json"`
	CreatedAt   int64  `json:"created_at"`
}

type opsLicenseIssuanceItem struct {
	ID                string `json:"id"`
	ChannelID         string `json:"channel_id"`
	ChannelName       string `json:"channel_name"`
	IssuedByUserID    string `json:"issued_by_user_id"`
	IssuedByHandle    string `json:"issued_by_handle"`
	PlanTier          string `json:"plan_tier"`
	MaxMembers        int32  `json:"max_members"`
	MaxWorkerDevices  int32  `json:"max_worker_devices"`
	ExpiresAt         *int64 `json:"expires_at,omitempty"`
	InstancePubkeyHex string `json:"instance_pubkey_hex"`
	CreatedAt         int64  `json:"created_at"`
}

type officialPersonalTokenItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	TokenPrefix string `json:"token_prefix"`
	Scopes      string `json:"scopes"`
	LastUsedAt  *int64 `json:"last_used_at,omitempty"`
	ExpiresAt   *int64 `json:"expires_at,omitempty"`
	RevokedAt   *int64 `json:"revoked_at,omitempty"`
	CreatedAt   int64  `json:"created_at"`
}

type opsRbacAssignmentItem struct {
	UserID      string `json:"user_id"`
	Handle      string `json:"handle"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
	AvatarURL   string `json:"avatar_url"`
	Role        string `json:"role"`
	Source      string `json:"source"`
	GrantedBy   string `json:"granted_by,omitempty"`
	UpdatedAt   int64  `json:"updated_at"`
}

// ---- Lazy Schema Bootstrap (PostgreSQL + SQLite) ----

func (s *Server) ensureOpsExtendedSchema(ctx context.Context) error {
	s.opsSchemaMu.Lock()
	defer s.opsSchemaMu.Unlock()
	if s.opsSchemaReady {
		return nil
	}

	pgDDL := []string{
		`CREATE TABLE IF NOT EXISTS official_ops_roles (
			user_id TEXT PRIMARY KEY,
			role TEXT NOT NULL,
			granted_by TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS official_ops_audit_logs (
			id TEXT PRIMARY KEY,
			actor_user_id TEXT NOT NULL,
			actor_handle TEXT NOT NULL DEFAULT '',
			actor_ip TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			target_kind TEXT NOT NULL DEFAULT '',
			target_id TEXT NOT NULL DEFAULT '',
			before_json TEXT NOT NULL DEFAULT '',
			after_json TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_official_ops_audit_created ON official_ops_audit_logs(created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS official_license_issuances (
			id TEXT PRIMARY KEY,
			channel_id TEXT NOT NULL,
			channel_name TEXT NOT NULL DEFAULT '',
			issued_by_user_id TEXT NOT NULL,
			issued_by_handle TEXT NOT NULL DEFAULT '',
			plan_tier TEXT NOT NULL,
			max_members INTEGER NOT NULL DEFAULT 0,
			max_worker_devices INTEGER NOT NULL DEFAULT 0,
			expires_at BIGINT,
			instance_pubkey_hex TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_official_license_issuances_created ON official_license_issuances(created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS official_personal_tokens (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			name TEXT NOT NULL,
			token_prefix TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,
			scopes TEXT NOT NULL DEFAULT 'read,write',
			last_used_at BIGINT,
			expires_at BIGINT,
			revoked_at BIGINT,
			created_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_official_pat_user ON official_personal_tokens(user_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS official_platform_settings (
			key TEXT PRIMARY KEY,
			value_json TEXT NOT NULL,
			updated_by TEXT NOT NULL DEFAULT '',
			updated_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS official_channel_meta (
			channel_id TEXT PRIMARY KEY,
			status TEXT NOT NULL DEFAULT 'active',
			default_chat_style TEXT NOT NULL DEFAULT 'bubble',
			updated_at BIGINT NOT NULL
		)`,
	}

	sqliteDDL := []string{
		`CREATE TABLE IF NOT EXISTS official_ops_roles (
			user_id TEXT PRIMARY KEY,
			role TEXT NOT NULL,
			granted_by TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS official_ops_audit_logs (
			id TEXT PRIMARY KEY,
			actor_user_id TEXT NOT NULL,
			actor_handle TEXT NOT NULL DEFAULT '',
			actor_ip TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			target_kind TEXT NOT NULL DEFAULT '',
			target_id TEXT NOT NULL DEFAULT '',
			before_json TEXT NOT NULL DEFAULT '',
			after_json TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_official_ops_audit_created ON official_ops_audit_logs(created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS official_license_issuances (
			id TEXT PRIMARY KEY,
			channel_id TEXT NOT NULL,
			channel_name TEXT NOT NULL DEFAULT '',
			issued_by_user_id TEXT NOT NULL,
			issued_by_handle TEXT NOT NULL DEFAULT '',
			plan_tier TEXT NOT NULL,
			max_members INTEGER NOT NULL DEFAULT 0,
			max_worker_devices INTEGER NOT NULL DEFAULT 0,
			expires_at INTEGER,
			instance_pubkey_hex TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_official_license_issuances_created ON official_license_issuances(created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS official_personal_tokens (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			name TEXT NOT NULL,
			token_prefix TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,
			scopes TEXT NOT NULL DEFAULT 'read,write',
			last_used_at INTEGER,
			expires_at INTEGER,
			revoked_at INTEGER,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_official_pat_user ON official_personal_tokens(user_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS official_platform_settings (
			key TEXT PRIMARY KEY,
			value_json TEXT NOT NULL,
			updated_by TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS official_channel_meta (
			channel_id TEXT PRIMARY KEY,
			status TEXT NOT NULL DEFAULT 'active',
			default_chat_style TEXT NOT NULL DEFAULT 'bubble',
			updated_at INTEGER NOT NULL
		)`,
	}

	if pool := s.pgPool(); pool != nil {
		for _, stmt := range pgDDL {
			if _, err := pool.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		s.opsSchemaReady = true
		return nil
	}
	if db := s.sqlDB(); db != nil {
		for _, stmt := range sqliteDDL {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		s.opsSchemaReady = true
		return nil
	}
	return nil
}

// ---- Route Registration ----

func registerOpsExtendedRoutes(mux *http.ServeMux, s *Server) {
	// =========================================================================
	// 1. Authenticated Official User Developer Portal Endpoints
	// =========================================================================

	// Provision a new Official Cloud Hosted Workspace (creates real multi-tenant channel + registered_channels row).
	mux.HandleFunc("POST /api/v1/official/cloud-workspaces", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req struct {
			Name             string              `json:"name"`
			Description      string              `json:"description,omitempty"`
			IsPublicListed   bool                `json:"is_public_listed"`
			DefaultChatStyle *protocol.ChatStyle `json:"default_chat_style,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 256<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "Workspace name is required", GetRequestID(r.Context()), nil)
			return
		}
		if len(name) > 80 {
			name = name[:80]
		}
		style := protocol.ChatStyleBubble
		if req.DefaultChatStyle != nil && req.DefaultChatStyle.Valid() {
			style = *req.DefaultChatStyle
		}

		policy := s.getCloudHostingPolicy(r.Context())
		if !s.isOpsWriter(r.Context(), p) {
			owned, lErr := s.listOfficialChannels(r.Context(), p.UserID)
			if lErr == nil {
				cloudCount := 0
				for _, ch := range owned {
					if ch.HostMode == protocol.HostModeOfficialCloud {
						cloudCount++
					}
				}
				if policy.FreeCloudWorkspacesPerUser > 0 && cloudCount >= policy.FreeCloudWorkspacesPerUser {
					WriteProblem(w, http.StatusForbidden, "cloud_workspace_quota_exceeded",
						fmt.Sprintf("Free cloud workspace limit reached (%d/%d)", cloudCount, policy.FreeCloudWorkspacesPerUser),
						GetRequestID(r.Context()), nil)
					return
				}
			}
		}

		isPublic := req.IsPublicListed && (policy.AllowPublicDirectorySelfList || s.isOpsWriter(r.Context(), p))
		nowMs := s.clock()
		chnID := protocol.NewID(protocol.IdPrefixChannel)
		handle := strings.TrimSpace(p.Handle)
		if handle == "" {
			handle = p.UserID
		}
		displayName := strings.TrimSpace(p.DisplayName)
		if displayName == "" {
			displayName = handle
		}
		avatarURL := p.AvatarURL
		if uRec, uErr := s.store.GetUserByID(r.Context(), p.UserID); uErr == nil {
			if uRec.Handle != "" {
				handle = uRec.Handle
			}
			if uRec.DisplayName != "" {
				displayName = uRec.DisplayName
			}
			if uRec.AvatarURL != "" {
				avatarURL = uRec.AvatarURL
			}
		}

		createdCh, err := s.store.CreateChannelSingleton(r.Context(), store.CreateSingletonChannelParams{
			Channel: store.ChannelRecord{
				ID:               chnID,
				SingletonLock:    1,
				Name:             name,
				Description:      strings.TrimSpace(req.Description),
				DefaultChatStyle: style,
				OwnerUserID:      p.UserID,
				CreatedAt:        nowMs,
				UpdatedAt:        nowMs,
			},
			OwnerMember: store.ChannelMemberRecord{
				ChannelID:   chnID,
				UserID:      p.UserID,
				Handle:      handle,
				DisplayName: displayName,
				AvatarURL:   avatarURL,
				BaseRole:    protocol.BaseRoleOwner,
				JoinedAt:    nowMs,
				UpdatedAt:   nowMs,
			},
			DefaultConversationID: protocol.NewID(protocol.IdPrefixConversation),
			DefaultConversation:   "General",
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}

		secretHash := sha256HexString(opsRandomHex(24))
		maxMembers := policy.DefaultMaxMembers
		if maxMembers <= 0 {
			maxMembers = license.DefaultFreeMaxMembers
		}
		maxWorkers := policy.DefaultMaxWorkers
		if maxWorkers <= 0 {
			maxWorkers = license.DefaultFreeMaxWorkerDevices
		}
		endpoint := strings.TrimRight(requestServerURL(r, s.issuerURL), "/")
		reg, regErr := s.store.RegisterChannel(r.Context(), store.RegisteredChannelRecord{
			ID:                chnID,
			OwnerUserID:       p.UserID,
			HostMode:          protocol.HostModeOfficialCloud,
			Name:              name,
			Description:       strings.TrimSpace(req.Description),
			EndpointURL:       endpoint,
			IsPublicListed:    isPublic,
			ChannelSecretHash: secretHash,
			PlanTier:          protocol.PlanTierFree,
			MaxMembers:        maxMembers,
			MaxWorkerDevices:  maxWorkers,
			RelayEnabled:      true,
			AllowLocalAuth:    false,
			GraceDays:         license.DefaultGraceDays,
			ReportedMembers:   1,
			ReportedWorkers:   0,
			LastHeartbeatAt:   &nowMs,
			CreatedAt:         nowMs,
			UpdatedAt:         nowMs,
		})
		if regErr != nil {
			WriteProblemDetails(w, r, regErr)
			return
		}
		_ = s.upsertChannelMeta(r.Context(), chnID, "active", string(style))

		item := s.toOpsChannelItem(reg, handle, displayName, "", avatarURL)
		item.Status = "active"
		item.DefaultChatStyle = string(style)
		WriteJSON(w, http.StatusCreated, map[string]any{
			"channel":            createdCh.ToDto(),
			"registered_channel": item,
		})
	})

	// Update owner's cloud workspace or selfhost instance metadata / public listing / status.
	mux.HandleFunc("PATCH /api/v1/official/my-channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		channelID := strings.TrimSpace(r.PathValue("id"))
		reg, err := s.store.GetRegisteredChannel(r.Context(), channelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if reg.OwnerUserID != p.UserID && !s.isOpsWriter(r.Context(), p) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "Only the channel owner can modify this workspace", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			Name             *string `json:"name,omitempty"`
			Description      *string `json:"description,omitempty"`
			EndpointURL      *string `json:"endpoint_url,omitempty"`
			IsPublicListed   *bool   `json:"is_public_listed,omitempty"`
			Status           *string `json:"status,omitempty"`
			DefaultChatStyle *string `json:"default_chat_style,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.Status != nil {
			st := strings.ToLower(strings.TrimSpace(*req.Status))
			if st != "active" && st != "paused" {
				WriteProblem(w, http.StatusBadRequest, "validation_error", "status must be 'active' or 'paused'", GetRequestID(r.Context()), nil)
				return
			}
			req.Status = &st
		}
		updated, err := s.updateRegisteredChannelFields(r.Context(), channelID, req.Name, req.Description, req.EndpointURL, req.IsPublicListed, req.Status, req.DefaultChatStyle)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"channel": updated})
	})

	// Delete/destroy owner's cloud workspace or unregister selfhost instance.
	mux.HandleFunc("DELETE /api/v1/official/my-channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		channelID := strings.TrimSpace(r.PathValue("id"))
		reg, err := s.store.GetRegisteredChannel(r.Context(), channelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if reg.OwnerUserID != p.UserID && !s.isOpsWriter(r.Context(), p) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "Only the channel owner can remove this workspace", GetRequestID(r.Context()), nil)
			return
		}
		if err := s.deleteOfficialChannel(r.Context(), channelID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "channel_id": channelID})
	})

	// Rotate channel_secret for owner's selfhost instance.
	mux.HandleFunc("POST /api/v1/official/my-channels/{id}/rotate-secret", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		channelID := strings.TrimSpace(r.PathValue("id"))
		reg, err := s.store.GetRegisteredChannel(r.Context(), channelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if reg.OwnerUserID != p.UserID && !s.isOpsWriter(r.Context(), p) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "Only the channel owner can rotate channel secret", GetRequestID(r.Context()), nil)
			return
		}
		newSecret, err := s.rotateRegisteredChannelSecret(r.Context(), channelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"channel_id":     channelID,
			"channel_secret": newSecret,
			"rotated_at":     s.clock(),
		})
	})

	// Owner download valid .denv-license for their own selfhost instance.
	mux.HandleFunc("GET /api/v1/official/my-channels/{id}/license-file", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		channelID := strings.TrimSpace(r.PathValue("id"))
		reg, err := s.store.GetRegisteredChannel(r.Context(), channelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if reg.OwnerUserID != p.UserID && !s.isOpsWriter(r.Context(), p) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "Only the channel owner can download this license", GetRequestID(r.Context()), nil)
			return
		}
		if len(s.licensePrivKey) != ed25519.PrivateKeySize {
			WriteProblem(w, http.StatusServiceUnavailable, "license_key_not_configured", "Official license signing key is not configured", GetRequestID(r.Context()), nil)
			return
		}
		pubHex := strings.TrimSpace(r.URL.Query().Get("instance_pubkey_hex"))
		if pubHex == "" {
			pubHex = reg.InstancePubkeyHex
		}
		pol, err := license.IssueOfflineLicenseFile(reg, pubHex, s.clock(), s.licensePrivKey, s.licenseKeyID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, pol)
	})

	// Sync GitHub profile metadata (avatar remains strictly GitHub-locked).
	mux.HandleFunc("POST /api/v1/official/me/sync-github", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		userRec, err := s.syncOfficialUserFromGitHub(r.Context(), p.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"synced": true,
			"user":   userRec.ToDto(),
		})
	})

	// Personal Access Tokens (PAT / CLI Token) CRUD.
	mux.HandleFunc("GET /api/v1/official/me/tokens", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		tokens, err := s.listPersonalTokens(r.Context(), p.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
	})

	mux.HandleFunc("POST /api/v1/official/me/tokens", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req struct {
			Name          string `json:"name"`
			Scopes        string `json:"scopes,omitempty"`
			ExpiresInDays int    `json:"expires_in_days,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 32<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "Token name is required", GetRequestID(r.Context()), nil)
			return
		}
		scopes := strings.TrimSpace(req.Scopes)
		if scopes == "" {
			scopes = "cli,channels:read,channels:write"
		}
		item, rawToken, err := s.createPersonalToken(r.Context(), p.UserID, name, scopes, req.ExpiresInDays)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, map[string]any{
			"token":     item,
			"plaintext": rawToken,
		})
	})

	mux.HandleFunc("DELETE /api/v1/official/me/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		tokenID := strings.TrimSpace(r.PathValue("id"))
		if err := s.revokePersonalToken(r.Context(), p.UserID, tokenID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"revoked": true, "token_id": tokenID})
	})

	// Authorized selfhost instances linked to the current user (owner or member) + revocation.
	mux.HandleFunc("GET /api/v1/official/me/authorized-instances", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		all, err := s.listOfficialChannels(r.Context(), p.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		out := make([]opsChannelItem, 0)
		for _, ch := range all {
			if ch.HostMode == protocol.HostModeSelfhost {
				out = append(out, ch)
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"instances": out})
	})

	mux.HandleFunc("DELETE /api/v1/official/me/authorized-instances/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := s.authenticateMePrincipal(r)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		channelID := strings.TrimSpace(r.PathValue("id"))
		reg, err := s.store.GetRegisteredChannel(r.Context(), channelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if reg.OwnerUserID != p.UserID && !s.isOpsWriter(r.Context(), p) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "Cannot revoke authorization for an instance you do not own", GetRequestID(r.Context()), nil)
			return
		}
		// Rotating secret invalidates existing selfhost relay/federation binding cleanly.
		if _, err := s.rotateRegisteredChannelSecret(r.Context(), channelID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"revoked": true, "channel_id": channelID})
	})

	// Public / user release channels metadata (used by deploy wizard & selfhost update checks).
	mux.HandleFunc("GET /api/v1/official/releases", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, s.getReleaseChannelsConfig(r.Context()))
	})

	// =========================================================================
	// 2. Super Admin /ops/* Extended Governance Endpoints (10 Modules)
	// =========================================================================

	// Module 2 & 3: Ops patch / rotate-secret / delete channel (cloud & selfhost).
	mux.HandleFunc("PATCH /api/v1/ops/channels/{id}", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		channelID := strings.TrimSpace(r.PathValue("id"))
		var req struct {
			Name             *string `json:"name,omitempty"`
			Description      *string `json:"description,omitempty"`
			EndpointURL      *string `json:"endpoint_url,omitempty"`
			IsPublicListed   *bool   `json:"is_public_listed,omitempty"`
			Status           *string `json:"status,omitempty"`
			DefaultChatStyle *string `json:"default_chat_style,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.Status != nil {
			st := strings.ToLower(strings.TrimSpace(*req.Status))
			if st != "active" && st != "paused" && st != "banned" {
				WriteProblem(w, http.StatusBadRequest, "validation_error", "status must be active, paused, or banned", GetRequestID(r.Context()), nil)
				return
			}
			req.Status = &st
		}
		prev, _ := s.store.GetRegisteredChannel(r.Context(), channelID)
		updated, err := s.updateRegisteredChannelFields(r.Context(), channelID, req.Name, req.Description, req.EndpointURL, req.IsPublicListed, req.Status, req.DefaultChatStyle)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.channel.updated", "channel", channelID,
			map[string]any{"name": prev.Name, "is_public_listed": prev.IsPublicListed},
			map[string]any{"name": updated.Name, "is_public_listed": updated.IsPublicListed, "status": updated.Status})
		WriteJSON(w, http.StatusOK, map[string]any{"channel": updated})
	}))

	mux.HandleFunc("POST /api/v1/ops/channels/{id}/rotate-secret", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		channelID := strings.TrimSpace(r.PathValue("id"))
		newSecret, err := s.rotateRegisteredChannelSecret(r.Context(), channelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.channel.secret_rotated", "channel", channelID, nil, map[string]any{"rotated": true})
		WriteJSON(w, http.StatusOK, map[string]any{
			"channel_id":     channelID,
			"channel_secret": newSecret,
			"rotated_at":     s.clock(),
		})
	}))

	mux.HandleFunc("DELETE /api/v1/ops/channels/{id}", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		channelID := strings.TrimSpace(r.PathValue("id"))
		prev, _ := s.store.GetRegisteredChannel(r.Context(), channelID)
		if err := s.deleteOfficialChannel(r.Context(), channelID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.channel.deleted", "channel", channelID,
			map[string]any{"name": prev.Name, "host_mode": prev.HostMode}, nil)
		WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "channel_id": channelID})
	}))

	// Module 4: License issuance history.
	mux.HandleFunc("GET /api/v1/ops/licenses/history", s.requireOpsReader(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		items, err := s.listLicenseIssuances(r.Context(), parseIntQuery(r, "limit", 100))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	// Module 5: User sessions inspection, force kick all sessions, and dynamic Ops RBAC.
	mux.HandleFunc("GET /api/v1/ops/users/{id}/sessions", s.requireOpsReader(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		targetID := strings.TrimSpace(r.PathValue("id"))
		gov := s.ensureSecurityGovernance(r.Context())
		if gov.sessions == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"sessions": []UserSessionRecord{}})
			return
		}
		sessions, err := gov.sessions.ListActiveByUser(r.Context(), targetID, "")
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
	}))

	mux.HandleFunc("POST /api/v1/ops/users/{id}/revoke-sessions", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		targetID := strings.TrimSpace(r.PathValue("id"))
		if targetID == "" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "user id is required", GetRequestID(r.Context()), nil)
			return
		}
		revoked, evicted := s.revokeAllOfficialUserSessions(r.Context(), targetID)
		s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.user.sessions_revoked", "user", targetID, nil,
			map[string]any{"revoked_sessions": revoked, "evicted_connections": evicted})
		WriteJSON(w, http.StatusOK, map[string]any{
			"user_id":             targetID,
			"revoked_sessions":    revoked,
			"evicted_connections": evicted,
		})
	}))

	mux.HandleFunc("GET /api/v1/ops/rbac", s.requireOpsReader(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		assignments, err := s.listOpsRbacAssignments(r.Context())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		envRoots := make([]string, 0, len(s.opsAdminIdentifiers))
		for k := range s.opsAdminIdentifiers {
			envRoots = append(envRoots, k)
		}
		sort.Strings(envRoots)
		WriteJSON(w, http.StatusOK, map[string]any{
			"env_root_identifiers": envRoots,
			"assignments":          assignments,
		})
	}))

	mux.HandleFunc("PUT /api/v1/ops/rbac/{user_id}", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		targetID := strings.TrimSpace(r.PathValue("user_id"))
		var req struct {
			Role string `json:"role"`
		}
		if err := decodeJSONBody(r, &req, 32<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		role := strings.ToLower(strings.TrimSpace(req.Role))
		if role != "super_admin" && role != "readonly_auditor" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "role must be super_admin or readonly_auditor", GetRequestID(r.Context()), nil)
			return
		}
		if _, err := s.store.GetUserByID(r.Context(), targetID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if err := s.setDBOpsRole(r.Context(), targetID, role, p.UserID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.rbac.assigned", "user", targetID, nil, map[string]any{"role": role})
		WriteJSON(w, http.StatusOK, map[string]any{"user_id": targetID, "role": role})
	}))

	mux.HandleFunc("DELETE /api/v1/ops/rbac/{user_id}", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		targetID := strings.TrimSpace(r.PathValue("user_id"))
		if targetID == p.UserID {
			WriteProblem(w, http.StatusConflict, "cannot_revoke_self", "You cannot revoke your own ops admin role", GetRequestID(r.Context()), nil)
			return
		}
		if err := s.deleteDBOpsRole(r.Context(), targetID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.rbac.revoked", "user", targetID, nil, nil)
		WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "user_id": targetID})
	}))

	// Modules 2, 4, 6, 7, 8, 9: Platform Settings (cloud-hosting, auth, network, storage-mail, releases, billing).
	mux.HandleFunc("GET /api/v1/ops/settings/{section}", s.requireOpsReader(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		section := strings.ToLower(strings.TrimSpace(r.PathValue("section")))
		switch section {
		case "cloud-hosting":
			WriteJSON(w, http.StatusOK, s.getCloudHostingPolicy(r.Context()))
		case "auth":
			pol := s.getAuthFederationPolicy(r.Context())
			var jwksKeys []auth.JWK
			if s.jwksMgr != nil {
				jwksKeys = s.jwksMgr.Keys()
			}
			WriteJSON(w, http.StatusOK, map[string]any{
				"policy":              pol,
				"official_auth_mode":  s.resolvedOfficialAuthMode(),
				"avatar_locked":       s.isAvatarManagedByGitHub(r.Context()),
				"github_enabled":      s.githubAuth.Enabled(),
				"github_client_id":    maskSecretTail(s.githubAuth.ClientID),
				"github_callback_url": s.githubCallbackURL(r),
				"jwks_keys":           jwksKeys,
				"license_key_id":      s.licenseKeyID,
				"license_pubkey_hex":  s.licensePubkeyHex(),
			})
		case "network":
			WriteJSON(w, http.StatusOK, s.getNetworkInfraConfig(r.Context()))
		case "storage-mail":
			WriteJSON(w, http.StatusOK, s.getStorageMailPushConfig(r.Context()))
		case "releases":
			WriteJSON(w, http.StatusOK, s.getReleaseChannelsConfig(r.Context()))
		case "billing":
			WriteJSON(w, http.StatusOK, s.getBillingPlatformConfig(r.Context()))
		default:
			WriteProblem(w, http.StatusNotFound, "not_found", "Unknown ops settings section", GetRequestID(r.Context()), nil)
		}
	}))

	mux.HandleFunc("PUT /api/v1/ops/settings/{section}", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		section := strings.ToLower(strings.TrimSpace(r.PathValue("section")))
		switch section {
		case "cloud-hosting":
			var cfg cloudHostingPolicy
			if err := decodeJSONBody(r, &cfg, 64<<10); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			if cfg.FreeCloudWorkspacesPerUser < 0 {
				cfg.FreeCloudWorkspacesPerUser = 0
			}
			if cfg.DefaultMaxMembers <= 0 {
				cfg.DefaultMaxMembers = license.DefaultFreeMaxMembers
			}
			if cfg.DefaultMaxWorkers <= 0 {
				cfg.DefaultMaxWorkers = license.DefaultFreeMaxWorkerDevices
			}
			prev := s.getCloudHostingPolicy(r.Context())
			if err := s.savePlatformSetting(r.Context(), "cloud_hosting_policy", cfg, p.UserID); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.settings.cloud_hosting", "settings", section, prev, cfg)
			WriteJSON(w, http.StatusOK, cfg)

		case "auth":
			var cfg authFederationPolicy
			if err := decodeJSONBody(r, &cfg, 64<<10); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			cleanDomains := make([]string, 0, len(cfg.AllowedCallbackDomains))
			for _, d := range cfg.AllowedCallbackDomains {
				if trimmed := strings.TrimSpace(d); trimmed != "" {
					cleanDomains = append(cleanDomains, trimmed)
				}
			}
			cfg.AllowedCallbackDomains = cleanDomains
			cfg.EnforceGitHubAvatar = true
			prev := s.getAuthFederationPolicy(r.Context())
			if err := s.savePlatformSetting(r.Context(), "auth_federation_policy", cfg, p.UserID); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.settings.auth", "settings", section, prev, cfg)
			WriteJSON(w, http.StatusOK, cfg)

		case "network":
			var cfg networkInfraConfig
			if err := decodeJSONBody(r, &cfg, 128<<10); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			prev := s.getNetworkInfraConfig(r.Context())
			if err := s.savePlatformSetting(r.Context(), "network_infra_config", cfg, p.UserID); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.settings.network", "settings", section, prev, cfg)
			WriteJSON(w, http.StatusOK, cfg)

		case "storage-mail":
			var cfg storageMailPushConfig
			if err := decodeJSONBody(r, &cfg, 128<<10); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			if cfg.BlobDriver == "" {
				cfg.BlobDriver = "local"
			}
			prev := s.getStorageMailPushConfig(r.Context())
			if err := s.savePlatformSetting(r.Context(), "storage_mail_push_config", cfg, p.UserID); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.settings.storage_mail", "settings", section, prev, cfg)
			WriteJSON(w, http.StatusOK, cfg)

		case "releases":
			var cfg releaseChannelsConfig
			if err := decodeJSONBody(r, &cfg, 128<<10); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			if cfg.Channel == "" {
				cfg.Channel = "stable"
			}
			prev := s.getReleaseChannelsConfig(r.Context())
			if err := s.savePlatformSetting(r.Context(), "release_channels_config", cfg, p.UserID); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.settings.releases", "settings", section, prev, cfg)
			WriteJSON(w, http.StatusOK, cfg)

		case "billing":
			var cfg billingPlatformConfig
			if err := decodeJSONBody(r, &cfg, 128<<10); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			prev := s.getBillingPlatformConfig(r.Context())
			if err := s.savePlatformSetting(r.Context(), "billing_platform_config", cfg, p.UserID); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.settings.billing", "settings", section, prev, cfg)
			WriteJSON(w, http.StatusOK, cfg)

		default:
			WriteProblem(w, http.StatusNotFound, "not_found", "Unknown ops settings section", GetRequestID(r.Context()), nil)
		}
	}))

	// Module 6: GitHub OAuth connectivity probe.
	mux.HandleFunc("POST /api/v1/ops/settings/auth/test-github", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		if !s.githubAuth.Enabled() {
			WriteJSON(w, http.StatusOK, map[string]any{
				"ok":      false,
				"message": "GitHub OAuth credentials (DENV_GITHUB_CLIENT_ID / DENV_GITHUB_CLIENT_SECRET) are not configured.",
			})
			return
		}
		client := &http.Client{Timeout: 5 * time.Second}
		start := time.Now()
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, s.githubAuth.apiBase()+"/zen", nil)
		req.Header.Set("User-Agent", "tinadec-denv-official")
		resp, err := client.Do(req)
		latency := time.Since(start).Milliseconds()
		if err != nil {
			WriteJSON(w, http.StatusOK, map[string]any{
				"ok":         false,
				"latency_ms": latency,
				"message":    err.Error(),
			})
			return
		}
		_ = resp.Body.Close()
		WriteJSON(w, http.StatusOK, map[string]any{
			"ok":          resp.StatusCode >= 200 && resp.StatusCode < 400,
			"status_code": resp.StatusCode,
			"latency_ms":  latency,
			"message":     fmt.Sprintf("GitHub API responded HTTP %d in %dms", resp.StatusCode, latency),
		})
	}))

	// Module 8: Storage & Mail self-test.
	mux.HandleFunc("POST /api/v1/ops/settings/storage-mail/test", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		cfg := s.getStorageMailPushConfig(r.Context())
		checks := []map[string]any{
			{
				"name":   "blob_storage",
				"driver": cfg.BlobDriver,
				"ok":     cfg.BlobDriver == "local" || (strings.TrimSpace(cfg.S3Endpoint) != "" && strings.TrimSpace(cfg.S3Bucket) != ""),
				"detail": fmt.Sprintf("Driver=%s Bucket=%s", cfg.BlobDriver, cfg.S3Bucket),
			},
			{
				"name":   "smtp_gateway",
				"ok":     strings.TrimSpace(cfg.SmtpHost) != "" && cfg.SmtpPort > 0,
				"detail": fmt.Sprintf("Host=%s:%d From=%s", cfg.SmtpHost, cfg.SmtpPort, cfg.SmtpFrom),
			},
			{
				"name":   "webpush",
				"ok":     !cfg.WebPushEnabled || strings.TrimSpace(cfg.WebPushVapidPublicKey) != "",
				"detail": fmt.Sprintf("Enabled=%v", cfg.WebPushEnabled),
			},
		}
		WriteJSON(w, http.StatusOK, map[string]any{"checks": checks})
	}))

	// Module 10: Audit logs, session pruning maintenance, and one-click diagnostics.
	mux.HandleFunc("GET /api/v1/ops/audit-logs", s.requireOpsReader(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		action := strings.TrimSpace(r.URL.Query().Get("action"))
		limit := parseIntQuery(r, "limit", 100)
		logs, err := s.listOpsAuditLogs(r.Context(), q, action, limit)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"logs": logs})
	}))

	mux.HandleFunc("POST /api/v1/ops/maintenance/prune-sessions", s.requireOpsAdmin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		pruned := s.pruneExpiredOfficialSessions(r.Context())
		s.recordOpsAudit(r.Context(), p, s.ClientIPString(r), "ops.maintenance.prune_sessions", "maintenance", "sessions", nil,
			map[string]any{"pruned_count": pruned})
		WriteJSON(w, http.StatusOK, map[string]any{
			"pruned_count": pruned,
			"executed_at":  s.clock(),
		})
	}))

	mux.HandleFunc("GET /api/v1/ops/diagnostics", s.requireOpsReader(func(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
		pingStart := time.Now()
		dbBackend, dbErr := s.pingOfficialDB(r.Context())
		dbLatencyMs := time.Since(pingStart).Milliseconds()
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		uptimeSec := int64(0)
		if s.startedAt > 0 && s.clock() >= s.startedAt {
			uptimeSec = (s.clock() - s.startedAt) / 1000
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"service":              s.serviceName,
			"server_version":       ResolvedServerVersion(),
			"go_version":           runtime.Version(),
			"goos":                 runtime.GOOS,
			"goarch":               runtime.GOARCH,
			"num_goroutines":       runtime.NumGoroutine(),
			"heap_alloc_mb":        float64(mem.HeapAlloc) / (1024 * 1024),
			"uptime_seconds":       uptimeSec,
			"db_backend":           dbBackend,
			"db_healthy":           dbErr == nil,
			"db_latency_ms":        dbLatencyMs,
			"github_oauth_enabled": s.githubAuth.Enabled(),
			"avatar_locked":        s.isAvatarManagedByGitHub(r.Context()),
			"ed25519_key_healthy":  len(s.licensePrivKey) == ed25519.PrivateKeySize,
			"license_key_id":       s.licenseKeyID,
			"issuer_url":           requestServerURL(r, s.issuerURL),
			"collected_at":         s.clock(),
		})
	}))
}

// ---- Storage & Domain Helpers (Dual PG + SQLite) ----

func (s *Server) pingOfficialDB(ctx context.Context) (string, error) {
	if pool := s.pgPool(); pool != nil {
		return "postgres", pool.Ping(ctx)
	}
	if db := s.sqlDB(); db != nil {
		return "sqlite", db.PingContext(ctx)
	}
	return "unknown", nil
}

func (s *Server) lookupDBOpsRole(ctx context.Context, userID string) string {
	if strings.TrimSpace(userID) == "" {
		return ""
	}
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return ""
	}
	var role string
	if pool := s.pgPool(); pool != nil {
		if err := pool.QueryRow(ctx, `SELECT role FROM official_ops_roles WHERE user_id = $1`, userID).Scan(&role); err == nil {
			return strings.TrimSpace(role)
		}
		return ""
	}
	if db := s.sqlDB(); db != nil {
		if err := db.QueryRowContext(ctx, `SELECT role FROM official_ops_roles WHERE user_id = ?`, userID).Scan(&role); err == nil {
			return strings.TrimSpace(role)
		}
	}
	return ""
}

func (s *Server) setDBOpsRole(ctx context.Context, userID, role, grantedBy string) error {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return err
	}
	nowMs := s.clock()
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			INSERT INTO official_ops_roles (user_id, role, granted_by, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $4)
			ON CONFLICT (user_id) DO UPDATE SET role = EXCLUDED.role, granted_by = EXCLUDED.granted_by, updated_at = EXCLUDED.updated_at`,
			userID, role, grantedBy, nowMs)
		return err
	}
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			INSERT INTO official_ops_roles (user_id, role, granted_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (user_id) DO UPDATE SET role = excluded.role, granted_by = excluded.granted_by, updated_at = excluded.updated_at`,
			userID, role, grantedBy, nowMs, nowMs)
		return err
	}
	return nil
}

func (s *Server) deleteDBOpsRole(ctx context.Context, userID string) error {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return err
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `DELETE FROM official_ops_roles WHERE user_id = $1`, userID)
		return err
	}
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `DELETE FROM official_ops_roles WHERE user_id = ?`, userID)
		return err
	}
	return nil
}

func (s *Server) listOpsRbacAssignments(ctx context.Context) ([]opsRbacAssignmentItem, error) {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return nil, err
	}
	users, err := s.listOfficialUsers(ctx, "")
	if err != nil {
		return nil, err
	}
	userMap := make(map[string]opsUserItem, len(users))
	out := make([]opsRbacAssignmentItem, 0)
	seen := make(map[string]struct{})
	for _, u := range users {
		userMap[u.ID] = u
		if u.IsRootOpsAdmin {
			seen[u.ID] = struct{}{}
			out = append(out, opsRbacAssignmentItem{
				UserID:      u.ID,
				Handle:      u.Handle,
				DisplayName: u.DisplayName,
				Email:       u.Email,
				AvatarURL:   u.AvatarURL,
				Role:        "root_super_admin",
				Source:      "env",
				UpdatedAt:   u.UpdatedAt,
			})
		}
	}
	appendRow := func(uid, role, grantedBy string, updatedAt int64) {
		if _, exists := seen[uid]; exists {
			return
		}
		seen[uid] = struct{}{}
		u := userMap[uid]
		out = append(out, opsRbacAssignmentItem{
			UserID:      uid,
			Handle:      u.Handle,
			DisplayName: u.DisplayName,
			Email:       u.Email,
			AvatarURL:   u.AvatarURL,
			Role:        role,
			Source:      "database",
			GrantedBy:   grantedBy,
			UpdatedAt:   updatedAt,
		})
	}
	if pool := s.pgPool(); pool != nil {
		rows, qErr := pool.Query(ctx, `SELECT user_id, role, granted_by, updated_at FROM official_ops_roles ORDER BY updated_at DESC`)
		if qErr == nil {
			defer rows.Close()
			for rows.Next() {
				var uid, role, gb string
				var upd int64
				if rows.Scan(&uid, &role, &gb, &upd) == nil {
					appendRow(uid, role, gb, upd)
				}
			}
		}
	} else if db := s.sqlDB(); db != nil {
		rows, qErr := db.QueryContext(ctx, `SELECT user_id, role, granted_by, updated_at FROM official_ops_roles ORDER BY updated_at DESC`)
		if qErr == nil {
			defer rows.Close()
			for rows.Next() {
				var uid, role, gb string
				var upd int64
				if rows.Scan(&uid, &role, &gb, &upd) == nil {
					appendRow(uid, role, gb, upd)
				}
			}
		}
	}
	return out, nil
}

func (s *Server) countActiveUserSessions(ctx context.Context, userID string) int {
	nowMs := s.clock()
	var cnt int
	if pool := s.pgPool(); pool != nil {
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM auth_sessions WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > $2`, userID, nowMs).Scan(&cnt); err == nil {
			return cnt
		}
		return 0
	}
	if db := s.sqlDB(); db != nil {
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_auth_sessions WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ?`, userID, nowMs).Scan(&cnt); err == nil {
			return cnt
		}
	}
	return 0
}

func (s *Server) revokeAllOfficialUserSessions(ctx context.Context, userID string) (int, int) {
	nowMs := s.clock()
	revoked := 0
	if pool := s.pgPool(); pool != nil {
		if tag, err := pool.Exec(ctx, `UPDATE auth_sessions SET revoked_at = COALESCE(revoked_at, $1) WHERE user_id = $2 AND revoked_at IS NULL`, nowMs, userID); err == nil {
			revoked += int(tag.RowsAffected())
		}
		_, _ = pool.Exec(ctx, `UPDATE user_sessions SET revoked_at = COALESCE(revoked_at, $1) WHERE user_id = $2 AND revoked_at IS NULL`, nowMs, userID)
	} else if db := s.sqlDB(); db != nil {
		if res, err := db.ExecContext(ctx, `UPDATE local_auth_sessions SET revoked_at = COALESCE(revoked_at, ?) WHERE user_id = ? AND revoked_at IS NULL`, nowMs, userID); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				revoked += int(n)
			}
		}
		_, _ = db.ExecContext(ctx, `UPDATE user_sessions SET revoked_at = COALESCE(revoked_at, ?) WHERE user_id = ? AND revoked_at IS NULL`, nowMs, userID)
	}
	evicted := 0
	if s.hub != nil {
		evicted = s.hub.EvictUser(userID, "ops_force_logout")
	}
	return revoked, evicted
}

func (s *Server) pruneExpiredOfficialSessions(ctx context.Context) int {
	nowMs := s.clock()
	pruned := 0
	if pool := s.pgPool(); pool != nil {
		if tag, err := pool.Exec(ctx, `DELETE FROM auth_sessions WHERE expires_at < $1 OR (revoked_at IS NOT NULL AND revoked_at < $2)`, nowMs, nowMs-(7*24*time.Hour).Milliseconds()); err == nil {
			pruned += int(tag.RowsAffected())
		}
		if tag, err := pool.Exec(ctx, `DELETE FROM user_sessions WHERE expires_at < $1 OR (revoked_at IS NOT NULL AND revoked_at < $2)`, nowMs, nowMs-(7*24*time.Hour).Milliseconds()); err == nil {
			pruned += int(tag.RowsAffected())
		}
	} else if db := s.sqlDB(); db != nil {
		if res, err := db.ExecContext(ctx, `DELETE FROM local_auth_sessions WHERE expires_at < ? OR (revoked_at IS NOT NULL AND revoked_at < ?)`, nowMs, nowMs-(7*24*time.Hour).Milliseconds()); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				pruned += int(n)
			}
		}
		if res, err := db.ExecContext(ctx, `DELETE FROM user_sessions WHERE expires_at < ? OR (revoked_at IS NOT NULL AND revoked_at < ?)`, nowMs, nowMs-(7*24*time.Hour).Milliseconds()); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				pruned += int(n)
			}
		}
	}
	return pruned
}

func (s *Server) recordOpsAudit(ctx context.Context, actor auth.Principal, ip, action, targetKind, targetID string, beforeObj, afterObj any) {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return
	}
	id := "oaud_" + opsRandomHex(12)
	beforeStr := marshalCompactJSON(beforeObj)
	afterStr := marshalCompactJSON(afterObj)
	nowMs := s.clock()
	if pool := s.pgPool(); pool != nil {
		_, _ = pool.Exec(ctx, `
			INSERT INTO official_ops_audit_logs (id, actor_user_id, actor_handle, actor_ip, action, target_kind, target_id, before_json, after_json, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			id, actor.UserID, actor.Handle, ip, action, targetKind, targetID, beforeStr, afterStr, nowMs)
		return
	}
	if db := s.sqlDB(); db != nil {
		_, _ = db.ExecContext(ctx, `
			INSERT INTO official_ops_audit_logs (id, actor_user_id, actor_handle, actor_ip, action, target_kind, target_id, before_json, after_json, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, actor.UserID, actor.Handle, ip, action, targetKind, targetID, beforeStr, afterStr, nowMs)
	}
}

func (s *Server) countOpsAuditLogs(ctx context.Context) int {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return 0
	}
	var cnt int
	if pool := s.pgPool(); pool != nil {
		_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM official_ops_audit_logs`).Scan(&cnt)
		return cnt
	}
	if db := s.sqlDB(); db != nil {
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM official_ops_audit_logs`).Scan(&cnt)
	}
	return cnt
}

func (s *Server) listOpsAuditLogs(ctx context.Context, q, action string, limit int) ([]opsAuditLogItem, error) {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	pat := "%" + strings.ToLower(strings.TrimSpace(q)) + "%"
	act := strings.TrimSpace(action)
	items := []opsAuditLogItem{}

	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, actor_user_id, actor_handle, actor_ip, action, target_kind, target_id, before_json, after_json, created_at
			FROM official_ops_audit_logs
			WHERE ($1 = '' OR action = $1)
			  AND ($2 = '%%' OR LOWER(actor_handle) LIKE $2 OR LOWER(action) LIKE $2 OR LOWER(target_id) LIKE $2 OR LOWER(after_json) LIKE $2)
			ORDER BY created_at DESC LIMIT $3`, act, pat, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var it opsAuditLogItem
			if err := rows.Scan(&it.ID, &it.ActorUserID, &it.ActorHandle, &it.ActorIP, &it.Action, &it.TargetKind, &it.TargetID, &it.BeforeJSON, &it.AfterJSON, &it.CreatedAt); err != nil {
				return nil, err
			}
			items = append(items, it)
		}
		return items, rows.Err()
	}

	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, actor_user_id, actor_handle, actor_ip, action, target_kind, target_id, before_json, after_json, created_at
			FROM official_ops_audit_logs
			WHERE (? = '' OR action = ?)
			  AND (? = '%%' OR LOWER(actor_handle) LIKE ? OR LOWER(action) LIKE ? OR LOWER(target_id) LIKE ? OR LOWER(after_json) LIKE ?)
			ORDER BY created_at DESC LIMIT ?`, act, act, pat, pat, pat, pat, pat, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var it opsAuditLogItem
			if err := rows.Scan(&it.ID, &it.ActorUserID, &it.ActorHandle, &it.ActorIP, &it.Action, &it.TargetKind, &it.TargetID, &it.BeforeJSON, &it.AfterJSON, &it.CreatedAt); err != nil {
				return nil, err
			}
			items = append(items, it)
		}
		return items, rows.Err()
	}
	return items, nil
}

func (s *Server) recordLicenseIssuance(ctx context.Context, actor auth.Principal, reg store.RegisteredChannelRecord, pubHex string) {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return
	}
	id := "lic_" + opsRandomHex(10)
	nowMs := s.clock()
	var exp any
	if reg.LicenseExpiresAt != nil {
		exp = *reg.LicenseExpiresAt
	}
	if pool := s.pgPool(); pool != nil {
		_, _ = pool.Exec(ctx, `
			INSERT INTO official_license_issuances (id, channel_id, channel_name, issued_by_user_id, issued_by_handle, plan_tier, max_members, max_worker_devices, expires_at, instance_pubkey_hex, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			id, reg.ID, reg.Name, actor.UserID, actor.Handle, string(reg.PlanTier), reg.MaxMembers, reg.MaxWorkerDevices, exp, pubHex, nowMs)
		return
	}
	if db := s.sqlDB(); db != nil {
		_, _ = db.ExecContext(ctx, `
			INSERT INTO official_license_issuances (id, channel_id, channel_name, issued_by_user_id, issued_by_handle, plan_tier, max_members, max_worker_devices, expires_at, instance_pubkey_hex, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, reg.ID, reg.Name, actor.UserID, actor.Handle, string(reg.PlanTier), reg.MaxMembers, reg.MaxWorkerDevices, exp, pubHex, nowMs)
	}
}

func (s *Server) listLicenseIssuances(ctx context.Context, limit int) ([]opsLicenseIssuanceItem, error) {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	items := []opsLicenseIssuanceItem{}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, channel_id, channel_name, issued_by_user_id, issued_by_handle, plan_tier, max_members, max_worker_devices, expires_at, instance_pubkey_hex, created_at
			FROM official_license_issuances ORDER BY created_at DESC LIMIT $1`, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var it opsLicenseIssuanceItem
			var exp sql.NullInt64
			if err := rows.Scan(&it.ID, &it.ChannelID, &it.ChannelName, &it.IssuedByUserID, &it.IssuedByHandle, &it.PlanTier, &it.MaxMembers, &it.MaxWorkerDevices, &exp, &it.InstancePubkeyHex, &it.CreatedAt); err != nil {
				return nil, err
			}
			if exp.Valid {
				v := exp.Int64
				it.ExpiresAt = &v
			}
			items = append(items, it)
		}
		return items, rows.Err()
	}
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, channel_id, channel_name, issued_by_user_id, issued_by_handle, plan_tier, max_members, max_worker_devices, expires_at, instance_pubkey_hex, created_at
			FROM official_license_issuances ORDER BY created_at DESC LIMIT ?`, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var it opsLicenseIssuanceItem
			var exp sql.NullInt64
			if err := rows.Scan(&it.ID, &it.ChannelID, &it.ChannelName, &it.IssuedByUserID, &it.IssuedByHandle, &it.PlanTier, &it.MaxMembers, &it.MaxWorkerDevices, &exp, &it.InstancePubkeyHex, &it.CreatedAt); err != nil {
				return nil, err
			}
			if exp.Valid {
				v := exp.Int64
				it.ExpiresAt = &v
			}
			items = append(items, it)
		}
		return items, rows.Err()
	}
	return items, nil
}

func (s *Server) upsertChannelMeta(ctx context.Context, channelID, status, chatStyle string) error {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return err
	}
	if status == "" {
		status = "active"
	}
	if chatStyle == "" {
		chatStyle = "bubble"
	}
	nowMs := s.clock()
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			INSERT INTO official_channel_meta (channel_id, status, default_chat_style, updated_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (channel_id) DO UPDATE SET status = EXCLUDED.status, default_chat_style = EXCLUDED.default_chat_style, updated_at = EXCLUDED.updated_at`,
			channelID, status, chatStyle, nowMs)
		return err
	}
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			INSERT INTO official_channel_meta (channel_id, status, default_chat_style, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (channel_id) DO UPDATE SET status = excluded.status, default_chat_style = excluded.default_chat_style, updated_at = excluded.updated_at`,
			channelID, status, chatStyle, nowMs)
		return err
	}
	return nil
}

func (s *Server) enrichOpsChannelMeta(ctx context.Context, item *opsChannelItem) {
	if item == nil {
		return
	}
	if item.Status == "" {
		item.Status = "active"
	}
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return
	}
	var st, style string
	if pool := s.pgPool(); pool != nil {
		if err := pool.QueryRow(ctx, `SELECT status, default_chat_style FROM official_channel_meta WHERE channel_id = $1`, item.ID).Scan(&st, &style); err == nil {
			if st != "" {
				item.Status = st
			}
			if style != "" {
				item.DefaultChatStyle = style
			}
		}
	} else if db := s.sqlDB(); db != nil {
		if err := db.QueryRowContext(ctx, `SELECT status, default_chat_style FROM official_channel_meta WHERE channel_id = ?`, item.ID).Scan(&st, &style); err == nil {
			if st != "" {
				item.Status = st
			}
			if style != "" {
				item.DefaultChatStyle = style
			}
		}
	}
	if item.HostMode == protocol.HostModeOfficialCloud {
		if chRec, err := s.store.GetChannel(ctx, item.ID); err == nil && chRec.AvatarURL != "" {
			item.AvatarURL = chRec.AvatarURL
		}
		if cnt, err := s.store.CountChannelMembers(ctx, item.ID); err == nil && cnt > 0 {
			item.ReportedMembers = cnt
		}
		if item.Status == "paused" || item.Status == "banned" {
			item.Online = false
		}
	}
}

func (s *Server) updateRegisteredChannelFields(
	ctx context.Context,
	channelID string,
	name, description, endpointURL *string,
	isPublic *bool,
	status, chatStyle *string,
) (opsChannelItem, error) {
	rec, err := s.store.GetRegisteredChannel(ctx, channelID)
	if err != nil {
		return opsChannelItem{}, err
	}
	nextName := rec.Name
	if name != nil && strings.TrimSpace(*name) != "" {
		nextName = strings.TrimSpace(*name)
	}
	nextDesc := rec.Description
	if description != nil {
		nextDesc = strings.TrimSpace(*description)
	}
	nextEp := rec.EndpointURL
	if endpointURL != nil {
		nextEp = strings.TrimSpace(*endpointURL)
	}
	nextPub := rec.IsPublicListed
	if isPublic != nil {
		nextPub = *isPublic
	}
	nowMs := s.clock()

	if pool := s.pgPool(); pool != nil {
		_, err = pool.Exec(ctx, `
			UPDATE registered_channels
			SET name = $1, description = $2, endpoint_url = $3, is_public_listed = $4, updated_at = $5
			WHERE id = $6`, nextName, nextDesc, nextEp, nextPub, nowMs, channelID)
		if err != nil {
			return opsChannelItem{}, err
		}
		_, _ = pool.Exec(ctx, `UPDATE channels SET name = $1, description = $2, updated_at = $3 WHERE id = $4`, nextName, nextDesc, nowMs, channelID)
	} else if db := s.sqlDB(); db != nil {
		pubInt := 0
		if nextPub {
			pubInt = 1
		}
		_, err = db.ExecContext(ctx, `
			UPDATE registered_channels
			SET name = ?, description = ?, endpoint_url = ?, is_public_listed = ?, updated_at = ?
			WHERE id = ?`, nextName, nextDesc, nextEp, pubInt, nowMs, channelID)
		if err != nil {
			return opsChannelItem{}, err
		}
		_, _ = db.ExecContext(ctx, `UPDATE channels SET name = ?, description = ?, updated_at = ? WHERE id = ?`, nextName, nextDesc, nowMs, channelID)
	}

	if status != nil || chatStyle != nil {
		curStatus := "active"
		curStyle := "bubble"
		if status != nil && *status != "" {
			curStatus = *status
		}
		if chatStyle != nil && *chatStyle != "" {
			curStyle = *chatStyle
		}
		_ = s.upsertChannelMeta(ctx, channelID, curStatus, curStyle)
	}

	fresh, err := s.store.GetRegisteredChannel(ctx, channelID)
	if err != nil {
		return opsChannelItem{}, err
	}
	item := s.toOpsChannelItem(fresh, "", "", "", "")
	s.enrichOpsChannelMeta(ctx, &item)
	return item, nil
}

func (s *Server) rotateRegisteredChannelSecret(ctx context.Context, channelID string) (string, error) {
	if _, err := s.store.GetRegisteredChannel(ctx, channelID); err != nil {
		return "", err
	}
	newSecret := "chs_" + opsRandomHex(24)
	hash := sha256HexString(newSecret)
	nowMs := s.clock()
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `UPDATE registered_channels SET channel_secret_hash = $1, updated_at = $2 WHERE id = $3`, hash, nowMs, channelID)
		return newSecret, err
	}
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `UPDATE registered_channels SET channel_secret_hash = ?, updated_at = ? WHERE id = ?`, hash, nowMs, channelID)
		return newSecret, err
	}
	return "", store.ErrNotFound
}

func (s *Server) deleteOfficialChannel(ctx context.Context, channelID string) error {
	_ = s.ensureOpsExtendedSchema(ctx)
	if pool := s.pgPool(); pool != nil {
		_, _ = pool.Exec(ctx, `DELETE FROM official_channel_meta WHERE channel_id = $1`, channelID)
		_, _ = pool.Exec(ctx, `DELETE FROM channel_members WHERE channel_id = $1`, channelID)
		_, _ = pool.Exec(ctx, `DELETE FROM conversations WHERE channel_id = $1`, channelID)
		_, _ = pool.Exec(ctx, `DELETE FROM channels WHERE id = $1`, channelID)
		tag, err := pool.Exec(ctx, `DELETE FROM registered_channels WHERE id = $1`, channelID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return store.ErrNotFound
		}
		return nil
	}
	if db := s.sqlDB(); db != nil {
		_, _ = db.ExecContext(ctx, `DELETE FROM official_channel_meta WHERE channel_id = ?`, channelID)
		_, _ = db.ExecContext(ctx, `DELETE FROM channel_members WHERE channel_id = ?`, channelID)
		_, _ = db.ExecContext(ctx, `DELETE FROM conversations WHERE channel_id = ?`, channelID)
		_, _ = db.ExecContext(ctx, `DELETE FROM channels WHERE id = ?`, channelID)
		res, err := db.ExecContext(ctx, `DELETE FROM registered_channels WHERE id = ?`, channelID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		return nil
	}
	return store.ErrNotFound
}

func (s *Server) syncOfficialUserFromGitHub(ctx context.Context, userID string) (store.UserRecord, error) {
	uRec, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		return store.UserRecord{}, err
	}
	var subject string
	if pool := s.pgPool(); pool != nil {
		_ = pool.QueryRow(ctx, `SELECT subject FROM user_sso_identities WHERE user_id = $1 AND provider = 'github' LIMIT 1`, userID).Scan(&subject)
	} else if db := s.sqlDB(); db != nil {
		_ = db.QueryRowContext(ctx, `SELECT subject FROM local_user_sso_identities WHERE user_id = ? AND provider = 'github' LIMIT 1`, userID).Scan(&subject)
	}
	if strings.TrimSpace(subject) == "" {
		return uRec, nil
	}
	// Query public GitHub user profile by numeric id (no user token required; safe best-effort refresh).
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.githubAuth.apiBase()+"/user/"+strings.TrimSpace(subject), nil)
	if err != nil {
		return uRec, nil
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "tinadec-denv-official")
	resp, err := client.Do(req)
	if err != nil {
		return uRec, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return uRec, nil
	}
	var gh githubUserProfile
	if err := json.NewDecoder(resp.Body).Decode(&gh); err != nil {
		return uRec, nil
	}
	nextDisplay := strings.TrimSpace(gh.Name)
	if nextDisplay == "" {
		nextDisplay = strings.TrimSpace(gh.Login)
	}
	if nextDisplay == "" {
		nextDisplay = uRec.DisplayName
	}
	nextAvatar := strings.TrimSpace(gh.AvatarURL)
	if nextAvatar == "" {
		nextAvatar = uRec.AvatarURL
	}
	nextBio := strings.TrimSpace(gh.Bio)
	if nextBio == "" {
		nextBio = uRec.StatusText
	}
	nowMs := s.clock()
	if pool := s.pgPool(); pool != nil {
		_, _ = pool.Exec(ctx, `UPDATE users SET display_name = $1, avatar_url = $2, status_text = $3, updated_at = $4 WHERE id = $5`,
			nextDisplay, nextAvatar, nextBio, nowMs, userID)
	} else if db := s.sqlDB(); db != nil {
		_, _ = db.ExecContext(ctx, `UPDATE local_users SET display_name = ?, avatar_url = ?, status_text = ?, updated_at = ? WHERE id = ?`,
			nextDisplay, nextAvatar, nextBio, nowMs, userID)
	}
	if fresh, fErr := s.store.GetUserByID(ctx, userID); fErr == nil {
		return fresh, nil
	}
	return uRec, nil
}

func (s *Server) listPersonalTokens(ctx context.Context, userID string) ([]officialPersonalTokenItem, error) {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return nil, err
	}
	items := []officialPersonalTokenItem{}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, name, token_prefix, scopes, last_used_at, expires_at, revoked_at, created_at
			FROM official_personal_tokens WHERE user_id = $1 AND revoked_at IS NULL ORDER BY created_at DESC`, userID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var it officialPersonalTokenItem
			var lu, exp, rev sql.NullInt64
			if err := rows.Scan(&it.ID, &it.Name, &it.TokenPrefix, &it.Scopes, &lu, &exp, &rev, &it.CreatedAt); err != nil {
				return nil, err
			}
			if lu.Valid {
				v := lu.Int64
				it.LastUsedAt = &v
			}
			if exp.Valid {
				v := exp.Int64
				it.ExpiresAt = &v
			}
			if rev.Valid {
				v := rev.Int64
				it.RevokedAt = &v
			}
			items = append(items, it)
		}
		return items, rows.Err()
	}
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, name, token_prefix, scopes, last_used_at, expires_at, revoked_at, created_at
			FROM official_personal_tokens WHERE user_id = ? AND revoked_at IS NULL ORDER BY created_at DESC`, userID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var it officialPersonalTokenItem
			var lu, exp, rev sql.NullInt64
			if err := rows.Scan(&it.ID, &it.Name, &it.TokenPrefix, &it.Scopes, &lu, &exp, &rev, &it.CreatedAt); err != nil {
				return nil, err
			}
			if lu.Valid {
				v := lu.Int64
				it.LastUsedAt = &v
			}
			if exp.Valid {
				v := exp.Int64
				it.ExpiresAt = &v
			}
			if rev.Valid {
				v := rev.Int64
				it.RevokedAt = &v
			}
			items = append(items, it)
		}
		return items, rows.Err()
	}
	return items, nil
}

func (s *Server) createPersonalToken(ctx context.Context, userID, name, scopes string, expiresInDays int) (officialPersonalTokenItem, string, error) {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return officialPersonalTokenItem{}, "", err
	}
	id := "pat_" + opsRandomHex(10)
	rawToken := "denv_pat_" + opsRandomHex(24)
	prefix := rawToken[:16]
	hash := sha256HexString(rawToken)
	nowMs := s.clock()
	var expPtr *int64
	var expVal any
	if expiresInDays > 0 {
		v := nowMs + int64(expiresInDays)*24*time.Hour.Milliseconds()
		expPtr = &v
		expVal = v
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			INSERT INTO official_personal_tokens (id, user_id, name, token_prefix, token_hash, scopes, expires_at, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, id, userID, name, prefix, hash, scopes, expVal, nowMs)
		if err != nil {
			return officialPersonalTokenItem{}, "", err
		}
	} else if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			INSERT INTO official_personal_tokens (id, user_id, name, token_prefix, token_hash, scopes, expires_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, userID, name, prefix, hash, scopes, expVal, nowMs)
		if err != nil {
			return officialPersonalTokenItem{}, "", err
		}
	}
	return officialPersonalTokenItem{
		ID:          id,
		Name:        name,
		TokenPrefix: prefix,
		Scopes:      scopes,
		ExpiresAt:   expPtr,
		CreatedAt:   nowMs,
	}, rawToken, nil
}

func (s *Server) revokePersonalToken(ctx context.Context, userID, tokenID string) error {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return err
	}
	nowMs := s.clock()
	if pool := s.pgPool(); pool != nil {
		tag, err := pool.Exec(ctx, `UPDATE official_personal_tokens SET revoked_at = $1 WHERE id = $2 AND user_id = $3 AND revoked_at IS NULL`, nowMs, tokenID, userID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return store.ErrNotFound
		}
		return nil
	}
	if db := s.sqlDB(); db != nil {
		res, err := db.ExecContext(ctx, `UPDATE official_personal_tokens SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`, nowMs, tokenID, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		return nil
	}
	return store.ErrNotFound
}

// ---- Platform Settings Load/Save Helpers ----

func (s *Server) loadPlatformSetting(ctx context.Context, key string, dst any) bool {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return false
	}
	var raw string
	if pool := s.pgPool(); pool != nil {
		if err := pool.QueryRow(ctx, `SELECT value_json FROM official_platform_settings WHERE key = $1`, key).Scan(&raw); err != nil {
			return false
		}
	} else if db := s.sqlDB(); db != nil {
		if err := db.QueryRowContext(ctx, `SELECT value_json FROM official_platform_settings WHERE key = ?`, key).Scan(&raw); err != nil {
			return false
		}
	} else {
		return false
	}
	return json.Unmarshal([]byte(raw), dst) == nil
}

func (s *Server) savePlatformSetting(ctx context.Context, key string, val any, updatedBy string) error {
	if err := s.ensureOpsExtendedSchema(ctx); err != nil {
		return err
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	nowMs := s.clock()
	if pool := s.pgPool(); pool != nil {
		_, err = pool.Exec(ctx, `
			INSERT INTO official_platform_settings (key, value_json, updated_by, updated_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (key) DO UPDATE SET value_json = EXCLUDED.value_json, updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`,
			key, string(raw), updatedBy, nowMs)
		return err
	}
	if db := s.sqlDB(); db != nil {
		_, err = db.ExecContext(ctx, `
			INSERT INTO official_platform_settings (key, value_json, updated_by, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET value_json = excluded.value_json, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
			key, string(raw), updatedBy, nowMs)
		return err
	}
	return nil
}

func (s *Server) getCloudHostingPolicy(ctx context.Context) cloudHostingPolicy {
	out := cloudHostingPolicy{
		FreeCloudWorkspacesPerUser:   3,
		DefaultMaxMembers:            license.DefaultFreeMaxMembers,
		DefaultMaxWorkers:            license.DefaultFreeMaxWorkerDevices,
		AllowPublicDirectorySelfList: true,
	}
	_ = s.loadPlatformSetting(ctx, "cloud_hosting_policy", &out)
	return out
}

func (s *Server) getAuthFederationPolicy(ctx context.Context) authFederationPolicy {
	out := authFederationPolicy{
		AllowedCallbackDomains: []string{"*.lincube.top", "localhost", "127.0.0.1"},
		EnforceGitHubAvatar:    true,
	}
	_ = s.loadPlatformSetting(ctx, "auth_federation_policy", &out)
	out.EnforceGitHubAvatar = true
	return out
}

func (s *Server) getNetworkInfraConfig(ctx context.Context) networkInfraConfig {
	out := networkInfraConfig{
		RelayEnabled:           true,
		RelayURL:               strings.TrimRight(s.issuerURL, "/") + "/ws/v1/relay",
		TurnURLs:               []string{"stun:stun.cloudflare.com:3478"},
		SfuProvider:            "pion_builtin",
		SfuURL:                 "",
		CloudflareTunnelPreset: "docker compose -f deploy/docker-compose.selfhost.yml --profile cloudflare up -d",
		TailscalePreset:        "DENV_TSNET_ENABLED=true DENV_TSNET_HOSTNAME=denv-node ./denv-selfhost",
	}
	_ = s.loadPlatformSetting(ctx, "network_infra_config", &out)
	return out
}

func (s *Server) getStorageMailPushConfig(ctx context.Context) storageMailPushConfig {
	out := storageMailPushConfig{
		BlobDriver: "local",
		SmtpPort:   587,
	}
	_ = s.loadPlatformSetting(ctx, "storage_mail_push_config", &out)
	return out
}

func (s *Server) getReleaseChannelsConfig(ctx context.Context) releaseChannelsConfig {
	nowMs := s.clock()
	out := releaseChannelsConfig{
		Channel: "stable",
		Artifacts: []releaseArtifactItem{
			{
				Component:    "denv-selfhost",
				Version:      ResolvedServerVersion(),
				ReleaseNotes: "Official Unified Identity, Cloud Hub & Self-Host Server",
				DownloadURL:  "https://github.com/Tinadec/TinadecDenv/releases/latest",
				PublishedAt:  nowMs,
			},
			{
				Component:    "TinadecOffice",
				Version:      "0.9.0",
				ReleaseNotes: "Unified Partner Desk, Doc 08 Artifact Auto-Backfill & Denv Bridge v4",
				DownloadURL:  "https://github.com/Tinadec/TinadecOffice/releases/latest",
				PublishedAt:  nowMs,
			},
			{
				Component:    "TinadecTerminal",
				Version:      "0.2.0",
				ReleaseNotes: "Layered Ring 0/1 Headless Terminal Agent & CLI Bridge",
				DownloadURL:  "https://github.com/Tinadec/TinadecTerminal/releases/latest",
				PublishedAt:  nowMs,
			},
		},
	}
	_ = s.loadPlatformSetting(ctx, "release_channels_config", &out)
	return out
}

func (s *Server) getBillingPlatformConfig(ctx context.Context) billingPlatformConfig {
	out := billingPlatformConfig{
		BillingEnabled: false,
		WebhookURL:     "",
		Coupons:        []billingCouponItem{},
	}
	_ = s.loadPlatformSetting(ctx, "billing_platform_config", &out)
	if out.Coupons == nil {
		out.Coupons = []billingCouponItem{}
	}
	return out
}

// ---- Small Pure Utilities ----

func opsRandomHex(numBytes int) string {
	buf := make([]byte, numBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func sha256HexString(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func marshalCompactJSON(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func maskSecretTail(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) <= 6 {
		if s == "" {
			return ""
		}
		return "******"
	}
	return s[:4] + "******" + s[len(s)-4:]
}
