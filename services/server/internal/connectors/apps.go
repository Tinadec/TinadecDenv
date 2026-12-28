package connectors

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// AppInstallMode distinguishes Official Cloud multi-tenant apps, domestic ISV store apps,
// self-built long-connection bots, and outbound webhooks.
type AppInstallMode string

const (
	AppInstallModeOfficialApp AppInstallMode = "official_app"
	AppInstallModeISVStore    AppInstallMode = "isv_store"
	AppInstallModeSelfBuiltWS AppInstallMode = "self_built_ws"
	AppInstallModeWebhook     AppInstallMode = "webhook"
)

// AppCatalogStatus honestly reports whether a multi-tenant app can be installed immediately.
type AppCatalogStatus string

const (
	AppStatusAvailable            AppCatalogStatus = "available"
	AppStatusPendingQualification AppCatalogStatus = "pending_qualification"
	AppStatusMissingServerConfig  AppCatalogStatus = "missing_server_config"
)

// AppCatalogItem describes one platform entry in GET /api/v1/connectors/apps/catalog.
type AppCatalogItem struct {
	ID                  string           `json:"id"`
	Platform            string           `json:"platform"`
	DisplayName         string           `json:"display_name"`
	InstallMode         AppInstallMode   `json:"install_mode"`
	Status              AppCatalogStatus `json:"status"`
	StatusLabel         string           `json:"status_label"`
	SupportsSelfBuiltWS bool             `json:"supports_self_built_ws"`
	FallbackMode        AppInstallMode   `json:"fallback_mode,omitempty"`
	QualificationNote   string           `json:"qualification_note,omitempty"`
	RequiredEnvKeys     []string         `json:"required_env_keys,omitempty"`
}

// AppInstallationDto is the redacted API representation of a multi-tenant app installation.
type AppInstallationDto struct {
	ID                string         `json:"id"`
	Platform          string         `json:"platform"`
	InstallMode       AppInstallMode `json:"install_mode"`
	ExternalTenantID  string         `json:"external_tenant_id"`
	SpaceID           string         `json:"space_id"`
	ChannelID         string         `json:"channel_id"`
	Status            string         `json:"status"`
	InstalledByUserID string         `json:"installed_by_user_id"`
	CreatedAt         int64          `json:"created_at"`
	UpdatedAt         int64          `json:"updated_at"`
}

// ChannelSubscriptionDto controls which Denv events push into an external IM channel.
type ChannelSubscriptionDto struct {
	ID                    string   `json:"id"`
	InstallationID        string   `json:"installation_id"`
	ChannelID             string   `json:"channel_id"`
	ConversationID        string   `json:"conversation_id"`
	ExternalChannelID     string   `json:"external_channel_id"`
	Events                []string `json:"events"` // work_item | approval | companion_reply | scm_pr | alert
	AllowCompanionMention bool     `json:"allow_companion_mention"`
	DeepLinkEnabled       bool     `json:"deep_link_enabled"`
	UpdatedAt             int64    `json:"updated_at"`
}

// InstallInitResult is returned by GET /api/v1/connectors/apps/{platform}/install.
type InstallInitResult struct {
	Platform     string           `json:"platform"`
	Status       AppCatalogStatus `json:"status"`
	InstallMode  AppInstallMode   `json:"install_mode"`
	AuthorizeURL string           `json:"authorize_url,omitempty"`
	BindToken    string           `json:"bind_token,omitempty"`
	BotCommand   string           `json:"bot_command,omitempty"`
	ExpiresAt    int64            `json:"expires_at,omitempty"`
	Message      string           `json:"message,omitempty"`
}

// MultiTenantAppProvider abstracts both immediate Official Apps (TG/Discord/Slack)
// and domestic ISV Store placeholders (Lark/DingTalk/WeCom).
type MultiTenantAppProvider interface {
	CatalogEntry() AppCatalogItem
	BeginInstall(ctx context.Context, svc *Service, channelID, spaceID, convID, userID, redirectBase string) (InstallInitResult, error)
	HandleCallback(ctx context.Context, svc *Service, q url.Values) (AppInstallationDto, error)
}

var ErrAppPendingQualification = newError(http.StatusNotImplemented, "app_pending_qualification", "Official store app is awaiting enterprise ISV qualification; use self-built long-connection or webhook instead", nil)

