package scm

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/protocol"
)

type scmConnectionRecord struct {
	ID             string
	ChannelID      string
	Provider       protocol.ScmProvider
	BaseURL        string
	RepoFullName   string
	AccessTokenEnc string
	WebhookSecret  string
	SyncIssues     bool
	SyncPRs        bool
	CreatedAt      int64
}

func (r scmConnectionRecord) toDto() protocol.ScmConnectionDto {
	return protocol.ScmConnectionDto{
		ID:           r.ID,
		ChannelID:    r.ChannelID,
		Provider:     r.Provider,
		BaseURL:      r.BaseURL,
		RepoFullName: r.RepoFullName,
		SyncIssues:   r.SyncIssues,
		SyncPRs:      r.SyncPRs,
		CreatedAt:    r.CreatedAt,
	}
}

type scmWorkLinkRecord struct {
	ID              string
	ChannelID       string
	WorkItemID      string
	SCMConnectionID string
	Provider        protocol.ScmProvider
	LinkKind        protocol.ScmLinkKind
	ExternalNumber  int64
	ExternalURL     string
	ExternalState   string
	CIStatus        *string
	HeadBranch      string
	UpdatedAt       int64
}

func (r scmWorkLinkRecord) toDto() protocol.ScmWorkLinkDto {
	return protocol.ScmWorkLinkDto{
		ID:              r.ID,
		ChannelID:       r.ChannelID,
		WorkItemID:      r.WorkItemID,
		SCMConnectionID: r.SCMConnectionID,
		Provider:        r.Provider,
		LinkKind:        r.LinkKind,
		ExternalNumber:  r.ExternalNumber,
		ExternalURL:     r.ExternalURL,
		ExternalState:   r.ExternalState,
		CIStatus:        r.CIStatus,
		UpdatedAt:       r.UpdatedAt,
	}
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

func (s *Service) insertSCMConnection(ctx context.Context, rec scmConnectionRecord) error {
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			INSERT INTO scm_connections (
				id, channel_id, provider, base_url, repo_full_name,
				access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, rec.ID, rec.ChannelID, string(rec.Provider), rec.BaseURL, rec.RepoFullName,
			rec.AccessTokenEnc, rec.WebhookSecret, boolToInt(rec.SyncIssues), boolToInt(rec.SyncPRs), rec.CreatedAt)
		return err
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			INSERT INTO scm_connections (
				id, channel_id, provider, base_url, repo_full_name,
				access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		`, rec.ID, rec.ChannelID, string(rec.Provider), rec.BaseURL, rec.RepoFullName,
			rec.AccessTokenEnc, rec.WebhookSecret, int32(boolToInt(rec.SyncIssues)), int32(boolToInt(rec.SyncPRs)), rec.CreatedAt)
		return err
	}
	return errors.New("scm: store exposes neither DB() nor Pool()")
}

func (s *Service) getSCMConnectionByID(ctx context.Context, connID string) (scmConnectionRecord, error) {
	if db := s.sqlDB(); db != nil {
		var rec scmConnectionRecord
		var prov string
		var si, sp int
		err := db.QueryRowContext(ctx, `
			SELECT id, channel_id, provider, base_url, repo_full_name,
			       access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
			FROM scm_connections
			WHERE id = ?
		`, connID).Scan(&rec.ID, &rec.ChannelID, &prov, &rec.BaseURL, &rec.RepoFullName,
			&rec.AccessTokenEnc, &rec.WebhookSecret, &si, &sp, &rec.CreatedAt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return scmConnectionRecord{}, ErrConnectionNotFound
			}
			return scmConnectionRecord{}, err
		}
		rec.Provider = protocol.ScmProvider(prov)
		rec.SyncIssues = si != 0
		rec.SyncPRs = sp != 0
		return rec, nil
	}
	if pool := s.pgPool(); pool != nil {
		var rec scmConnectionRecord
		var prov string
		var si, sp int32
		err := pool.QueryRow(ctx, `
			SELECT id, channel_id, provider, base_url, repo_full_name,
			       access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
			FROM scm_connections
			WHERE id = $1
		`, connID).Scan(&rec.ID, &rec.ChannelID, &prov, &rec.BaseURL, &rec.RepoFullName,
			&rec.AccessTokenEnc, &rec.WebhookSecret, &si, &sp, &rec.CreatedAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return scmConnectionRecord{}, ErrConnectionNotFound
			}
			return scmConnectionRecord{}, err
		}
		rec.Provider = protocol.ScmProvider(prov)
		rec.SyncIssues = si != 0
		rec.SyncPRs = sp != 0
		return rec, nil
	}
	return scmConnectionRecord{}, errors.New("scm: store exposes neither DB() nor Pool()")
}

func (s *Service) getSCMConnection(ctx context.Context, channelID, connID string) (scmConnectionRecord, error) {
	rec, err := s.getSCMConnectionByID(ctx, connID)
	if err != nil {
		return scmConnectionRecord{}, err
	}
	if rec.ChannelID != channelID {
		return scmConnectionRecord{}, ErrConnectionNotFound
	}
	return rec, nil
}

func (s *Service) listSCMConnections(ctx context.Context, channelID string) ([]scmConnectionRecord, error) {
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, channel_id, provider, base_url, repo_full_name,
			       access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
			FROM scm_connections
			WHERE channel_id = ?
			ORDER BY created_at ASC
		`, channelID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []scmConnectionRecord
		for rows.Next() {
			var rec scmConnectionRecord
			var prov string
			var si, sp int
			if err := rows.Scan(&rec.ID, &rec.ChannelID, &prov, &rec.BaseURL, &rec.RepoFullName,
				&rec.AccessTokenEnc, &rec.WebhookSecret, &si, &sp, &rec.CreatedAt); err != nil {
				return nil, err
			}
			rec.Provider = protocol.ScmProvider(prov)
			rec.SyncIssues = si != 0
			rec.SyncPRs = sp != 0
			out = append(out, rec)
		}
		return out, rows.Err()
	}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, channel_id, provider, base_url, repo_full_name,
			       access_token_enc, webhook_secret, sync_issues, sync_prs, created_at
			FROM scm_connections
			WHERE channel_id = $1
			ORDER BY created_at ASC
		`, channelID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []scmConnectionRecord
		for rows.Next() {
			var rec scmConnectionRecord
			var prov string
			var si, sp int32
			if err := rows.Scan(&rec.ID, &rec.ChannelID, &prov, &rec.BaseURL, &rec.RepoFullName,
				&rec.AccessTokenEnc, &rec.WebhookSecret, &si, &sp, &rec.CreatedAt); err != nil {
				return nil, err
			}
			rec.Provider = protocol.ScmProvider(prov)
			rec.SyncIssues = si != 0
			rec.SyncPRs = sp != 0
			out = append(out, rec)
		}
		return out, rows.Err()
	}
	return nil, errors.New("scm: store exposes neither DB() nor Pool()")
}

func (s *Service) upsertSCMWorkLink(ctx context.Context, rec scmWorkLinkRecord) (scmWorkLinkRecord, error) {
	if rec.ID == "" {
		rec.ID = protocol.NewID(protocol.IdPrefixSCMWorkLink)
	}
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			INSERT INTO scm_work_links (
				id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
				external_number, external_url, external_state, ci_status, head_branch, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (scm_connection_id, link_kind, external_number) DO UPDATE SET
				work_item_id   = excluded.work_item_id,
				external_url   = excluded.external_url,
				external_state = excluded.external_state,
				ci_status      = COALESCE(excluded.ci_status, scm_work_links.ci_status),
				head_branch    = CASE WHEN excluded.head_branch <> '' THEN excluded.head_branch ELSE scm_work_links.head_branch END,
				updated_at     = excluded.updated_at
		`, rec.ID, rec.ChannelID, rec.WorkItemID, rec.SCMConnectionID, string(rec.Provider), string(rec.LinkKind),
			rec.ExternalNumber, rec.ExternalURL, rec.ExternalState, rec.CIStatus, rec.HeadBranch, rec.UpdatedAt)
		if err != nil {
			return scmWorkLinkRecord{}, err
		}
		return s.getSCMWorkLinkByExternal(ctx, rec.SCMConnectionID, rec.LinkKind, rec.ExternalNumber)
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			INSERT INTO scm_work_links (
				id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
				external_number, external_url, external_state, ci_status, head_branch, updated_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (scm_connection_id, link_kind, external_number) DO UPDATE SET
				work_item_id   = EXCLUDED.work_item_id,
				external_url   = EXCLUDED.external_url,
				external_state = EXCLUDED.external_state,
				ci_status      = COALESCE(EXCLUDED.ci_status, scm_work_links.ci_status),
				head_branch    = CASE WHEN EXCLUDED.head_branch <> '' THEN EXCLUDED.head_branch ELSE scm_work_links.head_branch END,
				updated_at     = EXCLUDED.updated_at
		`, rec.ID, rec.ChannelID, rec.WorkItemID, rec.SCMConnectionID, string(rec.Provider), string(rec.LinkKind),
			rec.ExternalNumber, rec.ExternalURL, rec.ExternalState, rec.CIStatus, rec.HeadBranch, rec.UpdatedAt)
		if err != nil {
			return scmWorkLinkRecord{}, err
		}
		return s.getSCMWorkLinkByExternal(ctx, rec.SCMConnectionID, rec.LinkKind, rec.ExternalNumber)
	}
	return scmWorkLinkRecord{}, errors.New("scm: store exposes neither DB() nor Pool()")
}

func (s *Service) getSCMWorkLinkByExternal(ctx context.Context, connID string, kind protocol.ScmLinkKind, number int64) (scmWorkLinkRecord, error) {
	if db := s.sqlDB(); db != nil {
		var r scmWorkLinkRecord
		var prov, lk string
		var ci sql.NullString
		err := db.QueryRowContext(ctx, `
			SELECT id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
			       external_number, external_url, external_state, ci_status, head_branch, updated_at
			FROM scm_work_links
			WHERE scm_connection_id = ? AND link_kind = ? AND external_number = ?
		`, connID, string(kind), number).Scan(
			&r.ID, &r.ChannelID, &r.WorkItemID, &r.SCMConnectionID, &prov, &lk,
			&r.ExternalNumber, &r.ExternalURL, &r.ExternalState, &ci, &r.HeadBranch, &r.UpdatedAt,
		)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return scmWorkLinkRecord{}, ErrNotFound
			}
			return scmWorkLinkRecord{}, err
		}
		r.Provider = protocol.ScmProvider(prov)
		r.LinkKind = protocol.ScmLinkKind(lk)
		if ci.Valid {
			v := ci.String
			r.CIStatus = &v
		}
		return r, nil
	}
	if pool := s.pgPool(); pool != nil {
		var r scmWorkLinkRecord
		var prov, lk string
		err := pool.QueryRow(ctx, `
			SELECT id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
			       external_number, external_url, external_state, ci_status, head_branch, updated_at
			FROM scm_work_links
			WHERE scm_connection_id = $1 AND link_kind = $2 AND external_number = $3
		`, connID, string(kind), number).Scan(
			&r.ID, &r.ChannelID, &r.WorkItemID, &r.SCMConnectionID, &prov, &lk,
			&r.ExternalNumber, &r.ExternalURL, &r.ExternalState, &r.CIStatus, &r.HeadBranch, &r.UpdatedAt,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return scmWorkLinkRecord{}, ErrNotFound
			}
			return scmWorkLinkRecord{}, err
		}
		r.Provider = protocol.ScmProvider(prov)
		r.LinkKind = protocol.ScmLinkKind(lk)
		return r, nil
	}
	return scmWorkLinkRecord{}, errors.New("scm: store exposes neither DB() nor Pool()")
}

func (s *Service) listSCMWorkLinksByWorkItem(ctx context.Context, channelID, workItemID string) ([]scmWorkLinkRecord, error) {
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
			       external_number, external_url, external_state, ci_status, head_branch, updated_at
			FROM scm_work_links
			WHERE channel_id = ? AND work_item_id = ?
			ORDER BY updated_at DESC
		`, channelID, workItemID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []scmWorkLinkRecord
		for rows.Next() {
			var r scmWorkLinkRecord
			var prov, lk string
			var ci sql.NullString
			if err := rows.Scan(&r.ID, &r.ChannelID, &r.WorkItemID, &r.SCMConnectionID, &prov, &lk,
				&r.ExternalNumber, &r.ExternalURL, &r.ExternalState, &ci, &r.HeadBranch, &r.UpdatedAt); err != nil {
				return nil, err
			}
			r.Provider = protocol.ScmProvider(prov)
			r.LinkKind = protocol.ScmLinkKind(lk)
			if ci.Valid {
				v := ci.String
				r.CIStatus = &v
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
			       external_number, external_url, external_state, ci_status, head_branch, updated_at
			FROM scm_work_links
			WHERE channel_id = $1 AND work_item_id = $2
			ORDER BY updated_at DESC
		`, channelID, workItemID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []scmWorkLinkRecord
		for rows.Next() {
			var r scmWorkLinkRecord
			var prov, lk string
			if err := rows.Scan(&r.ID, &r.ChannelID, &r.WorkItemID, &r.SCMConnectionID, &prov, &lk,
				&r.ExternalNumber, &r.ExternalURL, &r.ExternalState, &r.CIStatus, &r.HeadBranch, &r.UpdatedAt); err != nil {
				return nil, err
			}
			r.Provider = protocol.ScmProvider(prov)
			r.LinkKind = protocol.ScmLinkKind(lk)
			out = append(out, r)
		}
		return out, rows.Err()
	}
	return nil, errors.New("scm: store exposes neither DB() nor Pool()")
}

func (s *Service) listSCMPRLinksByBranch(ctx context.Context, connID, headBranch string) ([]scmWorkLinkRecord, error) {
	if headBranch == "" {
		return nil, nil
	}
	if db := s.sqlDB(); db != nil {
		rows, err := db.QueryContext(ctx, `
			SELECT id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
			       external_number, external_url, external_state, ci_status, head_branch, updated_at
			FROM scm_work_links
			WHERE scm_connection_id = ? AND link_kind = 'pull_request' AND head_branch = ?
			ORDER BY updated_at DESC
		`, connID, headBranch)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []scmWorkLinkRecord
		for rows.Next() {
			var r scmWorkLinkRecord
			var prov, lk string
			var ci sql.NullString
			if err := rows.Scan(&r.ID, &r.ChannelID, &r.WorkItemID, &r.SCMConnectionID, &prov, &lk,
				&r.ExternalNumber, &r.ExternalURL, &r.ExternalState, &ci, &r.HeadBranch, &r.UpdatedAt); err != nil {
				return nil, err
			}
			r.Provider = protocol.ScmProvider(prov)
			r.LinkKind = protocol.ScmLinkKind(lk)
			if ci.Valid {
				v := ci.String
				r.CIStatus = &v
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	if pool := s.pgPool(); pool != nil {
		rows, err := pool.Query(ctx, `
			SELECT id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
			       external_number, external_url, external_state, ci_status, head_branch, updated_at
			FROM scm_work_links
			WHERE scm_connection_id = $1 AND link_kind = 'pull_request' AND head_branch = $2
			ORDER BY updated_at DESC
		`, connID, headBranch)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []scmWorkLinkRecord
		for rows.Next() {
			var r scmWorkLinkRecord
			var prov, lk string
			if err := rows.Scan(&r.ID, &r.ChannelID, &r.WorkItemID, &r.SCMConnectionID, &prov, &lk,
				&r.ExternalNumber, &r.ExternalURL, &r.ExternalState, &r.CIStatus, &r.HeadBranch, &r.UpdatedAt); err != nil {
				return nil, err
			}
			r.Provider = protocol.ScmProvider(prov)
			r.LinkKind = protocol.ScmLinkKind(lk)
			out = append(out, r)
		}
		return out, rows.Err()
	}
	return nil, errors.New("scm: store exposes neither DB() nor Pool()")
}

func (s *Service) updateSCMWorkLinkCIStatus(ctx context.Context, linkID, ciStatus string, updatedAt int64) error {
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			UPDATE scm_work_links SET ci_status = ?, updated_at = ? WHERE id = ?
		`, ciStatus, updatedAt, linkID)
		return err
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			UPDATE scm_work_links SET ci_status = $1, updated_at = $2 WHERE id = $3
		`, ciStatus, updatedAt, linkID)
		return err
	}
	return errors.New("scm: store exposes neither DB() nor Pool()")
}

func (s *Service) updateSCMWorkLinkState(ctx context.Context, linkID, externalState string, updatedAt int64) error {
	if db := s.sqlDB(); db != nil {
		_, err := db.ExecContext(ctx, `
			UPDATE scm_work_links SET external_state = ?, updated_at = ? WHERE id = ?
		`, externalState, updatedAt, linkID)
		return err
	}
	if pool := s.pgPool(); pool != nil {
		_, err := pool.Exec(ctx, `
			UPDATE scm_work_links SET external_state = $1, updated_at = $2 WHERE id = $3
		`, externalState, updatedAt, linkID)
		return err
	}
	return errors.New("scm: store exposes neither DB() nor Pool()")
}

func (s *Service) findSCMBadgeMessageID(ctx context.Context, channelID, convID, clientMsgID string) (string, error) {
	if db := s.sqlDB(); db != nil {
		var msgID string
		err := db.QueryRowContext(ctx, `
			SELECT id FROM messages
			WHERE channel_id = ? AND conversation_id = ? AND sender_id = 'system' AND client_msg_id = ? AND recalled_at IS NULL
			LIMIT 1
		`, channelID, convID, clientMsgID).Scan(&msgID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", ErrNotFound
			}
			return "", err
		}
		return msgID, nil
	}
	if pool := s.pgPool(); pool != nil {
		var msgID string
		err := pool.QueryRow(ctx, `
			SELECT id FROM messages
			WHERE channel_id = $1 AND conversation_id = $2 AND sender_id = 'system' AND client_msg_id = $3 AND recalled_at IS NULL
			LIMIT 1
		`, channelID, convID, clientMsgID).Scan(&msgID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", ErrNotFound
			}
			return "", err
		}
		return msgID, nil
	}
	return "", ErrNotFound
}
