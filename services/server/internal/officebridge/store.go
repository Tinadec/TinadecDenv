package officebridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// Store handles SQLite or PostgreSQL persistence for pairing codes, bound Office nodes,
// and synced companions, plus channel/space ownership queries.
type Store struct {
	db         *sql.DB
	ownedDB    bool
	isPostgres bool
}

type PairingCodeRecord struct {
	Code      string
	SpaceID   string
	Label     string
	CreatedBy string
	ExpiresAt int64
	UsedAt    *int64
	CreatedAt int64
}

type NodeRecord struct {
	NodeID          string
	NodeName        string
	HostLabel       string
	GatewayURL      string
	TokenHash       string
	SpaceID         string
	OwnerUserID          string
	NodeKind             string
	Ring                 string
	ProbeJSON            string
	ProviderProxyEnabled bool
	ToolsHand            []string
	OS                   string
	Arch            string
	ProtocolVersion int
	Capabilities    []string
	TokenCreatedAt  int64
	TokenExpiresAt  int64
	RevokedAt       int64
	TokenGeneration int
	Paused          bool
	Version         string
	LastSeenAt      int64
	CreatedAt       int64
	UpdatedAt       int64
}

type CompanionRecord struct {
	CompanionID     string
	NodeID          string
	SpaceID         string
	Name            string
	Avatar          string
	RoleSummary     string
	Capabilities    []string
	Online          bool
	Paused          bool
	RecruitmentMode string
	SyncEnabled     bool
	UpdatedAt       int64
}

// NewStoreFromDB creates an officebridge Store backed by an existing SQLite *sql.DB.
func NewStoreFromDB(ctx context.Context, db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("officebridge: nil *sql.DB")
	}
	s := &Store{db: db, ownedDB: false, isPostgres: false}
	if err := s.Migrate(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// NewStoreFromPGPool creates an officebridge Store backed by the shared PostgreSQL pgxpool.Pool
// (eliminating any per-instance split-brain SQLite fallback on multi-instance PG deployments).
func NewStoreFromPGPool(ctx context.Context, pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, errors.New("officebridge: nil *pgxpool.Pool")
	}
	db := stdlib.OpenDBFromPool(pool)
	s := &Store{db: db, ownedDB: true, isPostgres: true}
	if err := s.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// OpenSQLiteStore opens a dedicated SQLite database for standalone tests.
func OpenSQLiteStore(ctx context.Context, pathOrDSN string) (*Store, error) {
	if !strings.HasPrefix(pathOrDSN, "file:") && pathOrDSN != ":memory:" {
		if dir := filepath.Dir(pathOrDSN); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("officebridge: mkdir: %w", err)
			}
		}
	}
	dsn := buildSQLiteDSN(pathOrDSN)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("officebridge: open sqlite: %w", err)
	}
	if pathOrDSN == ":memory:" || strings.Contains(pathOrDSN, "mode=memory") {
		db.SetMaxOpenConns(4)
		db.SetMaxIdleConns(4)
	} else {
		db.SetMaxOpenConns(4)
		db.SetMaxIdleConns(0)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("officebridge: ping sqlite: %w", err)
	}
	s := &Store{db: db, ownedDB: true, isPostgres: false}
	if err := s.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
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
	if pathOrDSN == ":memory:" {
		return "file:officebridge_mem?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	}
	q := url.Values{}
	for _, p := range pragmas {
		q.Add("_pragma", p)
	}
	return pathOrDSN + "?" + q.Encode()
}

func (s *Store) Close() error {
	if s == nil || !s.ownedDB || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) q(query string) string {
	if !s.isPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	idx := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(idx))
			idx++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

const latestBridgeSchemaVersion = 5

var bridgeV3Migrations = []string{
	`CREATE TABLE IF NOT EXISTS office_diff_approvals (
		approval_id TEXT PRIMARY KEY,
		space_id TEXT NOT NULL,
		channel_id TEXT NOT NULL DEFAULT '',
		conversation_id TEXT NOT NULL,
		topic_id TEXT NOT NULL DEFAULT '',
		dispatch_id TEXT NOT NULL,
		node_id TEXT NOT NULL,
		companion_id TEXT NOT NULL DEFAULT '',
		workspace_id TEXT NOT NULL DEFAULT '',
		file_path TEXT NOT NULL,
		unified_diff TEXT NOT NULL DEFAULT '',
		risk_level TEXT NOT NULL DEFAULT 'medium',
		summary TEXT NOT NULL DEFAULT '',
		base_sha256 TEXT NOT NULL,
		diff_sha256 TEXT NOT NULL,
		expires_at BIGINT NOT NULL,
		nonce TEXT NOT NULL,
		decision TEXT NOT NULL DEFAULT 'pending',
		decided_by TEXT NOT NULL DEFAULT '',
		decided_at BIGINT NOT NULL DEFAULT 0,
		decision_reason TEXT NOT NULL DEFAULT '',
		decision_idempotency_key TEXT NOT NULL DEFAULT '',
		delivered_to_node_at BIGINT NOT NULL DEFAULT 0,
		apply_status TEXT NOT NULL DEFAULT '',
		apply_error TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_diff_approvals_space_decision ON office_diff_approvals(space_id, decision, expires_at);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_diff_approvals_conv ON office_diff_approvals(conversation_id, created_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_diff_approvals_dispatch ON office_diff_approvals(dispatch_id);`,
}

// BuildPGDiffApprovalsV3MigrationSQL returns the idempotent PostgreSQL DDL statements for schema v3.
func BuildPGDiffApprovalsV3MigrationSQL() []string {
	out := make([]string, len(bridgeV3Migrations))
	copy(out, bridgeV3Migrations)
	return out
}

type nodeColumnMigration struct {
	Name       string
	SQLiteDef  string
	PostgresDef string
}

var nodeV2Columns = []nodeColumnMigration{
	{Name: "owner_user_id", SQLiteDef: "TEXT NOT NULL DEFAULT ''", PostgresDef: "TEXT NOT NULL DEFAULT ''"},
	{Name: "node_kind", SQLiteDef: "TEXT NOT NULL DEFAULT ''", PostgresDef: "TEXT NOT NULL DEFAULT ''"},
	{Name: "os", SQLiteDef: "TEXT NOT NULL DEFAULT ''", PostgresDef: "TEXT NOT NULL DEFAULT ''"},
	{Name: "arch", SQLiteDef: "TEXT NOT NULL DEFAULT ''", PostgresDef: "TEXT NOT NULL DEFAULT ''"},
	{Name: "protocol_version", SQLiteDef: "INTEGER NOT NULL DEFAULT 0", PostgresDef: "INTEGER NOT NULL DEFAULT 0"},
	{Name: "capabilities_json", SQLiteDef: "TEXT NOT NULL DEFAULT '[]'", PostgresDef: "TEXT NOT NULL DEFAULT '[]'"},
	{Name: "token_created_at", SQLiteDef: "BIGINT NOT NULL DEFAULT 0", PostgresDef: "BIGINT NOT NULL DEFAULT 0"},
	{Name: "token_expires_at", SQLiteDef: "BIGINT NOT NULL DEFAULT 0", PostgresDef: "BIGINT NOT NULL DEFAULT 0"},
	{Name: "revoked_at", SQLiteDef: "BIGINT NOT NULL DEFAULT 0", PostgresDef: "BIGINT NOT NULL DEFAULT 0"},
	{Name: "token_generation", SQLiteDef: "INTEGER NOT NULL DEFAULT 1", PostgresDef: "INTEGER NOT NULL DEFAULT 1"},
}