// EnsureAppSchema creates SQLite + PostgreSQL dual-compatible tables for multi-tenant apps.
func (s *Service) EnsureAppSchema(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS connector_app_installations (
			id TEXT PRIMARY KEY,
			platform TEXT NOT NULL,
			install_mode TEXT NOT NULL,
			external_tenant_id TEXT NOT NULL DEFAULT '',
			space_id TEXT NOT NULL DEFAULT '',
			channel_id TEXT NOT NULL,
			credentials_enc TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			installed_by_user_id TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_conn_app_inst_channel ON connector_app_installations(channel_id, platform);`,
		`CREATE TABLE IF NOT EXISTS connector_channel_subscriptions (
			id TEXT PRIMARY KEY,
			installation_id TEXT NOT NULL,
			channel_id TEXT NOT NULL,
			conversation_id TEXT NOT NULL,
			external_channel_id TEXT NOT NULL DEFAULT '',
			events_json TEXT NOT NULL DEFAULT '["work_item","approval","companion_reply"]',
			allow_companion_mention INTEGER NOT NULL DEFAULT 1,
			deep_link_enabled INTEGER NOT NULL DEFAULT 1,
			updated_at BIGINT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_conn_ch_sub_channel ON connector_channel_subscriptions(channel_id, conversation_id);`,
		`CREATE TABLE IF NOT EXISTS connector_app_bind_tokens (
			token TEXT PRIMARY KEY,
			platform TEXT NOT NULL,
			channel_id TEXT NOT NULL,
			space_id TEXT NOT NULL DEFAULT '',
			conversation_id TEXT NOT NULL DEFAULT '',
			user_id TEXT NOT NULL,
			expires_at BIGINT NOT NULL,
			used_at BIGINT NOT NULL DEFAULT 0
		);`,
	}
	db := s.sqlDB()
	if db == nil {
		if pg, ok := s.store.(interface{ SocialSQLDB() *sql.DB }); ok {
			db = pg.SocialSQLDB()
		}
	}
	if db == nil {
		return nil
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) appDB() (*sql.DB, bool) {
	if db := s.sqlDB(); db != nil {
		return db, false
	}
	if pg, ok := s.store.(interface{ SocialSQLDB() *sql.DB }); ok && pg.SocialSQLDB() != nil {
		return pg.SocialSQLDB(), true
	}
	return nil, false
}

func sqlPlaceholders(query string, isPG bool) string {
	if !isPG {
		return query
	}
	var b strings.Builder
	idx := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			fmt.Fprintf(&b, "$%d", idx)
			idx++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

func randTokenHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Service) defaultAppProviders() []MultiTenantAppProvider {
	return []MultiTenantAppProvider{
		telegramAppProvider{},
		discordAppProvider{},
		slackAppProvider{},
		isvPlaceholderProvider{
			id:           "lark_isv",
			platform:     "lark",
			displayName:  "飞书 / Lark 官方商店应用",
			envPrefix:    "DENV_LARK_ISV_",
			requiredKeys: []string{"DENV_LARK_ISV_APP_ID", "DENV_LARK_ISV_APP_SECRET", "DENV_LARK_ISV_ENCRYPT_KEY"},
			note:         "需完成中国大陆企业主体与飞书 ISV 应用商店审核；当前可直接使用企业自建应用 pbbp2 长连接。",
		},
		isvPlaceholderProvider{
			id:           "dingtalk_isv",
			platform:     "dingtalk",
			displayName:  "钉钉应用市场官方应用",
			envPrefix:    "DENV_DINGTALK_ISV_",
			requiredKeys: []string{"DENV_DINGTALK_ISV_SUITE_KEY", "DENV_DINGTALK_ISV_SUITE_SECRET"},
			note:         "需完成钉钉 ISV 服务商资质与安全审核；当前可直接使用企业自建应用 Stream 长连接或群机器人卡片。",
		},
		isvPlaceholderProvider{
			id:           "wecom_isv",
			platform:     "wecom",
			displayName:  "企业微信官方代开发应用",
			envPrefix:    "DENV_WECOM_ISV_",
			requiredKeys: []string{"DENV_WECOM_ISV_SUITE_ID", "DENV_WECOM_ISV_SUITE_SECRET"},
			note:         "需完成企业微信服务商代开发资质审核；当前可直接使用企业自建应用 Webhook 或 openws 长连接。",
		},
	}
}

func (s *Service) ListAppCatalog() []AppCatalogItem {
	providers := s.defaultAppProviders()
	items := make([]AppCatalogItem, 0, len(providers))
	for _, p := range providers {
		items = append(items, p.CatalogEntry())
	}
	return items
}

func (s *Service) findAppProvider(key string) (MultiTenantAppProvider, bool) {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, p := range s.defaultAppProviders() {
		entry := p.CatalogEntry()
		if entry.ID == k || entry.Platform == k {
			return p, true
		}
	}
	return nil, false
}

func (s *Service) BeginAppInstall(ctx context.Context, platformKey, channelID, spaceID, convID, userID, redirectBase string) (InstallInitResult, error) {
	p, ok := s.findAppProvider(platformKey)
	if !ok {
		return InstallInitResult{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported connector app platform", nil)
	}
	return p.BeginInstall(ctx, s, channelID, spaceID, convID, userID, redirectBase)
}

func (s *Service) HandleAppCallback(ctx context.Context, platformKey string, q url.Values) (AppInstallationDto, error) {
	p, ok := s.findAppProvider(platformKey)
	if !ok {
		return AppInstallationDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "unsupported connector app platform", nil)
	}
	return p.HandleCallback(ctx, s, q)
}

func (s *Service) issueBindToken(ctx context.Context, platform, channelID, spaceID, convID, userID string, ttl time.Duration) (string, int64, error) {
	db, isPG := s.appDB()
	if db == nil {
		return "", 0, errors.New("connectors: database unavailable")
	}
	tok := "bnd_" + randTokenHex(16)
	exp := s.clock() + ttl.Milliseconds()
	_, err := db.ExecContext(ctx, sqlPlaceholders(`
		INSERT INTO connector_app_bind_tokens (token, platform, channel_id, space_id, conversation_id, user_id, expires_at, used_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0)`, isPG),
		tok, platform, channelID, spaceID, convID, userID, exp,
	)
	return tok, exp, err
}

func (s *Service) consumeBindToken(ctx context.Context, platform, tok string) (channelID, spaceID, convID, userID string, err error) {
	db, isPG := s.appDB()
	if db == nil {
		return "", "", "", "", errors.New("connectors: database unavailable")
	}
	var exp, used int64
	err = db.QueryRowContext(ctx, sqlPlaceholders(`
		SELECT channel_id, space_id, conversation_id, user_id, expires_at, used_at
		FROM connector_app_bind_tokens
		WHERE token = ? AND platform = ?`, isPG), tok, platform).Scan(
		&channelID, &spaceID, &convID, &userID, &exp, &used,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", "", newError(http.StatusBadRequest, "invalid_bind_token", "invalid or unknown bind token", nil)
	}
	if err != nil {
		return "", "", "", "", err
	}
	now := s.clock()
	if used > 0 || (exp > 0 && now > exp) {
		return "", "", "", "", newError(http.StatusGone, "bind_token_expired", "bind token expired or already used", nil)
	}
	if _, err := db.ExecContext(ctx, sqlPlaceholders(`UPDATE connector_app_bind_tokens SET used_at = ? WHERE token = ?`, isPG), now, tok); err != nil {
		return "", "", "", "", err
	}
	return channelID, spaceID, convID, userID, nil
}

func (s *Service) SaveAppInstallation(ctx context.Context, rec AppInstallationDto, creds map[string]string) (AppInstallationDto, error) {
	db, isPG := s.appDB()
	if db == nil {
		return AppInstallationDto{}, errors.New("connectors: database unavailable")
	}
	if rec.ID == "" {
		rec.ID = "cai_" + randTokenHex(10)
	}
	now := s.clock()
	if rec.CreatedAt == 0 {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	if rec.Status == "" {
		rec.Status = "active"
	}
	credsJSON, _ := json.Marshal(creds)
	enc, err := s.encryptCredentials(rec.ChannelID, string(credsJSON))
	if err != nil {
		return AppInstallationDto{}, err
	}
	_, err = db.ExecContext(ctx, sqlPlaceholders(`
		INSERT INTO connector_app_installations (
			id, platform, install_mode, external_tenant_id, space_id, channel_id,
			credentials_enc, status, installed_by_user_id, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			external_tenant_id = excluded.external_tenant_id,
			credentials_enc = excluded.credentials_enc,
			status = excluded.status,
			updated_at = excluded.updated_at`, isPG),
		rec.ID, rec.Platform, string(rec.InstallMode), rec.ExternalTenantID, rec.SpaceID, rec.ChannelID,
		enc, rec.Status, rec.InstalledByUserID, rec.CreatedAt, rec.UpdatedAt,
	)
	return rec, err
}

func (s *Service) ListAppInstallations(ctx context.Context, channelID string) ([]AppInstallationDto, error) {
	db, isPG := s.appDB()
	if db == nil {
		return []AppInstallationDto{}, nil
	}
	rows, err := db.QueryContext(ctx, sqlPlaceholders(`
		SELECT id, platform, install_mode, external_tenant_id, space_id, channel_id,
		       status, installed_by_user_id, created_at, updated_at
		FROM connector_app_installations
		WHERE channel_id = ?
		ORDER BY created_at DESC`, isPG), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AppInstallationDto, 0)
	for rows.Next() {
		var dto AppInstallationDto
		var mode string
		if err := rows.Scan(
			&dto.ID, &dto.Platform, &mode, &dto.ExternalTenantID, &dto.SpaceID,
			&dto.ChannelID, &dto.Status, &dto.InstalledByUserID, &dto.CreatedAt, &dto.UpdatedAt,
		); err != nil {
			return nil, err
		}
		dto.InstallMode = AppInstallMode(mode)
		out = append(out, dto)
	}
	return out, rows.Err()
}

func (s *Service) DeleteAppInstallation(ctx context.Context, channelID, installationID string) error {
	db, isPG := s.appDB()
	if db == nil {
		return nil
	}
	_, err := db.ExecContext(ctx, sqlPlaceholders(`DELETE FROM connector_app_installations WHERE id = ? AND channel_id = ?`, isPG), installationID, channelID)
	return err
}

func (s *Service) UpsertChannelSubscription(ctx context.Context, sub ChannelSubscriptionDto) (ChannelSubscriptionDto, error) {
	db, isPG := s.appDB()
	if db == nil {
		return ChannelSubscriptionDto{}, errors.New("connectors: database unavailable")
	}
	if sub.ID == "" {
		sub.ID = "ccs_" + randTokenHex(10)
	}
	if len(sub.Events) == 0 {
		sub.Events = []string{"work_item", "approval", "companion_reply"}
	}
	evJSON, _ := json.Marshal(sub.Events)
	sub.UpdatedAt = s.clock()
	_, err := db.ExecContext(ctx, sqlPlaceholders(`
		INSERT INTO connector_channel_subscriptions (
			id, installation_id, channel_id, conversation_id, external_channel_id,
			events_json, allow_companion_mention, deep_link_enabled, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			external_channel_id = excluded.external_channel_id,
			events_json = excluded.events_json,
			allow_companion_mention = excluded.allow_companion_mention,
			deep_link_enabled = excluded.deep_link_enabled,
			updated_at = excluded.updated_at`, isPG),
		sub.ID, sub.InstallationID, sub.ChannelID, sub.ConversationID, sub.ExternalChannelID,
		string(evJSON), boolToInt(sub.AllowCompanionMention), boolToInt(sub.DeepLinkEnabled), sub.UpdatedAt,
	)
	return sub, err
}

func (s *Service) ListChannelSubscriptions(ctx context.Context, channelID string) ([]ChannelSubscriptionDto, error) {
	db, isPG := s.appDB()
	if db == nil {
		return []ChannelSubscriptionDto{}, nil
	}
	rows, err := db.QueryContext(ctx, sqlPlaceholders(`
		SELECT id, installation_id, channel_id, conversation_id, external_channel_id,
		       events_json, allow_companion_mention, deep_link_enabled, updated_at
		FROM connector_channel_subscriptions
		WHERE channel_id = ?
		ORDER BY updated_at DESC`, isPG), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ChannelSubscriptionDto, 0)
	for rows.Next() {
		var dto ChannelSubscriptionDto
		var evJSON string
		var allowMention, deepLink int
		if err := rows.Scan(
			&dto.ID, &dto.InstallationID, &dto.ChannelID, &dto.ConversationID, &dto.ExternalChannelID,
			&evJSON, &allowMention, &deepLink, &dto.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(evJSON), &dto.Events)
		dto.AllowCompanionMention = allowMention != 0
		dto.DeepLinkEnabled = deepLink != 0
		out = append(out, dto)
	}
	return out, rows.Err()
}

// --- Immediate Official Multi-Tenant App Providers (Telegram / Discord / Slack) ---

type telegramAppProvider struct{}

func (telegramAppProvider) CatalogEntry() AppCatalogItem {
	bot := strings.TrimSpace(os.Getenv("DENV_TELEGRAM_BOT_USERNAME"))
	status := AppStatusAvailable
	label := "立即可用 · 一键绑定"
	if bot == "" {
		status = AppStatusMissingServerConfig
		label = "可配置官方 Bot（或使用自建 Bot Token）"
	}
	return AppCatalogItem{
		ID:                  "telegram_official",
		Platform:            "telegram",
		DisplayName:         "Telegram 官方机器人",
		InstallMode:         AppInstallModeOfficialApp,
		Status:              status,
		StatusLabel:         label,
		SupportsSelfBuiltWS: true,
		RequiredEnvKeys:     []string{"DENV_TELEGRAM_BOT_USERNAME", "DENV_TELEGRAM_BOT_TOKEN"},
	}
}

func (p telegramAppProvider) BeginInstall(ctx context.Context, svc *Service, channelID, spaceID, convID, userID, _ string) (InstallInitResult, error) {
	bot := strings.TrimSpace(os.Getenv("DENV_TELEGRAM_BOT_USERNAME"))
	if bot == "" {
		bot = "TinadecDenvBot"
	}
	tok, exp, err := svc.issueBindToken(ctx, "telegram", channelID, spaceID, convID, userID, 15*time.Minute)
	if err != nil {
		return InstallInitResult{}, err
	}
	status := p.CatalogEntry().Status
	return InstallInitResult{
		Platform:     "telegram",
		Status:       status,
		InstallMode:  AppInstallModeOfficialApp,
		AuthorizeURL: fmt.Sprintf("https://t.me/%s?start=%s", url.PathEscape(bot), url.QueryEscape(tok)),
		BindToken:    tok,
		BotCommand:   "/start " + tok,
		ExpiresAt:    exp,
	}, nil
}

func (telegramAppProvider) HandleCallback(ctx context.Context, svc *Service, q url.Values) (AppInstallationDto, error) {
	tok := strings.TrimSpace(q.Get("state"))
	if tok == "" {
		tok = strings.TrimSpace(q.Get("token"))
	}
	chatID := strings.TrimSpace(q.Get("chat_id"))
	chID, spID, _, uID, err := svc.consumeBindToken(ctx, "telegram", tok)
	if err != nil {
		return AppInstallationDto{}, err
	}
	return svc.SaveAppInstallation(ctx, AppInstallationDto{
		Platform:          "telegram",
		InstallMode:       AppInstallModeOfficialApp,
		ExternalTenantID:  chatID,
		SpaceID:           spID,
		ChannelID:         chID,
		Status:            "active",
		InstalledByUserID: uID,
	}, map[string]string{"chat_id": chatID})
}

type discordAppProvider struct{}

func (discordAppProvider) CatalogEntry() AppCatalogItem {
	cid := strings.TrimSpace(os.Getenv("DENV_DISCORD_CLIENT_ID"))
	status := AppStatusAvailable
	label := "立即可用 · 一键邀请进服务器"
	if cid == "" {
		status = AppStatusMissingServerConfig
		label = "可配置官方 App（或使用自建 Bot Token）"
	}
	return AppCatalogItem{
		ID:                  "discord_official",
		Platform:            "discord",
		DisplayName:         "Discord 官方应用",
		InstallMode:         AppInstallModeOfficialApp,
		Status:              status,
		StatusLabel:         label,
		SupportsSelfBuiltWS: true,
		RequiredEnvKeys:     []string{"DENV_DISCORD_CLIENT_ID", "DENV_DISCORD_CLIENT_SECRET", "DENV_DISCORD_PUBLIC_KEY"},
	}
}

func (p discordAppProvider) BeginInstall(ctx context.Context, svc *Service, channelID, spaceID, convID, userID, redirectBase string) (InstallInitResult, error) {
	cid := strings.TrimSpace(os.Getenv("DENV_DISCORD_CLIENT_ID"))
	tok, exp, err := svc.issueBindToken(ctx, "discord", channelID, spaceID, convID, userID, 15*time.Minute)
	if err != nil {
		return InstallInitResult{}, err
	}
	cb := strings.TrimRight(redirectBase, "/") + "/api/v1/connectors/apps/discord/callback"
	u := fmt.Sprintf("https://discord.com/oauth2/authorize?client_id=%s&scope=%s&permissions=274878024768&response_type=code&redirect_uri=%s&state=%s",
		url.QueryEscape(cid), url.QueryEscape("bot applications.commands"), url.QueryEscape(cb), url.QueryEscape(tok))
	return InstallInitResult{
		Platform:     "discord",
		Status:       p.CatalogEntry().Status,
		InstallMode:  AppInstallModeOfficialApp,
		AuthorizeURL: u,
		BindToken:    tok,
		ExpiresAt:    exp,
	}, nil
}

func (discordAppProvider) HandleCallback(ctx context.Context, svc *Service, q url.Values) (AppInstallationDto, error) {
	tok := strings.TrimSpace(q.Get("state"))
	guildID := strings.TrimSpace(q.Get("guild_id"))
	chID, spID, _, uID, err := svc.consumeBindToken(ctx, "discord", tok)
	if err != nil {
		return AppInstallationDto{}, err
	}
	return svc.SaveAppInstallation(ctx, AppInstallationDto{
		Platform:          "discord",
		InstallMode:       AppInstallModeOfficialApp,
		ExternalTenantID:  guildID,
		SpaceID:           spID,
		ChannelID:         chID,
		Status:            "active",
		InstalledByUserID: uID,
	}, map[string]string{"guild_id": guildID, "oauth_code": strings.TrimSpace(q.Get("code"))})
}

type slackAppProvider struct{}

func (slackAppProvider) CatalogEntry() AppCatalogItem {
	cid := strings.TrimSpace(os.Getenv("DENV_SLACK_CLIENT_ID"))
	status := AppStatusAvailable
	label := "立即可用 · 一键安装到工作区"
	if cid == "" {
		status = AppStatusMissingServerConfig
		label = "可配置官方 App（或使用自建 Socket Mode）"
	}
	return AppCatalogItem{
		ID:                  "slack_official",
		Platform:            "slack",
		DisplayName:         "Slack 官方应用",
		InstallMode:         AppInstallModeOfficialApp,
		Status:              status,
		StatusLabel:         label,
		SupportsSelfBuiltWS: true,
		RequiredEnvKeys:     []string{"DENV_SLACK_CLIENT_ID", "DENV_SLACK_CLIENT_SECRET", "DENV_SLACK_SIGNING_SECRET"},
	}
}

func (p slackAppProvider) BeginInstall(ctx context.Context, svc *Service, channelID, spaceID, convID, userID, redirectBase string) (InstallInitResult, error) {
	cid := strings.TrimSpace(os.Getenv("DENV_SLACK_CLIENT_ID"))
	tok, exp, err := svc.issueBindToken(ctx, "slack", channelID, spaceID, convID, userID, 15*time.Minute)
	if err != nil {
		return InstallInitResult{}, err
	}
	cb := strings.TrimRight(redirectBase, "/") + "/api/v1/connectors/apps/slack/callback"
	u := fmt.Sprintf("https://slack.com/oauth/v2/authorize?client_id=%s&scope=%s&redirect_uri=%s&state=%s",
		url.QueryEscape(cid), url.QueryEscape("chat:write,channels:history,im:history,commands"), url.QueryEscape(cb), url.QueryEscape(tok))
	return InstallInitResult{
		Platform:     "slack",
		Status:       p.CatalogEntry().Status,
		InstallMode:  AppInstallModeOfficialApp,
		AuthorizeURL: u,
		BindToken:    tok,
		ExpiresAt:    exp,
	}, nil
}

func (slackAppProvider) HandleCallback(ctx context.Context, svc *Service, q url.Values) (AppInstallationDto, error) {
	tok := strings.TrimSpace(q.Get("state"))
	teamID := strings.TrimSpace(q.Get("team_id"))
	chID, spID, _, uID, err := svc.consumeBindToken(ctx, "slack", tok)
	if err != nil {
		return AppInstallationDto{}, err
	}
	return svc.SaveAppInstallation(ctx, AppInstallationDto{
		Platform:          "slack",
		InstallMode:       AppInstallModeOfficialApp,
		ExternalTenantID:  teamID,
		SpaceID:           spID,
		ChannelID:         chID,
		Status:            "active",
		InstalledByUserID: uID,
	}, map[string]string{"team_id": teamID, "oauth_code": strings.TrimSpace(q.Get("code"))})
}

// --- Domestic ISV Store App Placeholders (Lark / DingTalk / WeCom) ---

type isvPlaceholderProvider struct {
	id           string
	platform     string
	displayName  string
	envPrefix    string
	requiredKeys []string
	note         string
}

func (p isvPlaceholderProvider) configured() bool {
	for _, k := range p.requiredKeys {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			return false
		}
	}
	return true
}

func (p isvPlaceholderProvider) CatalogEntry() AppCatalogItem {
	status := AppStatusPendingQualification
	label := "官方商店一键安装 · 资质筹备中"
	if p.configured() {
		status = AppStatusAvailable
		label = "立即可用 · 官方商店安装"
	}
	return AppCatalogItem{
		ID:                  p.id,
		Platform:            p.platform,
		DisplayName:         p.displayName,
		InstallMode:         AppInstallModeISVStore,
		Status:              status,
		StatusLabel:         label,
		SupportsSelfBuiltWS: true,
		FallbackMode:        AppInstallModeSelfBuiltWS,
		QualificationNote:   p.note,
		RequiredEnvKeys:     p.requiredKeys,
	}
}

func (p isvPlaceholderProvider) BeginInstall(ctx context.Context, svc *Service, channelID, spaceID, convID, userID, redirectBase string) (InstallInitResult, error) {
	if !p.configured() {
		return InstallInitResult{
			Platform:    p.platform,
			Status:      AppStatusPendingQualification,
			InstallMode: AppInstallModeISVStore,
			Message:     p.note,
		}, ErrAppPendingQualification
	}
	tok, exp, err := svc.issueBindToken(ctx, p.platform, channelID, spaceID, convID, userID, 15*time.Minute)
	if err != nil {
		return InstallInitResult{}, err
	}
	return InstallInitResult{
		Platform:     p.platform,
		Status:       AppStatusAvailable,
		InstallMode:  AppInstallModeISVStore,
		AuthorizeURL: strings.TrimRight(redirectBase, "/") + "/api/v1/connectors/apps/" + p.platform + "/callback?state=" + url.QueryEscape(tok),
		BindToken:    tok,
		ExpiresAt:    exp,
	}, nil
}

func (p isvPlaceholderProvider) HandleCallback(ctx context.Context, svc *Service, q url.Values) (AppInstallationDto, error) {
	if !p.configured() {
		return AppInstallationDto{}, ErrAppPendingQualification
	}
	tok := strings.TrimSpace(q.Get("state"))
	tenantKey := firstNonEmpty(q.Get("tenant_key"), q.Get("corp_id"), q.Get("auth_corp_id"))
	chID, spID, _, uID, err := svc.consumeBindToken(ctx, p.platform, tok)
	if err != nil {
		return AppInstallationDto{}, err
	}
	return svc.SaveAppInstallation(ctx, AppInstallationDto{
		Platform:          p.platform,
		InstallMode:       AppInstallModeISVStore,
		ExternalTenantID:  tenantKey,
		SpaceID:           spID,
		ChannelID:         chID,
		Status:            "active",
		InstalledByUserID: uID,
	}, map[string]string{
		"tenant_key":   tenantKey,
		"suite_ticket": strings.TrimSpace(q.Get("suite_ticket")),
		"auth_code":    strings.TrimSpace(q.Get("code")),
	})
}
