package notify

import (
	"context"
	"database/sql"
	"errors"
	netmail "net/mail"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

type webPushSubRecord struct {
	ID        string
	ChannelID string
	UserID    string
	DeviceID  *string
	Endpoint  string
	P256DH    string
	Auth      string
	CreatedAt int64
	UpdatedAt int64
}

type emailSettingsRecord struct {
	ChannelID            string
	SMTPHost             string
	SMTPPort             int32
	SMTPUser             string
	SMTPPasswordEnc      string
	FromAddress          string
	UseTLS               bool
	InboundMode          protocol.EmailInboundMode
	IMAPHost             *string
	IMAPPort             *int32
	IMAPUser             *string
	IMAPPasswordEnc      *string
	InboundWebhookSecret *string
	UpdatedAt            int64
}

type dueSoonWorkItemRow struct {
	ID             string
	ChannelID      string
	Title          string
	Status         protocol.WorkItemStatus
	AssigneeID     string
	ReviewerUserID *string
	DueAt          int64
	SourceConvID   *string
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

func (s *Service) upsertWebPushSubscription(ctx context.Context, rec webPushSubRecord) error {
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			INSERT INTO webpush_subscriptions (id, channel_id, user_id, device_id, endpoint, p256dh, auth, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(channel_id, endpoint) DO UPDATE SET
				user_id    = excluded.user_id,
				device_id  = excluded.device_id,
				p256dh     = excluded.p256dh,
				auth       = excluded.auth,
				updated_at = excluded.updated_at
		`, rec.ID, rec.ChannelID, rec.UserID, rec.DeviceID, rec.Endpoint, rec.P256DH, rec.Auth, rec.CreatedAt, rec.UpdatedAt)
		return err
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			INSERT INTO webpush_subscriptions (id, channel_id, user_id, device_id, endpoint, p256dh, auth, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT(channel_id, endpoint) DO UPDATE SET
				user_id    = EXCLUDED.user_id,
				device_id  = EXCLUDED.device_id,
				p256dh     = EXCLUDED.p256dh,
				auth       = EXCLUDED.auth,
				updated_at = EXCLUDED.updated_at
		`, rec.ID, rec.ChannelID, rec.UserID, rec.DeviceID, rec.Endpoint, rec.P256DH, rec.Auth, rec.CreatedAt, rec.UpdatedAt)
		return err
	}
	return errors.New("notify: store exposes neither DB() nor Pool()")
}

func (s *Service) listWebPushSubscriptions(ctx context.Context, channelID, userID string) ([]webPushSubRecord, error) {
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, channel_id, user_id, device_id, endpoint, p256dh, auth, created_at, updated_at
			FROM webpush_subscriptions
			WHERE channel_id = ? AND user_id = ?
			ORDER BY updated_at DESC
		`, channelID, userID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []webPushSubRecord
		for rows.Next() {
			var r webPushSubRecord
			var dev sql.NullString
			if err := rows.Scan(&r.ID, &r.ChannelID, &r.UserID, &dev, &r.Endpoint, &r.P256DH, &r.Auth, &r.CreatedAt, &r.UpdatedAt); err != nil {
				return nil, err
			}
			if dev.Valid {
				v := dev.String
				r.DeviceID = &v
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, channel_id, user_id, device_id, endpoint, p256dh, auth, created_at, updated_at
			FROM webpush_subscriptions
			WHERE channel_id = $1 AND user_id = $2
			ORDER BY updated_at DESC
		`, channelID, userID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []webPushSubRecord
		for rows.Next() {
			var r webPushSubRecord
			if err := rows.Scan(&r.ID, &r.ChannelID, &r.UserID, &r.DeviceID, &r.Endpoint, &r.P256DH, &r.Auth, &r.CreatedAt, &r.UpdatedAt); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	return nil, errors.New("notify: store exposes neither DB() nor Pool()")
}

func (s *Service) deleteWebPushSubscriptionByEndpoint(ctx context.Context, channelID, endpoint string) error {
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `DELETE FROM webpush_subscriptions WHERE channel_id = ? AND endpoint = ?`, channelID, endpoint)
		return err
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `DELETE FROM webpush_subscriptions WHERE channel_id = $1 AND endpoint = $2`, channelID, endpoint)
		return err
	}
	return nil
}

