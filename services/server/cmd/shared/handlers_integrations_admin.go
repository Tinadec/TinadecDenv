package shared

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/auth"
	"tinadec.dev/denv/server/internal/blobstore"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

const (
	kvKeyAdminOIDCConfig    = "admin_oidc_config_v1"
	kvKeyAdminOIDCMasterKey = "admin_oidc_master_key_v1"
	aadAdminOIDCConfig      = "admin_oidc:config:v1"

	kvKeyConnectorsMasterKey = "connectors_master_key_v1"
	kvKeySCMMasterKey        = "scm_master_key_v1"
)

type persistedOIDCProvider struct {
	Name         string   `json:"name"`
	DisplayName  string   `json:"display_name"`
	Issuer       string   `json:"issuer"`
	AuthorizeURL string   `json:"authorize_url"`
	TokenURL     string   `json:"token_url"`
	JWKSURL      string   `json:"jwks_url"`
	DiscoveryURL string   `json:"discovery_url"`
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret,omitempty"`
	RedirectURI  string   `json:"redirect_uri"`
	Scopes       []string `json:"scopes"`
	TokenFormat  string   `json:"token_format"`
	Enabled      bool     `json:"enabled"`
}

type persistedOIDCConfig struct {
	Enabled   bool                    `json:"enabled"`
	Providers []persistedOIDCProvider `json:"providers"`
	UpdatedAt int64                   `json:"updated_at"`
}

type redactedOIDCProviderDTO struct {
	Name               string   `json:"name"`
	DisplayName        string   `json:"display_name"`
	Issuer             string   `json:"issuer"`
	AuthorizeURL       string   `json:"authorize_url"`
	TokenURL           string   `json:"token_url"`
	JWKSURL            string   `json:"jwks_url"`
	DiscoveryURL       string   `json:"discovery_url"`
	ClientID           string   `json:"client_id"`
	ClientSecret       string   `json:"client_secret"`
	HasClientSecret    bool     `json:"has_client_secret"`
	ClientSecretMasked string   `json:"client_secret_masked"`
	RedirectURI        string   `json:"redirect_uri"`
	Scopes             []string `json:"scopes"`
	TokenFormat        string   `json:"token_format"`
	Enabled            bool     `json:"enabled"`
	Source             string   `json:"source"`
}

type redactedOIDCSummaryDTO struct {
	Enabled   bool                      `json:"enabled"`
	Providers []redactedOIDCProviderDTO `json:"providers"`
	UpdatedAt int64                     `json:"updated_at"`
}

type adminConnectorBindingDTO struct {
	ID                string   `json:"id"`
	ConversationID    string   `json:"conversation_id"`
	ExternalChannelID string   `json:"external_channel_id"`
	SyncMode          string   `json:"sync_mode"`
	Enabled           bool     `json:"enabled"`
	WebhookURL        string   `json:"webhook_url"`
	HasCredentials    bool     `json:"has_credentials"`
	CredentialKeys    []string `json:"credential_keys"`
	CreatedAt         int64    `json:"created_at"`
}

type adminConnectorKindSummaryDTO struct {
	Kind          string                     `json:"kind"`
	Label         string                     `json:"label"`
	Enabled       bool                       `json:"enabled"`
	Configured    bool                       `json:"configured"`
	BindingsCount int                        `json:"bindings_count"`
	Bindings      []adminConnectorBindingDTO `json:"bindings"`
}

type adminSCMConnectionDTO struct {
	ID               string `json:"id"`
	Provider         string `json:"provider"`
	BaseURL          string `json:"base_url"`
	RepoFullName     string `json:"repo_full_name"`
	SyncIssues       bool   `json:"sync_issues"`
	SyncPRs          bool   `json:"sync_prs"`
	WebhookURL       string `json:"webhook_url"`
	HasAccessToken   bool   `json:"has_access_token"`
	HasWebhookSecret bool   `json:"has_webhook_secret"`
	CreatedAt        int64  `json:"created_at"`
}

type adminSCMSummaryDTO struct {
	Enabled     bool                    `json:"enabled"`
	Connections []adminSCMConnectionDTO `json:"connections"`
}

var connectorKindsOrder = []struct {
	Kind  string
	Label string
}{
	{"lark", "Feishu / Lark"},
	{"wecom", "WeCom"},
	{"slack", "Slack"},
	{"telegram", "Telegram"},
	{"qq", "QQ Bot"},
	{"wechat", "WeChat"},
}

func maskAdminSecret(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "****"
	}
	return "****" + s[len(s)-4:]
}

