package connectors

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type bindingRecord struct {
	ID                string
	ChannelID         string
	Platform          protocol.ConnectorPlatform
	ConversationID    string
	ExternalChannelID string
	CredentialsEnc    string
	SyncMode          protocol.ConnectorSyncMode
	Enabled           bool
	CreatedAt         int64
}

func (b bindingRecord) toDto() protocol.ConnectorBindingDto {
	return protocol.ConnectorBindingDto{
		ID:                b.ID,
		ChannelID:         b.ChannelID,
		Platform:          b.Platform,
		ConversationID:    b.ConversationID,
		ExternalChannelID: b.ExternalChannelID,
		SyncMode:          b.SyncMode,
		Enabled:           b.Enabled,
		CreatedAt:         b.CreatedAt,
	}
}

type messageLinkRecord struct {
	ConnectorID   string
	ExternalMsgID string
	DenvMessageID string
	WorkItemID    *string
	CreatedAt     int64
}

func (s *Service) sqlDB() *sql.DB {
	if sq, ok := s.store.(interface{ DB() *sql.DB }); ok {
		return sq.DB()
	}
	return nil
}

func (s *Service) pgPool() *pgxpool.Pool {
	if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok {
		return pg.Pool()
	}
	return nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (s *Service) upsertBinding(ctx context.Context, rec bindingRecord) (bindingRecord, error) {
	enInt := boolToInt(rec.Enabled)
	if db := s.sqlDB(); db != nil {
		var existingID string
		err := db.QueryRowContext(ctx, `
			SELECT id FROM connector_bindings
			WHERE channel_id = ? AND platform = ? AND conversation_id = ? AND external_channel_id = ?
			LIMIT 1
		`, rec.ChannelID, string(rec.Platform), rec.ConversationID, rec.ExternalChannelID).Scan(&existingID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return bindingRecord{}, err
		}
		if err == nil && existingID != "" {
			rec.ID = existingID
			_, uErr := db.ExecContext(ctx, `
				UPDATE connector_bindings
				SET credentials_enc = ?, sync_mode = ?, enabled = ?
				WHERE id = ?
			`, rec.CredentialsEnc, string(rec.SyncMode), enInt, rec.ID)
			if uErr != nil {
				return bindingRecord{}, uErr
			}
			return s.getBindingByID(ctx, rec.ID)
		}
		if rec.ID == "" {
			rec.ID = protocol.NewID(protocol.IdPrefixConnectorBinding)
		}
		_, iErr := db.ExecContext(ctx, `
			INSERT INTO connector_bindings (
				id, channel_id, platform, conversation_id, external_channel_id,
				credentials_enc, sync_mode, enabled, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, rec.ID, rec.ChannelID, string(rec.Platform), rec.ConversationID, rec.ExternalChannelID,
			rec.CredentialsEnc, string(rec.SyncMode), enInt, rec.CreatedAt)
		if iErr != nil {
			return bindingRecord{}, iErr
		}
		return rec, nil
	}
	if pool := s.pgPool(); pool != nil {
		var existingID string
		err := pool.QueryRow(ctx, `
			SELECT id FROM connector_bindings
			WHERE channel_id = $1 AND platform = $2 AND conversation_id = $3 AND external_channel_id = $4
			LIMIT 1
		`, rec.ChannelID, string(rec.Platform), rec.ConversationID, rec.ExternalChannelID).Scan(&existingID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return bindingRecord{}, err
		}
		if err == nil && existingID != "" {
			rec.ID = existingID
			_, uErr := pool.Exec(ctx, `
				UPDATE connector_bindings
				SET credentials_enc = $1, sync_mode = $2, enabled = $3
				WHERE id = $4
			`, rec.CredentialsEnc, string(rec.SyncMode), int32(enInt), rec.ID)
			if uErr != nil {
				return bindingRecord{}, uErr
			}
			return s.getBindingByID(ctx, rec.ID)
		}
		if rec.ID == "" {
			rec.ID = protocol.NewID(protocol.IdPrefixConnectorBinding)
		}
		_, iErr := pool.Exec(ctx, `
			INSERT INTO connector_bindings (
				id, channel_id, platform, conversation_id, external_channel_id,
				credentials_enc, sync_mode, enabled, created_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		`, rec.ID, rec.ChannelID, string(rec.Platform), rec.ConversationID, rec.ExternalChannelID,
			rec.CredentialsEnc, string(rec.SyncMode), int32(enInt), rec.CreatedAt)
		if iErr != nil {
			return bindingRecord{}, iErr
		}
		return rec, nil
	}
	return bindingRecord{}, errors.New("connectors: store exposes neither DB() nor Pool()")
}

func (s *Service) listBindingsByChannel(ctx context.Context, channelID string) ([]protocol.ConnectorBindingDto, error) {
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, channel_id, platform, conversation_id, external_channel_id,
			       sync_mode, enabled, created_at
			FROM connector_bindings
			WHERE channel_id = ?
			ORDER BY created_at ASC
		`, channelID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []protocol.ConnectorBindingDto{}
		for rows.Next() {
			var b bindingRecord
			var plat, mode string
			var en int
			if err := rows.Scan(&b.ID, &b.ChannelID, &plat, &b.ConversationID, &b.ExternalChannelID,
				&mode, &en, &b.CreatedAt); err != nil {
				return nil, err
			}
			b.Platform = protocol.ConnectorPlatform(plat)
			b.SyncMode = protocol.ConnectorSyncMode(mode)
			b.Enabled = en != 0
			out = append(out, b.toDto())
		}
		return out, rows.Err()
	}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, channel_id, platform, conversation_id, external_channel_id,
			       sync_mode, enabled, created_at
			FROM connector_bindings
			WHERE channel_id = $1
			ORDER BY created_at ASC
		`, channelID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []protocol.ConnectorBindingDto{}
		for rows.Next() {
			var b bindingRecord
			var plat, mode string
			var en int32
			if err := rows.Scan(&b.ID, &b.ChannelID, &plat, &b.ConversationID, &b.ExternalChannelID,
				&mode, &en, &b.CreatedAt); err != nil {
				return nil, err
			}
			b.Platform = protocol.ConnectorPlatform(plat)
			b.SyncMode = protocol.ConnectorSyncMode(mode)
			b.Enabled = en != 0
			out = append(out, b.toDto())
		}
		return out, rows.Err()
	}
	return nil, errors.New("connectors: store exposes neither DB() nor Pool()")
}

func (s *Service) listActiveBindingsForConversation(ctx context.Context, channelID, conversationID string) ([]bindingRecord, error) {
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, channel_id, platform, conversation_id, external_channel_id,
			       credentials_enc, sync_mode, enabled, created_at
			FROM connector_bindings
			WHERE channel_id = ? AND conversation_id = ? AND enabled = 1
			ORDER BY created_at ASC
		`, channelID, conversationID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []bindingRecord
		for rows.Next() {
			var b bindingRecord
			var plat, mode string
			var en int
			if err := rows.Scan(&b.ID, &b.ChannelID, &plat, &b.ConversationID, &b.ExternalChannelID,
				&b.CredentialsEnc, &mode, &en, &b.CreatedAt); err != nil {
				return nil, err
			}
			b.Platform = protocol.ConnectorPlatform(plat)
			b.SyncMode = protocol.ConnectorSyncMode(mode)
			b.Enabled = en != 0
			out = append(out, b)
		}
		return out, rows.Err()
	}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, channel_id, platform, conversation_id, external_channel_id,
			       credentials_enc, sync_mode, enabled, created_at
			FROM connector_bindings
			WHERE channel_id = $1 AND conversation_id = $2 AND enabled = 1
			ORDER BY created_at ASC
		`, channelID, conversationID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []bindingRecord
		for rows.Next() {
			var b bindingRecord
			var plat, mode string
			var en int32
			if err := rows.Scan(&b.ID, &b.ChannelID, &plat, &b.ConversationID, &b.ExternalChannelID,
				&b.CredentialsEnc, &mode, &en, &b.CreatedAt); err != nil {
				return nil, err
			}
			b.Platform = protocol.ConnectorPlatform(plat)
			b.SyncMode = protocol.ConnectorSyncMode(mode)
			b.Enabled = en != 0
			out = append(out, b)
		}
		return out, rows.Err()
	}
	return nil, errors.New("connectors: store exposes neither DB() nor Pool()")
}

func (s *Service) listAllEnabledBindings(ctx context.Context) ([]bindingRecord, error) {
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, channel_id, platform, conversation_id, external_channel_id,
			       credentials_enc, sync_mode, enabled, created_at
			FROM connector_bindings
			WHERE enabled = 1
			ORDER BY created_at ASC
		`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []bindingRecord
		for rows.Next() {
			var b bindingRecord
			var plat, mode string
			var en int
			if err := rows.Scan(&b.ID, &b.ChannelID, &plat, &b.ConversationID, &b.ExternalChannelID,
				&b.CredentialsEnc, &mode, &en, &b.CreatedAt); err != nil {
				return nil, err
			}
			b.Platform = protocol.ConnectorPlatform(plat)
			b.SyncMode = protocol.ConnectorSyncMode(mode)
			b.Enabled = en != 0
			out = append(out, b)
		}
		return out, rows.Err()
	}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, channel_id, platform, conversation_id, external_channel_id,
			       credentials_enc, sync_mode, enabled, created_at
			FROM connector_bindings
			WHERE enabled = 1
			ORDER BY created_at ASC
		`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []bindingRecord
		for rows.Next() {
			var b bindingRecord
			var plat, mode string
			var en int32
			if err := rows.Scan(&b.ID, &b.ChannelID, &plat, &b.ConversationID, &b.ExternalChannelID,
				&b.CredentialsEnc, &mode, &en, &b.CreatedAt); err != nil {
				return nil, err
			}
			b.Platform = protocol.ConnectorPlatform(plat)
			b.SyncMode = protocol.ConnectorSyncMode(mode)
			b.Enabled = en != 0
			out = append(out, b)
		}
		return out, rows.Err()
	}
	return nil, errors.New("connectors: store exposes neither DB() nor Pool()")
}

func (s *Service) getBindingByID(ctx context.Context, bindingID string) (bindingRecord, error) {
	if db := s.sqlDB(); db != nil {
		var b bindingRecord
		var plat, mode string
		var en int
		err := db.QueryRowContext(ctx, `
			SELECT id, channel_id, platform, conversation_id, external_channel_id,
			       credentials_enc, sync_mode, enabled, created_at
			FROM connector_bindings
			WHERE id = ?
		`, bindingID).Scan(&b.ID, &b.ChannelID, &plat, &b.ConversationID, &b.ExternalChannelID,
			&b.CredentialsEnc, &mode, &en, &b.CreatedAt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return bindingRecord{}, ErrConnectorNotFound
			}
			return bindingRecord{}, err
		}
		b.Platform = protocol.ConnectorPlatform(plat)
		b.SyncMode = protocol.ConnectorSyncMode(mode)
		b.Enabled = en != 0
		return b, nil
	}
	if pool := s.pgPool(); pool != nil {
		var b bindingRecord
		var plat, mode string
		var en int32
		err := pool.QueryRow(ctx, `
			SELECT id, channel_id, platform, conversation_id, external_channel_id,
			       credentials_enc, sync_mode, enabled, created_at
			FROM connector_bindings
			WHERE id = $1
		`, bindingID).Scan(&b.ID, &b.ChannelID, &plat, &b.ConversationID, &b.ExternalChannelID,
			&b.CredentialsEnc, &mode, &en, &b.CreatedAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return bindingRecord{}, ErrConnectorNotFound
			}
			return bindingRecord{}, err
		}
		b.Platform = protocol.ConnectorPlatform(plat)
		b.SyncMode = protocol.ConnectorSyncMode(mode)
		b.Enabled = en != 0
		return b, nil
	}
	return bindingRecord{}, errors.New("connectors: store exposes neither DB() nor Pool()")
}

func (s *Service) getMessageLink(ctx context.Context, connectorID, externalMsgID string) (messageLinkRecord, error) {
	if db := s.sqlDB(); db != nil {
		var r messageLinkRecord
		var wid sql.NullString
		err := db.QueryRowContext(ctx, `
			SELECT connector_id, external_msg_id, denv_message_id, work_item_id, created_at
			FROM connector_message_links
			WHERE connector_id = ? AND external_msg_id = ?
		`, connectorID, externalMsgID).Scan(&r.ConnectorID, &r.ExternalMsgID, &r.DenvMessageID, &wid, &r.CreatedAt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return messageLinkRecord{}, ErrNotFound
			}
			return messageLinkRecord{}, err
		}
		if wid.Valid {
			v := wid.String
			r.WorkItemID = &v
		}
		return r, nil
	}
	if pool := s.pgPool(); pool != nil {
		var r messageLinkRecord
		err := pool.QueryRow(ctx, `
			SELECT connector_id, external_msg_id, denv_message_id, work_item_id, created_at
			FROM connector_message_links
			WHERE connector_id = $1 AND external_msg_id = $2
		`, connectorID, externalMsgID).Scan(&r.ConnectorID, &r.ExternalMsgID, &r.DenvMessageID, &r.WorkItemID, &r.CreatedAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return messageLinkRecord{}, ErrNotFound
			}
			return messageLinkRecord{}, err
		}
		return r, nil
	}
	return messageLinkRecord{}, errors.New("connectors: store exposes neither DB() nor Pool()")
}

func (s *Service) hasLinkByDenvMessage(ctx context.Context, connectorID, denvMessageID string) (bool, error) {
	if db := s.sqlDB(); db != nil {
		var count int
		err := db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM connector_message_links
			WHERE connector_id = ? AND denv_message_id = ?
		`, connectorID, denvMessageID).Scan(&count)
		return count > 0, err
	}
	if pool := s.pgPool(); pool != nil {
		var count int
		err := pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM connector_message_links
			WHERE connector_id = $1 AND denv_message_id = $2
		`, connectorID, denvMessageID).Scan(&count)
		return count > 0, err
	}
	return false, nil
}

func (s *Service) insertMessageLinkIdempotent(ctx context.Context, connectorID, externalMsgID, denvMessageID string, workItemID *string, createdAt int64) error {
	if strings.TrimSpace(externalMsgID) == "" {
		return nil
	}
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			INSERT INTO connector_message_links (
				connector_id, external_msg_id, denv_message_id, work_item_id, created_at
			) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (connector_id, external_msg_id) DO NOTHING
		`, connectorID, externalMsgID, denvMessageID, workItemID, createdAt)
		return err
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			INSERT INTO connector_message_links (
				connector_id, external_msg_id, denv_message_id, work_item_id, created_at
			) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (connector_id, external_msg_id) DO NOTHING
		`, connectorID, externalMsgID, denvMessageID, workItemID, createdAt)
		return err
	}
	return errors.New("connectors: store exposes neither DB() nor Pool()")
}

func userLinkKVKey(channelID string, platform protocol.ConnectorPlatform, externalUserID string) string {
	return "conn_user_link:" + channelID + ":" + string(platform) + ":" + externalUserID
}

// SetUserLink binds an external platform user ID in a channel to a Denv channel member user ID.
func (s *Service) SetUserLink(ctx context.Context, channelID string, platform protocol.ConnectorPlatform, externalUserID, denvUserID string) error {
	cid := strings.TrimSpace(channelID)
	extUID := strings.TrimSpace(externalUserID)
	uid := strings.TrimSpace(denvUserID)
	if cid == "" || !platform.Valid() || extUID == "" || uid == "" {
		return newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id, platform, external_user_id, and denv_user_id are required", nil)
	}
	if _, err := s.store.GetChannelMember(ctx, cid, uid); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrNotFound
		}
		return err
	}
	return s.store.SetInstanceKV(ctx, userLinkKVKey(cid, platform, extUID), uid, s.clock())
}

// GetUserLink resolves a bound Denv user ID for an external platform user in a channel.
func (s *Service) GetUserLink(ctx context.Context, channelID string, platform protocol.ConnectorPlatform, externalUserID string) (string, bool, error) {
	extUID := strings.TrimSpace(externalUserID)
	if extUID == "" {
		return "", false, nil
	}
	uid, err := s.store.GetInstanceKV(ctx, userLinkKVKey(channelID, platform, extUID))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return "", false, nil
	}
	return uid, true, nil
}