func (s *Service) getEmailSettings(ctx context.Context, channelID string) (emailSettingsRecord, error) {
	if db := s.sqlDB(); db != nil {
		var r emailSettingsRecord
		var useTLS int
		var mode string
		var imapHost, imapUser, imapPass, webhookSec sql.NullString
		var imapPort sql.NullInt64
		err := db.QueryRowContext(ctx, `
			SELECT channel_id, smtp_host, smtp_port, smtp_user, smtp_password_enc, from_address,
				   use_tls, inbound_mode, imap_host, imap_port, imap_user, imap_password_enc,
				   inbound_webhook_secret, updated_at
			FROM channel_email_settings
			WHERE channel_id = ?
		`, channelID).Scan(
			&r.ChannelID, &r.SMTPHost, &r.SMTPPort, &r.SMTPUser, &r.SMTPPasswordEnc, &r.FromAddress,
			&useTLS, &mode, &imapHost, &imapPort, &imapUser, &imapPass, &webhookSec, &r.UpdatedAt,
		)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return emailSettingsRecord{}, ErrNotFound
			}
			return emailSettingsRecord{}, err
		}
		r.UseTLS = useTLS != 0
		r.InboundMode = protocol.EmailInboundMode(mode)
		if imapHost.Valid {
			v := imapHost.String
			r.IMAPHost = &v
		}
		if imapPort.Valid {
			v := int32(imapPort.Int64)
			r.IMAPPort = &v
		}
		if imapUser.Valid {
			v := imapUser.String
			r.IMAPUser = &v
		}
		if imapPass.Valid {
			v := imapPass.String
			r.IMAPPasswordEnc = &v
		}
		if webhookSec.Valid {
			v := webhookSec.String
			r.InboundWebhookSecret = &v
		}
		return r, nil
	}
	if pool := s.pgPool(); pool != nil {
		var r emailSettingsRecord
		var useTLS int32
		var mode string
		err := pool.QueryRow(ctx, `
			SELECT channel_id, smtp_host, smtp_port, smtp_user, smtp_password_enc, from_address,
				   use_tls, inbound_mode, imap_host, imap_port, imap_user, imap_password_enc,
				   inbound_webhook_secret, updated_at
			FROM channel_email_settings
			WHERE channel_id = $1
		`, channelID).Scan(
			&r.ChannelID, &r.SMTPHost, &r.SMTPPort, &r.SMTPUser, &r.SMTPPasswordEnc, &r.FromAddress,
			&useTLS, &mode, &r.IMAPHost, &r.IMAPPort, &r.IMAPUser, &r.IMAPPasswordEnc,
			&r.InboundWebhookSecret, &r.UpdatedAt,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return emailSettingsRecord{}, ErrNotFound
			}
			return emailSettingsRecord{}, err
		}
		r.UseTLS = useTLS != 0
		r.InboundMode = protocol.EmailInboundMode(mode)
		return r, nil
	}
	return emailSettingsRecord{}, errors.New("notify: store exposes neither DB() nor Pool()")
}

