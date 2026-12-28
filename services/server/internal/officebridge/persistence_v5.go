package officebridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Schema v5 migrations: persistent Channel Bridges, idempotent bridge message log,
// durable 24h offline companion dispatch queue, and persisted Live2D sync metadata.
// All statements are SQLite & PostgreSQL dual-compatible.
var bridgeV5Tables = []string{
	`CREATE TABLE IF NOT EXISTS office_channel_bridges (
		bridge_id TEXT PRIMARY KEY,
		space_id TEXT NOT NULL,
		node_id TEXT NOT NULL,
		local_conversation_id TEXT NOT NULL,
		denv_channel_id TEXT NOT NULL,
		denv_channel_name TEXT NOT NULL,
		history_mode TEXT NOT NULL DEFAULT 'from_now',
		status TEXT NOT NULL DEFAULT 'live',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_channel_bridges_space ON office_channel_bridges(space_id, updated_at DESC);`,
	`CREATE TABLE IF NOT EXISTS office_channel_bridge_messages (
		id TEXT PRIMARY KEY,
		bridge_id TEXT NOT NULL,
		space_id TEXT NOT NULL,
		denv_channel_id TEXT NOT NULL,
		topic_id TEXT NOT NULL DEFAULT '',
		source TEXT NOT NULL,
		author_name TEXT NOT NULL,
		body TEXT NOT NULL,
		client_message_id TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_bridge_msgs_bridge ON office_channel_bridge_messages(bridge_id, created_at ASC);`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_ob_bridge_msgs_dedup ON office_channel_bridge_messages(bridge_id, client_message_id) WHERE client_message_id <> '';`,
	`CREATE TABLE IF NOT EXISTS office_dispatch_queue (
		dispatch_id TEXT PRIMARY KEY,
		space_id TEXT NOT NULL,
		channel_id TEXT NOT NULL DEFAULT '',
		node_id TEXT NOT NULL,
		companion_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		conversation_kind TEXT NOT NULL DEFAULT 'channel',
		topic_id TEXT NOT NULL DEFAULT '',
		sender_user_id TEXT NOT NULL DEFAULT '',
		sender_name TEXT NOT NULL DEFAULT '',
		message_id TEXT NOT NULL DEFAULT '',
		text TEXT NOT NULL,
		history_json TEXT NOT NULL DEFAULT '[]',
		status TEXT NOT NULL DEFAULT 'queued',
		attempts INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL,
		expires_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_dispatch_queue_node_status ON office_dispatch_queue(node_id, status, created_at ASC);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_dispatch_queue_space_status ON office_dispatch_queue(space_id, status, created_at ASC);`,
	`CREATE TABLE IF NOT EXISTS office_companion_live2d_bundles (
		space_id TEXT NOT NULL,
		companion_id TEXT NOT NULL,
		node_id TEXT NOT NULL,
		model_id TEXT NOT NULL,
		sync_model_bundle INTEGER NOT NULL DEFAULT 0,
		gateway_asset_base TEXT NOT NULL DEFAULT '',
		thumbnail_data_url TEXT NOT NULL DEFAULT '',
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (space_id, companion_id)
	);`,
}

// BuildPGBridgeV5MigrationSQL returns the idempotent PostgreSQL DDL statements for schema v5.
func BuildPGBridgeV5MigrationSQL() []string {
	out := make([]string, len(bridgeV5Tables))
	copy(out, bridgeV5Tables)
	return out
}

func (s *Store) migrateNodeV5(ctx context.Context) error {
	for _, stmt := range bridgeV5Tables {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("officebridge: migrate v5 stmt failed: %w", err)
		}
	}
	return nil
}

// --- Channel Bridges Persistence ---

func (s *Store) UpsertChannelBridge(ctx context.Context, b ChannelBridgeDto) (ChannelBridgeDto, error) {
	if existing, err := s.GetChannelBridge(ctx, b.BridgeID); err == nil {
		b.CreatedAt = existing.CreatedAt
	}
	_, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_channel_bridges (
			bridge_id, space_id, node_id, local_conversation_id, denv_channel_id,
			denv_channel_name, history_mode, status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(bridge_id) DO UPDATE SET
			node_id = excluded.node_id,
			local_conversation_id = excluded.local_conversation_id,
			denv_channel_id = excluded.denv_channel_id,
			denv_channel_name = excluded.denv_channel_name,
			history_mode = excluded.history_mode,
			status = excluded.status,
			updated_at = excluded.updated_at`),
		b.BridgeID, b.SpaceID, b.NodeID, b.LocalConversationID, b.DenvChannelID,
		b.DenvChannelName, b.HistoryMode, b.Status, b.CreatedAt, b.UpdatedAt,
	)
	return b, err
}

