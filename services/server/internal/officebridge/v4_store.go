package officebridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
)

// Schema v4 migrations (Doc 02): SQLite & PostgreSQL dual-compatible.
var nodeV4Columns = []nodeColumnMigration{
	{Name: "ring", SQLiteDef: "TEXT NOT NULL DEFAULT 'office'", PostgresDef: "TEXT NOT NULL DEFAULT 'office'"},
	{Name: "probe_json", SQLiteDef: "TEXT NOT NULL DEFAULT '{}'", PostgresDef: "TEXT NOT NULL DEFAULT '{}'"},
	{Name: "provider_proxy_enabled", SQLiteDef: "INTEGER NOT NULL DEFAULT 0", PostgresDef: "INTEGER NOT NULL DEFAULT 0"},
	{Name: "tools_hand_json", SQLiteDef: "TEXT NOT NULL DEFAULT '[]'", PostgresDef: "TEXT NOT NULL DEFAULT '[]'"},
}

var threadRunColumns = []nodeColumnMigration{
	{Name: "run_id", SQLiteDef: "TEXT NOT NULL DEFAULT ''", PostgresDef: "TEXT NOT NULL DEFAULT ''"},
	{Name: "run_lease_expires_at", SQLiteDef: "BIGINT NOT NULL DEFAULT 0", PostgresDef: "BIGINT NOT NULL DEFAULT 0"},
}

const threadLeaseIndex = `CREATE INDEX IF NOT EXISTS idx_ob_thread_lease ON office_bridge_work_threads(run_lease_expires_at) WHERE status IN ('running', 'awaiting_gate');`

var bridgeV4Tables = []string{
	`CREATE TABLE IF NOT EXISTS office_bridge_node_workspaces (
		node_id TEXT NOT NULL,
		project_id TEXT NOT NULL,
		space_id TEXT NOT NULL,
		name TEXT NOT NULL,
		root_summary TEXT NOT NULL DEFAULT '',
		sync_enabled INTEGER NOT NULL DEFAULT 1,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (node_id, project_id)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_node_workspaces_space ON office_bridge_node_workspaces(space_id, sync_enabled);`,
	`CREATE TABLE IF NOT EXISTS office_bridge_node_modes (
		node_id TEXT NOT NULL,
		mode_version_id TEXT NOT NULL,
		space_id TEXT NOT NULL,
		slug TEXT NOT NULL,
		display_name TEXT NOT NULL,
		runtime_policy TEXT NOT NULL DEFAULT '',
		capabilities_json TEXT NOT NULL DEFAULT '[]',
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (node_id, mode_version_id)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_node_modes_space ON office_bridge_node_modes(space_id);`,
	`CREATE TABLE IF NOT EXISTS office_bridge_node_external_agents (
		node_id TEXT NOT NULL,
		agent_id TEXT NOT NULL,
		space_id TEXT NOT NULL,
		adapter_kind TEXT NOT NULL,
		display_name TEXT NOT NULL,
		version TEXT NOT NULL DEFAULT '',
		capabilities_json TEXT NOT NULL DEFAULT '[]',
		available INTEGER NOT NULL DEFAULT 1,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (node_id, agent_id)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_node_ext_agents_space ON office_bridge_node_external_agents(space_id, available);`,
	`CREATE TABLE IF NOT EXISTS office_bridge_work_threads (
		thread_id TEXT PRIMARY KEY,
		space_id TEXT NOT NULL,
		parent_conversation_id TEXT NOT NULL,
		root_message_id TEXT NOT NULL DEFAULT '',
		title TEXT NOT NULL,
		node_id TEXT NOT NULL,
		project_id TEXT NOT NULL,
		office_session_id TEXT NOT NULL DEFAULT '',
		executor_kind TEXT NOT NULL DEFAULT 'tinadec_mode',
		mode_version_id TEXT NOT NULL DEFAULT '',
		mode_slug TEXT NOT NULL DEFAULT '',
		external_agent_id TEXT NOT NULL DEFAULT '',
		actor_companion_id TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'active',
		archived INTEGER NOT NULL DEFAULT 0,
		archived_at BIGINT NOT NULL DEFAULT 0,
		created_by_user_id TEXT NOT NULL,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_work_threads_parent ON office_bridge_work_threads(parent_conversation_id, archived, updated_at DESC);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_work_threads_space ON office_bridge_work_threads(space_id, archived, updated_at DESC);`,
	`CREATE TABLE IF NOT EXISTS office_interaction_gates (
		gate_id TEXT PRIMARY KEY,
		space_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		thread_id TEXT NOT NULL DEFAULT '',
		dispatch_id TEXT NOT NULL,
		node_id TEXT NOT NULL,
		office_session_id TEXT NOT NULL DEFAULT '',
		gate_kind TEXT NOT NULL,
		title TEXT NOT NULL,
		summary TEXT NOT NULL DEFAULT '',
		payload_json TEXT NOT NULL DEFAULT '{}',
		nonce TEXT NOT NULL,
		expires_at BIGINT NOT NULL,
		decision TEXT NOT NULL DEFAULT 'pending',
		decision_payload_json TEXT NOT NULL DEFAULT '{}',
		decided_by_user_id TEXT NOT NULL DEFAULT '',
		decision_idempotency_key TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		decided_at BIGINT NOT NULL DEFAULT 0
	);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_gates_space_decision ON office_interaction_gates(space_id, decision, expires_at);`,
	`CREATE INDEX IF NOT EXISTS idx_ob_gates_pending_thread ON office_interaction_gates(thread_id) WHERE decision = 'pending';`,
}

