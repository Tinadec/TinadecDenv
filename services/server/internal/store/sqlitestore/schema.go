package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// SQLiteStore implements store.Store on top of pure-Go modernc.org/sqlite (CGO_ENABLED=0).
type SQLiteStore struct {
	db *sql.DB
}

var _ store.Store = (*SQLiteStore)(nil)

type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Open opens a SQLite database at pathOrDSN with WAL, synchronous=NORMAL, foreign_keys=ON,
// and busy_timeout=5000 configured on every pooled connection via DSN _pragma parameters.
func Open(pathOrDSN string) (*SQLiteStore, error) {
	dsn := buildSQLiteDSN(pathOrDSN)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: open: %w", err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlitestore: ping: %w", err)
	}
	return &SQLiteStore{db: db}, nil
}

func buildSQLiteDSN(pathOrDSN string) string {
	pragmas := []string{
		"journal_mode(WAL)",
		"synchronous(NORMAL)",
		"foreign_keys(1)",
		"busy_timeout(5000)",
	}
	if strings.HasPrefix(pathOrDSN, "file:") {
		if strings.Contains(pathOrDSN, "_pragma=") {
			return pathOrDSN
		}
		sep := "?"
		if strings.Contains(pathOrDSN, "?") {
			sep = "&"
		}
		var b strings.Builder
		b.WriteString(pathOrDSN)
		for i, p := range pragmas {
			if i == 0 {
				b.WriteString(sep)
			} else {
				b.WriteByte('&')
			}
			b.WriteString("_pragma=")
			b.WriteString(url.QueryEscape(p))
		}
		return b.String()
	}

	q := url.Values{}
	for _, p := range pragmas {
		q.Add("_pragma", p)
	}
	return pathOrDSN + "?" + q.Encode()
}

func (s *SQLiteStore) DB() *sql.DB {
	return s.db
}

func (s *SQLiteStore) Dispatches() *store.DispatchQueue {
	return store.NewDispatchQueue(s.db)
}

func (s *SQLiteStore) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *SQLiteStore) Mode() protocol.HostMode {
	return protocol.HostModeSelfhost
}

// sqliteMigration is one versioned schema step. Version 1 is the original schema; later schema
// changes append a higher version instead of editing an applied one.
type sqliteMigration struct {
	Version int
	Apply   func(ctx context.Context, tx *sql.Conn) error
}

var sqliteVersionedMigrations = []sqliteMigration{
	{Version: 1, Apply: migrateSQLiteV1},
	{Version: 2, Apply: migrateSQLiteV2},
	{Version: 3, Apply: migrateSQLiteV3},
}

