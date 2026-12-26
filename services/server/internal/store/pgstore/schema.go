package pgstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// PGStore implements store.Store on top of PostgreSQL via pgx/v5/pgxpool.
type PGStore struct {
	pool       *pgxpool.Pool
	sqlDB      *sql.DB
	dispatches *store.DispatchQueue
}

var _ store.Store = (*PGStore)(nil)

type pgQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Open connects a pgxpool.Pool to dsn and pings PostgreSQL.
func Open(ctx context.Context, dsn string) (*PGStore, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("pgstore: parse dsn: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("pgstore: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pgstore: ping: %w", err)
	}
	return NewFromPool(pool), nil
}

// NewFromPool wraps an existing pgxpool.Pool.
func NewFromPool(pool *pgxpool.Pool) *PGStore {
	stdDB := stdlib.OpenDBFromPool(pool)
	return &PGStore{
		pool:       pool,
		sqlDB:      stdDB,
		dispatches: store.NewDispatchQueue(stdlib.OpenDBFromPool(pool)),
	}
}

func (s *PGStore) Dispatches() *store.DispatchQueue { return s.dispatches }

func (s *PGStore) Pool() *pgxpool.Pool {
	return s.pool
}

// SocialSQLDB exposes a database/sql handle backed by the same pgxpool for shared social/invite/space SQL handlers.
func (s *PGStore) SocialSQLDB() *sql.DB {
	return s.sqlDB
}

func (s *PGStore) Close() error {
	if s.dispatches != nil {
		_ = s.dispatches.Close()
	}
	if s.sqlDB != nil {
		_ = s.sqlDB.Close()
	}
	if s.pool != nil {
		s.pool.Close()
	}
	return nil
}

func (s *PGStore) Mode() protocol.HostMode {
	return protocol.HostModeOfficialCloud
}

// pgMigration is one versioned schema step. Version 1 is the original schema; later schema changes
// append a higher version instead of editing an applied one.
type pgMigration struct {
	Version int
	Apply   func(ctx context.Context, tx pgx.Tx) error
}

var pgVersionedMigrations = []pgMigration{
	{Version: 1, Apply: migratePGV1},
	{Version: 2, Apply: migratePGV2},
	{Version: 3, Apply: migratePGV3},
	{Version: 4, Apply: migratePGV4},
	{Version: 5, Apply: migratePGV5},
}