// BuildPGNodeBusV4MigrationSQL returns the idempotent PostgreSQL DDL statements for schema v4.
func BuildPGNodeBusV4MigrationSQL() []string {
	stmts := make([]string, 0, len(nodeV4Columns)+len(bridgeV4Tables)+len(threadRunColumns)+1)
	for _, col := range nodeV4Columns {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE office_bridge_nodes ADD COLUMN IF NOT EXISTS %s %s;", col.Name, col.PostgresDef))
	}
	stmts = append(stmts, bridgeV4Tables...)
	for _, col := range threadRunColumns {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE office_bridge_work_threads ADD COLUMN IF NOT EXISTS %s %s;", col.Name, col.PostgresDef))
	}
	return append(stmts, threadLeaseIndex)
}

func (s *Store) migrateNodeV4(ctx context.Context) error {
	if s.isPostgres {
		for _, stmt := range BuildPGNodeBusV4MigrationSQL() {
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	}

	if err := s.addV4Columns(ctx, "office_bridge_nodes", nodeV4Columns); err != nil {
		return err
	}
	for _, stmt := range bridgeV4Tables {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if err := s.addV4Columns(ctx, "office_bridge_work_threads", threadRunColumns); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, threadLeaseIndex)
	return err
}

func (s *Store) addV4Columns(ctx context.Context, table string, columns []nodeColumnMigration) error {
	existing := make(map[string]bool)
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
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

	for _, col := range columns {
		if existing[col.Name] {
			continue
		}
		stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s;", table, col.Name, col.SQLiteDef)
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	return nil
}

// --- Node Manifest Metadata & Catalog Tables (Schema v4) ---

func (s *Store) UpdateNodeManifestMeta(ctx context.Context, nodeID, ring, probeJSON string, providerProxy bool, toolsHand []string, nowMs int64) error {
	if strings.TrimSpace(ring) == "" {
		ring = string(protocol.NodeRingOffice)
	}
	if strings.TrimSpace(probeJSON) == "" {
		probeJSON = "{}"
	}
	proxyInt := 0
	if providerProxy {
		proxyInt = 1
	}
	if toolsHand == nil {
		toolsHand = []string{}
	}
	thBytes, _ := json.Marshal(toolsHand)
	_, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_bridge_nodes
		SET ring = ?, probe_json = ?, provider_proxy_enabled = ?, tools_hand_json = ?, last_seen_at = ?, updated_at = ?
		WHERE node_id = ?`),
		ring, probeJSON, proxyInt, string(thBytes), nowMs, nowMs, nodeID,
	)
	return err
}

func (s *Store) SyncNodeWorkspaces(ctx context.Context, nodeID, spaceID string, full bool, incoming []protocol.NodeWorkspaceDto, nowMs int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if full {
		if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM office_bridge_node_workspaces WHERE node_id = ?`), nodeID); err != nil {
			return err
		}
	}
	for _, ws := range incoming {
		pid := strings.TrimSpace(ws.ProjectID)
		if pid == "" {
			continue
		}
		name := strings.TrimSpace(ws.Name)
		if name == "" {
			name = pid
		}
		syncInt := 0
		if ws.SyncEnabled {
			syncInt = 1
		}
		_, err := tx.ExecContext(ctx, s.q(`
			INSERT INTO office_bridge_node_workspaces (
				node_id, project_id, space_id, name, root_summary, sync_enabled, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(node_id, project_id) DO UPDATE SET
				space_id = excluded.space_id,
				name = excluded.name,
				root_summary = excluded.root_summary,
				sync_enabled = excluded.sync_enabled,
				updated_at = excluded.updated_at`),
			nodeID, pid, spaceID, name, strings.TrimSpace(ws.RootSummary), syncInt, nowMs,
		)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListNodeWorkspaces(ctx context.Context, spaceID, nodeID string) ([]protocol.NodeWorkspaceDto, error) {
	var conds []string
	var args []any
	if spaceID = strings.TrimSpace(spaceID); spaceID != "" {
		conds = append(conds, "space_id = ?")
		args = append(args, spaceID)
	}
	if nodeID = strings.TrimSpace(nodeID); nodeID != "" {
		conds = append(conds, "node_id = ?")
		args = append(args, nodeID)
	}
	q := `SELECT node_id, project_id, space_id, name, root_summary, sync_enabled, updated_at FROM office_bridge_node_workspaces`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY name ASC, project_id ASC"
	rows, err := s.db.QueryContext(ctx, s.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]protocol.NodeWorkspaceDto, 0)
	for rows.Next() {
		var dto protocol.NodeWorkspaceDto
		var se int
		if err := rows.Scan(&dto.NodeID, &dto.ProjectID, &dto.SpaceID, &dto.Name, &dto.RootSummary, &se, &dto.UpdatedAt); err != nil {
			return nil, err
		}
		dto.SyncEnabled = se != 0
		out = append(out, dto)
	}
	return out, rows.Err()
}