func registerIntegrationsAdminRoutes(mux *http.ServeMux, s *Server) {
	mux.HandleFunc("GET /api/v1/admin/integrations/summary", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		summary, err := s.buildIntegrationsSummary(r.Context(), cctx.ChannelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, summary)
	}))

	mux.HandleFunc("PUT /api/v1/admin/integrations/oidc", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		if s.gate != nil {
			if err := s.gate.AllowWrite(r.Context()); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		var req struct {
			Enabled   bool                    `json:"enabled"`
			Providers []persistedOIDCProvider `json:"providers"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		updated, err := s.updateAdminOIDCConfig(r.Context(), req.Enabled, req.Providers)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, updated)
	}))

	mux.HandleFunc("PUT /api/v1/admin/integrations/connectors/{kind}", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if s.gate != nil {
			if err := s.gate.AllowWrite(r.Context()); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		kind := normalizeConnectorKind(r.PathValue("kind"))
		if kind == "" {
			WriteProblemDetails(w, r, NewHTTPError(http.StatusBadRequest, "validation_error", "unsupported connector kind (allowed: lark, wecom, slack, telegram, qq, wechat)", nil, nil))
			return
		}
		var req struct {
			ID                string            `json:"id,omitempty"`
			ConversationID    string            `json:"conversation_id"`
			ExternalChannelID string            `json:"external_channel_id"`
			SyncMode          string            `json:"sync_mode,omitempty"`
			Enabled           *bool             `json:"enabled,omitempty"`
			Credentials       map[string]string `json:"credentials,omitempty"`
			Delete            bool              `json:"delete,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		binding, kindSummary, err := s.upsertAdminConnector(r.Context(), cctx.ChannelID, kind, req.ID, req.ConversationID, req.ExternalChannelID, req.SyncMode, enabled, req.Credentials, req.Delete)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"binding":   binding,
			"connector": kindSummary,
		})
	}))

	mux.HandleFunc("PUT /api/v1/admin/integrations/scm", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if s.gate != nil {
			if err := s.gate.AllowWrite(r.Context()); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		var req struct {
			ID            string `json:"id,omitempty"`
			Provider      string `json:"provider"`
			BaseURL       string `json:"base_url,omitempty"`
			RepoFullName  string `json:"repo_full_name"`
			AccessToken   string `json:"access_token,omitempty"`
			WebhookSecret string `json:"webhook_secret,omitempty"`
			SyncIssues    *bool  `json:"sync_issues,omitempty"`
			SyncPRs       *bool  `json:"sync_prs,omitempty"`
			Delete        bool   `json:"delete,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		syncIssues := true
		if req.SyncIssues != nil {
			syncIssues = *req.SyncIssues
		}
		syncPRs := true
		if req.SyncPRs != nil {
			syncPRs = *req.SyncPRs
		}
		conn, summary, err := s.upsertAdminSCM(r.Context(), cctx.ChannelID, req.ID, req.Provider, req.BaseURL, req.RepoFullName, req.AccessToken, req.WebhookSecret, syncIssues, syncPRs, req.Delete)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"connection": conn,
			"scm":        summary,
		})
	}))
}

func normalizeConnectorKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "lark", "feishu":
		return "lark"
	case "wecom":
		return "wecom"
	case "slack":
		return "slack"
	case "telegram", "tg":
		return "telegram"
	case "qq":
		return "qq"
	case "wechat":
		return "wechat"
	default:
		return ""
	}
}

func (s *Server) getOIDCProvider() *auth.ExternalOIDCProvider {
	s.oidcMu.RLock()
	p := s.oidcProv
	s.oidcMu.RUnlock()
	return p
}

func (s *Server) reloadOIDCProvider(ctx context.Context) error {
	persisted, found, err := s.loadAdminOIDCConfig(ctx)
	if err != nil {
		return err
	}
	merged := make([]auth.OIDCProviderConfig, 0, len(s.staticOIDC)+len(persisted.Providers))
	seen := make(map[string]struct{})
	if found && persisted.Enabled {
		for _, p := range persisted.Providers {
			if !p.Enabled || strings.TrimSpace(p.Name) == "" {
				continue
			}
			name := strings.TrimSpace(p.Name)
			seen[name] = struct{}{}
			merged = append(merged, auth.OIDCProviderConfig{
				Name:         name,
				DisplayName:  p.DisplayName,
				Issuer:       p.Issuer,
				AuthorizeURL: p.AuthorizeURL,
				TokenURL:     p.TokenURL,
				JWKSURL:      p.JWKSURL,
				DiscoveryURL: p.DiscoveryURL,
				ClientID:     p.ClientID,
				ClientSecret: p.ClientSecret,
				RedirectURI:  p.RedirectURI,
				Scopes:       append([]string(nil), p.Scopes...),
				TokenFormat:  p.TokenFormat,
			})
		}
	}
	for _, st := range s.staticOIDC {
		name := strings.TrimSpace(st.Name)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		merged = append(merged, st)
	}
	prov, err := auth.NewExternalOIDCProvider(
		s.store,
		s.builtInAuth,
		merged,
		nil,
		func() time.Time { return time.UnixMilli(s.clock()) },
	)
	if err != nil {
		return err
	}
	s.oidcMu.Lock()
	s.oidcProv = prov
	s.oidcMu.Unlock()
	return nil
}

func (s *Server) buildIntegrationsSummary(ctx context.Context, channelID string) (map[string]any, error) {
	oidcSummary, err := s.getRedactedOIDCSummary(ctx)
	if err != nil {
		return nil, err
	}
	connsSummary, err := s.listAdminConnectorsSummary(ctx, channelID)
	if err != nil {
		return nil, err
	}
	scmSummary, err := s.listAdminSCMSummary(ctx, channelID)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"oidc":       oidcSummary,
		"connectors": connsSummary,
		"scm":        scmSummary,
	}, nil
}

func (s *Server) getRedactedOIDCSummary(ctx context.Context) (redactedOIDCSummaryDTO, error) {
	persisted, found, err := s.loadAdminOIDCConfig(ctx)
	if err != nil {
		return redactedOIDCSummaryDTO{}, err
	}
	out := redactedOIDCSummaryDTO{
		Enabled:   persisted.Enabled,
		Providers: []redactedOIDCProviderDTO{},
		UpdatedAt: persisted.UpdatedAt,
	}
	seen := make(map[string]struct{})
	if found {
		for _, p := range persisted.Providers {
			seen[p.Name] = struct{}{}
			scopes := p.Scopes
			if len(scopes) == 0 {
				scopes = []string{"openid", "profile", "email"}
			}
			tf := p.TokenFormat
			if tf == "" {
				tf = "auto"
			}
			out.Providers = append(out.Providers, redactedOIDCProviderDTO{
				Name:               p.Name,
				DisplayName:        p.DisplayName,
				Issuer:             p.Issuer,
				AuthorizeURL:       p.AuthorizeURL,
				TokenURL:           p.TokenURL,
				JWKSURL:            p.JWKSURL,
				DiscoveryURL:       p.DiscoveryURL,
				ClientID:           p.ClientID,
				ClientSecret:       "",
				HasClientSecret:    p.ClientSecret != "",
				ClientSecretMasked: maskAdminSecret(p.ClientSecret),
				RedirectURI:        p.RedirectURI,
				Scopes:             scopes,
				TokenFormat:        tf,
				Enabled:            p.Enabled,
				Source:             "admin",
			})
		}
	}
	for _, st := range s.staticOIDC {
		if _, ok := seen[st.Name]; ok {
			continue
		}
		scopes := st.Scopes
		if len(scopes) == 0 {
			scopes = []string{"openid", "profile", "email"}
		}
		tf := st.TokenFormat
		if tf == "" {
			tf = "auto"
		}
		out.Enabled = true
		out.Providers = append(out.Providers, redactedOIDCProviderDTO{
			Name:               st.Name,
			DisplayName:        st.DisplayName,
			Issuer:             st.Issuer,
			AuthorizeURL:       st.AuthorizeURL,
			TokenURL:           st.TokenURL,
			JWKSURL:            st.JWKSURL,
			DiscoveryURL:       st.DiscoveryURL,
			ClientID:           st.ClientID,
			ClientSecret:       "",
			HasClientSecret:    st.ClientSecret != "",
			ClientSecretMasked: maskAdminSecret(st.ClientSecret),
			RedirectURI:        st.RedirectURI,
			Scopes:             scopes,
			TokenFormat:        tf,
			Enabled:            true,
			Source:             "env",
		})
	}
	return out, nil
}

func (s *Server) updateAdminOIDCConfig(ctx context.Context, enabled bool, incoming []persistedOIDCProvider) (redactedOIDCSummaryDTO, error) {
	existing, _, err := s.loadAdminOIDCConfig(ctx)
	if err != nil {
		return redactedOIDCSummaryDTO{}, err
	}
	existingByName := make(map[string]persistedOIDCProvider, len(existing.Providers))
	for _, p := range existing.Providers {
		existingByName[strings.TrimSpace(p.Name)] = p
	}

	nextList := make([]persistedOIDCProvider, 0, len(incoming))
	seen := make(map[string]struct{}, len(incoming))
	for _, raw := range incoming {
		name := strings.TrimSpace(raw.Name)
		if name == "" {
			return redactedOIDCSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "OIDC provider name is required", nil, nil)
		}
		if _, dup := seen[name]; dup {
			return redactedOIDCSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "duplicate OIDC provider name: "+name, nil, nil)
		}
		seen[name] = struct{}{}

		p := persistedOIDCProvider{
			Name:         name,
			DisplayName:  strings.TrimSpace(raw.DisplayName),
			Issuer:       strings.TrimSpace(raw.Issuer),
			AuthorizeURL: strings.TrimSpace(raw.AuthorizeURL),
			TokenURL:     strings.TrimSpace(raw.TokenURL),
			JWKSURL:      strings.TrimSpace(raw.JWKSURL),
			DiscoveryURL: strings.TrimSpace(raw.DiscoveryURL),
			ClientID:     strings.TrimSpace(raw.ClientID),
			ClientSecret: strings.TrimSpace(raw.ClientSecret),
			RedirectURI:  strings.TrimSpace(raw.RedirectURI),
			Scopes:       store.NormalizeStringsSet(raw.Scopes),
			TokenFormat:  strings.TrimSpace(raw.TokenFormat),
			Enabled:      raw.Enabled,
		}
		if p.DisplayName == "" {
			p.DisplayName = name
		}
		if len(p.Scopes) == 0 {
			p.Scopes = []string{"openid", "profile", "email"}
		}
		if p.TokenFormat == "" {
			p.TokenFormat = "auto"
		}
		if p.TokenFormat != "auto" && p.TokenFormat != "form" && p.TokenFormat != "json" {
			return redactedOIDCSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid OIDC token_format", nil, nil)
		}
		// Blank client_secret preserves existing stored secret.
		if p.ClientSecret == "" {
			if prev, ok := existingByName[name]; ok {
				p.ClientSecret = prev.ClientSecret
			}
		}
		// Validate non-empty URLs against SSRF.
		for _, uStr := range []string{p.Issuer, p.AuthorizeURL, p.TokenURL, p.JWKSURL, p.DiscoveryURL} {
			if uStr != "" {
				if _, uErr := blobstore.ValidateRemoteURL(uStr, s.allowLoopbackRemotes); uErr != nil {
					return redactedOIDCSummaryDTO{}, mapBlobStoreHTTPError(uErr)
				}
			}
		}
		if p.Enabled && p.Issuer == "" && p.AuthorizeURL == "" {
			return redactedOIDCSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "enabled OIDC provider requires issuer or authorize_url", nil, nil)
		}
		nextList = append(nextList, p)
	}

	nextCfg := persistedOIDCConfig{
		Enabled:   enabled,
		Providers: nextList,
		UpdatedAt: s.clock(),
	}
	if err := s.saveAdminOIDCConfig(ctx, nextCfg); err != nil {
		return redactedOIDCSummaryDTO{}, err
	}
	if err := s.reloadOIDCProvider(ctx); err != nil {
		return redactedOIDCSummaryDTO{}, err
	}
	return s.getRedactedOIDCSummary(ctx)
}

func (s *Server) loadAdminOIDCConfig(ctx context.Context) (persistedOIDCConfig, bool, error) {
	rawEnc, err := s.store.GetInstanceKV(ctx, kvKeyAdminOIDCConfig)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return persistedOIDCConfig{}, false, nil
		}
		return persistedOIDCConfig{}, false, err
	}
	rawEnc = strings.TrimSpace(rawEnc)
	if rawEnc == "" {
		return persistedOIDCConfig{}, false, nil
	}
	key, err := s.resolveDomainAESKey(ctx, "DENV_OIDC_MASTER_KEY", kvKeyAdminOIDCMasterKey, ":admin_oidc:aes256gcm:v1")
	if err != nil {
		return persistedOIDCConfig{}, false, err
	}
	plain, err := decryptAESGCMString(key, aadAdminOIDCConfig, rawEnc)
	if err != nil {
		return persistedOIDCConfig{}, false, err
	}
	var cfg persistedOIDCConfig
	if err := json.Unmarshal([]byte(plain), &cfg); err != nil {
		return persistedOIDCConfig{}, false, err
	}
	return cfg, true, nil
}

func (s *Server) saveAdminOIDCConfig(ctx context.Context, cfg persistedOIDCConfig) error {
	key, err := s.resolveDomainAESKey(ctx, "DENV_OIDC_MASTER_KEY", kvKeyAdminOIDCMasterKey, ":admin_oidc:aes256gcm:v1")
	if err != nil {
		return err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	enc, err := encryptAESGCMString(key, aadAdminOIDCConfig, string(raw))
	if err != nil {
		return err
	}
	return s.store.SetInstanceKV(ctx, kvKeyAdminOIDCConfig, enc, cfg.UpdatedAt)
}

func (s *Server) listAdminConnectorsSummary(ctx context.Context, channelID string) ([]adminConnectorKindSummaryDTO, error) {
	byKind := make(map[string][]adminConnectorBindingDTO)
	connKey, _ := s.resolveDomainAESKey(ctx, "DENV_CONNECTORS_MASTER_KEY", kvKeyConnectorsMasterKey, ":connectors:aes256gcm:v1")

	addRow := func(id, platform, convID, extID, credsEnc, syncMode string, enabled bool, createdAt int64) {
		k := normalizeConnectorKind(platform)
		if k == "" {
			k = strings.ToLower(strings.TrimSpace(platform))
		}
		keys := []string{}
		hasCreds := strings.TrimSpace(credsEnc) != ""
		if hasCreds && len(connKey) == 32 {
			if plain, err := decryptAESGCMString(connKey, "connectors:"+channelID, credsEnc); err == nil {
				var m map[string]string
				if json.Unmarshal([]byte(plain), &m) == nil {
					for mk, mv := range m {
						if strings.TrimSpace(mv) != "" {
							keys = append(keys, mk)
						}
					}
					sort.Strings(keys)
				}
			}
		}
		byKind[k] = append(byKind[k], adminConnectorBindingDTO{
			ID:                id,
			ConversationID:    convID,
			ExternalChannelID: extID,
			SyncMode:          syncMode,
			Enabled:           enabled,
			WebhookURL:        "/api/v1/webhooks/connectors/" + k + "/" + id,
			HasCredentials:    hasCreds,
			CredentialKeys:    keys,
			CreatedAt:         createdAt,
		})
	}

	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, platform, conversation_id, external_channel_id, credentials_enc, sync_mode, enabled, created_at
			FROM connector_bindings WHERE channel_id = ? ORDER BY created_at DESC`, channelID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, platform, convID, extID, credsEnc, syncMode string
			var enabledInt int
			var createdAt int64
			if err := rows.Scan(&id, &platform, &convID, &extID, &credsEnc, &syncMode, &enabledInt, &createdAt); err != nil {
				return nil, err
			}
			addRow(id, platform, convID, extID, credsEnc, syncMode, enabledInt != 0, createdAt)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		rows, err := pg.Pool().Query(ctx, `
			SELECT id, platform, conversation_id, external_channel_id, credentials_enc, sync_mode, enabled, created_at
			FROM connector_bindings WHERE channel_id = $1 ORDER BY created_at DESC`, channelID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, platform, convID, extID, credsEnc, syncMode string
			var enabledInt int
			var createdAt int64
			if err := rows.Scan(&id, &platform, &convID, &extID, &credsEnc, &syncMode, &enabledInt, &createdAt); err != nil {
				return nil, err
			}
			addRow(id, platform, convID, extID, credsEnc, syncMode, enabledInt != 0, createdAt)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	out := make([]adminConnectorKindSummaryDTO, 0, len(connectorKindsOrder))
	for _, spec := range connectorKindsOrder {
		bindings := byKind[spec.Kind]
		if bindings == nil {
			bindings = []adminConnectorBindingDTO{}
		}
		anyEnabled := false
		for _, b := range bindings {
			if b.Enabled {
				anyEnabled = true
				break
			}
		}
		out = append(out, adminConnectorKindSummaryDTO{
			Kind:          spec.Kind,
			Label:         spec.Label,
			Enabled:       anyEnabled,
			Configured:    len(bindings) > 0,
			BindingsCount: len(bindings),
			Bindings:      bindings,
		})
	}
	return out, nil
}

func (s *Server) upsertAdminConnector(
	ctx context.Context,
	channelID, kind, id, convID, extID, syncMode string,
	enabled bool,
	creds map[string]string,
	del bool,
) (*adminConnectorBindingDTO, adminConnectorKindSummaryDTO, error) {
	id = strings.TrimSpace(id)
	convID = strings.TrimSpace(convID)
	extID = strings.TrimSpace(extID)
	syncMode = strings.TrimSpace(syncMode)
	if syncMode == "" {
		syncMode = "bidirectional"
	}
	if syncMode != "bidirectional" && syncMode != "inbound_only" && syncMode != "outbound_only" {
		return nil, adminConnectorKindSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "invalid sync_mode", nil, nil)
	}

	if del {
		if id == "" {
			return nil, adminConnectorKindSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "id is required to delete connector binding", nil, nil)
		}
		if db := s.sqlDB(); db != nil {
			if _, err := db.ExecContext(ctx, `DELETE FROM connector_bindings WHERE channel_id = ? AND id = ? AND platform = ?`, channelID, id, kind); err != nil {
				return nil, adminConnectorKindSummaryDTO{}, err
			}
		} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
			if _, err := pg.Pool().Exec(ctx, `DELETE FROM connector_bindings WHERE channel_id = $1 AND id = $2 AND platform = $3`, channelID, id, kind); err != nil {
				return nil, adminConnectorKindSummaryDTO{}, err
			}
		}
		list, err := s.listAdminConnectorsSummary(ctx, channelID)
		if err != nil {
			return nil, adminConnectorKindSummaryDTO{}, err
		}
		for _, item := range list {
			if item.Kind == kind {
				return nil, item, nil
			}
		}
		return nil, adminConnectorKindSummaryDTO{Kind: kind, Bindings: []adminConnectorBindingDTO{}}, nil
	}

	if convID == "" || extID == "" {
		return nil, adminConnectorKindSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "conversation_id and external_channel_id are required", nil, nil)
	}
	if _, err := s.store.GetConversation(ctx, channelID, convID, ""); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, adminConnectorKindSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "conversation_id not found in channel", nil, err)
		}
		return nil, adminConnectorKindSummaryDTO{}, err
	}

	connKey, err := s.resolveDomainAESKey(ctx, "DENV_CONNECTORS_MASTER_KEY", kvKeyConnectorsMasterKey, ":connectors:aes256gcm:v1")
	if err != nil {
		return nil, adminConnectorKindSummaryDTO{}, err
	}

	mergedCreds := make(map[string]string)
	isUpdate := false
	if id != "" {
		var existingEnc string
		if db := s.sqlDB(); db != nil {
			err := db.QueryRowContext(ctx, `SELECT credentials_enc FROM connector_bindings WHERE channel_id = ? AND id = ? AND platform = ?`, channelID, id, kind).Scan(&existingEnc)
			if err == nil {
				isUpdate = true
			} else if !errors.Is(err, sql.ErrNoRows) {
				return nil, adminConnectorKindSummaryDTO{}, err
			}
		} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
			err := pg.Pool().QueryRow(ctx, `SELECT credentials_enc FROM connector_bindings WHERE channel_id = $1 AND id = $2 AND platform = $3`, channelID, id, kind).Scan(&existingEnc)
			if err == nil {
				isUpdate = true
			}
		}
		if isUpdate && existingEnc != "" {
			if plain, dErr := decryptAESGCMString(connKey, "connectors:"+channelID, existingEnc); dErr == nil {
				_ = json.Unmarshal([]byte(plain), &mergedCreds)
			}
		}
	}
	for k, v := range creds {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		// Preserve existing stored secret if incoming field value is blank.
		if strings.TrimSpace(v) == "" {
			continue
		}
		mergedCreds[k] = v
	}

	credsRaw, _ := json.Marshal(mergedCreds)
	credsEnc, err := encryptAESGCMString(connKey, "connectors:"+channelID, string(credsRaw))
	if err != nil {
		return nil, adminConnectorKindSummaryDTO{}, err
	}

	nowMs := s.clock()
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	if id == "" {
		id = protocol.NewID(protocol.IdPrefixConnectorBinding)
	}

	if db := s.sqlDB(); db != nil {
		if isUpdate {
			_, err = db.ExecContext(ctx, `
				UPDATE connector_bindings
				SET conversation_id = ?, external_channel_id = ?, credentials_enc = ?, sync_mode = ?, enabled = ?
				WHERE channel_id = ? AND id = ? AND platform = ?`,
				convID, extID, credsEnc, syncMode, enabledInt, channelID, id, kind,
			)
		} else {
			_, err = db.ExecContext(ctx, `
				INSERT INTO connector_bindings (
					id, channel_id, platform, conversation_id, external_channel_id,
					credentials_enc, sync_mode, enabled, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, channelID, kind, convID, extID, credsEnc, syncMode, enabledInt, nowMs,
			)
		}
		if err != nil {
			return nil, adminConnectorKindSummaryDTO{}, err
		}
	} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		if isUpdate {
			_, err = pg.Pool().Exec(ctx, `
				UPDATE connector_bindings
				SET conversation_id = $1, external_channel_id = $2, credentials_enc = $3, sync_mode = $4, enabled = $5
				WHERE channel_id = $6 AND id = $7 AND platform = $8`,
				convID, extID, credsEnc, syncMode, enabledInt, channelID, id, kind,
			)
		} else {
			_, err = pg.Pool().Exec(ctx, `
				INSERT INTO connector_bindings (
					id, channel_id, platform, conversation_id, external_channel_id,
					credentials_enc, sync_mode, enabled, created_at
				) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				id, channelID, kind, convID, extID, credsEnc, syncMode, enabledInt, nowMs,
			)
		}
		if err != nil {
			return nil, adminConnectorKindSummaryDTO{}, err
		}
	}

	list, err := s.listAdminConnectorsSummary(ctx, channelID)
	if err != nil {
		return nil, adminConnectorKindSummaryDTO{}, err
	}
	var kindSum adminConnectorKindSummaryDTO
	var matched *adminConnectorBindingDTO
	for _, item := range list {
		if item.Kind == kind {
			kindSum = item
			for i := range item.Bindings {
				if item.Bindings[i].ID == id {
					b := item.Bindings[i]
					matched = &b
					break
				}
			}
			break
		}
	}
	return matched, kindSum, nil
}