// BuildPGNodeV2MigrationSQL returns the idempotent PostgreSQL DDL statements for schema v2.
func BuildPGNodeV2MigrationSQL() []string {
	stmts := make([]string, 0, len(nodeV2Columns)+1)
	for _, col := range nodeV2Columns {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE office_bridge_nodes ADD COLUMN IF NOT EXISTS %s %s;", col.Name, col.PostgresDef))
	}
	stmts = append(stmts, `CREATE INDEX IF NOT EXISTS idx_ob_nodes_owner ON office_bridge_nodes(owner_user_id);`)
	return stmts
}

var bridgeMigrations = []string{
	`CREATE TABLE IF NOT EXISTS office_bridge_schema_migrations (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		applied_at BIGINT NOT NULL
	);`,
	`CREATE TABLE IF NOT EXISTS office_bridge_pairing_codes (
		code TEXT PRIMARY KEY,
		space_id TEXT NOT NULL,
		label TEXT NOT NULL DEFAULT '',
		created_by TEXT NOT NULL DEFAULT '',
		expires_at BIGINT NOT NULL,
		used_at BIGINT,
		created_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_pairing_space ON office_bridge_pairing_codes(space_id, expires_at);`,
	`CREATE TABLE IF NOT EXISTS office_bridge_nodes (
		node_id TEXT PRIMARY KEY,
		node_name TEXT NOT NULL,
		host_label TEXT NOT NULL DEFAULT '',
		gateway_url TEXT NOT NULL DEFAULT '',
		token_hash TEXT NOT NULL,
		space_id TEXT NOT NULL,
		owner_user_id TEXT NOT NULL DEFAULT '',
		node_kind TEXT NOT NULL DEFAULT '',
		os TEXT NOT NULL DEFAULT '',
		arch TEXT NOT NULL DEFAULT '',
		protocol_version INTEGER NOT NULL DEFAULT 0,
		capabilities_json TEXT NOT NULL DEFAULT '[]',
		token_created_at BIGINT NOT NULL DEFAULT 0,
		token_expires_at BIGINT NOT NULL DEFAULT 0,
		revoked_at BIGINT NOT NULL DEFAULT 0,
		token_generation INTEGER NOT NULL DEFAULT 1,
		paused INTEGER NOT NULL DEFAULT 0,
		version TEXT NOT NULL DEFAULT '',
		last_seen_at BIGINT NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_nodes_space ON office_bridge_nodes(space_id);`,
	`CREATE TABLE IF NOT EXISTS office_bridge_companions (
		companion_id TEXT NOT NULL,
		node_id TEXT NOT NULL,
		space_id TEXT NOT NULL,
		name TEXT NOT NULL,
		avatar TEXT NOT NULL DEFAULT '',
		role_summary TEXT NOT NULL DEFAULT '',
		capabilities_json TEXT NOT NULL DEFAULT '[]',
		online INTEGER NOT NULL DEFAULT 0,
		paused INTEGER NOT NULL DEFAULT 0,
		recruitment_mode TEXT NOT NULL DEFAULT 'auto_notify',
		sync_enabled INTEGER NOT NULL DEFAULT 1,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (node_id, companion_id),
		FOREIGN KEY (node_id) REFERENCES office_bridge_nodes(node_id) ON DELETE CASCADE
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_companions_space ON office_bridge_companions(space_id, sync_enabled);`,
}

func (s *Store) Migrate(ctx context.Context) error {
	nowMs := time.Now().UnixMilli()
	for _, stmt := range bridgeMigrations {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("officebridge: migrate v1 failed: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_bridge_schema_migrations (version, name, applied_at)
		VALUES (?, ?, ?)
		ON CONFLICT(version) DO NOTHING`),
		1, "001_initial_tables", nowMs,
	); err != nil {
		return fmt.Errorf("officebridge: record migration v1 failed: %w", err)
	}

	if err := s.migrateNodeV2Columns(ctx); err != nil {
		return fmt.Errorf("officebridge: migrate v2 failed: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_bridge_schema_migrations (version, name, applied_at)
		VALUES (?, ?, ?)
		ON CONFLICT(version) DO NOTHING`),
		2, "002_node_identity_and_token_lifecycle", nowMs,
	); err != nil {
		return fmt.Errorf("officebridge: record migration v2 failed: %w", err)
	}

	for _, stmt := range bridgeV3Migrations {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("officebridge: migrate v3 failed: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_bridge_schema_migrations (version, name, applied_at)
		VALUES (?, ?, ?)
		ON CONFLICT(version) DO NOTHING`),
		3, "003_office_diff_approvals", nowMs,
	); err != nil {
		return fmt.Errorf("officebridge: record migration v3 failed: %w", err)
	}

	if err := s.migrateNodeV4(ctx); err != nil {
		return fmt.Errorf("officebridge: migrate v4 failed: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_bridge_schema_migrations (version, name, applied_at)
		VALUES (?, ?, ?)
		ON CONFLICT(version) DO NOTHING`),
		4, "004_unified_node_bus_and_gates", nowMs,
	); err != nil {
		return fmt.Errorf("officebridge: record migration v4 failed: %w", err)
	}
	if err := s.migrateNodeV5(ctx); err != nil {
		return fmt.Errorf("officebridge: migrate v5 failed: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_bridge_schema_migrations (version, name, applied_at)
		VALUES (?, ?, ?)
		ON CONFLICT(version) DO NOTHING`),
		latestBridgeSchemaVersion, "005_persistent_bridges_and_dispatch_queue", nowMs,
	); err != nil {
		return fmt.Errorf("officebridge: record migration v5 failed: %w", err)
	}
	return nil
}

func (s *Store) migrateNodeV2Columns(ctx context.Context) error {
	if s.isPostgres {
		for _, stmt := range BuildPGNodeV2MigrationSQL() {
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	}
	existing := make(map[string]bool)
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(office_bridge_nodes)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[strings.ToLower(strings.TrimSpace(name))] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, col := range nodeV2Columns {
		if existing[col.Name] {
			continue
		}
		stmt := fmt.Sprintf("ALTER TABLE office_bridge_nodes ADD COLUMN %s %s;", col.Name, col.SQLiteDef)
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	_, err = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_ob_nodes_owner ON office_bridge_nodes(owner_user_id);`)
	return err
}

// SchemaVersion returns the highest applied office_bridge_schema_migrations version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM office_bridge_schema_migrations`).Scan(&v); err != nil {
		return 0, err
	}
	if !v.Valid {
		return 0, nil
	}
	return int(v.Int64), nil
}