func (s *Store) SyncNodeModes(ctx context.Context, nodeID, spaceID string, full bool, incoming []protocol.NodeModeDto, nowMs int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if full {
		if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM office_bridge_node_modes WHERE node_id = ?`), nodeID); err != nil {
			return err
		}
	}
	for _, m := range incoming {
		mvid := strings.TrimSpace(m.ModeVersionID)
		if mvid == "" {
			continue
		}
		caps := m.Capabilities
		if caps == nil {
			caps = []string{}
		}
		capsJSON, _ := json.Marshal(caps)
		_, err := tx.ExecContext(ctx, s.q(`
			INSERT INTO office_bridge_node_modes (
				node_id, mode_version_id, space_id, slug, display_name, runtime_policy, capabilities_json, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(node_id, mode_version_id) DO UPDATE SET
				space_id = excluded.space_id,
				slug = excluded.slug,
				display_name = excluded.display_name,
				runtime_policy = excluded.runtime_policy,
				capabilities_json = excluded.capabilities_json,
				updated_at = excluded.updated_at`),
			nodeID, mvid, spaceID, strings.TrimSpace(m.Slug), strings.TrimSpace(m.DisplayName),
			strings.TrimSpace(m.RuntimePolicy), string(capsJSON), nowMs,
		)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListNodeModes(ctx context.Context, spaceID, nodeID string) ([]protocol.NodeModeDto, error) {
	var conds []string
	var args []any
	if spaceID = strings.TrimSpace(spaceID); spaceID != "" {
		conds = append(conds, "space_id = ?")
		args = append(args, spaceID)
	}
	if nodeID = strings.TrimSpace(nodeID); nodeID != "" {
		conds = append(conds, "node_id = ?")
		args = append(args, nodeID)
	}
	q := `SELECT node_id, mode_version_id, space_id, slug, display_name, runtime_policy, capabilities_json, updated_at FROM office_bridge_node_modes`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY slug ASC, mode_version_id ASC"
	rows, err := s.db.QueryContext(ctx, s.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]protocol.NodeModeDto, 0)
	for rows.Next() {
		var dto protocol.NodeModeDto
		var capsJSON string
		if err := rows.Scan(&dto.NodeID, &dto.ModeVersionID, &dto.SpaceID, &dto.Slug, &dto.DisplayName, &dto.RuntimePolicy, &capsJSON, &dto.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(capsJSON), &dto.Capabilities)
		if dto.Capabilities == nil {
			dto.Capabilities = []string{}
		}
		out = append(out, dto)
	}
	return out, rows.Err()
}

func (s *Store) SyncNodeExternalAgents(ctx context.Context, nodeID, spaceID string, full bool, incoming []protocol.NodeExternalAgentDto, nowMs int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if full {
		if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM office_bridge_node_external_agents WHERE node_id = ?`), nodeID); err != nil {
			return err
		}
	}
	for _, a := range incoming {
		aid := strings.TrimSpace(a.AgentID)
		if aid == "" {
			continue
		}
		kind := a.AdapterKind
		if !kind.Valid() {
			kind = protocol.ExternalAgentAdapterKindCliStdio
		}
		caps := a.Capabilities
		if caps == nil {
			caps = []string{}
		}
		capsJSON, _ := json.Marshal(caps)
		avail := 0
		if a.Available {
			avail = 1
		}
		_, err := tx.ExecContext(ctx, s.q(`
			INSERT INTO office_bridge_node_external_agents (
				node_id, agent_id, space_id, adapter_kind, display_name, version, capabilities_json, available, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(node_id, agent_id) DO UPDATE SET
				space_id = excluded.space_id,
				adapter_kind = excluded.adapter_kind,
				display_name = excluded.display_name,
				version = excluded.version,
				capabilities_json = excluded.capabilities_json,
				available = excluded.available,
				updated_at = excluded.updated_at`),
			nodeID, aid, spaceID, string(kind), strings.TrimSpace(a.DisplayName),
			strings.TrimSpace(a.Version), string(capsJSON), avail, nowMs,
		)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListNodeExternalAgents(ctx context.Context, spaceID, nodeID string) ([]protocol.NodeExternalAgentDto, error) {
	var conds []string
	var args []any
	if spaceID = strings.TrimSpace(spaceID); spaceID != "" {
		conds = append(conds, "space_id = ?")
		args = append(args, spaceID)
	}
	if nodeID = strings.TrimSpace(nodeID); nodeID != "" {
		conds = append(conds, "node_id = ?")
		args = append(args, nodeID)
	}
	q := `SELECT node_id, agent_id, space_id, adapter_kind, display_name, version, capabilities_json, available, updated_at FROM office_bridge_node_external_agents`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY display_name ASC, agent_id ASC"
	rows, err := s.db.QueryContext(ctx, s.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]protocol.NodeExternalAgentDto, 0)
	for rows.Next() {
		var dto protocol.NodeExternalAgentDto
		var kindStr, capsJSON string
		var avail int
		if err := rows.Scan(&dto.NodeID, &dto.AgentID, &dto.SpaceID, &kindStr, &dto.DisplayName, &dto.Version, &capsJSON, &avail, &dto.UpdatedAt); err != nil {
			return nil, err
		}
		dto.AdapterKind = protocol.ExternalAgentAdapterKind(kindStr)
		_ = json.Unmarshal([]byte(capsJSON), &dto.Capabilities)
		if dto.Capabilities == nil {
			dto.Capabilities = []string{}
		}
		dto.Available = avail != 0
		out = append(out, dto)
	}
	return out, rows.Err()
}