func (s *Service) upsertEmailSettings(ctx context.Context, r emailSettingsRecord) error {
	useTLSInt := 0
	if r.UseTLS {
		useTLSInt = 1
	}
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			INSERT INTO channel_email_settings (
				channel_id, smtp_host, smtp_port, smtp_user, smtp_password_enc, from_address,
				use_tls, inbound_mode, imap_host, imap_port, imap_user, imap_password_enc,
				inbound_webhook_secret, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(channel_id) DO UPDATE SET
				smtp_host              = excluded.smtp_host,
				smtp_port              = excluded.smtp_port,
				smtp_user              = excluded.smtp_user,
				smtp_password_enc      = excluded.smtp_password_enc,
				from_address           = excluded.from_address,
				use_tls                = excluded.use_tls,
				inbound_mode           = excluded.inbound_mode,
				imap_host              = excluded.imap_host,
				imap_port              = excluded.imap_port,
				imap_user              = excluded.imap_user,
				imap_password_enc      = excluded.imap_password_enc,
				inbound_webhook_secret = excluded.inbound_webhook_secret,
				updated_at             = excluded.updated_at
		`, r.ChannelID, r.SMTPHost, r.SMTPPort, r.SMTPUser, r.SMTPPasswordEnc, r.FromAddress,
			useTLSInt, string(r.InboundMode), r.IMAPHost, r.IMAPPort, r.IMAPUser, r.IMAPPasswordEnc,
			r.InboundWebhookSecret, r.UpdatedAt)
		return err
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			INSERT INTO channel_email_settings (
				channel_id, smtp_host, smtp_port, smtp_user, smtp_password_enc, from_address,
				use_tls, inbound_mode, imap_host, imap_port, imap_user, imap_password_enc,
				inbound_webhook_secret, updated_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			ON CONFLICT(channel_id) DO UPDATE SET
				smtp_host              = EXCLUDED.smtp_host,
				smtp_port              = EXCLUDED.smtp_port,
				smtp_user              = EXCLUDED.smtp_user,
				smtp_password_enc      = EXCLUDED.smtp_password_enc,
				from_address           = EXCLUDED.from_address,
				use_tls                = EXCLUDED.use_tls,
				inbound_mode           = EXCLUDED.inbound_mode,
				imap_host              = EXCLUDED.imap_host,
				imap_port              = EXCLUDED.imap_port,
				imap_user              = EXCLUDED.imap_user,
				imap_password_enc      = EXCLUDED.imap_password_enc,
				inbound_webhook_secret = EXCLUDED.inbound_webhook_secret,
				updated_at             = EXCLUDED.updated_at
		`, r.ChannelID, r.SMTPHost, r.SMTPPort, r.SMTPUser, r.SMTPPasswordEnc, r.FromAddress,
			int32(useTLSInt), string(r.InboundMode), r.IMAPHost, r.IMAPPort, r.IMAPUser, r.IMAPPasswordEnc,
			r.InboundWebhookSecret, r.UpdatedAt)
		return err
	}
	return errors.New("notify: store exposes neither DB() nor Pool()")
}

func (s *Service) listIMAPEnabledSettings(ctx context.Context) ([]emailSettingsRecord, error) {
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT channel_id, smtp_host, smtp_port, smtp_user, smtp_password_enc, from_address,
				   use_tls, inbound_mode, imap_host, imap_port, imap_user, imap_password_enc,
				   inbound_webhook_secret, updated_at
			FROM channel_email_settings
			WHERE inbound_mode = 'imap'
		`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []emailSettingsRecord
		for rows.Next() {
			var r emailSettingsRecord
			var useTLS int
			var mode string
			var imapHost, imapUser, imapPass, webhookSec sql.NullString
			var imapPort sql.NullInt64
			if err := rows.Scan(
				&r.ChannelID, &r.SMTPHost, &r.SMTPPort, &r.SMTPUser, &r.SMTPPasswordEnc, &r.FromAddress,
				&useTLS, &mode, &imapHost, &imapPort, &imapUser, &imapPass, &webhookSec, &r.UpdatedAt,
			); err != nil {
				return nil, err
			}
			r.UseTLS = useTLS != 0
			r.InboundMode = protocol.EmailInboundMode(mode)
			if imapHost.Valid {
				v := imapHost.String
				r.IMAPHost = &v
			}
			if imapPort.Valid {
				v := int32(imapPort.Int64)
				r.IMAPPort = &v
			}
			if imapUser.Valid {
				v := imapUser.String
				r.IMAPUser = &v
			}
			if imapPass.Valid {
				v := imapPass.String
				r.IMAPPasswordEnc = &v
			}
			if webhookSec.Valid {
				v := webhookSec.String
				r.InboundWebhookSecret = &v
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT channel_id, smtp_host, smtp_port, smtp_user, smtp_password_enc, from_address,
				   use_tls, inbound_mode, imap_host, imap_port, imap_user, imap_password_enc,
				   inbound_webhook_secret, updated_at
			FROM channel_email_settings
			WHERE inbound_mode = 'imap'
		`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []emailSettingsRecord
		for rows.Next() {
			var r emailSettingsRecord
			var useTLS int32
			var mode string
			if err := rows.Scan(
				&r.ChannelID, &r.SMTPHost, &r.SMTPPort, &r.SMTPUser, &r.SMTPPasswordEnc, &r.FromAddress,
				&useTLS, &mode, &r.IMAPHost, &r.IMAPPort, &r.IMAPUser, &r.IMAPPasswordEnc,
				&r.InboundWebhookSecret, &r.UpdatedAt,
			); err != nil {
				return nil, err
			}
			r.UseTLS = useTLS != 0
			r.InboundMode = protocol.EmailInboundMode(mode)
			out = append(out, r)
		}
		return out, rows.Err()
	}
	return nil, nil
}