func (s *Store) GetChannelBridge(ctx context.Context, bridgeID string) (ChannelBridgeDto, error) {
	var b ChannelBridgeDto
	err := s.db.QueryRowContext(ctx, s.q(`
		SELECT bridge_id, space_id, node_id, local_conversation_id, denv_channel_id,
		       denv_channel_name, history_mode, status, created_at, updated_at
		FROM office_channel_bridges
		WHERE bridge_id = ?`), bridgeID).Scan(
		&b.BridgeID, &b.SpaceID, &b.NodeID, &b.LocalConversationID, &b.DenvChannelID,
		&b.DenvChannelName, &b.HistoryMode, &b.Status, &b.CreatedAt, &b.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelBridgeDto{}, ErrConversationAccess
	}
	return b, err
}

func (s *Store) ListChannelBridges(ctx context.Context, spaceID string) ([]ChannelBridgeDto, error) {
	var rows *sql.Rows
	var err error
	if strings.TrimSpace(spaceID) == "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT bridge_id, space_id, node_id, local_conversation_id, denv_channel_id,
			       denv_channel_name, history_mode, status, created_at, updated_at
			FROM office_channel_bridges
			ORDER BY updated_at DESC, bridge_id ASC`)
	} else {
		rows, err = s.db.QueryContext(ctx, s.q(`
			SELECT bridge_id, space_id, node_id, local_conversation_id, denv_channel_id,
			       denv_channel_name, history_mode, status, created_at, updated_at
			FROM office_channel_bridges
			WHERE space_id = ?
			ORDER BY updated_at DESC, bridge_id ASC`), spaceID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ChannelBridgeDto, 0)
	for rows.Next() {
		var b ChannelBridgeDto
		if err := rows.Scan(
			&b.BridgeID, &b.SpaceID, &b.NodeID, &b.LocalConversationID, &b.DenvChannelID,
			&b.DenvChannelName, &b.HistoryMode, &b.Status, &b.CreatedAt, &b.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) CloseChannelBridge(ctx context.Context, spaceID, bridgeID string, nowMs int64) (ChannelBridgeDto, bool, error) {
	b, err := s.GetChannelBridge(ctx, bridgeID)
	if err != nil {
		return ChannelBridgeDto{}, false, nil
	}
	if spaceID != "" && b.SpaceID != spaceID {
		return ChannelBridgeDto{}, false, nil
	}
	b.Status = "closed"
	b.UpdatedAt = nowMs
	if _, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_channel_bridges SET status = 'closed', updated_at = ? WHERE bridge_id = ?`),
		nowMs, bridgeID,
	); err != nil {
		return ChannelBridgeDto{}, false, err
	}
	return b, true, nil
}

