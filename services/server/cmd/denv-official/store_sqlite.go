package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
	"tinadec.dev/denv/server/internal/store/sqlitestore"
)

// OfficialSQLiteStore wraps SQLiteStore for lightweight / single-node denv-official deployments
// when DENV_PG_DSN is not configured. Production multi-tenant cloud deployments should use pgstore.
type OfficialSQLiteStore struct {
	*sqlitestore.SQLiteStore
}

var _ store.Store = (*OfficialSQLiteStore)(nil)

func OpenOfficialSQLiteStore(ctx context.Context, path string) (*OfficialSQLiteStore, error) {
	st, err := sqlitestore.Open(path)
	if err != nil {
		return nil, err
	}
	if err := st.Migrate(ctx); err != nil {
		_ = st.Close()
		return nil, err
	}
	off := &OfficialSQLiteStore{SQLiteStore: st}
	if err := off.migrateOfficialTables(ctx); err != nil {
		_ = st.Close()
		return nil, err
	}
	return off, nil
}

func (s *OfficialSQLiteStore) Mode() protocol.HostMode {
	return protocol.HostModeOfficialCloud
}

func (s *OfficialSQLiteStore) migrateOfficialTables(ctx context.Context) error {
	_, err := s.DB().ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS registered_channels (
			id TEXT PRIMARY KEY,
			owner_user_id TEXT NOT NULL,
			host_mode TEXT NOT NULL,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			endpoint_url TEXT NOT NULL DEFAULT '',
			is_public_listed INTEGER NOT NULL DEFAULT 0,
			channel_secret_hash TEXT NOT NULL,
			instance_pubkey_hex TEXT NOT NULL DEFAULT '',
			plan_tier TEXT NOT NULL DEFAULT 'free',
			max_members INTEGER NOT NULL DEFAULT 0,
			max_worker_devices INTEGER NOT NULL DEFAULT 0,
			relay_enabled INTEGER NOT NULL DEFAULT 0,
			allow_local_auth INTEGER NOT NULL DEFAULT 0,
			grace_days INTEGER NOT NULL DEFAULT 7,
			license_expires_at INTEGER,
			reported_members INTEGER NOT NULL DEFAULT 0,
			reported_workers INTEGER NOT NULL DEFAULT 0,
			last_heartbeat_at INTEGER,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_registered_channels_owner ON registered_channels(owner_user_id);
		CREATE INDEX IF NOT EXISTS idx_registered_channels_public ON registered_channels(is_public_listed, created_at);
	`)
	return err
}

func (s *OfficialSQLiteStore) RegisterChannel(ctx context.Context, rec store.RegisteredChannelRecord) (store.RegisteredChannelRecord, error) {
	isPublic := 0
	if rec.IsPublicListed {
		isPublic = 1
	}
	relayEnabled := 0
	if rec.RelayEnabled {
		relayEnabled = 1
	}
	allowLocal := 0
	if rec.AllowLocalAuth {
		allowLocal = 1
	}
	var expiresAt any
	if rec.LicenseExpiresAt != nil {
		expiresAt = *rec.LicenseExpiresAt
	}
	var lastHB any
	if rec.LastHeartbeatAt != nil {
		lastHB = *rec.LastHeartbeatAt
	}
	_, err := s.DB().ExecContext(ctx, `
		INSERT INTO registered_channels (
			id, owner_user_id, host_mode, name, description, endpoint_url, is_public_listed,
			channel_secret_hash, instance_pubkey_hex, plan_tier, max_members, max_worker_devices,
			relay_enabled, allow_local_auth, grace_days, license_expires_at,
			reported_members, reported_workers, last_heartbeat_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.OwnerUserID, string(rec.HostMode), rec.Name, rec.Description, rec.EndpointURL, isPublic,
		rec.ChannelSecretHash, rec.InstancePubkeyHex, string(rec.PlanTier), rec.MaxMembers, rec.MaxWorkerDevices,
		relayEnabled, allowLocal, rec.GraceDays, expiresAt,
		rec.ReportedMembers, rec.ReportedWorkers, lastHB, rec.CreatedAt, rec.UpdatedAt,
	)
	if err != nil {
		return store.RegisteredChannelRecord{}, fmt.Errorf("official sqlitestore register channel: %w", err)
	}
	return rec, nil
}

func (s *OfficialSQLiteStore) GetRegisteredChannel(ctx context.Context, channelID string) (store.RegisteredChannelRecord, error) {
	row := s.DB().QueryRowContext(ctx, `
		SELECT id, owner_user_id, host_mode, name, description, endpoint_url, is_public_listed,
			channel_secret_hash, instance_pubkey_hex, plan_tier, max_members, max_worker_devices,
			relay_enabled, allow_local_auth, grace_days, license_expires_at,
			reported_members, reported_workers, last_heartbeat_at, created_at, updated_at
		FROM registered_channels
		WHERE id = ?`, channelID)
	return scanRegisteredChannelRow(row)
}

func (s *OfficialSQLiteStore) UpdateChannelHeartbeat(ctx context.Context, channelID, instancePubkeyHex string, reportedMembers, reportedWorkers int32, now int64) (store.RegisteredChannelRecord, error) {
	rec, err := s.GetRegisteredChannel(ctx, channelID)
	if err != nil {
		return store.RegisteredChannelRecord{}, err
	}
	pub := rec.InstancePubkeyHex
	if pub == "" && strings.TrimSpace(instancePubkeyHex) != "" {
		pub = strings.TrimSpace(instancePubkeyHex)
	}
	_, err = s.DB().ExecContext(ctx, `
		UPDATE registered_channels
		SET instance_pubkey_hex = ?, reported_members = ?, reported_workers = ?, last_heartbeat_at = ?, updated_at = ?
		WHERE id = ?`,
		pub, reportedMembers, reportedWorkers, now, now, channelID,
	)
	if err != nil {
		return store.RegisteredChannelRecord{}, err
	}
	return s.GetRegisteredChannel(ctx, channelID)
}

func (s *OfficialSQLiteStore) EntitleRegisteredChannel(
	ctx context.Context,
	channelID string,
	planTier protocol.PlanTier,
	maxMembers, maxWorkers int32,
	relayEnabled, allowLocalAuth bool,
	graceDays int32,
	licenseExpiresAt *int64,
	now int64,
) (store.RegisteredChannelRecord, error) {
	relayInt := 0
	if relayEnabled {
		relayInt = 1
	}
	localInt := 0
	if allowLocalAuth {
		localInt = 1
	}
	var exp any
	if licenseExpiresAt != nil {
		exp = *licenseExpiresAt
	}
	res, err := s.DB().ExecContext(ctx, `
		UPDATE registered_channels
		SET plan_tier = ?, max_members = ?, max_worker_devices = ?, relay_enabled = ?,
			allow_local_auth = ?, grace_days = ?, license_expires_at = ?, updated_at = ?
		WHERE id = ?`,
		string(planTier), maxMembers, maxWorkers, relayInt, localInt, graceDays, exp, now, channelID,
	)
	if err != nil {
		return store.RegisteredChannelRecord{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.RegisteredChannelRecord{}, store.ErrNotFound
	}
	return s.GetRegisteredChannel(ctx, channelID)
}

func (s *OfficialSQLiteStore) SearchPublicDirectory(ctx context.Context, q string, kind protocol.DirectoryKind, _ string, limit int) (store.PublicDirectoryResult, error) {
	if kind == "" {
		kind = protocol.DirectoryKindAll
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	out := store.PublicDirectoryResult{
		Channels: []protocol.PublicChannelDto{},
		Agents:   []protocol.PublicAgentCardDto{},
	}
	if kind != protocol.DirectoryKindAll && kind != protocol.DirectoryKindChannel {
		return out, nil
	}
	pattern := "%" + strings.ToLower(strings.TrimSpace(q)) + "%"
	rows, err := s.DB().QueryContext(ctx, `
		SELECT id, owner_user_id, host_mode, name, description, endpoint_url, is_public_listed,
			channel_secret_hash, instance_pubkey_hex, plan_tier, max_members, max_worker_devices,
			relay_enabled, allow_local_auth, grace_days, license_expires_at,
			reported_members, reported_workers, last_heartbeat_at, created_at, updated_at
		FROM registered_channels
		WHERE is_public_listed = 1
		  AND (? = '%%' OR LOWER(name) LIKE ? OR LOWER(description) LIKE ?)
		ORDER BY created_at DESC
		LIMIT ?`, pattern, pattern, pattern, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		rec, scanErr := scanRegisteredChannelRow(rows)
		if scanErr != nil {
			return out, scanErr
		}
		var ep *string
		if strings.TrimSpace(rec.EndpointURL) != "" {
			v := rec.EndpointURL
			ep = &v
		}
		out.Channels = append(out.Channels, protocol.PublicChannelDto{
			ID:          rec.ID,
			Name:        rec.Name,
			Description: rec.Description,
			HostMode:    rec.HostMode,
			EndpointURL: ep,
			MemberCount: rec.ReportedMembers,
		})
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRegisteredChannelRow(row rowScanner) (store.RegisteredChannelRecord, error) {
	var (
		rec              store.RegisteredChannelRecord
		hostMode         string
		planTier         string
		isPublic         int
		relayEnabled     int
		allowLocalAuth   int
		licenseExpiresAt sql.NullInt64
		lastHeartbeatAt  sql.NullInt64
	)
	err := row.Scan(
		&rec.ID, &rec.OwnerUserID, &hostMode, &rec.Name, &rec.Description, &rec.EndpointURL, &isPublic,
		&rec.ChannelSecretHash, &rec.InstancePubkeyHex, &planTier, &rec.MaxMembers, &rec.MaxWorkerDevices,
		&relayEnabled, &allowLocalAuth, &rec.GraceDays, &licenseExpiresAt,
		&rec.ReportedMembers, &rec.ReportedWorkers, &lastHeartbeatAt, &rec.CreatedAt, &rec.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.RegisteredChannelRecord{}, store.ErrNotFound
		}
		return store.RegisteredChannelRecord{}, err
	}
	rec.HostMode = protocol.HostMode(hostMode)
	rec.PlanTier = protocol.PlanTier(planTier)
	rec.IsPublicListed = isPublic != 0
	rec.RelayEnabled = relayEnabled != 0
	rec.AllowLocalAuth = allowLocalAuth != 0
	if licenseExpiresAt.Valid {
		v := licenseExpiresAt.Int64
		rec.LicenseExpiresAt = &v
	}
	if lastHeartbeatAt.Valid {
		v := lastHeartbeatAt.Int64
		rec.LastHeartbeatAt = &v
	}
	return rec, nil
}