// --- Channel & Space Ownership Enforcement (Denv P1-1) ---

// ValidateSpaceBelongsToChannel checks that spaceID is either channelID itself (the channel's
// default space) OR exists in the `spaces` table with `channel_id = channelID`.
func (s *Store) ValidateSpaceBelongsToChannel(ctx context.Context, channelID, spaceID string) error {
	channelID = strings.TrimSpace(channelID)
	spaceID = strings.TrimSpace(spaceID)
	if channelID == "" {
		return ErrSpaceAccessDenied
	}
	if spaceID == "" || spaceID == channelID {
		return nil
	}
	var ownerChannelID string
	err := s.db.QueryRowContext(ctx, s.q(`SELECT channel_id FROM spaces WHERE id = ?`), spaceID).Scan(&ownerChannelID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		// If `spaces` table doesn't exist yet on a minimal schema, only channelID itself is valid.
		if isMissingTableError(err) {
			return ErrSpaceAccessDenied
		}
		return err
	}
	if ownerChannelID != channelID {
		return ErrSpaceAccessDenied
	}
	return nil
}

// ResolveChannelSpaceIDs returns all space IDs owned by channelID (always including channelID itself).
func (s *Store) ResolveChannelSpaceIDs(ctx context.Context, channelID string) ([]string, error) {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return nil, nil
	}
	seen := map[string]struct{}{channelID: {}}
	out := []string{channelID}

	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id FROM spaces WHERE channel_id = ?`), channelID)
	if err != nil {
		if isMissingTableError(err) {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sid string
		if rows.Scan(&sid) == nil && sid != "" {
			if _, ok := seen[sid]; !ok {
				seen[sid] = struct{}{}
				out = append(out, sid)
			}
		}
	}
	return out, rows.Err()
}

// LookupSpaceChannelID resolves the owning channel_id for spaceID (returning spaceID itself if it
// is a channel ID directly).
func (s *Store) LookupSpaceChannelID(ctx context.Context, spaceID string) (string, error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return "", ErrSpaceNotFound
	}
	var ownerChannelID string
	err := s.db.QueryRowContext(ctx, s.q(`SELECT channel_id FROM spaces WHERE id = ?`), spaceID).Scan(&ownerChannelID)
	if err == nil && ownerChannelID != "" {
		return ownerChannelID, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) && !isMissingTableError(err) {
		return "", err
	}
	return spaceID, nil
}

// ValidateConversationInSpace strictly enforces that conversationID exists and belongs to BOTH
// expectedChannelID and expectedSpaceID (blocking cross-channel AND same-channel cross-space access).
// A conversation with empty `space_id` belongs to its channel's default space (`channel_id`).
func (s *Store) ValidateConversationInSpace(ctx context.Context, expectedChannelID, expectedSpaceID, conversationID string) error {
	expectedSpaceID = strings.TrimSpace(expectedSpaceID)
	conversationID = strings.TrimSpace(conversationID)
	if expectedSpaceID == "" || conversationID == "" {
		return ErrConversationAccess
	}
	expectedChannelID = strings.TrimSpace(expectedChannelID)
	if expectedChannelID == "" {
		chID, err := s.LookupSpaceChannelID(ctx, expectedSpaceID)
		if err != nil || chID == "" {
			return ErrConversationAccess
		}
		expectedChannelID = chID
	}
	if err := s.ValidateSpaceBelongsToChannel(ctx, expectedChannelID, expectedSpaceID); err != nil {
		return ErrConversationAccess
	}

	if strings.HasPrefix(conversationID, "dm_") {
		var exists int
		err := s.db.QueryRowContext(ctx, s.q(`SELECT 1 FROM dm_conversations WHERE id = ?`), conversationID).Scan(&exists)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrConversationAccess
			}
			if isMissingTableError(err) {
				return ErrConversationAccess
			}
			return err
		}
		return nil
	}

	var convChannelID, convSpaceID string
	err := s.db.QueryRowContext(ctx, s.q(`SELECT channel_id, COALESCE(space_id, '') FROM conversations WHERE id = ?`), conversationID).Scan(&convChannelID, &convSpaceID)
	if err != nil && isMissingColumnError(err) {
		err = s.db.QueryRowContext(ctx, s.q(`SELECT channel_id FROM conversations WHERE id = ?`), conversationID).Scan(&convChannelID)
		convSpaceID = ""
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || isMissingTableError(err) {
			return ErrConversationAccess
		}
		return err
	}
	if convChannelID != expectedChannelID {
		return ErrConversationAccess
	}
	effectiveSpaceID := strings.TrimSpace(convSpaceID)
	if effectiveSpaceID == "" {
		effectiveSpaceID = convChannelID
	}
	if effectiveSpaceID != expectedSpaceID {
		return ErrConversationAccess
	}
	return nil
}

func isMissingColumnError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such column") || strings.Contains(msg, "column \"space_id\" does not exist") || strings.Contains(msg, "undefined column")
}

func isMissingTableError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") || strings.Contains(msg, "does not exist") || strings.Contains(msg, "undefined table")
}

// --- Pairing Codes ---

func (s *Store) CreatePairingCode(ctx context.Context, rec PairingCodeRecord) error {
	_, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_bridge_pairing_codes (code, space_id, label, created_by, expires_at, used_at, created_at)
		VALUES (?, ?, ?, ?, ?, NULL, ?)`),
		rec.Code, rec.SpaceID, rec.Label, rec.CreatedBy, rec.ExpiresAt, rec.CreatedAt,
	)
	return err
}