func migrateSQLiteV3(ctx context.Context, tx *sql.Conn) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS conversation_deletions (
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		PRIMARY KEY (channel_id, user_id, conversation_id)
	) WITHOUT ROWID`)
	return err
}

// Migrate records every applied version in schema_migrations and runs only the versions missing
// from it. A database created before versions were tracked has no schema_migrations table, so the
// idempotent version 1 runs once more for it.
func (s *SQLiteStore) Migrate(ctx context.Context) error {
	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')))`); err != nil {
			return fmt.Errorf("sqlitestore: ensure schema_migrations: %w", err)
		}
		applied := map[int]bool{}
		rows, err := tx.QueryContext(ctx, `SELECT version FROM schema_migrations`)
		if err != nil {
			return fmt.Errorf("sqlitestore: read schema_migrations: %w", err)
		}
		for rows.Next() {
			var version int
			if err := rows.Scan(&version); err != nil {
				_ = rows.Close()
				return err
			}
			applied[version] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("sqlitestore: read schema_migrations rows: %w", err)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, migration := range sqliteVersionedMigrations {
			if applied[migration.Version] {
				continue
			}
			if err := migration.Apply(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version) VALUES (?)`, migration.Version); err != nil {
				return fmt.Errorf("sqlitestore: record migration %d: %w", migration.Version, err)
			}
		}
		return nil
	})
}

// Older servers accepted acknowledgements past the end of a DM or an empty room.
// Left untouched, these cursors would silently consume future messages.
func migrateSQLiteV2(ctx context.Context, tx *sql.Conn) error {
	for _, stmt := range []string{
		`UPDATE conversation_members SET read_seq = c.last_seq FROM conversations AS c
		 WHERE conversation_members.conversation_id = c.id AND conversation_members.read_seq > c.last_seq`,
		`UPDATE dm_members SET read_seq = d.last_seq FROM dm_conversations AS d
		 WHERE dm_members.dm_id = d.id AND dm_members.read_seq > d.last_seq`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("repair invalid read cursors: %w", err)
		}
	}
	return nil
}

func migrateSQLiteV1(ctx context.Context, tx *sql.Conn) error {
	var rebuild []string
	for table, oldKey := range map[string]string{"worker_devices": "id TEXT PRIMARY KEY", "webpush_subscriptions": "endpoint TEXT NOT NULL UNIQUE", "local_user_sso_identities": "PRIMARY KEY (provider, subject)"} {
		var old bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=? AND instr(sql, ?) > 0)`, table, oldKey).Scan(&old); err != nil {
			return err
		}
		if old {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE `+table+` RENAME TO `+table+`_old`); err != nil {
				return err
			}
			rebuild = append(rebuild, table)
		}
	}
	for _, stmt := range sqliteMigrations {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("sqlitestore: migrate stmt failed: %w\nSQL: %s", err, stmt)
		}
	}
	if err := ensureSQLiteConversationColumns(ctx, tx); err != nil {
		return err
	}
	if err := ensureSQLiteUserColumns(ctx, tx); err != nil {
		return err
	}
	if err := ensureSQLiteAttachmentColumns(ctx, tx); err != nil {
		return err
	}
	if err := ensureSQLiteConversationMemberColumns(ctx, tx); err != nil {
		return err
	}
	if err := ensureSQLiteChannelColumns(ctx, tx); err != nil {
		return err
	}
	for _, table := range rebuild {
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+` SELECT * FROM `+table+`_old; DROP TABLE `+table+`_old`); err != nil {
			return err
		}
	}
	if len(rebuild) != 0 {
		for _, stmt := range sqliteMigrations {
			if strings.HasPrefix(stmt, "CREATE INDEX") {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *SQLiteStore) withImmediateTx(ctx context.Context, fn func(tx *sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("sqlitestore: acquire conn: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("sqlitestore: begin immediate: %w", err)
	}

	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	if err := fn(conn); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("sqlitestore: commit: %w", err)
	}
	committed = true
	return nil
}

func mapSQLiteErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() {
		case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
			return fmt.Errorf("%w: %v", store.ErrDuplicate, err)
		case sqlite3.SQLITE_CONSTRAINT_CHECK:
			return fmt.Errorf("%w: %v", store.ErrConflict, err)
		case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
			return fmt.Errorf("%w: %v", store.ErrNotFound, err)
		case sqlite3.SQLITE_CONSTRAINT:
			return fmt.Errorf("%w: %v", store.ErrConflict, err)
		}
	}
	return err
}

var sqliteMigrations = []string{
	// 1. channels (singleton_lock = 1 + UNIQUE enforces at most 1 channel per SQLite instance)
	`CREATE TABLE IF NOT EXISTS channels (
		id TEXT PRIMARY KEY,
		singleton_lock INTEGER NOT NULL DEFAULT 1 CHECK (singleton_lock = 1),
		name TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		avatar_url TEXT NOT NULL DEFAULT '',
		default_chat_style TEXT NOT NULL DEFAULT 'bubble',
		owner_user_id TEXT NOT NULL,
		quota_token_jwt TEXT NOT NULL DEFAULT '',
		offline_license_blob TEXT NOT NULL DEFAULT '',
		last_official_sync_at INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		UNIQUE (singleton_lock)
	)`,

	// 2. channel_members
	`CREATE TABLE IF NOT EXISTS channel_members (
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		handle TEXT NOT NULL,
		display_name TEXT NOT NULL,
		avatar_url TEXT NOT NULL DEFAULT '',
		base_role TEXT NOT NULL DEFAULT 'member',
		joined_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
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
		created_at INTEGER NOT NULL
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
		last_seen_at INTEGER,
		is_online INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (channel_id, id)
	)`,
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
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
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
		created_at INTEGER NOT NULL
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
		last_seq INTEGER NOT NULL DEFAULT 0,
		last_message_at INTEGER NOT NULL DEFAULT 0,
		last_preview_text TEXT NOT NULL DEFAULT '',
		created_by TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_conversations_channel ON conversations (channel_id, last_message_at DESC)`,

	// 9. conversation_members
	`CREATE TABLE IF NOT EXISTS conversation_members (
		conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
		member_kind TEXT NOT NULL,
		member_id TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT 'member',
		read_seq INTEGER NOT NULL DEFAULT 0,
		mention_unread INTEGER NOT NULL DEFAULT 0,
		pinned INTEGER NOT NULL DEFAULT 0,
		muted INTEGER NOT NULL DEFAULT 0,
		notification_pref TEXT NOT NULL DEFAULT 'all',
		joined_at INTEGER NOT NULL,
		PRIMARY KEY (conversation_id, member_kind, member_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_conv_members_member ON conversation_members (member_kind, member_id)`,

	// 10. messages
	`CREATE TABLE IF NOT EXISTS messages (
		conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
		seq INTEGER NOT NULL,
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
		created_at INTEGER NOT NULL,
		edited_at INTEGER,
		recalled_at INTEGER,
		PRIMARY KEY (conversation_id, seq),
		UNIQUE (conversation_id, sender_id, client_msg_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_messages_thread ON messages (conversation_id, thread_root_id, seq)`,
	`CREATE INDEX IF NOT EXISTS idx_messages_channel_id ON messages (channel_id, id)`,
	`CREATE INDEX IF NOT EXISTS idx_messages_reply_to ON messages (channel_id, reply_to_id)`,
	store.DispatchSchema,
	store.DispatchDueIndex,

	// FTS5 virtual table + 3 triggers (excludes recalled messages)
	`CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
		message_id UNINDEXED,
		channel_id UNINDEXED,
		conversation_id UNINDEXED,
		body_text
	)`,
	`CREATE TRIGGER IF NOT EXISTS trg_messages_fts_ai AFTER INSERT ON messages
	WHEN new.recalled_at IS NULL
	BEGIN
		INSERT INTO messages_fts(message_id, channel_id, conversation_id, body_text)
		VALUES (new.id, new.channel_id, new.conversation_id, new.body_text);
	END`,
	`CREATE TRIGGER IF NOT EXISTS trg_messages_fts_au AFTER UPDATE OF body_text, recalled_at ON messages
	BEGIN
		DELETE FROM messages_fts WHERE message_id = old.id;
		INSERT INTO messages_fts(message_id, channel_id, conversation_id, body_text)
		SELECT new.id, new.channel_id, new.conversation_id, new.body_text
		WHERE new.recalled_at IS NULL;
	END`,
	`CREATE TRIGGER IF NOT EXISTS trg_messages_fts_ad AFTER DELETE ON messages
	BEGIN
		DELETE FROM messages_fts WHERE message_id = old.id;
	END`,

	// 11. work_milestones
	`CREATE TABLE IF NOT EXISTS work_milestones (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		title TEXT NOT NULL,
		target_date INTEGER NOT NULL,
		state TEXT NOT NULL DEFAULT 'open',
		created_at INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_milestones_channel ON work_milestones (channel_id, target_date)`,

	// 12. work_items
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
		start_at INTEGER,
		due_at INTEGER,
		progress_pct INTEGER NOT NULL DEFAULT 0,
		board_order INTEGER NOT NULL DEFAULT 0,
		source_conversation_id TEXT,
		source_message_id TEXT,
		source_message_ids_json TEXT NOT NULL DEFAULT '[]',
		labels_json TEXT NOT NULL DEFAULT '[]',
		created_by TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		UNIQUE (channel_id, number)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_channel_status ON work_items (channel_id, status, board_order)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_assignee ON work_items (channel_id, assignee_kind, assignee_id)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_dates ON work_items (channel_id, start_at, due_at)`,

	// 13. work_item_dependencies
	`CREATE TABLE IF NOT EXISTS work_item_dependencies (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		predecessor_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
		successor_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
		relation_type TEXT NOT NULL DEFAULT 'finish_to_start',
		created_at INTEGER NOT NULL,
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
		created_at INTEGER NOT NULL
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
		external_number INTEGER NOT NULL,
		external_url TEXT NOT NULL,
		external_state TEXT NOT NULL,
		ci_status TEXT,
		head_branch TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL,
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
		lease_expires_at INTEGER NOT NULL DEFAULT 0,
		delivered_to_worker_at INTEGER,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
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
		decided_at INTEGER,
		delivered_to_worker_at INTEGER,
		created_at INTEGER NOT NULL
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
		size_bytes INTEGER NOT NULL,
		sha256_hex TEXT NOT NULL,
		storage_backend TEXT NOT NULL DEFAULT 'local',
		storage_key TEXT NOT NULL,
		external_url TEXT NOT NULL DEFAULT '',
		scope_kind TEXT NOT NULL,
		scope_id TEXT NOT NULL,
		created_at INTEGER NOT NULL
	)`,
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
		size_bytes INTEGER NOT NULL,
		width INTEGER NOT NULL DEFAULT 0,
		height INTEGER NOT NULL DEFAULT 0,
		sha256_hex TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_media_avatars_user ON media_avatars (user_id, created_at DESC)`,

	// 18c. inbox_read_items (unified action inbox idempotent read markers)
	`CREATE TABLE IF NOT EXISTS inbox_read_items (
		user_id TEXT NOT NULL,
		channel_id TEXT NOT NULL,
		item_id TEXT NOT NULL,
		read_at INTEGER NOT NULL,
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
		created_at INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_connectors_channel ON connector_bindings (channel_id, platform)`,

	// 20. connector_message_links
	`CREATE TABLE IF NOT EXISTS connector_message_links (
		connector_id TEXT NOT NULL REFERENCES connector_bindings(id) ON DELETE CASCADE,
		external_msg_id TEXT NOT NULL,
		denv_message_id TEXT NOT NULL,
		work_item_id TEXT,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (connector_id, external_msg_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_conn_msg_denv ON connector_message_links (denv_message_id)`,

	// Supporting tables required by M2 & M3 contracts
	`CREATE TABLE IF NOT EXISTS channel_invites (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		code TEXT NOT NULL UNIQUE,
		base_role TEXT NOT NULL,
		max_uses INTEGER,
		uses_count INTEGER NOT NULL DEFAULT 0,
		expires_at INTEGER,
		visible_conversation_ids_json TEXT NOT NULL DEFAULT '[]',
		visible_work_item_ids_json TEXT NOT NULL DEFAULT '[]',
		created_by TEXT NOT NULL,
		created_at INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_channel_invites_channel ON channel_invites (channel_id, created_at)`,

	`CREATE TABLE IF NOT EXISTS message_reactions (
		message_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		emoji TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (message_id, user_id, emoji)
	)`,

	`CREATE TABLE IF NOT EXISTS attachment_uploads (
		upload_id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		uploader_id TEXT NOT NULL,
		file_name TEXT NOT NULL,
		mime_type TEXT NOT NULL,
		total_size INTEGER NOT NULL,
		sha256_hex TEXT,
		received_bytes INTEGER NOT NULL DEFAULT 0,
		temp_path TEXT NOT NULL,
		created_at INTEGER NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS instance_keys (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at INTEGER NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS local_users (
		id TEXT PRIMARY KEY,
		handle TEXT NOT NULL UNIQUE,
		email TEXT NOT NULL UNIQUE,
		email_verified INTEGER NOT NULL DEFAULT 0,
		password_hash TEXT NOT NULL DEFAULT '',
		display_name TEXT NOT NULL,
		avatar_url TEXT NOT NULL DEFAULT '',
		status_text TEXT NOT NULL DEFAULT '',
		state TEXT NOT NULL DEFAULT 'active',
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_local_users_handle_lower ON local_users (LOWER(handle))`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_local_users_email_lower ON local_users (LOWER(email))`,

	`CREATE TABLE IF NOT EXISTS local_user_sso_identities (
		provider TEXT NOT NULL,
		subject TEXT NOT NULL,
		user_id TEXT NOT NULL REFERENCES local_users(id) ON DELETE CASCADE,
		issuer TEXT NOT NULL,
		raw_claims_json TEXT NOT NULL DEFAULT '{}',
		linked_at INTEGER NOT NULL,
		PRIMARY KEY (provider, issuer, subject)
	)`,

	`CREATE TABLE IF NOT EXISTS local_auth_sessions (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL REFERENCES local_users(id) ON DELETE CASCADE,
		token_family_id TEXT NOT NULL,
		refresh_token_hash TEXT NOT NULL UNIQUE,
		device_id TEXT NOT NULL,
		device_name TEXT NOT NULL,
		client_kind TEXT NOT NULL,
		expires_at INTEGER NOT NULL,
		revoked_at INTEGER,
		rotated INTEGER NOT NULL DEFAULT 0,
		replaced_by_session_id TEXT,
		created_at INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_local_auth_sessions_family ON local_auth_sessions (token_family_id)`,
	`CREATE INDEX IF NOT EXISTS idx_local_auth_sessions_user ON local_auth_sessions (user_id)`,

	`CREATE TABLE IF NOT EXISTS oidc_states (
		state TEXT PRIMARY KEY,
		provider TEXT NOT NULL,
		code_challenge TEXT NOT NULL,
		code_challenge_method TEXT NOT NULL,
		redirect_uri TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		consumed_at INTEGER
	)`,

	`CREATE TABLE IF NOT EXISTS webpush_subscriptions (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		device_id TEXT,
		endpoint TEXT NOT NULL,
		p256dh TEXT NOT NULL,
		auth TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		UNIQUE (channel_id, endpoint)
	)`,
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
		updated_at INTEGER NOT NULL
	)`,

	// Selfhost Friends & DMs (parity with Official Hub)
	`CREATE TABLE IF NOT EXISTS friendships (
		id TEXT NOT NULL UNIQUE,
		user_a_id TEXT NOT NULL,
		user_b_id TEXT NOT NULL,
		requester_id TEXT NOT NULL,
		blocked_by_user_id TEXT,
		state TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (user_a_id, user_b_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_friendships_b ON friendships (user_b_id)`,
	`CREATE INDEX IF NOT EXISTS idx_friendships_id ON friendships (id)`,

	`CREATE TABLE IF NOT EXISTS dm_conversations (
		id TEXT PRIMARY KEY,
		kind TEXT NOT NULL DEFAULT 'direct',
		pair_key TEXT UNIQUE,
		last_seq INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL,
		created_at INTEGER NOT NULL
	)`,

	`CREATE TABLE IF NOT EXISTS dm_members (
		dm_id TEXT NOT NULL REFERENCES dm_conversations(id) ON DELETE CASCADE,
		user_id TEXT NOT NULL,
		read_seq INTEGER NOT NULL DEFAULT 0,
		pinned INTEGER NOT NULL DEFAULT 0,
		muted INTEGER NOT NULL DEFAULT 0,
		joined_at INTEGER NOT NULL,
		PRIMARY KEY (dm_id, user_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_dm_members_user ON dm_members (user_id, dm_id)`,

	`CREATE TABLE IF NOT EXISTS dm_messages (
		dm_id TEXT NOT NULL REFERENCES dm_conversations(id) ON DELETE CASCADE,
		seq INTEGER NOT NULL,
		id TEXT NOT NULL UNIQUE,
		sender_id TEXT NOT NULL,
		client_msg_id TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT 'text',
		body_json TEXT NOT NULL DEFAULT '{}',
		created_at INTEGER NOT NULL,
		edited_at INTEGER,
		recalled_at INTEGER,
		PRIMARY KEY (dm_id, seq),
		UNIQUE (dm_id, sender_id, client_msg_id)
	)`,

	// Org Member Directory preferences (starred / friend group / note)
	`CREATE TABLE IF NOT EXISTS directory_member_prefs (
		owner_user_id TEXT NOT NULL,
		target_user_id TEXT NOT NULL,
		starred INTEGER NOT NULL DEFAULT 0,
		friend_group TEXT NOT NULL DEFAULT '',
		note TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL,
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
		archived_at INTEGER,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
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
		expires_at INTEGER,
		require_approval INTEGER NOT NULL DEFAULT 0,
		revoked_at INTEGER,
		label TEXT NOT NULL DEFAULT '',
		created_by TEXT NOT NULL,
		created_at INTEGER NOT NULL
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
		redeemed_at INTEGER NOT NULL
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
		decided_at INTEGER,
		created_at INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_member_admissions_channel ON member_admissions (channel_id, status, created_at DESC)`,

	// Official Ops Control Plane Tables (schema parity with PGStore)
	`CREATE TABLE IF NOT EXISTS ops_admins (
		user_id TEXT PRIMARY KEY,
		role TEXT NOT NULL DEFAULT 'ops_admin',
		created_by TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS ops_tenant_reviews (
		channel_id TEXT PRIMARY KEY,
		review_status TEXT NOT NULL DEFAULT 'pending_review',
		review_reason TEXT NOT NULL DEFAULT '',
		reviewed_by TEXT NOT NULL DEFAULT '',
		reviewed_at INTEGER,
		updated_at INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS ops_issued_licenses (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		channel_name TEXT NOT NULL DEFAULT '',
		instance_pubkey_hex TEXT NOT NULL,
		plan_tier TEXT NOT NULL,
		max_members INTEGER NOT NULL,
		max_worker_devices INTEGER NOT NULL,
		relay_enabled INTEGER NOT NULL DEFAULT 0,
		allow_local_auth INTEGER NOT NULL DEFAULT 0,
		grace_days INTEGER NOT NULL DEFAULT 7,
		issued_at INTEGER NOT NULL,
		expires_at INTEGER,
		status TEXT NOT NULL DEFAULT 'active',
		revoked_at INTEGER,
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
		reviewed_at INTEGER,
		updated_at INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS ops_audit_logs (
		id TEXT PRIMARY KEY,
		timestamp INTEGER NOT NULL,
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
		created_at INTEGER NOT NULL,
		last_seen_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		revoked_at INTEGER NOT NULL DEFAULT 0,
		replaced_by_session_id TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_user_sessions_user ON user_sessions (user_id, revoked_at, last_seen_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_user_sessions_family ON user_sessions (token_family_id)`,
	`CREATE INDEX IF NOT EXISTS idx_user_sessions_device ON user_sessions (user_id, device_id)`,

	`CREATE TABLE IF NOT EXISTS selfhost_audit_logs (
		id TEXT PRIMARY KEY,
		seq INTEGER NOT NULL,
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
		created_at INTEGER NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_selfhost_audit_logs_seq ON selfhost_audit_logs (service_instance_id, seq)`,
	`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_created ON selfhost_audit_logs (created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_action ON selfhost_audit_logs (action, created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_selfhost_audit_logs_actor ON selfhost_audit_logs (actor_user_id, created_at DESC)`,
}

func ensureSQLiteConversationColumns(ctx context.Context, tx *sql.Conn) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(conversations)`)
	if err != nil {
		return fmt.Errorf("sqlitestore: pragma table_info(conversations): %w", err)
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	addCols := []struct {
		name string
		ddl  string
	}{
		{"space_id", `ALTER TABLE conversations ADD COLUMN space_id TEXT NOT NULL DEFAULT ''`},
		{"topic", `ALTER TABLE conversations ADD COLUMN topic TEXT NOT NULL DEFAULT ''`},
		{"description", `ALTER TABLE conversations ADD COLUMN description TEXT NOT NULL DEFAULT ''`},
		{"allowed_companion_ids_json", `ALTER TABLE conversations ADD COLUMN allowed_companion_ids_json TEXT NOT NULL DEFAULT '[]'`},
		{"companion_policy", `ALTER TABLE conversations ADD COLUMN companion_policy TEXT NOT NULL DEFAULT 'all'`},
		{"archived", `ALTER TABLE conversations ADD COLUMN archived INTEGER NOT NULL DEFAULT 0`},
	}
	for _, col := range addCols {
		if !existing[col.name] {
			if _, err := tx.ExecContext(ctx, col.ddl); err != nil {
				return fmt.Errorf("sqlitestore: add column %s: %w", col.name, err)
			}
		}
	}
	return nil
}

func ensureSQLiteUserColumns(ctx context.Context, tx *sql.Conn) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(local_users)`)
	if err != nil {
		return fmt.Errorf("sqlitestore: pragma table_info(local_users): %w", err)
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if !existing["status_text"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE local_users ADD COLUMN status_text TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("sqlitestore: add local_users.status_text: %w", err)
		}
	}
	return nil
}