func (s *Server) listAdminSCMSummary(ctx context.Context, channelID string) (adminSCMSummaryDTO, error) {
	out := adminSCMSummaryDTO{
		Enabled:     false,
		Connections: []adminSCMConnectionDTO{},
	}
	addRow := func(id, provider, baseURL, repoFullName, tokenEnc, webhookSecret string, syncIssues, syncPRs bool, createdAt int64) {
		out.Enabled = true
		out.Connections = append(out.Connections, adminSCMConnectionDTO{
			ID:               id,
			Provider:         provider,
			BaseURL:          baseURL,
			RepoFullName:     repoFullName,
			SyncIssues:       syncIssues,
			SyncPRs:          syncPRs,
			WebhookURL:       "/api/v1/webhooks/scm/" + provider + "/" + id,
			HasAccessToken:   strings.TrimSpace(tokenEnc) != "",
			HasWebhookSecret: strings.TrimSpace(webhookSecret) != "",
			CreatedAt:        createdAt,
		})
	}
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, provider, base_url, repo_full_name, access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
			FROM scm_connections WHERE channel_id = ? ORDER BY created_at DESC`, channelID)
		if err != nil {
			return out, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, prov, baseURL, repo, tokenEnc, whSec string
			var si, sp int
			var createdAt int64
			if err := rows.Scan(&id, &prov, &baseURL, &repo, &tokenEnc, &whSec, &si, &sp, &createdAt); err != nil {
				return out, err
			}
			addRow(id, prov, baseURL, repo, tokenEnc, whSec, si != 0, sp != 0, createdAt)
		}
		return out, rows.Err()
	} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		rows, err := pg.Pool().Query(ctx, `
			SELECT id, provider, base_url, repo_full_name, access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
			FROM scm_connections WHERE channel_id = $1 ORDER BY created_at DESC`, channelID)
		if err != nil {
			return out, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, prov, baseURL, repo, tokenEnc, whSec string
			var si, sp int
			var createdAt int64
			if err := rows.Scan(&id, &prov, &baseURL, &repo, &tokenEnc, &whSec, &si, &sp, &createdAt); err != nil {
				return out, err
			}
			addRow(id, prov, baseURL, repo, tokenEnc, whSec, si != 0, sp != 0, createdAt)
		}
		return out, rows.Err()
	}
	return out, nil
}

func (s *Server) upsertAdminSCM(
	ctx context.Context,
	channelID, id, provider, baseURL, repoFullName, accessToken, webhookSecret string,
	syncIssues, syncPRs, del bool,
) (*adminSCMConnectionDTO, adminSCMSummaryDTO, error) {
	id = strings.TrimSpace(id)
	provider = strings.ToLower(strings.TrimSpace(provider))
	baseURL = strings.TrimSpace(baseURL)
	repoFullName = strings.TrimSpace(repoFullName)

	if del {
		if id == "" {
			return nil, adminSCMSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "id is required to delete SCM connection", nil, nil)
		}
		if db := s.sqlDB(); db != nil {
			if _, err := db.ExecContext(ctx, `DELETE FROM scm_connections WHERE channel_id = ? AND id = ?`, channelID, id); err != nil {
				return nil, adminSCMSummaryDTO{}, err
			}
		} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
			if _, err := pg.Pool().Exec(ctx, `DELETE FROM scm_connections WHERE channel_id = $1 AND id = $2`, channelID, id); err != nil {
				return nil, adminSCMSummaryDTO{}, err
			}
		}
		sum, err := s.listAdminSCMSummary(ctx, channelID)
		return nil, sum, err
	}

	switch provider {
	case "github":
		if baseURL == "" {
			baseURL = "https://api.github.com"
		}
	case "gitlab":
		if baseURL == "" {
			baseURL = "https://gitlab.com/api/v4"
		}
	case "gitee":
		if baseURL == "" {
			baseURL = "https://gitee.com/api/v5"
		}
	default:
		return nil, adminSCMSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "provider must be github, gitlab, or gitee", nil, nil)
	}
	if repoFullName == "" || !strings.Contains(repoFullName, "/") {
		return nil, adminSCMSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "repo_full_name (owner/repo) is required", nil, nil)
	}
	if _, err := blobstore.ValidateRemoteURL(baseURL, s.allowLoopbackRemotes); err != nil {
		return nil, adminSCMSummaryDTO{}, mapBlobStoreHTTPError(err)
	}

	scmKey, err := s.resolveDomainAESKey(ctx, "DENV_SCM_MASTER_KEY", kvKeySCMMasterKey, ":scm:aes256gcm:v1")
	if err != nil {
		return nil, adminSCMSummaryDTO{}, err
	}

	isUpdate := false
	var existingTokenEnc, existingWebhookSec string
	if id != "" {
		if db := s.sqlDB(); db != nil {
			err := db.QueryRowContext(ctx, `SELECT access_token_enc, webhook_secret FROM scm_connections WHERE channel_id = ? AND id = ?`, channelID, id).Scan(&existingTokenEnc, &existingWebhookSec)
			if err == nil {
				isUpdate = true
			} else if !errors.Is(err, sql.ErrNoRows) {
				return nil, adminSCMSummaryDTO{}, err
			}
		} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
			err := pg.Pool().QueryRow(ctx, `SELECT access_token_enc, webhook_secret FROM scm_connections WHERE channel_id = $1 AND id = $2`, channelID, id).Scan(&existingTokenEnc, &existingWebhookSec)
			if err == nil {
				isUpdate = true
			}
		}
	}

	tokenEnc := existingTokenEnc
	if strings.TrimSpace(accessToken) != "" {
		tokenEnc, err = encryptAESGCMString(scmKey, "scm:"+channelID, strings.TrimSpace(accessToken))
		if err != nil {
			return nil, adminSCMSummaryDTO{}, err
		}
	} else if !isUpdate {
		return nil, adminSCMSummaryDTO{}, NewHTTPError(http.StatusBadRequest, "validation_error", "access_token is required for new SCM connection", nil, nil)
	}

	whSec := existingWebhookSec
	if strings.TrimSpace(webhookSecret) != "" {
		whSec = strings.TrimSpace(webhookSecret)
	} else if whSec == "" {
		genSec, rErr := randomHexToken(20)
		if rErr != nil {
			return nil, adminSCMSummaryDTO{}, rErr
		}
		whSec = "whsec_" + genSec
	}

	si, sp := 0, 0
	if syncIssues {
		si = 1
	}
	if syncPRs {
		sp = 1
	}
	if id == "" {
		id = protocol.NewID(protocol.IdPrefixSCMConnection)
	}
	nowMs := s.clock()

	if db := s.sqlDB(); db != nil {
		if isUpdate {
			_, err = db.ExecContext(ctx, `
				UPDATE scm_connections
				SET provider = ?, base_url = ?, repo_full_name = ?, access_token_enc = ?, webhook_secret = ?, sync_issues = ?, sync_prs = ?
				WHERE channel_id = ? AND id = ?`,
				provider, baseURL, repoFullName, tokenEnc, whSec, si, sp, channelID, id,
			)
		} else {
			_, err = db.ExecContext(ctx, `
				INSERT INTO scm_connections (
					id, channel_id, provider, base_url, repo_full_name,
					access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, channelID, provider, baseURL, repoFullName, tokenEnc, whSec, si, sp, nowMs,
			)
		}
		if err != nil {
			return nil, adminSCMSummaryDTO{}, err
		}
	} else if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		if isUpdate {
			_, err = pg.Pool().Exec(ctx, `
				UPDATE scm_connections
				SET provider = $1, base_url = $2, repo_full_name = $3, access_token_enc = $4, webhook_secret = $5, sync_issues = $6, sync_prs = $7
				WHERE channel_id = $8 AND id = $9`,
				provider, baseURL, repoFullName, tokenEnc, whSec, si, sp, channelID, id,
			)
		} else {
			_, err = pg.Pool().Exec(ctx, `
				INSERT INTO scm_connections (
					id, channel_id, provider, base_url, repo_full_name,
					access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
				) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
				id, channelID, provider, baseURL, repoFullName, tokenEnc, whSec, si, sp, nowMs,
			)
		}
		if err != nil {
			return nil, adminSCMSummaryDTO{}, err
		}
	}

	sum, err := s.listAdminSCMSummary(ctx, channelID)
	if err != nil {
		return nil, adminSCMSummaryDTO{}, err
	}
	var matched *adminSCMConnectionDTO
	for i := range sum.Connections {
		if sum.Connections[i].ID == id {
			c := sum.Connections[i]
			matched = &c
			break
		}
	}
	return matched, sum, nil
}

func (s *Server) resolveDomainAESKey(ctx context.Context, envName, kvKey, domainSuffix string) ([]byte, error) {
	var master []byte
	if envVal := strings.TrimSpace(os.Getenv(envName)); envVal != "" {
		b, err := decode32ByteKey(envVal)
		if err != nil {
			return nil, fmt.Errorf("invalid %s: %w", envName, err)
		}
		master = b
	} else {
		raw, kvErr := s.store.GetInstanceKV(ctx, kvKey)
		if kvErr == nil && strings.TrimSpace(raw) != "" {
			b, err := decode32ByteKey(raw)
			if err != nil {
				return nil, fmt.Errorf("corrupt persisted key %s: %w", kvKey, err)
			}
			master = b
		} else if kvErr != nil && !errors.Is(kvErr, store.ErrNotFound) {
			return nil, kvErr
		} else {
			master = make([]byte, 32)
			if _, rErr := io.ReadFull(rand.Reader, master); rErr != nil {
				return nil, rErr
			}
			if sErr := s.store.SetInstanceKV(ctx, kvKey, hex.EncodeToString(master), s.clock()); sErr != nil {
				return nil, sErr
			}
		}
	}
	sum := sha256.Sum256(append(append([]byte(nil), master...), []byte(domainSuffix)...))
	return sum[:], nil
}

func decode32ByteKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, errors.New("expected 32-byte hex or base64 key")
}

func encryptAESGCMString(key []byte, aad, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return "v1:" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func decryptAESGCMString(key []byte, aad, ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if !strings.HasPrefix(ciphertext, "v1:") {
		return "", errors.New("unsupported secret envelope version")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ciphertext, "v1:"))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("truncated ciphertext")
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], []byte(aad))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