func (s *Service) listDueSoonWorkItems(ctx context.Context, nowMs, deadlineMs int64) ([]dueSoonWorkItemRow, error) {
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, channel_id, title, status, assignee_id, reviewer_user_id, due_at, source_conversation_id
			FROM work_items
			WHERE due_at IS NOT NULL AND due_at > ? AND due_at <= ?
			  AND status NOT IN ('done', 'cancelled')
			  AND assignee_kind = 'user' AND assignee_id IS NOT NULL AND assignee_id <> ''
		`, nowMs, deadlineMs)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []dueSoonWorkItemRow
		for rows.Next() {
			var r dueSoonWorkItemRow
			var st string
			var rev, srcConv sql.NullString
			if err := rows.Scan(&r.ID, &r.ChannelID, &r.Title, &st, &r.AssigneeID, &rev, &r.DueAt, &srcConv); err != nil {
				return nil, err
			}
			r.Status = protocol.WorkItemStatus(st)
			if rev.Valid && rev.String != "" {
				v := rev.String
				r.ReviewerUserID = &v
			}
			if srcConv.Valid && srcConv.String != "" {
				v := srcConv.String
				r.SourceConvID = &v
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, channel_id, title, status, assignee_id, reviewer_user_id, due_at, source_conversation_id
			FROM work_items
			WHERE due_at IS NOT NULL AND due_at > $1 AND due_at <= $2
			  AND status NOT IN ('done', 'cancelled')
			  AND assignee_kind = 'user' AND assignee_id IS NOT NULL AND assignee_id <> ''
		`, nowMs, deadlineMs)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []dueSoonWorkItemRow
		for rows.Next() {
			var r dueSoonWorkItemRow
			var st string
			if err := rows.Scan(&r.ID, &r.ChannelID, &r.Title, &st, &r.AssigneeID, &r.ReviewerUserID, &r.DueAt, &r.SourceConvID); err != nil {
				return nil, err
			}
			r.Status = protocol.WorkItemStatus(st)
			out = append(out, r)
		}
		return out, rows.Err()
	}
	return nil, nil
}

func (s *Service) resolveUserEmail(ctx context.Context, channelID, userID string) (string, error) {
	u, err := s.store.GetUserByID(ctx, userID)
	if err == nil && strings.TrimSpace(u.Email) != "" {
		return strings.TrimSpace(u.Email), nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if s.cfg.UserEmails != nil {
		em, rErr := s.cfg.UserEmails.ResolveEmail(ctx, channelID, userID)
		if rErr == nil && strings.TrimSpace(em) != "" {
			return strings.TrimSpace(em), nil
		}
	}
	if kv, kErr := s.store.GetInstanceKV(ctx, "notify_user_email:"+channelID+":"+userID); kErr == nil && strings.TrimSpace(kv) != "" {
		return strings.TrimSpace(kv), nil
	}
	return "", ErrNotFound
}

func (s *Service) resolveChannelMemberByEmail(ctx context.Context, channelID, rawFrom string) (store.ChannelMemberRecord, string, error) {
	parsed, err := netmail.ParseAddress(strings.TrimSpace(rawFrom))
	var addr string
	if err == nil && parsed != nil && strings.TrimSpace(parsed.Address) != "" {
		addr = strings.ToLower(strings.TrimSpace(parsed.Address))
	} else {
		addr = strings.ToLower(strings.TrimSpace(rawFrom))
	}
	if addr == "" || !strings.Contains(addr, "@") {
		return store.ChannelMemberRecord{}, "", newError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid sender email address", nil)
	}

	var userID string
	u, err := s.store.GetUserByIdentifier(ctx, addr)
	if err == nil && strings.EqualFold(strings.TrimSpace(u.Email), addr) {
		userID = u.ID
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.ChannelMemberRecord{}, "", err
	}

	if userID == "" && s.cfg.UserEmails != nil {
		if uid, rErr := s.cfg.UserEmails.ResolveUserByEmail(ctx, channelID, addr); rErr == nil && strings.TrimSpace(uid) != "" {
			userID = strings.TrimSpace(uid)
		}
	}
	if userID == "" {
		return store.ChannelMemberRecord{}, "", ErrSenderNotMember
	}

	member, err := s.store.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.ChannelMemberRecord{}, "", ErrSenderNotMember
		}
		return store.ChannelMemberRecord{}, "", err
	}
	return member, addr, nil
}
