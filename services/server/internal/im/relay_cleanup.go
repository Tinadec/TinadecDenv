package im

import (
	"context"
	"database/sql"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/blobstore"
)

type relayAttachmentRow struct {
	id             string
	storageBackend string
	storageKey     string
}

// PurgeExpiredFreeRelayMedia removes Official Cloud Free-tier temporary relay media records
// stored under "relay-media/%" older than FreeRelayRetentionDays (7 days) and deletes
// underlying blob objects when no other attachment record references the same key.
// Permanent attachments ("attachments/%") and avatars ("avatars/%") are never touched.
func (s *Service) PurgeExpiredFreeRelayMedia(ctx context.Context) (int, error) {
	cutoffMs := s.clock() - int64(FreeRelayRetentionDays)*24*60*60*1000
	likePrefix := FreeRelayStoragePrefix + "%"

	if pgProv, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pgProv.Pool() != nil {
		return s.purgeExpiredRelayPG(ctx, pgProv.Pool(), likePrefix, cutoffMs)
	}
	if sqProv, ok := s.store.(interface{ DB() *sql.DB }); ok && sqProv.DB() != nil {
		return s.purgeExpiredRelaySQLite(ctx, sqProv.DB(), likePrefix, cutoffMs)
	}
	return 0, nil
}

func (s *Service) purgeExpiredRelayPG(ctx context.Context, pool *pgxpool.Pool, likePrefix string, cutoffMs int64) (int, error) {
	rows, err := pool.Query(ctx, `
		SELECT id, storage_backend, storage_key
		FROM attachments
		WHERE storage_key LIKE $1 AND created_at < $2
		ORDER BY created_at ASC
		LIMIT 500`, likePrefix, cutoffMs)
	if err != nil {
		return 0, err
	}
	var expired []relayAttachmentRow
	for rows.Next() {
		var r relayAttachmentRow
		if scanErr := rows.Scan(&r.id, &r.storageBackend, &r.storageKey); scanErr == nil {
			expired = append(expired, r)
		}
	}
	rows.Close()

	deleted := 0
	for _, item := range expired {
		if _, err := pool.Exec(ctx, `DELETE FROM attachments WHERE id = $1`, item.id); err != nil {
			continue
		}
		deleted++
		var remaining int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM attachments WHERE storage_key = $1`, item.storageKey).Scan(&remaining); err == nil && remaining == 0 {
			if bs := s.getBlobStore(); bs != nil {
				_ = bs.DeleteByBackend(ctx, blobstore.BackendKind(item.storageBackend), item.storageKey)
			}
		}
	}
	return deleted, nil
}

func (s *Service) purgeExpiredRelaySQLite(ctx context.Context, db *sql.DB, likePrefix string, cutoffMs int64) (int, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, storage_backend, storage_key
		FROM attachments
		WHERE storage_key LIKE ? AND created_at < ?
		ORDER BY created_at ASC
		LIMIT 500`, likePrefix, cutoffMs)
	if err != nil {
		return 0, err
	}
	var expired []relayAttachmentRow
	for rows.Next() {
		var r relayAttachmentRow
		if scanErr := rows.Scan(&r.id, &r.storageBackend, &r.storageKey); scanErr == nil {
			expired = append(expired, r)
		}
	}
	_ = rows.Close()

	deleted := 0
	for _, item := range expired {
		if _, err := db.ExecContext(ctx, `DELETE FROM attachments WHERE id = ?`, item.id); err != nil {
			continue
		}
		deleted++
		var remaining int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachments WHERE storage_key = ?`, item.storageKey).Scan(&remaining); err == nil && remaining == 0 {
			if bs := s.getBlobStore(); bs != nil {
				_ = bs.DeleteByBackend(ctx, blobstore.BackendKind(item.storageBackend), item.storageKey)
			}
		}
	}
	return deleted, nil
}

// StartFreeRelayMediaSweeper runs periodic cleanup of expired 7-day temporary relay blobs.
func (s *Service) StartFreeRelayMediaSweeper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	go func() {
		if n, err := s.PurgeExpiredFreeRelayMedia(ctx); err == nil && n > 0 {
			log.Printf("im: purged %d expired free-tier relay attachments on startup", n)
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if n, err := s.PurgeExpiredFreeRelayMedia(ctx); err == nil && n > 0 {
					log.Printf("im: purged %d expired free-tier relay attachments", n)
				}
			}
		}
	}()
}