// --- Collapsible & Archivable Work Threads (Schema v4) ---

type WorkThreadRecord struct {
	runID                string
	runLeaseExpiresAt    int64
	ThreadID             string
	SpaceID              string
	ParentConversationID string
	RootMessageID        string
	Title                string
	NodeID               string
	ProjectID            string
	OfficeSessionID      string
	ExecutorKind         string
	ModeVersionID        string
	ModeSlug             string
	ExternalAgentID      string
	ActorCompanionID     string
	Status               string
	Archived             bool
	ArchivedAt           int64
	CreatedByUserID      string
	CreatedAt            int64
	UpdatedAt            int64
}

func (r WorkThreadRecord) ToDto() protocol.WorkThreadDto {
	dto := protocol.WorkThreadDto{
		ThreadID:             r.ThreadID,
		SpaceID:              r.SpaceID,
		ParentConversationID: r.ParentConversationID,
		Title:                r.Title,
		NodeID:               r.NodeID,
		ProjectID:            r.ProjectID,
		Status:               protocol.WorkThreadStatus(r.Status),
		Archived:             r.Archived,
		ArchivedAt:           r.ArchivedAt,
		CreatedByUserID:      r.CreatedByUserID,
		CreatedAt:            r.CreatedAt,
		UpdatedAt:            r.UpdatedAt,
	}
	if r.RootMessageID != "" {
		v := r.RootMessageID
		dto.RootMessageID = &v
	}
	if r.OfficeSessionID != "" {
		v := r.OfficeSessionID
		dto.OfficeSessionID = &v
	}
	if r.ExecutorKind != "" {
		v := protocol.SessionExecutorKind(r.ExecutorKind)
		dto.ExecutorKind = &v
	}
	if r.ModeVersionID != "" {
		v := r.ModeVersionID
		dto.ModeVersionID = &v
	}
	if r.ModeSlug != "" {
		v := r.ModeSlug
		dto.ModeSlug = &v
	}
	if r.ExternalAgentID != "" {
		v := r.ExternalAgentID
		dto.ExternalAgentID = &v
	}
	if r.ActorCompanionID != "" {
		v := r.ActorCompanionID
		dto.ActorCompanionID = &v
	}
	return dto
}

const workThreadSelectCols = `thread_id, space_id, parent_conversation_id, root_message_id, title, node_id, project_id, office_session_id, executor_kind, mode_version_id, mode_slug, external_agent_id, actor_companion_id, status, archived, archived_at, created_by_user_id, created_at, updated_at, run_id, run_lease_expires_at`