func migratePGV5(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS conversation_deletions (
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		PRIMARY KEY (channel_id, user_id, conversation_id)
	)`)
	return err
}

// pgMigrateLockID identifies the transaction-scoped advisory lock that lets only one instance
// migrate at a time, so replicas starting together cannot both record the same version.
const pgMigrateLockID int64 = 0x64656e76

// Migrate records every applied version in schema_migrations and runs only the versions missing
// from it. A database created before versions were tracked has no schema_migrations table, so the
// idempotent version 1 runs once more for it.
func (s *PGStore) Migrate(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pgstore: begin migrate: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, pgMigrateLockID); err != nil {
		return fmt.Errorf("pgstore: acquire migrate lock: %w", err)
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("pgstore: ensure schema_migrations: %w", err)
	}
	applied := map[int]bool{}
	rows, err := tx.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("pgstore: read schema_migrations: %w", err)
	}
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			return err
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("pgstore: read schema_migrations rows: %w", err)
	}
	rows.Close()
	for _, migration := range pgVersionedMigrations {
		if applied[migration.Version] {
			continue
		}
		if err := migration.Apply(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, migration.Version); err != nil {
			return fmt.Errorf("pgstore: record migration %d: %w", migration.Version, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pgstore: commit migrate: %w", err)
	}
	return nil
}

// Older servers accepted acknowledgements past the end of a DM or an empty room.
// Left untouched, these cursors would silently consume future messages.
func migratePGV4(ctx context.Context, tx pgx.Tx) error {
	for _, stmt := range []string{
		`UPDATE conversation_members SET read_seq = c.last_seq FROM conversations AS c
		 WHERE conversation_members.conversation_id = c.id AND conversation_members.read_seq > c.last_seq`,
		`UPDATE dm_members SET read_seq = d.last_seq FROM dm_conversations AS d
		 WHERE dm_members.dm_id = d.id AND dm_members.read_seq > d.last_seq`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("repair invalid read cursors: %w", err)
		}
	}
	return nil
}

func migratePGV1(ctx context.Context, tx pgx.Tx) error {
	for _, stmt := range pgMigrations {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("pgstore: migrate stmt failed: %w\nSQL: %s", err, stmt)
		}
	}
	return nil
}

func migratePGV3(ctx context.Context, tx pgx.Tx) error {
	const stmt = `ALTER TABLE channels ADD COLUMN IF NOT EXISTS avatar_url TEXT NOT NULL DEFAULT ''`
	if _, err := tx.Exec(ctx, stmt); err != nil {
		return fmt.Errorf("pgstore: migrate v3 failed: %w\nSQL: %s", err, stmt)
	}
	return nil
}

func mapPGErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505": // unique_violation
			return fmt.Errorf("%w: %s", store.ErrDuplicate, pgErr.Message)
		case "23503": // foreign_key_violation
			return fmt.Errorf("%w: %s", store.ErrNotFound, pgErr.Message)
		case "23514", "23502": // check_violation, not_null_violation
			return fmt.Errorf("%w: %s", store.ErrConflict, pgErr.Message)
		}
	}
	return err
}

var pgMigrations = []string{
	// =========================================================================
	// Part A: 8 Official Control-Plane Tables + oidc_states + instance_keys
	// =========================================================================
	// 1. users
	`CREATE TABLE IF NOT EXISTS users (
		id TEXT PRIMARY KEY,
		handle TEXT NOT NULL UNIQUE,
		email TEXT NOT NULL UNIQUE,
		email_verified BOOLEAN NOT NULL DEFAULT FALSE,
		password_hash TEXT NOT NULL DEFAULT '',
		display_name TEXT NOT NULL,
		avatar_url TEXT NOT NULL DEFAULT '',
		status_text TEXT NOT NULL DEFAULT '',
		state TEXT NOT NULL DEFAULT 'active',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_handle_lower ON users (LOWER(handle))`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email_lower ON users (LOWER(email))`,

	// 2. user_sso_identities
	`CREATE TABLE IF NOT EXISTS user_sso_identities (
		provider TEXT NOT NULL,
		subject TEXT NOT NULL,
		user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		issuer TEXT NOT NULL,
		raw_claims_json TEXT NOT NULL DEFAULT '{}',
		linked_at BIGINT NOT NULL,
		PRIMARY KEY (provider, issuer, subject)
	)`,
	`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='user_sso_identities'::regclass AND contype='p' AND cardinality(conkey)=2) THEN ALTER TABLE user_sso_identities DROP CONSTRAINT user_sso_identities_pkey, ADD PRIMARY KEY(provider, issuer, subject); END IF; END $$`,
	`CREATE INDEX IF NOT EXISTS idx_sso_user_id ON user_sso_identities (user_id)`,

	// 3. auth_sessions
	`CREATE TABLE IF NOT EXISTS auth_sessions (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		token_family_id TEXT NOT NULL,
		refresh_token_hash TEXT NOT NULL UNIQUE,
		device_id TEXT NOT NULL,
		device_name TEXT NOT NULL,
		client_kind TEXT NOT NULL,
		expires_at BIGINT NOT NULL,
		revoked_at BIGINT,
		rotated BOOLEAN NOT NULL DEFAULT FALSE,
		replaced_by_session_id TEXT,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_sessions_family ON auth_sessions (token_family_id)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_sessions_user ON auth_sessions (user_id)`,

	// 4. friendships
	`CREATE TABLE IF NOT EXISTS friendships (
		id TEXT NOT NULL UNIQUE,
		user_a_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		user_b_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		requester_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		blocked_by_user_id TEXT,
		state TEXT NOT NULL,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (user_a_id, user_b_id),
		CHECK (user_a_id < user_b_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_friendships_b ON friendships (user_b_id)`,
	`CREATE INDEX IF NOT EXISTS idx_friendships_id ON friendships (id)`,

	// 5. dm_conversations
	`CREATE TABLE IF NOT EXISTS dm_conversations (
		id TEXT PRIMARY KEY,
		kind TEXT NOT NULL DEFAULT 'direct',
		pair_key TEXT UNIQUE,
		last_seq BIGINT NOT NULL DEFAULT 0,
		updated_at BIGINT NOT NULL,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_dm_conv_updated ON dm_conversations (updated_at DESC)`,

	// 6. dm_members
	`CREATE TABLE IF NOT EXISTS dm_members (
		dm_id TEXT NOT NULL REFERENCES dm_conversations(id) ON DELETE CASCADE,
		user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		read_seq BIGINT NOT NULL DEFAULT 0,
		pinned BOOLEAN NOT NULL DEFAULT FALSE,
		muted BOOLEAN NOT NULL DEFAULT FALSE,
		joined_at BIGINT NOT NULL,
		PRIMARY KEY (dm_id, user_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_dm_members_user ON dm_members (user_id)`,

	// 7. dm_messages (16 KiB body_json check)
	`CREATE TABLE IF NOT EXISTS dm_messages (
		dm_id TEXT NOT NULL REFERENCES dm_conversations(id) ON DELETE CASCADE,
		seq BIGINT NOT NULL,
		id TEXT NOT NULL UNIQUE,
		sender_id TEXT NOT NULL REFERENCES users(id),
		client_msg_id TEXT NOT NULL,
		kind TEXT NOT NULL,
		body_json TEXT NOT NULL CHECK (octet_length(body_json) <= 16384),
		created_at BIGINT NOT NULL,
		edited_at BIGINT,
		recalled_at BIGINT,
		PRIMARY KEY (dm_id, seq),
		UNIQUE (dm_id, sender_id, client_msg_id)
	)`,

	// 8. registered_channels
	`CREATE TABLE IF NOT EXISTS registered_channels (
		id TEXT PRIMARY KEY,
		owner_user_id TEXT NOT NULL REFERENCES users(id),
		host_mode TEXT NOT NULL,
		name TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		avatar_url TEXT NOT NULL DEFAULT '',
		endpoint_url TEXT NOT NULL DEFAULT '',
		is_public_listed BOOLEAN NOT NULL DEFAULT FALSE,
		instance_pubkey_hex TEXT NOT NULL DEFAULT '',
		channel_secret_hash TEXT NOT NULL,
		plan_tier TEXT NOT NULL DEFAULT 'free',
		max_members INT NOT NULL DEFAULT 10,
		max_worker_devices INT NOT NULL DEFAULT 3,
		relay_enabled BOOLEAN NOT NULL DEFAULT FALSE,
		allow_local_auth BOOLEAN NOT NULL DEFAULT FALSE,
		grace_days INT NOT NULL DEFAULT 7,
		last_heartbeat_at BIGINT,
		reported_members INT NOT NULL DEFAULT 0,
		reported_workers INT NOT NULL DEFAULT 0,
		license_expires_at BIGINT,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_reg_channels_owner ON registered_channels (owner_user_id)`,
	`CREATE INDEX IF NOT EXISTS idx_reg_channels_public ON registered_channels (is_public_listed) WHERE is_public_listed = TRUE`,

	// oidc_states & instance_keys
	`CREATE TABLE IF NOT EXISTS oidc_states (
		state TEXT PRIMARY KEY,
		provider TEXT NOT NULL,
		code_challenge TEXT NOT NULL,
		code_challenge_method TEXT NOT NULL,
		redirect_uri TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		expires_at BIGINT NOT NULL,
		consumed_at BIGINT
	)`,
	`CREATE TABLE IF NOT EXISTS instance_keys (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,

	// =========================================================================
	// Part B: 20 Multi-Tenant Channel Business Tables (no UNIQUE(singleton_lock))
	// =========================================================================
	// 1. channels
	`CREATE TABLE IF NOT EXISTS channels (
		id TEXT PRIMARY KEY,
		singleton_lock INTEGER NOT NULL DEFAULT 1,
		name TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		avatar_url TEXT NOT NULL DEFAULT '',
		default_chat_style TEXT NOT NULL DEFAULT 'bubble',
		owner_user_id TEXT NOT NULL,
		quota_token_jwt TEXT NOT NULL DEFAULT '',
		offline_license_blob TEXT NOT NULL DEFAULT '',
		last_official_sync_at BIGINT NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,

	// 2. channel_members
	`CREATE TABLE IF NOT EXISTS channel_members (
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		handle TEXT NOT NULL,
		display_name TEXT NOT NULL,
		avatar_url TEXT NOT NULL DEFAULT '',
		base_role TEXT NOT NULL DEFAULT 'member',
		joined_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (channel_id, user_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_channel_members_user ON channel_members (user_id, channel_id)`,

	// 3. role_tags
	`CREATE TABLE IF NOT EXISTS role_tags (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		name TEXT NOT NULL,
		color_hex TEXT NOT NULL DEFAULT '#6366f1',
		permissions_json TEXT NOT NULL,
		sort_order INTEGER NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_role_tags_channel ON role_tags (channel_id, sort_order)`,

	// 4. member_role_tags
	`CREATE TABLE IF NOT EXISTS member_role_tags (
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		role_id TEXT NOT NULL REFERENCES role_tags(id) ON DELETE CASCADE,
		PRIMARY KEY (channel_id, user_id, role_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_member_role_tags_role ON member_role_tags (role_id)`,

	// 5. worker_devices
	`CREATE TABLE IF NOT EXISTS worker_devices (
		id TEXT NOT NULL,
		channel_id TEXT NOT NULL,
		owner_user_id TEXT NOT NULL,
		display_name TEXT NOT NULL,
		os_platform TEXT NOT NULL,
		role_labels_json TEXT NOT NULL DEFAULT '[]',
		capabilities_json TEXT NOT NULL DEFAULT '{}',
		buddy_agent_id TEXT,
		last_seen_at BIGINT,
		is_online INTEGER NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL,
		PRIMARY KEY (channel_id, id)
	)`,
	`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='worker_devices'::regclass AND contype='p' AND cardinality(conkey)=1) THEN ALTER TABLE worker_devices DROP CONSTRAINT worker_devices_pkey, ADD PRIMARY KEY(channel_id, id); END IF; END $$`,
	`CREATE INDEX IF NOT EXISTS idx_worker_devices_channel ON worker_devices (channel_id, owner_user_id)`,

	// 6. agent_profiles
	`CREATE TABLE IF NOT EXISTS agent_profiles (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		owner_user_id TEXT NOT NULL,
		worker_device_id TEXT NOT NULL,
		core_agent_slug TEXT NOT NULL,
		handle TEXT NOT NULL,
		display_name TEXT NOT NULL,
		avatar_pet_key TEXT NOT NULL DEFAULT 'default',
		bio_card_json TEXT NOT NULL DEFAULT '{}',
		default_reply_mode TEXT NOT NULL DEFAULT 'mention_only',
		approval_target TEXT NOT NULL DEFAULT 'owner',
		state TEXT NOT NULL DEFAULT 'active',
		trusted_peer_ids_json TEXT NOT NULL DEFAULT '[]',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL,
		UNIQUE (channel_id, handle)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_agent_profiles_channel ON agent_profiles (channel_id, state)`,

	// 7. permission_grants
	`CREATE TABLE IF NOT EXISTS permission_grants (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		subject_kind TEXT NOT NULL,
		subject_id TEXT NOT NULL,
		resource_kind TEXT NOT NULL,
		resource_id TEXT NOT NULL,
		actions_json TEXT NOT NULL,
		constraints_json TEXT NOT NULL DEFAULT '{}',
		source_prompt TEXT,
		created_by TEXT NOT NULL,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_perm_grants_lookup ON permission_grants (channel_id, subject_kind, subject_id, resource_kind, resource_id)`,

	// 8. conversations
	`CREATE TABLE IF NOT EXISTS conversations (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		kind TEXT NOT NULL,
		title TEXT NOT NULL,
		avatar_url TEXT NOT NULL DEFAULT '',
		visibility TEXT NOT NULL DEFAULT 'members',
		autonomous_agent_ids_json TEXT NOT NULL DEFAULT '[]',
		last_seq BIGINT NOT NULL DEFAULT 0,
		last_message_at BIGINT NOT NULL DEFAULT 0,
		last_preview_text TEXT NOT NULL DEFAULT '',
		created_by TEXT NOT NULL,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`ALTER TABLE conversations ADD COLUMN IF NOT EXISTS space_id TEXT NOT NULL DEFAULT '',
		ADD COLUMN IF NOT EXISTS companion_policy TEXT NOT NULL DEFAULT 'all',
		ADD COLUMN IF NOT EXISTS allowed_companion_ids_json TEXT NOT NULL DEFAULT '[]'`,
	`CREATE INDEX IF NOT EXISTS idx_conversations_channel ON conversations (channel_id, last_message_at DESC)`,

	// 9. conversation_members
	`CREATE TABLE IF NOT EXISTS conversation_members (
		conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
		member_kind TEXT NOT NULL,
		member_id TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT 'member',
		read_seq BIGINT NOT NULL DEFAULT 0,
		mention_unread INTEGER NOT NULL DEFAULT 0,
		pinned INTEGER NOT NULL DEFAULT 0,
		muted INTEGER NOT NULL DEFAULT 0,
		notification_pref TEXT NOT NULL DEFAULT 'all',
		joined_at BIGINT NOT NULL,
		PRIMARY KEY (conversation_id, member_kind, member_id)
	)`,
	`ALTER TABLE conversation_members ADD COLUMN IF NOT EXISTS notification_pref TEXT NOT NULL DEFAULT 'all'`,
	`UPDATE conversation_members SET notification_pref = 'muted' WHERE muted != 0 AND notification_pref = 'all'`,
	`CREATE INDEX IF NOT EXISTS idx_conv_members_member ON conversation_members (member_kind, member_id)`,

	// 10. messages + partial GIN tsvector index
	`CREATE TABLE IF NOT EXISTS messages (
		conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
		seq BIGINT NOT NULL,
		id TEXT NOT NULL UNIQUE,
		channel_id TEXT NOT NULL,
		sender_kind TEXT NOT NULL,
		sender_id TEXT NOT NULL,
		client_msg_id TEXT NOT NULL,
		thread_root_id TEXT,
		reply_to_id TEXT,
		kind TEXT NOT NULL,
		body_text TEXT NOT NULL DEFAULT '',
		payload_json TEXT NOT NULL DEFAULT '{}',
		created_at BIGINT NOT NULL,
		edited_at BIGINT,
		recalled_at BIGINT,
		PRIMARY KEY (conversation_id, seq),
		UNIQUE (conversation_id, sender_id, client_msg_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_messages_thread ON messages (conversation_id, thread_root_id, seq)`,
	`CREATE INDEX IF NOT EXISTS idx_messages_channel_id ON messages (channel_id, id)`,
	`CREATE INDEX IF NOT EXISTS idx_messages_reply_to ON messages (channel_id, reply_to_id)`,
	store.DispatchSchema,
	store.DispatchDueIndex,
	`CREATE INDEX IF NOT EXISTS idx_messages_tsv_gin ON messages USING GIN (to_tsvector('simple', body_text)) WHERE recalled_at IS NULL`,

	// 11. work_milestones
	`CREATE TABLE IF NOT EXISTS work_milestones (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		title TEXT NOT NULL,
		target_date BIGINT NOT NULL,
		state TEXT NOT NULL DEFAULT 'open',
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_milestones_channel ON work_milestones (channel_id, target_date)`,

	// 12. work_items + GIN tsvector index
	`CREATE TABLE IF NOT EXISTS work_items (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		number INTEGER NOT NULL,
		title TEXT NOT NULL,
		description_md TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'todo',
		priority TEXT NOT NULL DEFAULT 'medium',
		assignee_kind TEXT,
		assignee_id TEXT,
		reviewer_user_id TEXT,
		milestone_id TEXT REFERENCES work_milestones(id) ON DELETE SET NULL,
		start_at BIGINT,
		due_at BIGINT,
		progress_pct INTEGER NOT NULL DEFAULT 0,
		board_order INTEGER NOT NULL DEFAULT 0,
		source_conversation_id TEXT,
		source_message_id TEXT,
		source_message_ids_json TEXT NOT NULL DEFAULT '[]',
		labels_json TEXT NOT NULL DEFAULT '[]',
		created_by TEXT NOT NULL,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL,
		UNIQUE (channel_id, number)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_channel_status ON work_items (channel_id, status, board_order)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_assignee ON work_items (channel_id, assignee_kind, assignee_id)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_dates ON work_items (channel_id, start_at, due_at)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_tsv_gin ON work_items USING GIN (to_tsvector('simple', title || ' ' || description_md))`,

	// 13. work_item_dependencies
	`CREATE TABLE IF NOT EXISTS work_item_dependencies (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		predecessor_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
		successor_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
		relation_type TEXT NOT NULL DEFAULT 'finish_to_start',
		created_at BIGINT NOT NULL,
		UNIQUE (predecessor_id, successor_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_deps_channel ON work_item_dependencies (channel_id)`,
	`CREATE INDEX IF NOT EXISTS idx_work_deps_succ ON work_item_dependencies (successor_id)`,

	// 14. scm_connections
	`CREATE TABLE IF NOT EXISTS scm_connections (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		provider TEXT NOT NULL,
		base_url TEXT NOT NULL,
		repo_full_name TEXT NOT NULL,
		access_token_enc TEXT NOT NULL,
		webhook_secret TEXT NOT NULL,
		sync_issues INTEGER NOT NULL DEFAULT 1,
		sync_prs INTEGER NOT NULL DEFAULT 1,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_scm_conn_channel ON scm_connections (channel_id)`,

	// 15. scm_work_links
	`CREATE TABLE IF NOT EXISTS scm_work_links (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		work_item_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
		scm_connection_id TEXT NOT NULL REFERENCES scm_connections(id) ON DELETE CASCADE,
		provider TEXT NOT NULL,
		link_kind TEXT NOT NULL,
		external_number BIGINT NOT NULL,
		external_url TEXT NOT NULL,
		external_state TEXT NOT NULL,
		ci_status TEXT,
		head_branch TEXT NOT NULL DEFAULT '',
		updated_at BIGINT NOT NULL,
		UNIQUE (scm_connection_id, link_kind, external_number)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_scm_links_work ON scm_work_links (work_item_id)`,

	// 16. task_executions
	`CREATE TABLE IF NOT EXISTS task_executions (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		work_item_id TEXT REFERENCES work_items(id) ON DELETE SET NULL,
		conversation_id TEXT NOT NULL,
		trigger_message_id TEXT,
		parent_execution_id TEXT,
		agent_id TEXT NOT NULL,
		worker_device_id TEXT NOT NULL,
		requester_user_id TEXT NOT NULL,
		approval_target TEXT NOT NULL DEFAULT 'owner',
		lease_id TEXT NOT NULL DEFAULT '',
		lease_token TEXT NOT NULL DEFAULT '',
		phase TEXT NOT NULL DEFAULT 'planning',
		status TEXT NOT NULL,
		core_session_id TEXT,
		core_run_id TEXT,
		progress_pct INTEGER NOT NULL DEFAULT 0,
		prompt TEXT NOT NULL DEFAULT '',
		workspace_hint TEXT,
		result_summary_md TEXT,
		error_code TEXT,
		error_message TEXT,
		lease_expires_at BIGINT NOT NULL DEFAULT 0,
		delivered_to_worker_at BIGINT,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_task_exec_worker ON task_executions (worker_device_id, status)`,
	`CREATE INDEX IF NOT EXISTS idx_task_exec_lease ON task_executions (status, lease_expires_at)`,
	`CREATE INDEX IF NOT EXISTS idx_task_exec_channel ON task_executions (channel_id, updated_at)`,

	// 17. approval_requests
	`CREATE TABLE IF NOT EXISTS approval_requests (
		id TEXT PRIMARY KEY,
		execution_id TEXT NOT NULL REFERENCES task_executions(id) ON DELETE CASCADE,
		channel_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		work_item_id TEXT,
		card_message_id TEXT NOT NULL,
		core_permission_req_id TEXT NOT NULL,
		core_approval_id TEXT,
		tool_name TEXT NOT NULL,
		params_summary_json TEXT NOT NULL,
		risk_level TEXT NOT NULL,
		eligible_approvers_json TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending',
		decision TEXT,
		decision_scope TEXT,
		decision_reason TEXT,
		decided_by_user_id TEXT,
		decision_idempotency_key TEXT,
		decided_at BIGINT,
		delivered_to_worker_at BIGINT,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_approvals_exec ON approval_requests (execution_id, created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_approvals_undelivered ON approval_requests (channel_id, decision, delivered_to_worker_at)`,
	`CREATE INDEX IF NOT EXISTS idx_approvals_channel_status ON approval_requests (channel_id, status, created_at DESC)`,

	// 18. attachments
	`CREATE TABLE IF NOT EXISTS attachments (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		uploader_id TEXT NOT NULL,
		file_name TEXT NOT NULL,
		mime_type TEXT NOT NULL,
		size_bytes BIGINT NOT NULL,
		sha256_hex TEXT NOT NULL,
		storage_backend TEXT NOT NULL DEFAULT 'local',
		storage_key TEXT NOT NULL,
		external_url TEXT NOT NULL DEFAULT '',
		scope_kind TEXT NOT NULL,
		scope_id TEXT NOT NULL,
		created_at BIGINT NOT NULL
	)`,
	`ALTER TABLE attachments ADD COLUMN IF NOT EXISTS storage_backend TEXT NOT NULL DEFAULT 'local'`,
	`ALTER TABLE attachments ADD COLUMN IF NOT EXISTS external_url TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS idx_attachments_sha ON attachments (channel_id, sha256_hex)`,
	`CREATE INDEX IF NOT EXISTS idx_attachments_scope ON attachments (channel_id, scope_kind, scope_id)`,

	// 18b. media_avatars
	`CREATE TABLE IF NOT EXISTS media_avatars (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		storage_backend TEXT NOT NULL DEFAULT 'local',
		storage_key TEXT NOT NULL,
		external_url TEXT NOT NULL DEFAULT '',
		content_type TEXT NOT NULL,
		size_bytes BIGINT NOT NULL,
		width INTEGER NOT NULL DEFAULT 0,
		height INTEGER NOT NULL DEFAULT 0,
		sha256_hex TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_media_avatars_user ON media_avatars (user_id, created_at DESC)`,

	// 18c. inbox_read_items
	`CREATE TABLE IF NOT EXISTS inbox_read_items (
		user_id TEXT NOT NULL,
		channel_id TEXT NOT NULL,
		item_id TEXT NOT NULL,
		read_at BIGINT NOT NULL,
		PRIMARY KEY (user_id, channel_id, item_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_inbox_read_user ON inbox_read_items (channel_id, user_id, read_at DESC)`,

	// 19. connector_bindings
	`CREATE TABLE IF NOT EXISTS connector_bindings (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		platform TEXT NOT NULL,
		conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
		external_channel_id TEXT NOT NULL,
		credentials_enc TEXT NOT NULL,
		sync_mode TEXT NOT NULL DEFAULT 'bidirectional',
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_connectors_channel ON connector_bindings (channel_id, platform)`,

	// 20. connector_message_links
	`CREATE TABLE IF NOT EXISTS connector_message_links (
		connector_id TEXT NOT NULL REFERENCES connector_bindings(id) ON DELETE CASCADE,
		external_msg_id TEXT NOT NULL,
		denv_message_id TEXT NOT NULL,
		work_item_id TEXT,
		created_at BIGINT NOT NULL,
		PRIMARY KEY (connector_id, external_msg_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_conn_msg_denv ON connector_message_links (denv_message_id)`,

	// Supporting tables
	`CREATE TABLE IF NOT EXISTS channel_invites (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		code TEXT NOT NULL UNIQUE,
		base_role TEXT NOT NULL,
		max_uses INTEGER,
		uses_count INTEGER NOT NULL DEFAULT 0,
		expires_at BIGINT,
		visible_conversation_ids_json TEXT NOT NULL DEFAULT '[]',
		visible_work_item_ids_json TEXT NOT NULL DEFAULT '[]',
		created_by TEXT NOT NULL,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_channel_invites_channel ON channel_invites (channel_id, created_at)`,

	`CREATE TABLE IF NOT EXISTS message_reactions (
		message_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		emoji TEXT NOT NULL,
		created_at BIGINT NOT NULL,
		PRIMARY KEY (message_id, user_id, emoji)
	)`,

	`CREATE TABLE IF NOT EXISTS attachment_uploads (
		upload_id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		uploader_id TEXT NOT NULL,
		file_name TEXT NOT NULL,
		mime_type TEXT NOT NULL,
		total_size BIGINT NOT NULL,
		sha256_hex TEXT,
		received_bytes BIGINT NOT NULL DEFAULT 0,
		temp_path TEXT NOT NULL,
		created_at BIGINT NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS webpush_subscriptions (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		device_id TEXT,
		endpoint TEXT NOT NULL,
		p256dh TEXT NOT NULL,
		auth TEXT NOT NULL,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`ALTER TABLE webpush_subscriptions DROP CONSTRAINT IF EXISTS webpush_subscriptions_endpoint_key`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_webpush_channel_endpoint ON webpush_subscriptions (channel_id, endpoint)`,
	`CREATE INDEX IF NOT EXISTS idx_webpush_channel_user ON webpush_subscriptions (channel_id, user_id)`,

	`CREATE TABLE IF NOT EXISTS channel_email_settings (
		channel_id TEXT PRIMARY KEY,
		smtp_host TEXT NOT NULL,
		smtp_port INTEGER NOT NULL,
		smtp_user TEXT NOT NULL,
		smtp_password_enc TEXT NOT NULL DEFAULT '',
		from_address TEXT NOT NULL,
		use_tls INTEGER NOT NULL DEFAULT 1,
		inbound_mode TEXT NOT NULL DEFAULT 'disabled',
		imap_host TEXT,
		imap_port INTEGER,
		imap_user TEXT,
		imap_password_enc TEXT,
		inbound_webhook_secret TEXT,
		updated_at BIGINT NOT NULL
	)`,
	`ALTER TABLE agent_profiles DROP CONSTRAINT IF EXISTS agent_profiles_worker_device_id_fkey`,
	`ALTER TABLE task_executions DROP CONSTRAINT IF EXISTS task_executions_worker_device_id_fkey`,
	`ALTER TABLE task_executions DROP CONSTRAINT IF EXISTS task_executions_agent_id_fkey`,

	// Official Ops Control Plane Tables
	`CREATE TABLE IF NOT EXISTS ops_admins (
		user_id TEXT PRIMARY KEY,
		role TEXT NOT NULL DEFAULT 'ops_admin',
		created_by TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS ops_tenant_reviews (
		channel_id TEXT PRIMARY KEY,
		review_status TEXT NOT NULL DEFAULT 'pending_review',
		review_reason TEXT NOT NULL DEFAULT '',
		reviewed_by TEXT NOT NULL DEFAULT '',
		reviewed_at BIGINT,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS ops_issued_licenses (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		channel_name TEXT NOT NULL DEFAULT '',
		instance_pubkey_hex TEXT NOT NULL,
		plan_tier TEXT NOT NULL,
		max_members INT NOT NULL,
		max_worker_devices INT NOT NULL,
		relay_enabled BOOLEAN NOT NULL DEFAULT FALSE,
		allow_local_auth BOOLEAN NOT NULL DEFAULT FALSE,
		grace_days INT NOT NULL DEFAULT 7,
		issued_at BIGINT NOT NULL,
		expires_at BIGINT,
		status TEXT NOT NULL DEFAULT 'active',
		revoked_at BIGINT,
		revoked_by TEXT NOT NULL DEFAULT '',
		revoke_reason TEXT NOT NULL DEFAULT '',
		key_id TEXT NOT NULL DEFAULT '',
		issued_by TEXT NOT NULL DEFAULT '',
		policy_json TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_ops_licenses_channel ON ops_issued_licenses (channel_id, issued_at DESC)`,
	`CREATE TABLE IF NOT EXISTS ops_directory_reviews (
		channel_id TEXT PRIMARY KEY,
		directory_status TEXT NOT NULL DEFAULT 'pending',
		reviewed_by TEXT NOT NULL DEFAULT '',
		review_reason TEXT NOT NULL DEFAULT '',
		reviewed_at BIGINT,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS ops_audit_logs (
		id TEXT PRIMARY KEY,
		timestamp BIGINT NOT NULL,
		actor TEXT NOT NULL,
		actor_user_id TEXT NOT NULL DEFAULT '',
		category TEXT NOT NULL,
		severity TEXT NOT NULL,
		action TEXT NOT NULL,
		target TEXT NOT NULL,
		summary TEXT NOT NULL,
		request_id TEXT NOT NULL DEFAULT '',
		metadata_json TEXT NOT NULL DEFAULT '{}'
	)`,
	`CREATE INDEX IF NOT EXISTS idx_ops_audit_logs_ts ON ops_audit_logs (timestamp DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_ops_audit_logs_action ON ops_audit_logs (action, timestamp DESC)`,
	`ALTER TABLE users ADD COLUMN IF NOT EXISTS status_text TEXT NOT NULL DEFAULT ''`,

	// Phase 2 Pillar 7: Revocable User Sessions & Hash-Chained Selfhost Audit Logs
	`CREATE TABLE IF NOT EXISTS user_sessions (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		device_id TEXT NOT NULL,
		device_name TEXT NOT NULL DEFAULT '',
		client_kind TEXT NOT NULL DEFAULT 'pwa_wasm',
		token_family_id TEXT NOT NULL DEFAULT '',
		refresh_token_hash TEXT NOT NULL DEFAULT '',
		session_version INTEGER NOT NULL DEFAULT 1,
		ip_addr TEXT NOT NULL DEFAULT '',
		user_agent TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		last_seen_at BIGINT NOT NULL,
		expires_at BIGINT NOT NULL,
		revoked_at BIGINT NOT NULL DEFAULT 0,
		replaced_by_session_id TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_user_sessions_user ON user_sessions (user_id, revoked_at, last_seen_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_user_sessions_family ON user_sessions (token_family_id)`,
	`CREATE INDEX IF NOT EXISTS idx_user_sessions_device ON user_sessions (user_id, device_id)`,

	`CREATE TABLE IF NOT EXISTS selfhost_audit_logs (
		id TEXT PRIMARY KEY,
		seq BIGINT NOT NULL,
		service_instance_id TEXT NOT NULL,
		channel_id TEXT NOT NULL DEFAULT '',
		actor_user_id TEXT NOT NULL DEFAULT '',
		actor_handle TEXT NOT NULL DEFAULT '',
		actor_ip TEXT NOT NULL DEFAULT '',
		action TEXT NOT NULL,
		resource_type TEXT NOT NULL DEFAULT '',
		resource_id TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'ok',
		request_id TEXT NOT NULL DEFAULT '',
		metadata_json TEXT NOT NULL DEFAULT '{}',
		prev_hash TEXT NOT NULL,
		entry_hash TEXT NOT NULL,
		created_at BIGINT NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_selfhost_audit_logs_seq ON selfhost_audit_logs (service_instance_id, seq)`,
	`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_created ON selfhost_audit_logs (created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_action ON selfhost_audit_logs (action, created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_actor ON selfhost_audit_logs (actor_user_id, created_at DESC)`,
}

func migratePGV2(ctx context.Context, tx pgx.Tx) error {
	for i, stmt := range pgSchemaV2Statements {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("pgstore: migrate v2 statement %d failed: %w", i, err)
		}
	}
	return nil
}

var pgSchemaV2Statements = []string{
	// Org Member Directory preferences (starred / friend group / note)
	`CREATE TABLE IF NOT EXISTS directory_member_prefs (
		owner_user_id TEXT NOT NULL,
		target_user_id TEXT NOT NULL,
		starred INTEGER NOT NULL DEFAULT 0,
		friend_group TEXT NOT NULL DEFAULT '',
		note TEXT NOT NULL DEFAULT '',
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (owner_user_id, target_user_id)
	)`,

	// Multi-Space table (linked to channel_id; default space uses id = channel_id)
	`CREATE TABLE IF NOT EXISTS spaces (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		name TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		icon TEXT NOT NULL DEFAULT '',
		owner_user_id TEXT NOT NULL DEFAULT '',
		archived INTEGER NOT NULL DEFAULT 0,
		archived_at BIGINT,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_spaces_channel ON spaces (channel_id, created_at)`,

	// Social Invites (Link tokens + 6-digit codes + approval toggle)
	`CREATE TABLE IF NOT EXISTS invites (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		space_id TEXT NOT NULL DEFAULT '',
		token TEXT NOT NULL UNIQUE,
		code TEXT NOT NULL UNIQUE,
		default_role TEXT NOT NULL DEFAULT 'member',
		max_uses INTEGER,
		uses_count INTEGER NOT NULL DEFAULT 0,
		expires_at BIGINT,
		require_approval INTEGER NOT NULL DEFAULT 0,
		revoked_at BIGINT,
		label TEXT NOT NULL DEFAULT '',
		created_by TEXT NOT NULL,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_invites_channel ON invites (channel_id, created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_invites_space ON invites (space_id)`,

	// Invite redemption logs
	`CREATE TABLE IF NOT EXISTS invite_redemptions (
		id TEXT PRIMARY KEY,
		invite_id TEXT NOT NULL REFERENCES invites(id) ON DELETE CASCADE,
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		user_handle TEXT NOT NULL DEFAULT '',
		user_display_name TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'joined',
		admission_id TEXT,
		redeemed_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_invite_redemptions_invite ON invite_redemptions (invite_id, redeemed_at DESC)`,

	// Inbound member admission approval queue
	`CREATE TABLE IF NOT EXISTS member_admissions (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		space_id TEXT NOT NULL DEFAULT '',
		user_id TEXT NOT NULL,
		handle TEXT NOT NULL,
		email TEXT NOT NULL,
		display_name TEXT NOT NULL,
		invite_id TEXT,
		invite_code TEXT,
		requested_role TEXT NOT NULL DEFAULT 'member',
		note TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'pending',
		decided_by TEXT,
		decision_reason TEXT,
		decided_at BIGINT,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_member_admissions_channel ON member_admissions (channel_id, status, created_at DESC)`,

	// Conversation social metadata columns (parity with SQLite)
	`ALTER TABLE conversations ADD COLUMN IF NOT EXISTS space_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE conversations ADD COLUMN IF NOT EXISTS topic TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE conversations ADD COLUMN IF NOT EXISTS description TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE conversations ADD COLUMN IF NOT EXISTS allowed_companion_ids_json TEXT NOT NULL DEFAULT '[]'`,
	`ALTER TABLE conversations ADD COLUMN IF NOT EXISTS companion_policy TEXT NOT NULL DEFAULT 'all'`,
	`ALTER TABLE conversations ADD COLUMN IF NOT EXISTS archived INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE channels ADD COLUMN IF NOT EXISTS avatar_url TEXT NOT NULL DEFAULT ''`,
}