func ensureSQLiteAttachmentColumns(ctx context.Context, tx *sql.Conn) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(attachments)`)
	if err != nil {
		return fmt.Errorf("sqlitestore: pragma table_info(attachments): %w", err)
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	addCols := []struct {
		name string
		ddl  string
	}{
		{"storage_backend", `ALTER TABLE attachments ADD COLUMN storage_backend TEXT NOT NULL DEFAULT 'local'`},
		{"external_url", `ALTER TABLE attachments ADD COLUMN external_url TEXT NOT NULL DEFAULT ''`},
	}
	for _, col := range addCols {
		if !existing[col.name] {
			if _, err := tx.ExecContext(ctx, col.ddl); err != nil {
				return fmt.Errorf("sqlitestore: add attachments.%s: %w", col.name, err)
			}
		}
	}
	return nil
}

func ensureSQLiteConversationMemberColumns(ctx context.Context, tx *sql.Conn) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(conversation_members)`)
	if err != nil {
		return fmt.Errorf("sqlitestore: pragma table_info(conversation_members): %w", err)
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if !existing["notification_pref"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE conversation_members ADD COLUMN notification_pref TEXT NOT NULL DEFAULT 'all'`); err != nil {
			return fmt.Errorf("sqlitestore: add conversation_members.notification_pref: %w", err)
		}
		_, _ = tx.ExecContext(ctx, `UPDATE conversation_members SET notification_pref = 'muted' WHERE muted != 0`)
	}
	return nil
}

func ensureSQLiteChannelColumns(ctx context.Context, tx *sql.Conn) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(channels)`)
	if err != nil {
		return fmt.Errorf("sqlitestore: pragma table_info(channels): %w", err)
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if !existing["avatar_url"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE channels ADD COLUMN avatar_url TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("sqlitestore: add channels.avatar_url: %w", err)
		}
	}
	return nil
}