func scanWorkThread(sc rowScanner) (WorkThreadRecord, error) {
	var r WorkThreadRecord
	var arch int
	err := sc.Scan(
		&r.ThreadID, &r.SpaceID, &r.ParentConversationID, &r.RootMessageID, &r.Title,
		&r.NodeID, &r.ProjectID, &r.OfficeSessionID, &r.ExecutorKind,
		&r.ModeVersionID, &r.ModeSlug, &r.ExternalAgentID, &r.ActorCompanionID,
		&r.Status, &arch, &r.ArchivedAt, &r.CreatedByUserID, &r.CreatedAt, &r.UpdatedAt,
		&r.runID, &r.runLeaseExpiresAt,
	)
	if err != nil {
		return WorkThreadRecord{}, err
	}
	r.Archived = arch != 0
	return r, nil
}

func (s *Store) CreateWorkThread(ctx context.Context, rec WorkThreadRecord) error {
	if rec.Status == "" {
		rec.Status = string(protocol.WorkThreadStatusActive)
	}
	if rec.ExecutorKind == "" {
		rec.ExecutorKind = string(protocol.SessionExecutorKindTinadecMode)
	}
	arch := 0
	if rec.Archived {
		arch = 1
	}
	_, err := s.db.ExecContext(ctx, s.q(`
		INSERT INTO office_bridge_work_threads (
			thread_id, space_id, parent_conversation_id, root_message_id, title,
			node_id, project_id, office_session_id, executor_kind,
			mode_version_id, mode_slug, external_agent_id, actor_companion_id,
			status, archived, archived_at, created_by_user_id, created_at, updated_at, run_id, run_lease_expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		rec.ThreadID, rec.SpaceID, rec.ParentConversationID, rec.RootMessageID, rec.Title,
		rec.NodeID, rec.ProjectID, rec.OfficeSessionID, rec.ExecutorKind,
		rec.ModeVersionID, rec.ModeSlug, rec.ExternalAgentID, rec.ActorCompanionID,
		rec.Status, arch, rec.ArchivedAt, rec.CreatedByUserID, rec.CreatedAt, rec.UpdatedAt,
		rec.runID, rec.runLeaseExpiresAt,
	)
	return err
}

func (s *Store) GetWorkThread(ctx context.Context, threadID string) (WorkThreadRecord, error) {
	row := s.db.QueryRowContext(ctx, s.q(`SELECT `+workThreadSelectCols+` FROM office_bridge_work_threads WHERE thread_id = ?`), strings.TrimSpace(threadID))
	rec, err := scanWorkThread(row)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkThreadRecord{}, ErrWorkThreadNotFound
	}
	return rec, err
}

func (s *Store) ListWorkThreads(ctx context.Context, parentConversationID string, archivedFilter *bool) ([]WorkThreadRecord, error) {
	var conds []string
	var args []any
	conds = append(conds, "parent_conversation_id = ?")
	args = append(args, strings.TrimSpace(parentConversationID))
	if archivedFilter != nil {
		if *archivedFilter {
			conds = append(conds, "archived = 1")
		} else {
			conds = append(conds, "archived = 0")
		}
	}
	q := `SELECT ` + workThreadSelectCols + ` FROM office_bridge_work_threads WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY updated_at DESC, created_at DESC`
	rows, err := s.db.QueryContext(ctx, s.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkThreadRecord, 0)
	for rows.Next() {
		rec, err := scanWorkThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) ListWorkThreadsBySpace(ctx context.Context, spaceIDs []string, includeArchived bool) ([]WorkThreadRecord, error) {
	if len(spaceIDs) == 0 {
		return []WorkThreadRecord{}, nil
	}
	ph := make([]string, len(spaceIDs))
	args := make([]any, 0, len(spaceIDs))
	for i, sid := range spaceIDs {
		ph[i] = "?"
		args = append(args, sid)
	}
	q := `SELECT ` + workThreadSelectCols + ` FROM office_bridge_work_threads WHERE space_id IN (` + strings.Join(ph, ",") + `)`
	if !includeArchived {
		q += ` AND archived = 0`
	}
	q += ` ORDER BY updated_at DESC`
	rows, err := s.db.QueryContext(ctx, s.q(q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkThreadRecord, 0)
	for rows.Next() {
		rec, err := scanWorkThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) beginWorkThreadRun(ctx context.Context, rec WorkThreadRecord, previousUpdate int64) error {
	res, err := s.db.ExecContext(ctx, s.q(`UPDATE office_bridge_work_threads
		SET status = 'running', updated_at = ?, executor_kind = ?, mode_version_id = ?, mode_slug = ?, external_agent_id = ?, actor_companion_id = ?,
		    run_id = ?, run_lease_expires_at = ?
		WHERE thread_id = ? AND updated_at = ? AND archived = 0 AND status NOT IN ('running', 'awaiting_gate')`),
		rec.UpdatedAt, rec.ExecutorKind, rec.ModeVersionID, rec.ModeSlug, rec.ExternalAgentID, rec.ActorCompanionID,
		rec.runID, rec.runLeaseExpiresAt, rec.ThreadID, previousUpdate)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return NewBridgeError(409, "work_thread_busy", "Work thread already has an active dispatch")
	}
	return err
}

const workRunLeaseMs = int64(protocol.WireProtocolDefaultLeaseSec) * 1000

// A pre-migration busy thread has no lease. Allow one lease from its last
// activity before reclaiming it; never use updated_at as a run identity.
const expiredWorkRun = `run_lease_expires_at <= ? AND (run_lease_expires_at > 0 OR updated_at <= ?)`

func checkWorkRun(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrDispatchNotFound
	}
	return err
}

func (s *Store) renewWorkRun(ctx context.Context, threadID, runID string, expiresAt int64) error {
	return checkWorkRun(s.db.ExecContext(ctx, s.q(`UPDATE office_bridge_work_threads
		SET run_lease_expires_at = CASE WHEN run_lease_expires_at < ? THEN ? ELSE run_lease_expires_at END
		WHERE thread_id = ? AND run_id = ? AND status IN ('running', 'awaiting_gate')`), expiresAt, expiresAt, threadID, runID))
}

func (s *Store) updateLiveThreadStatus(ctx context.Context, threadID, runID string, status protocol.WorkThreadStatus, officeSessionID string, nowMs int64) error {
	return checkWorkRun(s.db.ExecContext(ctx, s.q(`UPDATE office_bridge_work_threads
		SET status = COALESCE(NULLIF(?, ''), status), office_session_id = COALESCE(NULLIF(?, ''), office_session_id), updated_at = ?
		WHERE thread_id = ? AND run_id = ? AND status IN ('running', 'awaiting_gate', 'active')`), status, officeSessionID, nowMs, threadID, runID))
}

// All terminal paths fence on the dispatch ID. Expiry also competes with a
// concurrent owner's renewal; losing either race must not invalidate its gates.
func (s *Store) finishWorkRun(ctx context.Context, threadID, runID string, status protocol.WorkThreadStatus, officeSessionID string, nowMs int64, expiredOnly bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := `UPDATE office_bridge_work_threads SET status = ?, run_id = '', run_lease_expires_at = 0,
		office_session_id = COALESCE(NULLIF(?, ''), office_session_id), updated_at = ?
		WHERE thread_id = ? AND run_id = ? AND status IN ('running', 'awaiting_gate')`
	args := []any{status, officeSessionID, nowMs, threadID, runID}
	if expiredOnly {
		q += ` AND ` + expiredWorkRun
		args = append(args, nowMs, nowMs-workRunLeaseMs)
	}
	if err := checkWorkRun(tx.ExecContext(ctx, s.q(q), args...)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, s.q(`UPDATE office_interaction_gates SET decision = 'expired', decided_at = ?
		WHERE thread_id = ? AND decision = 'pending'`), nowMs, threadID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) expireWorkRuns(ctx context.Context, nowMs int64) error {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT thread_id, run_id FROM office_bridge_work_threads
		WHERE status IN ('running', 'awaiting_gate') AND `+expiredWorkRun), nowMs, nowMs-workRunLeaseMs)
	if err != nil {
		return err
	}
	var expired []struct{ threadID, runID string }
	for rows.Next() {
		var run struct{ threadID, runID string }
		if err := rows.Scan(&run.threadID, &run.runID); err != nil {
			rows.Close()
			return err
		}
		expired = append(expired, run)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, run := range expired {
		err := s.finishWorkRun(ctx, run.threadID, run.runID, protocol.WorkThreadStatusFailed, "", nowMs, true)
		if err != nil && !errors.Is(err, ErrDispatchNotFound) {
			return err
		}
	}
	return nil
}

func (s *Store) SetWorkThreadArchived(ctx context.Context, threadID string, archived bool, nowMs int64) (WorkThreadRecord, error) {
	arch := 0
	var archAt int64
	if archived {
		arch = 1
		archAt = nowMs
	}
	res, err := s.db.ExecContext(ctx, s.q(`
		UPDATE office_bridge_work_threads
		SET archived = ?, archived_at = ?, updated_at = ?
		WHERE thread_id = ?`),
		arch, archAt, nowMs, strings.TrimSpace(threadID),
	)
	if err != nil {
		return WorkThreadRecord{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return WorkThreadRecord{}, ErrWorkThreadNotFound
	}
	return s.GetWorkThread(ctx, threadID)
}

// --- Unified Interaction Gates (Schema v4, Anti-TOCTOU) ---

type InteractionGateRecord struct {
	GateID                 string
	SpaceID                string
	ConversationID         string
	ThreadID               string
	DispatchID             string
	NodeID                 string
	OfficeSessionID        string
	GateKind               string
	Title                  string
	Summary                string
	PayloadJSON            string
	Nonce                  string
	ExpiresAt              int64
	Decision               string
	DecisionPayloadJSON    string
	DecidedByUserID        string
	DecisionIdempotencyKey string
	CreatedAt              int64
	DecidedAt              int64
}

func (r InteractionGateRecord) ToDto() protocol.InteractionGateDto {
	payload := map[string]json.RawMessage{}
	if strings.TrimSpace(r.PayloadJSON) != "" {
		_ = json.Unmarshal([]byte(r.PayloadJSON), &payload)
	}
	if payload == nil {
		payload = map[string]json.RawMessage{}
	}
	var decPayload map[string]json.RawMessage
	if strings.TrimSpace(r.DecisionPayloadJSON) != "" && strings.TrimSpace(r.DecisionPayloadJSON) != "{}" {
		_ = json.Unmarshal([]byte(r.DecisionPayloadJSON), &decPayload)
	}
	dto := protocol.InteractionGateDto{
		GateID:              r.GateID,
		SpaceID:             r.SpaceID,
		ConversationID:      r.ConversationID,
		DispatchID:          r.DispatchID,
		NodeID:              r.NodeID,
		GateKind:            protocol.InteractionGateKind(r.GateKind),
		Title:               r.Title,
		PayloadJSON:         payload,
		Nonce:               r.Nonce,
		ExpiresAt:           r.ExpiresAt,
		Decision:            protocol.InteractionGateDecision(r.Decision),
		DecisionPayloadJSON: decPayload,
		CreatedAt:           r.CreatedAt,
		DecidedAt:           r.DecidedAt,
	}
	if r.ThreadID != "" {
		v := r.ThreadID
		dto.ThreadID = &v
	}
	if r.OfficeSessionID != "" {
		v := r.OfficeSessionID
		dto.OfficeSessionID = &v
	}
	if r.Summary != "" {
		v := r.Summary
		dto.Summary = &v
	}
	if r.DecidedByUserID != "" {
		v := r.DecidedByUserID
		dto.DecidedByUserID = &v
	}
	if r.DecisionIdempotencyKey != "" {
		v := r.DecisionIdempotencyKey
		dto.DecisionIdempotencyKey = &v
	}
	return dto
}

const interactionGateSelectCols = `gate_id, space_id, conversation_id, thread_id, dispatch_id, node_id, office_session_id, gate_kind, title, summary, payload_json, nonce, expires_at, decision, decision_payload_json, decided_by_user_id, decision_idempotency_key, created_at, decided_at`

func scanInteractionGate(sc rowScanner) (InteractionGateRecord, error) {
	var r InteractionGateRecord
	err := sc.Scan(
		&r.GateID, &r.SpaceID, &r.ConversationID, &r.ThreadID, &r.DispatchID,
		&r.NodeID, &r.OfficeSessionID, &r.GateKind, &r.Title, &r.Summary,
		&r.PayloadJSON, &r.Nonce, &r.ExpiresAt, &r.Decision, &r.DecisionPayloadJSON,
		&r.DecidedByUserID, &r.DecisionIdempotencyKey, &r.CreatedAt, &r.DecidedAt,
	)
	return r, err
}

func (s *Store) InsertInteractionGate(ctx context.Context, rec InteractionGateRecord) (bool, error) {
	if rec.Decision == "" {
		rec.Decision = string(protocol.InteractionGateDecisionPending)
	}
	if strings.TrimSpace(rec.PayloadJSON) == "" {
		rec.PayloadJSON = "{}"
	}
	if strings.TrimSpace(rec.DecisionPayloadJSON) == "" {
		rec.DecisionPayloadJSON = "{}"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Serialize gate creation with completion and recovery on the thread row.
	if rec.ThreadID != "" {
		if err := checkWorkRun(tx.ExecContext(ctx, s.q(`UPDATE office_bridge_work_threads
			SET status = 'awaiting_gate', office_session_id = COALESCE(NULLIF(?, ''), office_session_id), updated_at = ?
			WHERE thread_id = ? AND run_id = ? AND status IN ('running', 'awaiting_gate', 'active')`),
			rec.OfficeSessionID, rec.CreatedAt, rec.ThreadID, rec.DispatchID)); err != nil {
			return false, err
		}
	}
	res, err := tx.ExecContext(ctx, s.q(`
		INSERT INTO office_interaction_gates (
			gate_id, space_id, conversation_id, thread_id, dispatch_id, node_id, office_session_id,
			gate_kind, title, summary, payload_json, nonce, expires_at, decision,
			decision_payload_json, decided_by_user_id, decision_idempotency_key, created_at, decided_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(gate_id) DO NOTHING`),
		rec.GateID, rec.SpaceID, rec.ConversationID, rec.ThreadID, rec.DispatchID, rec.NodeID, rec.OfficeSessionID,
		rec.GateKind, rec.Title, rec.Summary, rec.PayloadJSON, rec.Nonce, rec.ExpiresAt, rec.Decision,
		rec.DecisionPayloadJSON, rec.DecidedByUserID, rec.DecisionIdempotencyKey, rec.CreatedAt, rec.DecidedAt,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) GetInteractionGate(ctx context.Context, gateID string) (InteractionGateRecord, error) {
	row := s.db.QueryRowContext(ctx, s.q(`SELECT `+interactionGateSelectCols+` FROM office_interaction_gates WHERE gate_id = ?`), strings.TrimSpace(gateID))
	rec, err := scanInteractionGate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return InteractionGateRecord{}, ErrGateNotFound
	}
	return rec, err
}

func (s *Store) ListInteractionGates(ctx context.Context, spaceID, decision, conversationID string, limit int) ([]InteractionGateRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var conds []string
	var args []any
	if spaceID = strings.TrimSpace(spaceID); spaceID != "" {
		conds = append(conds, "space_id = ?")
		args = append(args, spaceID)
	}
	if decision = strings.TrimSpace(decision); decision != "" && decision != "all" {
		conds = append(conds, "decision = ?")
		args = append(args, decision)
	}
	if conversationID = strings.TrimSpace(conversationID); conversationID != "" {
		conds = append(conds, "conversation_id = ?")
		args = append(args, conversationID)
	}
	q := `SELECT ` + interactionGateSelectCols + ` FROM office_interaction_gates`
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
	out := make([]InteractionGateRecord, 0)
	for rows.Next() {
		rec, err := scanInteractionGate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// DecideInteractionGateAtomic executes a transactional conditional UPDATE
// (`WHERE gate_id = ? AND decision = 'pending' AND expires_at > ?`) guaranteeing
// at most ONE winning decision under arbitrary concurrency (anti-TOCTOU).
func (s *Store) DecideInteractionGateAtomic(
	ctx context.Context,
	gateID, decision, decisionPayloadJSON, decidedBy, idempotencyKey string,
	nowMs int64,
) (rec InteractionGateRecord, applied bool, expired bool, err error) {
	if strings.TrimSpace(decisionPayloadJSON) == "" {
		decisionPayloadJSON = "{}"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return InteractionGateRecord{}, false, false, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	res, err := tx.ExecContext(ctx, s.q(`
		UPDATE office_interaction_gates
		SET decision = ?, decision_payload_json = ?, decided_by_user_id = ?, decision_idempotency_key = ?, decided_at = ?
		WHERE gate_id = ? AND decision = 'pending' AND expires_at > ?`),
		decision, decisionPayloadJSON, decidedBy, idempotencyKey, nowMs,
		gateID, nowMs,
	)
	if err != nil {
		return InteractionGateRecord{}, false, false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return InteractionGateRecord{}, false, false, err
	}
	if affected == 1 {
		row := tx.QueryRowContext(ctx, s.q(`SELECT `+interactionGateSelectCols+` FROM office_interaction_gates WHERE gate_id = ?`), gateID)
		updated, scanErr := scanInteractionGate(row)
		if scanErr != nil {
			err = scanErr
			return InteractionGateRecord{}, false, false, err
		}
		if commitErr := tx.Commit(); commitErr != nil {
			err = commitErr
			return InteractionGateRecord{}, false, false, err
		}
		return updated, true, false, nil
	}

	row := tx.QueryRowContext(ctx, s.q(`SELECT `+interactionGateSelectCols+` FROM office_interaction_gates WHERE gate_id = ?`), gateID)
	existing, scanErr := scanInteractionGate(row)
	if errors.Is(scanErr, sql.ErrNoRows) {
		_ = tx.Rollback()
		return InteractionGateRecord{}, false, false, ErrGateNotFound
	}
	if scanErr != nil {
		err = scanErr
		return InteractionGateRecord{}, false, false, err
	}

	if existing.Decision == string(protocol.InteractionGateDecisionPending) && existing.ExpiresAt <= nowMs {
		_, _ = tx.ExecContext(ctx, s.q(`
			UPDATE office_interaction_gates
			SET decision = 'expired', decided_at = ?
			WHERE gate_id = ? AND decision = 'pending' AND expires_at <= ?`),
			nowMs, gateID, nowMs,
		)
		existing.Decision = string(protocol.InteractionGateDecisionExpired)
		existing.DecidedAt = nowMs
		if commitErr := tx.Commit(); commitErr != nil {
			err = commitErr
			return InteractionGateRecord{}, false, false, err
		}
		return existing, false, true, nil
	}

	_ = tx.Rollback()
	return existing, false, existing.Decision == string(protocol.InteractionGateDecisionExpired), nil
}