// InsertChannelBridgeMessageIdempotent persists a bridge message, returning inserted=false when
// (bridge_id, client_message_id) already exists across restarts.
func (s *Store) InsertChannelBridgeMessageIdempotent(ctx context.Context, m ChannelBridgeMessageDto) (inserted bool, err error) {
	res, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_channel_bridge_messages (
			id, bridge_id, space_id, denv_channel_id, topic_id,
			source, author_name, body, client_message_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`),
		m.ID, m.BridgeID, m.SpaceID, m.DenvChannelID, m.TopicID,
		m.Source, m.AuthorName, m.Body, m.ClientMessageID, m.CreatedAt,
	)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	if affected > 0 {
		_, _ = s.db.ExecContext(ctx, s.q(`UPDATE office_channel_bridges SET updated_at = ? WHERE bridge_id = ?`), m.CreatedAt, m.BridgeID)
		return true, nil
	}
	return false, nil
}

func (s *Store) ListChannelBridgeMessages(ctx context.Context, spaceID, bridgeID string) ([]ChannelBridgeMessageDto, error) {
	b, err := s.GetChannelBridge(ctx, bridgeID)
	if err != nil {
		return nil, nil
	}
	if spaceID != "" && b.SpaceID != spaceID {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT id, bridge_id, space_id, denv_channel_id, topic_id,
		       source, author_name, body, client_message_id, created_at
		FROM office_channel_bridge_messages
		WHERE bridge_id = ?
		ORDER BY created_at ASC, id ASC`), bridgeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ChannelBridgeMessageDto, 0)
	for rows.Next() {
		var m ChannelBridgeMessageDto
		if err := rows.Scan(
			&m.ID, &m.BridgeID, &m.SpaceID, &m.DenvChannelID, &m.TopicID,
			&m.Source, &m.AuthorName, &m.Body, &m.ClientMessageID, &m.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// --- Live2D Bundle Persistence ---

func (s *Store) UpsertCompanionLive2dBundle(ctx context.Context, dto CompanionLive2dBundleDto) error {
	syncInt := 0
	if dto.SyncModelBundle {
		syncInt = 1
	}
	_, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_companion_live2d_bundles (
			space_id, companion_id, node_id, model_id, sync_model_bundle,
			gateway_asset_base, thumbnail_data_url, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(space_id, companion_id) DO UPDATE SET
			node_id = excluded.node_id,
			model_id = excluded.model_id,
			sync_model_bundle = excluded.sync_model_bundle,
			gateway_asset_base = excluded.gateway_asset_base,
			thumbnail_data_url = excluded.thumbnail_data_url,
			updated_at = excluded.updated_at`),
		dto.SpaceID, dto.CompanionID, dto.NodeID, dto.ModelID, syncInt,
		dto.GatewayAssetBase, dto.ThumbnailDataURL, dto.UpdatedAt,
	)
	return err
}

func (s *Store) GetCompanionLive2dBundle(ctx context.Context, spaceID, companionID string) (CompanionLive2dBundleDto, bool, error) {
	var dto CompanionLive2dBundleDto
	var syncInt int
	err := s.db.QueryRowContext(ctx, s.q(`
		SELECT space_id, companion_id, node_id, model_id, sync_model_bundle,
		       gateway_asset_base, thumbnail_data_url, updated_at
		FROM office_companion_live2d_bundles
		WHERE space_id = ? AND companion_id = ?`), spaceID, companionID).Scan(
		&dto.SpaceID, &dto.CompanionID, &dto.NodeID, &dto.ModelID, &syncInt,
		&dto.GatewayAssetBase, &dto.ThumbnailDataURL, &dto.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return CompanionLive2dBundleDto{}, false, nil
	}
	if err != nil {
		return CompanionLive2dBundleDto{}, false, err
	}
	dto.SyncModelBundle = syncInt != 0
	return dto, true, nil
}

func (s *Store) ListCompanionLive2dBundles(ctx context.Context, spaceID string) ([]CompanionLive2dBundleDto, error) {
	var rows *sql.Rows
	var err error
	if strings.TrimSpace(spaceID) == "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT space_id, companion_id, node_id, model_id, sync_model_bundle,
			       gateway_asset_base, thumbnail_data_url, updated_at
			FROM office_companion_live2d_bundles
			ORDER BY updated_at DESC`)
	} else {
		rows, err = s.db.QueryContext(ctx, s.q(`
			SELECT space_id, companion_id, node_id, model_id, sync_model_bundle,
			       gateway_asset_base, thumbnail_data_url, updated_at
			FROM office_companion_live2d_bundles
			WHERE space_id = ?
			ORDER BY updated_at DESC`), spaceID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CompanionLive2dBundleDto, 0)
	for rows.Next() {
		var dto CompanionLive2dBundleDto
		var syncInt int
		if err := rows.Scan(
			&dto.SpaceID, &dto.CompanionID, &dto.NodeID, &dto.ModelID, &syncInt,
			&dto.GatewayAssetBase, &dto.ThumbnailDataURL, &dto.UpdatedAt,
		); err != nil {
			return nil, err
		}
		dto.SyncModelBundle = syncInt != 0
		out = append(out, dto)
	}
	return out, rows.Err()
}

// --- Durable 24h Offline Companion Dispatch Queue ---

type QueuedDispatchRecord struct {
	DispatchID       string                `json:"dispatch_id"`
	SpaceID          string                `json:"space_id"`
	ChannelID        string                `json:"channel_id"`
	NodeID           string                `json:"node_id"`
	CompanionID      string                `json:"companion_id"`
	ConversationID   string                `json:"conversation_id"`
	ConversationKind string                `json:"conversation_kind"`
	TopicID          string                `json:"topic_id,omitempty"`
	SenderUserID     string                `json:"sender_user_id"`
	SenderName       string                `json:"sender_name"`
	MessageID        string                `json:"message_id,omitempty"`
	Text             string                `json:"text"`
	History          []DispatchHistoryItem `json:"history,omitempty"`
	Status           string                `json:"status"` // queued | dispatched | failed | expired
	Attempts         int                   `json:"attempts"`
	LastError        string                `json:"last_error,omitempty"`
	CreatedAt        int64                 `json:"created_at"`
	UpdatedAt        int64                 `json:"updated_at"`
	ExpiresAt        int64                 `json:"expires_at"`
}

func (s *Store) EnqueueDispatch(ctx context.Context, rec QueuedDispatchRecord) error {
	histJSON := "[]"
	if len(rec.History) > 0 {
		if raw, err := json.Marshal(rec.History); err == nil {
			histJSON = string(raw)
		}
	}
	if rec.Status == "" {
		rec.Status = "queued"
	}
	_, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_dispatch_queue (
			dispatch_id, space_id, channel_id, node_id, companion_id, conversation_id,
			conversation_kind, topic_id, sender_user_id, sender_name, message_id, text,
			history_json, status, attempts, last_error, created_at, updated_at, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(dispatch_id) DO NOTHING`),
		rec.DispatchID, rec.SpaceID, rec.ChannelID, rec.NodeID, rec.CompanionID, rec.ConversationID,
		rec.ConversationKind, rec.TopicID, rec.SenderUserID, rec.SenderName, rec.MessageID, rec.Text,
		histJSON, rec.Status, rec.Attempts, rec.LastError, rec.CreatedAt, rec.UpdatedAt, rec.ExpiresAt,
	)
	return err
}

func (s *Store) ListQueuedDispatchesForNode(ctx context.Context, nodeID string, limit int) ([]QueuedDispatchRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT dispatch_id, space_id, channel_id, node_id, companion_id, conversation_id,
		       conversation_kind, topic_id, sender_user_id, sender_name, message_id, text,
		       history_json, status, attempts, last_error, created_at, updated_at, expires_at
		FROM office_dispatch_queue
		WHERE node_id = ? AND status = 'queued'
		ORDER BY created_at ASC, dispatch_id ASC
		LIMIT ?`), nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]QueuedDispatchRecord, 0)
	for rows.Next() {
		var rec QueuedDispatchRecord
		var histJSON string
		if err := rows.Scan(
			&rec.DispatchID, &rec.SpaceID, &rec.ChannelID, &rec.NodeID, &rec.CompanionID, &rec.ConversationID,
			&rec.ConversationKind, &rec.TopicID, &rec.SenderUserID, &rec.SenderName, &rec.MessageID, &rec.Text,
			&histJSON, &rec.Status, &rec.Attempts, &rec.LastError, &rec.CreatedAt, &rec.UpdatedAt, &rec.ExpiresAt,
		); err != nil {
			return nil, err
		}
		if histJSON != "" && histJSON != "[]" {
			_ = json.Unmarshal([]byte(histJSON), &rec.History)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) ListQueuedDispatchesForSpace(ctx context.Context, spaceID string, limit int) ([]QueuedDispatchRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT dispatch_id, space_id, channel_id, node_id, companion_id, conversation_id,
		       conversation_kind, topic_id, sender_user_id, sender_name, message_id, text,
		       history_json, status, attempts, last_error, created_at, updated_at, expires_at
		FROM office_dispatch_queue
		WHERE space_id = ? AND status = 'queued'
		ORDER BY created_at ASC, dispatch_id ASC
		LIMIT ?`), spaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]QueuedDispatchRecord, 0)
	for rows.Next() {
		var rec QueuedDispatchRecord
		var histJSON string
		if err := rows.Scan(
			&rec.DispatchID, &rec.SpaceID, &rec.ChannelID, &rec.NodeID, &rec.CompanionID, &rec.ConversationID,
			&rec.ConversationKind, &rec.TopicID, &rec.SenderUserID, &rec.SenderName, &rec.MessageID, &rec.Text,
			&histJSON, &rec.Status, &rec.Attempts, &rec.LastError, &rec.CreatedAt, &rec.UpdatedAt, &rec.ExpiresAt,
		); err != nil {
			return nil, err
		}
		if histJSON != "" && histJSON != "[]" {
			_ = json.Unmarshal([]byte(histJSON), &rec.History)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) UpdateQueuedDispatchStatus(ctx context.Context, dispatchID, status, lastError string, attempts int, nowMs int64) error {
	_, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_dispatch_queue
		SET status = ?, last_error = ?, attempts = ?, updated_at = ?
		WHERE dispatch_id = ?`),
		status, lastError, attempts, nowMs, dispatchID,
	)
	return err
}

func (s *Store) ListSiblingCompanions(ctx context.Context, spaceID, companionID, excludeNodeID string) ([]CompanionRecord, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT companion_id, node_id, space_id, name, avatar, role_summary,
		       capabilities_json, online, paused, recruitment_mode, sync_enabled, updated_at
		FROM office_bridge_companions
		WHERE space_id = ? AND companion_id = ? AND node_id <> ?
		  AND sync_enabled = 1 AND paused = 0
		ORDER BY updated_at DESC`), spaceID, companionID, excludeNodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CompanionRecord, 0)
	for rows.Next() {
		var c CompanionRecord
		var capsJSON string
		var onlineInt, pausedInt, syncInt int
		if err := rows.Scan(
			&c.CompanionID, &c.NodeID, &c.SpaceID, &c.Name, &c.Avatar, &c.RoleSummary,
			&capsJSON, &onlineInt, &pausedInt, &c.RecruitmentMode, &syncInt, &c.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(capsJSON), &c.Capabilities)
		c.Online = onlineInt != 0
		c.Paused = pausedInt != 0
		c.SyncEnabled = syncInt != 0
		out = append(out, c)
	}
	return out, rows.Err()
}