func (s *Store) ConsumePairingCode(ctx context.Context, code string, nowMs int64) (PairingCodeRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PairingCodeRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var rec PairingCodeRecord
	var usedAt sql.NullInt64
	err = tx.QueryRowContext(ctx, s.q(`
		SELECT code, space_id, label, created_by, expires_at, used_at, created_at
		FROM office_bridge_pairing_codes WHERE code = ?`),
		code,
	).Scan(&rec.Code, &rec.SpaceID, &rec.Label, &rec.CreatedBy, &rec.ExpiresAt, &usedAt, &rec.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PairingCodeRecord{}, ErrInvalidPairingCode
	}
	if err != nil {
		return PairingCodeRecord{}, err
	}
	if usedAt.Valid {
		return PairingCodeRecord{}, ErrInvalidPairingCode
	}
	if rec.ExpiresAt > 0 && nowMs > rec.ExpiresAt {
		return PairingCodeRecord{}, ErrPairingCodeExpired
	}
	res, err := tx.ExecContext(ctx, s.q(`UPDATE office_bridge_pairing_codes SET used_at = ? WHERE code = ? AND used_at IS NULL`), nowMs, code)
	if err != nil {
		return PairingCodeRecord{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return PairingCodeRecord{}, ErrInvalidPairingCode
	}
	if err := tx.Commit(); err != nil {
		return PairingCodeRecord{}, err
	}
	rec.UsedAt = &nowMs
	return rec, nil
}

// --- Nodes ---

const nodeSelectCols = `node_id, node_name, host_label, gateway_url, token_hash, space_id, owner_user_id, node_kind, ring, probe_json, provider_proxy_enabled, tools_hand_json, os, arch, protocol_version, capabilities_json, token_created_at, token_expires_at, revoked_at, token_generation, paused, version, last_seen_at, created_at, updated_at`

func (s *Store) UpsertNode(ctx context.Context, rec NodeRecord) error {
	paused := 0
	if rec.Paused {
		paused = 1
	}
	proxyEnabled := 0
	if rec.ProviderProxyEnabled {
		proxyEnabled = 1
	}
	ring := strings.TrimSpace(rec.Ring)
	if ring == "" {
		ring = "office"
	}
	probeJSON := strings.TrimSpace(rec.ProbeJSON)
	if probeJSON == "" {
		probeJSON = "{}"
	}
	toolsHand := rec.ToolsHand
	if toolsHand == nil {
		toolsHand = []string{}
	}
	toolsHandJSON, _ := json.Marshal(toolsHand)
	caps := rec.Capabilities
	if caps == nil {
		caps = []string{}
	}
	capsJSON, _ := json.Marshal(caps)
	tokenGen := rec.TokenGeneration
	if tokenGen <= 0 {
		tokenGen = 1
	}
	_, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_bridge_nodes (
			node_id, node_name, host_label, gateway_url, token_hash, space_id,
			owner_user_id, node_kind, ring, probe_json, provider_proxy_enabled, tools_hand_json,
			os, arch, protocol_version, capabilities_json,
			token_created_at, token_expires_at, revoked_at, token_generation,
			paused, version, last_seen_at, created_at, updated_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(node_id) DO UPDATE SET
			node_name = excluded.node_name,
			host_label = excluded.host_label,
			gateway_url = excluded.gateway_url,
			token_hash = excluded.token_hash,
			space_id = excluded.space_id,
			owner_user_id = excluded.owner_user_id,
			node_kind = excluded.node_kind,
			ring = excluded.ring,
			probe_json = excluded.probe_json,
			provider_proxy_enabled = excluded.provider_proxy_enabled,
			tools_hand_json = excluded.tools_hand_json,
			os = excluded.os,
			arch = excluded.arch,
			protocol_version = excluded.protocol_version,
			capabilities_json = excluded.capabilities_json,
			token_created_at = excluded.token_created_at,
			token_expires_at = excluded.token_expires_at,
			revoked_at = excluded.revoked_at,
			token_generation = excluded.token_generation,
			paused = excluded.paused,
			version = excluded.version,
			last_seen_at = excluded.last_seen_at,
			updated_at = excluded.updated_at`),
		rec.NodeID, rec.NodeName, rec.HostLabel, rec.GatewayURL, rec.TokenHash, rec.SpaceID,
		rec.OwnerUserID, rec.NodeKind, ring, probeJSON, proxyEnabled, string(toolsHandJSON),
		rec.OS, rec.Arch, rec.ProtocolVersion, string(capsJSON),
		rec.TokenCreatedAt, rec.TokenExpiresAt, rec.RevokedAt, tokenGen,
		paused, rec.Version, rec.LastSeenAt, rec.CreatedAt, rec.UpdatedAt,
	)
	return err
}

func scanNodeRecord(scan func(dest ...any) error) (NodeRecord, error) {
	var rec NodeRecord
	var capsJSON, toolsHandJSON string
	var paused, proxyEnabled int
	if err := scan(
		&rec.NodeID, &rec.NodeName, &rec.HostLabel, &rec.GatewayURL, &rec.TokenHash, &rec.SpaceID,
		&rec.OwnerUserID, &rec.NodeKind, &rec.Ring, &rec.ProbeJSON, &proxyEnabled, &toolsHandJSON,
		&rec.OS, &rec.Arch, &rec.ProtocolVersion, &capsJSON,
		&rec.TokenCreatedAt, &rec.TokenExpiresAt, &rec.RevokedAt, &rec.TokenGeneration,
		&paused, &rec.Version, &rec.LastSeenAt, &rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return NodeRecord{}, err
	}
	if strings.TrimSpace(rec.Ring) == "" {
		rec.Ring = "office"
	}
	if strings.TrimSpace(rec.ProbeJSON) == "" {
		rec.ProbeJSON = "{}"
	}
	rec.ProviderProxyEnabled = proxyEnabled != 0
	_ = json.Unmarshal([]byte(toolsHandJSON), &rec.ToolsHand)
	if rec.ToolsHand == nil {
		rec.ToolsHand = []string{}
	}
	_ = json.Unmarshal([]byte(capsJSON), &rec.Capabilities)
	if rec.Capabilities == nil {
		rec.Capabilities = []string{}
	}
	rec.Paused = paused != 0
	return rec, nil
}

func (s *Store) GetNode(ctx context.Context, nodeID string) (NodeRecord, error) {
	row := s.db.QueryRowContext(ctx, s.q(`SELECT `+nodeSelectCols+` FROM office_bridge_nodes WHERE node_id = ?`), nodeID)
	rec, err := scanNodeRecord(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return NodeRecord{}, ErrNodeNotFound
	}
	if err != nil {
		return NodeRecord{}, err
	}
	return rec, nil
}

func (s *Store) ListNodes(ctx context.Context, spaceID string) ([]NodeRecord, error) {
	if spaceID != "" {
		return s.ListNodesInSpaces(ctx, []string{spaceID})
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+nodeSelectCols+` FROM office_bridge_nodes ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodeRows(rows)
}

func (s *Store) ListNodesInSpaces(ctx context.Context, spaceIDs []string) ([]NodeRecord, error) {
	if len(spaceIDs) == 0 {
		return []NodeRecord{}, nil
	}
	placeholders := make([]string, len(spaceIDs))
	args := make([]any, len(spaceIDs))
	for i, sid := range spaceIDs {
		placeholders[i] = "?"
		args[i] = sid
	}
	query := fmt.Sprintf(`SELECT %s FROM office_bridge_nodes WHERE space_id IN (%s) ORDER BY created_at DESC`, nodeSelectCols, strings.Join(placeholders, ","))
	rows, err := s.db.QueryContext(ctx, s.q(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodeRows(rows)
}

func scanNodeRows(rows *sql.Rows) ([]NodeRecord, error) {
	out := make([]NodeRecord, 0)
	for rows.Next() {
		rec, err := scanNodeRecord(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) UpdateNodeMeta(ctx context.Context, nodeID, nodeName, hostLabel, gatewayURL, version string, lastSeenAt int64) error {
	return s.UpdateNodeHelloMeta(ctx, nodeID, NodeHelloPayload{
		NodeID:     nodeID,
		NodeName:   nodeName,
		HostLabel:  hostLabel,
		GatewayURL: gatewayURL,
		Version:    version,
	}, lastSeenAt)
}

func (s *Store) UpdateNodeHelloMeta(ctx context.Context, nodeID string, hello NodeHelloPayload, lastSeenAt int64) error {
	capsJSON := ""
	if hello.Capabilities != nil {
		if b, err := json.Marshal(hello.Capabilities); err == nil {
			capsJSON = string(b)
		}
	}
	_, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_bridge_nodes
		SET node_name = CASE WHEN ? != '' THEN ? ELSE node_name END,
			host_label = CASE WHEN ? != '' THEN ? ELSE host_label END,
			gateway_url = CASE WHEN ? != '' THEN ? ELSE gateway_url END,
			version = CASE WHEN ? != '' THEN ? ELSE version END,
			node_kind = CASE WHEN ? != '' THEN ? ELSE node_kind END,
			os = CASE WHEN ? != '' THEN ? ELSE os END,
			arch = CASE WHEN ? != '' THEN ? ELSE arch END,
			protocol_version = CASE WHEN ? > 0 THEN ? ELSE protocol_version END,
			capabilities_json = CASE WHEN ? != '' THEN ? ELSE capabilities_json END,
			last_seen_at = ?,
			updated_at = ?
		WHERE node_id = ?`),
		strings.TrimSpace(hello.NodeName), strings.TrimSpace(hello.NodeName),
		strings.TrimSpace(hello.HostLabel), strings.TrimSpace(hello.HostLabel),
		strings.TrimRight(strings.TrimSpace(hello.GatewayURL), "/"), strings.TrimRight(strings.TrimSpace(hello.GatewayURL), "/"),
		strings.TrimSpace(hello.Version), strings.TrimSpace(hello.Version),
		strings.TrimSpace(hello.NodeKind), strings.TrimSpace(hello.NodeKind),
		strings.TrimSpace(hello.OS), strings.TrimSpace(hello.OS),
		strings.TrimSpace(hello.Arch), strings.TrimSpace(hello.Arch),
		hello.ProtocolVersion, hello.ProtocolVersion,
		capsJSON, capsJSON,
		lastSeenAt, lastSeenAt, nodeID,
	)
	return err
}

func (s *Store) RevokeNode(ctx context.Context, nodeID string, nowMs int64) (NodeRecord, error) {
	res, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_bridge_nodes
		SET revoked_at = ?, token_generation = token_generation + 1, updated_at = ?
		WHERE node_id = ?`), nowMs, nowMs, nodeID)
	if err != nil {
		return NodeRecord{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return NodeRecord{}, ErrNodeNotFound
	}
	return s.GetNode(ctx, nodeID)
}

func (s *Store) SetNodeTokenExpiry(ctx context.Context, nodeID string, expiresAt, nowMs int64) error {
	res, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_bridge_nodes SET token_expires_at = ?, updated_at = ? WHERE node_id = ?`),
		expiresAt, nowMs, nodeID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNodeNotFound
	}
	return nil
}

func (s *Store) TouchNodeLastSeen(ctx context.Context, nodeID string, lastSeenAt int64) error {
	_, err := s.db.ExecContext(ctx, s.q(`UPDATE office_bridge_nodes SET last_seen_at = ?, updated_at = ? WHERE node_id = ?`), lastSeenAt, lastSeenAt, nodeID)
	return err
}

func (s *Store) SetNodePaused(ctx context.Context, nodeID string, paused bool, nowMs int64) error {
	p := 0
	if paused {
		p = 1
	}
	res, err := s.db.ExecContext(ctx, s.q(`UPDATE office_bridge_nodes SET paused = ?, updated_at = ? WHERE node_id = ?`), p, nowMs, nodeID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNodeNotFound
	}
	return nil
}

func (s *Store) DeleteNode(ctx context.Context, nodeID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	_, _ = tx.ExecContext(ctx, s.q(`DELETE FROM office_bridge_companions WHERE node_id = ?`), nodeID)
	_, _ = tx.ExecContext(ctx, s.q(`DELETE FROM office_bridge_node_workspaces WHERE node_id = ?`), nodeID)
	_, _ = tx.ExecContext(ctx, s.q(`DELETE FROM office_bridge_node_modes WHERE node_id = ?`), nodeID)
	_, _ = tx.ExecContext(ctx, s.q(`DELETE FROM office_bridge_node_external_agents WHERE node_id = ?`), nodeID)
	res, err := tx.ExecContext(ctx, s.q(`DELETE FROM office_bridge_nodes WHERE node_id = ?`), nodeID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNodeNotFound
	}
	return tx.Commit()
}

// --- Synced Companions ---

func (s *Store) SyncCompanions(ctx context.Context, nodeID, spaceID string, full bool, incoming []CompanionRecord, nowMs int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	existingPaused := make(map[string]bool)
	rows, err := tx.QueryContext(ctx, s.q(`SELECT companion_id, paused FROM office_bridge_companions WHERE node_id = ?`), nodeID)
	if err == nil {
		for rows.Next() {
			var cid string
			var p int
			if rows.Scan(&cid, &p) == nil {
				existingPaused[cid] = p != 0
			}
		}
		rows.Close()
	}

	seen := make(map[string]struct{}, len(incoming))
	for _, c := range incoming {
		if strings.TrimSpace(c.CompanionID) == "" {
			continue
		}
		seen[c.CompanionID] = struct{}{}
		caps := c.Capabilities
		if caps == nil {
			caps = []string{}
		}
		capsJSON, _ := json.Marshal(caps)
		onlineInt := 0
		if c.Online && c.SyncEnabled {
			onlineInt = 1
		}
		pausedInt := 0
		if c.Paused || existingPaused[c.CompanionID] {
			pausedInt = 1
		}
		syncInt := 0
		if c.SyncEnabled {
			syncInt = 1
		}
		recMode := strings.TrimSpace(c.RecruitmentMode)
		if recMode == "" {
			recMode = "auto_notify"
		}
		_, err := tx.ExecContext(ctx, s.q(`
			INSERT INTO office_bridge_companions (
				companion_id, node_id, space_id, name, avatar, role_summary,
				capabilities_json, online, paused, recruitment_mode, sync_enabled, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(node_id, companion_id) DO UPDATE SET
				space_id = excluded.space_id,
				name = excluded.name,
				avatar = excluded.avatar,
				role_summary = excluded.role_summary,
				capabilities_json = excluded.capabilities_json,
				online = excluded.online,
				paused = excluded.paused,
				recruitment_mode = excluded.recruitment_mode,
				sync_enabled = excluded.sync_enabled,
				updated_at = excluded.updated_at`),
			c.CompanionID, nodeID, spaceID, c.Name, c.Avatar, c.RoleSummary,
			string(capsJSON), onlineInt, pausedInt, recMode, syncInt, nowMs,
		)
		if err != nil {
			return err
		}
	}

	if full {
		for existingID := range existingPaused {
			if _, ok := seen[existingID]; !ok {
				if _, err := tx.ExecContext(ctx, s.q(`
					UPDATE office_bridge_companions
					SET sync_enabled = 0, online = 0, updated_at = ?
					WHERE node_id = ? AND companion_id = ?`),
					nowMs, nodeID, existingID,
				); err != nil {
					return err
				}
			}
		}
	}

	return tx.Commit()
}

func (s *Store) SetNodeCompanionsOffline(ctx context.Context, nodeID string, nowMs int64) error {
	_, err := s.db.ExecContext(ctx, s.q(`UPDATE office_bridge_companions SET online = 0, updated_at = ? WHERE node_id = ?`), nowMs, nodeID)
	return err
}

func (s *Store) SetCompanionPaused(ctx context.Context, nodeID, companionID string, paused bool, nowMs int64) (CompanionRecord, error) {
	p := 0
	if paused {
		p = 1
	}
	res, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_bridge_companions SET paused = ?, updated_at = ?
		WHERE node_id = ? AND companion_id = ?`), p, nowMs, nodeID, companionID)
	if err != nil {
		return CompanionRecord{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return CompanionRecord{}, ErrCompanionNotFound
	}
	return s.GetCompanion(ctx, nodeID, companionID)
}

func scanCompanionRows(rows *sql.Rows) ([]CompanionRecord, error) {
	out := make([]CompanionRecord, 0)
	for rows.Next() {
		var rec CompanionRecord
		var capsJSON string
		var online, paused, syncEnabled int
		if err := rows.Scan(&rec.CompanionID, &rec.NodeID, &rec.SpaceID, &rec.Name, &rec.Avatar, &rec.RoleSummary, &capsJSON, &online, &paused, &rec.RecruitmentMode, &syncEnabled, &rec.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(capsJSON), &rec.Capabilities)
		if rec.Capabilities == nil {
			rec.Capabilities = []string{}
		}
		rec.Online = online != 0
		rec.Paused = paused != 0
		rec.SyncEnabled = syncEnabled != 0
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) GetCompanion(ctx context.Context, nodeID, companionID string) (CompanionRecord, error) {
	nodeID = strings.TrimSpace(nodeID)
	companionID = strings.TrimSpace(companionID)
	if nodeID != "" {
		rows, err := s.db.QueryContext(ctx, s.q(`
			SELECT companion_id, node_id, space_id, name, avatar, role_summary, capabilities_json, online, paused, recruitment_mode, sync_enabled, updated_at
			FROM office_bridge_companions WHERE node_id = ? AND companion_id = ?`), nodeID, companionID)
		if err != nil {
			return CompanionRecord{}, err
		}
		defer rows.Close()
		items, err := scanCompanionRows(rows)
		if err != nil {
			return CompanionRecord{}, err
		}
		if len(items) == 0 {
			return CompanionRecord{}, ErrCompanionNotFound
		}
		return items[0], nil
	}
	// Never silently pick LIMIT 1 when multiple nodes own the same companion_id!
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT companion_id, node_id, space_id, name, avatar, role_summary, capabilities_json, online, paused, recruitment_mode, sync_enabled, updated_at
		FROM office_bridge_companions WHERE companion_id = ? LIMIT 2`), companionID)
	if err != nil {
		return CompanionRecord{}, err
	}
	defer rows.Close()
	items, err := scanCompanionRows(rows)
	if err != nil {
		return CompanionRecord{}, err
	}
	if len(items) == 0 {
		return CompanionRecord{}, ErrCompanionNotFound
	}
	if len(items) > 1 {
		return CompanionRecord{}, ErrAmbiguousCompanion
	}
	return items[0], nil
}

func (s *Store) GetCompanionByNodeSpaceAndID(ctx context.Context, nodeID, spaceID, companionID string) (CompanionRecord, error) {
	nodeID = strings.TrimSpace(nodeID)
	spaceID = strings.TrimSpace(spaceID)
	companionID = strings.TrimSpace(companionID)
	if nodeID == "" {
		return s.GetCompanionBySpaceAndID(ctx, spaceID, companionID)
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT companion_id, node_id, space_id, name, avatar, role_summary, capabilities_json, online, paused, recruitment_mode, sync_enabled, updated_at
		FROM office_bridge_companions
		WHERE node_id = ? AND companion_id = ? AND (? = '' OR space_id = ?)`),
		nodeID, companionID, spaceID, spaceID,
	)
	if err != nil {
		return CompanionRecord{}, err
	}
	defer rows.Close()
	items, err := scanCompanionRows(rows)
	if err != nil {
		return CompanionRecord{}, err
	}
	if len(items) == 0 {
		return CompanionRecord{}, ErrCompanionNotFound
	}
	return items[0], nil
}

func (s *Store) GetCompanionBySpaceAndID(ctx context.Context, spaceID, companionID string) (CompanionRecord, error) {
	spaceID = strings.TrimSpace(spaceID)
	companionID = strings.TrimSpace(companionID)
	// Reject ambiguous multi-node same-companion_id matches instead of silently picking LIMIT 1.
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT companion_id, node_id, space_id, name, avatar, role_summary, capabilities_json, online, paused, recruitment_mode, sync_enabled, updated_at
		FROM office_bridge_companions
		WHERE companion_id = ? AND (? = '' OR space_id = ?)
		LIMIT 2`), companionID, spaceID, spaceID,
	)
	if err != nil {
		return CompanionRecord{}, err
	}
	defer rows.Close()
	items, err := scanCompanionRows(rows)
	if err != nil {
		return CompanionRecord{}, err
	}
	if len(items) == 0 {
		return CompanionRecord{}, ErrCompanionNotFound
	}
	if len(items) > 1 {
		return CompanionRecord{}, ErrAmbiguousCompanion
	}
	return items[0], nil
}

func (s *Store) FindCompanionByNodeSpaceAndName(ctx context.Context, nodeID, spaceID, name string) (CompanionRecord, error) {
	nodeID = strings.TrimSpace(nodeID)
	spaceID = strings.TrimSpace(spaceID)
	name = strings.TrimSpace(name)
	if nodeID == "" {
		return s.FindCompanionByName(ctx, spaceID, name)
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT companion_id, node_id, space_id, name, avatar, role_summary, capabilities_json, online, paused, recruitment_mode, sync_enabled, updated_at
		FROM office_bridge_companions
		WHERE node_id = ? AND lower(name) = lower(?) AND (? = '' OR space_id = ?) AND sync_enabled = 1
		LIMIT 2`), nodeID, name, spaceID, spaceID,
	)
	if err != nil {
		return CompanionRecord{}, err
	}
	defer rows.Close()
	items, err := scanCompanionRows(rows)
	if err != nil {
		return CompanionRecord{}, err
	}
	if len(items) == 0 {
		return CompanionRecord{}, ErrCompanionNotFound
	}
	if len(items) > 1 {
		return CompanionRecord{}, ErrAmbiguousCompanion
	}
	return items[0], nil
}

func (s *Store) FindCompanionByName(ctx context.Context, spaceID, name string) (CompanionRecord, error) {
	spaceID = strings.TrimSpace(spaceID)
	name = strings.TrimSpace(name)
	// Reject ambiguous multi-node same-name companions instead of silently picking LIMIT 1.
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT companion_id, node_id, space_id, name, avatar, role_summary, capabilities_json, online, paused, recruitment_mode, sync_enabled, updated_at
		FROM office_bridge_companions
		WHERE lower(name) = lower(?) AND (? = '' OR space_id = ?) AND sync_enabled = 1
		LIMIT 2`), name, spaceID, spaceID,
	)
	if err != nil {
		return CompanionRecord{}, err
	}
	defer rows.Close()
	items, err := scanCompanionRows(rows)
	if err != nil {
		return CompanionRecord{}, err
	}
	if len(items) == 0 {
		return CompanionRecord{}, ErrCompanionNotFound
	}
	if len(items) > 1 {
		return CompanionRecord{}, ErrAmbiguousCompanion
	}
	return items[0], nil
}

func (s *Store) ListCompanions(ctx context.Context, spaceID, nodeID string, includeDisabled bool) ([]CompanionRecord, error) {
	var spaceIDs []string
	if spaceID != "" {
		spaceIDs = []string{spaceID}
	}
	return s.ListCompanionsInSpaces(ctx, spaceIDs, nodeID, includeDisabled)
}

func (s *Store) ListCompanionsInSpaces(ctx context.Context, spaceIDs []string, nodeID string, includeDisabled bool) ([]CompanionRecord, error) {
	var conds []string
	var args []any
	if len(spaceIDs) > 0 {
		ph := make([]string, len(spaceIDs))
		for i, sid := range spaceIDs {
			ph[i] = "?"
			args = append(args, sid)
		}
		conds = append(conds, fmt.Sprintf("space_id IN (%s)", strings.Join(ph, ",")))
	}
	if nodeID != "" {
		conds = append(conds, "node_id = ?")
		args = append(args, nodeID)
	}
	if !includeDisabled {
		conds = append(conds, "sync_enabled = 1")
	}
	q := `SELECT companion_id, node_id, space_id, name, avatar, role_summary, capabilities_json, online, paused, recruitment_mode, sync_enabled, updated_at FROM office_bridge_companions`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY online DESC, name ASC"

	rows, err := s.db.QueryContext(ctx, s.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]CompanionRecord, 0)
	for rows.Next() {
		var rec CompanionRecord
		var capsJSON string
		var online, paused, syncEnabled int
		if err := rows.Scan(&rec.CompanionID, &rec.NodeID, &rec.SpaceID, &rec.Name, &rec.Avatar, &rec.RoleSummary, &capsJSON, &online, &paused, &rec.RecruitmentMode, &syncEnabled, &rec.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(capsJSON), &rec.Capabilities)
		if rec.Capabilities == nil {
			rec.Capabilities = []string{}
		}
		rec.Online = online != 0
		rec.Paused = paused != 0
		rec.SyncEnabled = syncEnabled != 0
		out = append(out, rec)
	}
	return out, rows.Err()
}

// --- Anti-TOCTOU Inline Diff Approvals (Schema v3) ---

type DiffApprovalRecord struct {
	ApprovalID             string
	SpaceID                string
	ChannelID              string
	ConversationID         string
	TopicID                string
	DispatchID             string
	NodeID                 string
	CompanionID            string
	WorkspaceID            string
	FilePath               string
	UnifiedDiff            string
	RiskLevel              string
	Summary                string
	BaseSHA256             string
	DiffSHA256             string
	ExpiresAt              int64
	Nonce                  string
	Decision               string
	DecidedBy              string
	DecidedAt              int64
	DecisionReason         string
	DecisionIdempotencyKey string
	DeliveredToNodeAt      int64
	ApplyStatus            string
	ApplyError             string
	CreatedAt              int64
	UpdatedAt              int64
}

func (r DiffApprovalRecord) ToDto() DiffApprovalDto {
	return DiffApprovalDto{
		ApprovalID:        r.ApprovalID,
		SpaceID:           r.SpaceID,
		ChannelID:         r.ChannelID,
		ConversationID:    r.ConversationID,
		TopicID:           r.TopicID,
		DispatchID:        r.DispatchID,
		NodeID:            r.NodeID,
		CompanionID:       r.CompanionID,
		WorkspaceID:       r.WorkspaceID,
		FilePath:          r.FilePath,
		UnifiedDiff:       r.UnifiedDiff,
		RiskLevel:         r.RiskLevel,
		Summary:           r.Summary,
		BaseSHA256:        r.BaseSHA256,
		DiffSHA256:        r.DiffSHA256,
		ExpiresAt:         r.ExpiresAt,
		Nonce:             r.Nonce,
		Decision:          r.Decision,
		DecidedBy:         r.DecidedBy,
		DecidedAt:         r.DecidedAt,
		DecisionReason:    r.DecisionReason,
		DeliveredToNodeAt: r.DeliveredToNodeAt,
		ApplyStatus:       r.ApplyStatus,
		ApplyError:        r.ApplyError,
		CreatedAt:         r.CreatedAt,
		UpdatedAt:         r.UpdatedAt,
	}
}

const diffApprovalSelectCols = `
	approval_id, space_id, channel_id, conversation_id, topic_id, dispatch_id, node_id, companion_id,
	workspace_id, file_path, unified_diff, risk_level, summary, base_sha256, diff_sha256, expires_at,
	nonce, decision, decided_by, decided_at, decision_reason, decision_idempotency_key,
	delivered_to_node_at, apply_status, apply_error, created_at, updated_at
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanDiffApproval(sc rowScanner) (DiffApprovalRecord, error) {
	var rec DiffApprovalRecord
	err := sc.Scan(
		&rec.ApprovalID, &rec.SpaceID, &rec.ChannelID, &rec.ConversationID, &rec.TopicID,
		&rec.DispatchID, &rec.NodeID, &rec.CompanionID, &rec.WorkspaceID, &rec.FilePath,
		&rec.UnifiedDiff, &rec.RiskLevel, &rec.Summary, &rec.BaseSHA256, &rec.DiffSHA256,
		&rec.ExpiresAt, &rec.Nonce, &rec.Decision, &rec.DecidedBy, &rec.DecidedAt,
		&rec.DecisionReason, &rec.DecisionIdempotencyKey, &rec.DeliveredToNodeAt,
		&rec.ApplyStatus, &rec.ApplyError, &rec.CreatedAt, &rec.UpdatedAt,
	)
	return rec, err
}

func (s *Store) InsertDiffApproval(ctx context.Context, rec DiffApprovalRecord) (bool, error) {
	if rec.Decision == "" {
		rec.Decision = "pending"
	}
	if rec.RiskLevel == "" {
		rec.RiskLevel = "medium"
	}
	res, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_diff_approvals (
			approval_id, space_id, channel_id, conversation_id, topic_id, dispatch_id, node_id, companion_id,
			workspace_id, file_path, unified_diff, risk_level, summary, base_sha256, diff_sha256, expires_at,
			nonce, decision, decided_by, decided_at, decision_reason, decision_idempotency_key,
			delivered_to_node_at, apply_status, apply_error, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(approval_id) DO NOTHING`),
		rec.ApprovalID, rec.SpaceID, rec.ChannelID, rec.ConversationID, rec.TopicID, rec.DispatchID, rec.NodeID, rec.CompanionID,
		rec.WorkspaceID, rec.FilePath, rec.UnifiedDiff, rec.RiskLevel, rec.Summary, rec.BaseSHA256, rec.DiffSHA256, rec.ExpiresAt,
		rec.Nonce, rec.Decision, rec.DecidedBy, rec.DecidedAt, rec.DecisionReason, rec.DecisionIdempotencyKey,
		rec.DeliveredToNodeAt, rec.ApplyStatus, rec.ApplyError, rec.CreatedAt, rec.UpdatedAt,
	)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

func (s *Store) GetDiffApproval(ctx context.Context, spaceID, approvalID string) (DiffApprovalRecord, error) {
	spaceID = strings.TrimSpace(spaceID)
	approvalID = strings.TrimSpace(approvalID)
	var row *sql.Row
	if spaceID != "" {
		row = s.db.QueryRowContext(ctx, s.q(`SELECT `+diffApprovalSelectCols+` FROM office_diff_approvals WHERE approval_id = ? AND space_id = ?`), approvalID, spaceID)
	} else {
		row = s.db.QueryRowContext(ctx, s.q(`SELECT `+diffApprovalSelectCols+` FROM office_diff_approvals WHERE approval_id = ?`), approvalID)
	}
	rec, err := scanDiffApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DiffApprovalRecord{}, ErrDiffApprovalNotFound
	}
	return rec, err
}

func (s *Store) ListDiffApprovals(ctx context.Context, spaceID, status, conversationID string, limit int) ([]DiffApprovalRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var conds []string
	var args []any
	if spaceID = strings.TrimSpace(spaceID); spaceID != "" {
		conds = append(conds, "space_id = ?")
		args = append(args, spaceID)
	}
	if status = strings.TrimSpace(status); status != "" && status != "all" {
		conds = append(conds, "decision = ?")
		args = append(args, status)
	}
	if conversationID = strings.TrimSpace(conversationID); conversationID != "" {
		conds = append(conds, "conversation_id = ?")
		args = append(args, conversationID)
	}
	q := `SELECT ` + diffApprovalSelectCols + ` FROM office_diff_approvals`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, s.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]DiffApprovalRecord, 0)
	for rows.Next() {
		rec, err := scanDiffApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// DecideDiffApprovalAtomic executes a single transactional conditional UPDATE
// (`WHERE approval_id = ? AND space_id = ? AND decision = 'pending' AND expires_at > ?`)
// guaranteeing that under arbitrary concurrency at most ONE caller wins `applied = true`.
func (s *Store) DecideDiffApprovalAtomic(
	ctx context.Context,
	spaceID, approvalID, decision, decidedBy, reason, idempotencyKey string,
	nowMs int64,
) (rec DiffApprovalRecord, applied bool, expired bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DiffApprovalRecord{}, false, false, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	res, err := tx.ExecContext(ctx, s.q(`
		UPDATE office_diff_approvals
		SET decision = ?, decided_by = ?, decided_at = ?, decision_reason = ?, decision_idempotency_key = ?, updated_at = ?
		WHERE approval_id = ? AND space_id = ? AND decision = 'pending' AND expires_at > ?`),
		decision, decidedBy, nowMs, reason, idempotencyKey, nowMs,
		approvalID, spaceID, nowMs,
	)
	if err != nil {
		return DiffApprovalRecord{}, false, false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return DiffApprovalRecord{}, false, false, err
	}

	if affected == 1 {
		row := tx.QueryRowContext(ctx, s.q(`SELECT `+diffApprovalSelectCols+` FROM office_diff_approvals WHERE approval_id = ? AND space_id = ?`), approvalID, spaceID)
		updated, scanErr := scanDiffApproval(row)
		if scanErr != nil {
			err = scanErr
			return DiffApprovalRecord{}, false, false, err
		}
		if commitErr := tx.Commit(); commitErr != nil {
			err = commitErr
			return DiffApprovalRecord{}, false, false, err
		}
		return updated, true, false, nil
	}

	// Zero rows updated: either missing, already decided, or expired.
	row := tx.QueryRowContext(ctx, s.q(`SELECT `+diffApprovalSelectCols+` FROM office_diff_approvals WHERE approval_id = ? AND space_id = ?`), approvalID, spaceID)
	existing, scanErr := scanDiffApproval(row)
	if errors.Is(scanErr, sql.ErrNoRows) {
		_ = tx.Rollback()
		return DiffApprovalRecord{}, false, false, ErrDiffApprovalNotFound
	}
	if scanErr != nil {
		err = scanErr
		return DiffApprovalRecord{}, false, false, err
	}

	if existing.Decision == "pending" && existing.ExpiresAt <= nowMs {
		_, _ = tx.ExecContext(ctx, s.q(`
			UPDATE office_diff_approvals
			SET decision = 'expired', updated_at = ?
			WHERE approval_id = ? AND space_id = ? AND decision = 'pending' AND expires_at <= ?`),
			nowMs, approvalID, spaceID, nowMs,
		)
		existing.Decision = "expired"
		existing.UpdatedAt = nowMs
		if commitErr := tx.Commit(); commitErr != nil {
			err = commitErr
			return DiffApprovalRecord{}, false, false, err
		}
		return existing, false, true, nil
	}

	_ = tx.Rollback()
	return existing, false, existing.Decision == "expired", nil
}

func (s *Store) MarkDiffApprovalDelivered(ctx context.Context, spaceID, approvalID string, deliveredAt int64) error {
	_, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_diff_approvals
		SET delivered_to_node_at = ?, updated_at = ?
		WHERE approval_id = ? AND space_id = ?`),
		deliveredAt, deliveredAt, approvalID, spaceID,
	)
	return err
}

func (s *Store) UpdateDiffApprovalApplyResult(ctx context.Context, nodeID, spaceID, approvalID, applyStatus, applyError string, nowMs int64) (DiffApprovalRecord, error) {
	res, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_diff_approvals
		SET apply_status = ?, apply_error = ?, updated_at = ?
		WHERE approval_id = ? AND space_id = ? AND node_id = ?`),
		applyStatus, applyError, nowMs, approvalID, spaceID, nodeID,
	)
	if err != nil {
		return DiffApprovalRecord{}, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return DiffApprovalRecord{}, ErrDiffApprovalNotFound
	}
	return s.GetDiffApproval(ctx, spaceID, approvalID)
}
