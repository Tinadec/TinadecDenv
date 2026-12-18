package work

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"tinadec.dev/denv/server/internal/protocol"
)

// WorkItemDeliveryFields captures the Doc 06 delivery/project columns added onto work_items.
type WorkItemDeliveryFields struct {
	ProjectID        string
	LinkedThreadID   string
	GitBranch        string
	PRURL            string
	CIStatus         string
	AcceptanceStatus string
}

var workItemDeliveryColumns = []struct {
	Name string
	Def  string
}{
	{Name: "project_id", Def: "TEXT NOT NULL DEFAULT ''"},
	{Name: "linked_thread_id", Def: "TEXT NOT NULL DEFAULT ''"},
	{Name: "git_branch", Def: "TEXT NOT NULL DEFAULT ''"},
	{Name: "pr_url", Def: "TEXT NOT NULL DEFAULT ''"},
	{Name: "ci_status", Def: "TEXT NOT NULL DEFAULT ''"},
	{Name: "acceptance_status", Def: "TEXT NOT NULL DEFAULT ''"},
}

var projectSchemaTables = []string{
	`CREATE TABLE IF NOT EXISTS projects (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		space_id TEXT NOT NULL,
		slug TEXT NOT NULL,
		name TEXT NOT NULL,
		description_md TEXT NOT NULL DEFAULT '',
		default_node_id TEXT NOT NULL DEFAULT '',
		default_mode_slug TEXT NOT NULL DEFAULT 'team',
		workflow_config_json TEXT NOT NULL DEFAULT '{}',
		archived INTEGER NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_projects_channel_space ON projects(channel_id, space_id, archived);`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_projects_channel_slug ON projects(channel_id, slug);`,
	`CREATE TABLE IF NOT EXISTS project_scm_bindings (
		id TEXT PRIMARY KEY,
		project_id TEXT NOT NULL,
		channel_id TEXT NOT NULL,
		provider TEXT NOT NULL,
		base_url TEXT NOT NULL,
		repo_full_name TEXT NOT NULL,
		credential_ref TEXT NOT NULL,
		credential_enc TEXT NOT NULL DEFAULT '',
		sync_issues INTEGER NOT NULL DEFAULT 1,
		sync_prs INTEGER NOT NULL DEFAULT 1,
		sync_ci INTEGER NOT NULL DEFAULT 1,
		webhook_secret_ref TEXT NOT NULL DEFAULT '',
		webhook_secret_enc TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_project_scm_bindings_project ON project_scm_bindings(project_id);`,
	`CREATE TABLE IF NOT EXISTS project_autopilot_rules (
		id TEXT PRIMARY KEY,
		project_id TEXT NOT NULL,
		channel_id TEXT NOT NULL,
		name TEXT NOT NULL,
		trigger_kind TEXT NOT NULL,
		trigger_config_json TEXT NOT NULL DEFAULT '{}',
		target_node_id TEXT NOT NULL DEFAULT '',
		target_mode_slug TEXT NOT NULL DEFAULT 'team',
		target_squad_id TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 1,
		last_triggered_at BIGINT NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_project_autopilot_rules_project ON project_autopilot_rules(project_id, enabled);`,
	`CREATE TABLE IF NOT EXISTS work_dispatch_queue (
		dispatch_id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		project_id TEXT NOT NULL,
		work_item_id TEXT NOT NULL DEFAULT '',
		thread_id TEXT NOT NULL DEFAULT '',
		node_id TEXT NOT NULL DEFAULT '',
		mode_slug TEXT NOT NULL DEFAULT 'team',
		squad_id TEXT NOT NULL DEFAULT '',
		worktree_path TEXT NOT NULL DEFAULT '',
		git_branch TEXT NOT NULL DEFAULT '',
		pr_url TEXT NOT NULL DEFAULT '',
		ci_status TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'queued',
		attempts INTEGER NOT NULL DEFAULT 0,
		max_attempts INTEGER NOT NULL DEFAULT 3,
		lease_owner TEXT NOT NULL DEFAULT '',
		lease_expires_at BIGINT NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		evidence_json TEXT NOT NULL DEFAULT '{}',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_work_dispatch_queue_proj_status ON work_dispatch_queue(channel_id, project_id, status, updated_at DESC);`,
}

// BuildPGProjectSchemaSQL returns the idempotent PostgreSQL DDL statements for Projects,
// SCM Bindings, Autopilot Rules, Dispatch Queue, and work_items delivery columns (Doc 06).
func BuildPGProjectSchemaSQL() []string {
	stmts := make([]string, 0, len(projectSchemaTables)+len(workItemDeliveryColumns)+1)
	stmts = append(stmts, projectSchemaTables...)
	for _, col := range workItemDeliveryColumns {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE work_items ADD COLUMN IF NOT EXISTS %s %s;", col.Name, col.Def))
	}
	stmts = append(stmts, `CREATE INDEX IF NOT EXISTS idx_work_items_project ON work_items(channel_id, project_id);`)
	return stmts
}

type workDBHandle struct {
	db         *sql.DB
	isPostgres bool
	owned      bool
}

func (h *workDBHandle) q(query string) string {
	if !h.isPostgres {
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

func (s *Service) projectDB() *workDBHandle {
	s.projDBMu.Lock()
	defer s.projDBMu.Unlock()
	if s.projDB != nil {
		return s.projDB
	}
	if sq, ok := s.store.(interface{ DB() *sql.DB }); ok && sq.DB() != nil {
		s.projDB = &workDBHandle{db: sq.DB(), isPostgres: false, owned: false}
		return s.projDB
	}
	if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		s.projDB = &workDBHandle{db: stdlib.OpenDBFromPool(pg.Pool()), isPostgres: true, owned: true}
		return s.projDB
	}
	return nil
}

// EnsureProjectSchema idempotently creates the Doc 06 tables and work_items delivery columns
// on both SQLite and PostgreSQL.
func (s *Service) EnsureProjectSchema(ctx context.Context) error {
	h := s.projectDB()
	if h == nil {
		return nil
	}
	s.schemaOnce.Do(func() {
		if h.isPostgres {
			for _, stmt := range BuildPGProjectSchemaSQL() {
				if _, err := h.db.ExecContext(ctx, stmt); err != nil {
					s.schemaErr = fmt.Errorf("work: migrate PG project schema: %w", err)
					return
				}
			}
			return
		}
		for _, stmt := range projectSchemaTables {
			if _, err := h.db.ExecContext(ctx, stmt); err != nil {
				s.schemaErr = fmt.Errorf("work: migrate SQLite project schema: %w", err)
				return
			}
		}
		// Add work_items delivery columns idempotently on SQLite.
		existing := make(map[string]bool)
		rows, err := h.db.QueryContext(ctx, `PRAGMA table_info(work_items)`)
		if err == nil {
			for rows.Next() {
				var cid int
				var name, colType string
				var notNull, pk int
				var dflt sql.NullString
				if rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk) == nil {
					existing[strings.ToLower(strings.TrimSpace(name))] = true
				}
			}
			rows.Close()
			if len(existing) > 0 {
				for _, col := range workItemDeliveryColumns {
					if existing[col.Name] {
						continue
					}
					stmt := fmt.Sprintf("ALTER TABLE work_items ADD COLUMN %s %s;", col.Name, col.Def)
					if _, err := h.db.ExecContext(ctx, stmt); err != nil {
						s.schemaErr = fmt.Errorf("work: alter work_items.%s: %w", col.Name, err)
						return
					}
				}
				_, _ = h.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_work_items_project ON work_items(channel_id, project_id);`)
			}
		}
	})
	return s.schemaErr
}

// --- Secret sealing for project_scm_bindings credentials (no plaintext stored) ---

func (s *Service) sealProjectSecret(channelID, plaintext string) (string, error) {
	if strings.TrimSpace(plaintext) == "" {
		return "", nil
	}
	key := s.projectSecretKey()
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), []byte("work_scm:"+channelID))
	return "v1:" + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (s *Service) projectSecretKey() []byte {
	s.projKeyMu.Lock()
	defer s.projKeyMu.Unlock()
	if len(s.projKey) == 32 {
		return s.projKey
	}
	if len(s.encKeyInput) > 0 {
		sum := sha256.Sum256(s.encKeyInput)
		s.projKey = sum[:]
		return s.projKey
	}
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	s.projKey = buf
	return s.projKey
}

// --- WorkItem delivery fields persistence & hydration ---

func (s *Service) persistWorkItemDeliveryFields(ctx context.Context, channelID, workItemID string, patch WorkItemDeliveryPatch) error {
	if !patch.hasAny() {
		return nil
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return err
	}
	h := s.projectDB()
	if h == nil {
		return nil
	}
	var sets []string
	var args []any
	if patch.ProjectID != nil {
		sets = append(sets, "project_id = ?")
		args = append(args, strings.TrimSpace(*patch.ProjectID))
	}
	if patch.LinkedThreadID != nil {
		sets = append(sets, "linked_thread_id = ?")
		args = append(args, strings.TrimSpace(*patch.LinkedThreadID))
	}
	if patch.GitBranch != nil {
		sets = append(sets, "git_branch = ?")
		args = append(args, strings.TrimSpace(*patch.GitBranch))
	}
	if patch.PRURL != nil {
		sets = append(sets, "pr_url = ?")
		args = append(args, strings.TrimSpace(*patch.PRURL))
	}
	if patch.CIStatus != nil {
		sets = append(sets, "ci_status = ?")
		args = append(args, strings.TrimSpace(string(*patch.CIStatus)))
	}
	if patch.AcceptanceStatus != nil {
		sets = append(sets, "acceptance_status = ?")
		args = append(args, strings.TrimSpace(string(*patch.AcceptanceStatus)))
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, channelID, workItemID)
	q := `UPDATE work_items SET ` + strings.Join(sets, ", ") + ` WHERE channel_id = ? AND id = ?`
	_, err := h.db.ExecContext(ctx, h.q(q), args...)
	return err
}

type WorkItemDeliveryPatch struct {
	ProjectID        *string
	LinkedThreadID   *string
	GitBranch        *string
	PRURL            *string
	CIStatus         *protocol.WorkItemCiStatus
	AcceptanceStatus *protocol.WorkItemAcceptanceStatus
}

func (p WorkItemDeliveryPatch) hasAny() bool {
	return p.ProjectID != nil || p.LinkedThreadID != nil || p.GitBranch != nil || p.PRURL != nil || p.CIStatus != nil || p.AcceptanceStatus != nil
}

func (s *Service) hydrateWorkItemDelivery(ctx context.Context, channelID string, dto *protocol.WorkItemDto) {
	if dto == nil {
		return
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return
	}
	h := s.projectDB()
	if h == nil {
		return
	}
	var f WorkItemDeliveryFields
	err := h.db.QueryRowContext(ctx, h.q(`
		SELECT COALESCE(project_id, ''), COALESCE(linked_thread_id, ''), COALESCE(git_branch, ''),
		       COALESCE(pr_url, ''), COALESCE(ci_status, ''), COALESCE(acceptance_status, '')
		FROM work_items WHERE channel_id = ? AND id = ?`),
		channelID, dto.ID,
	).Scan(&f.ProjectID, &f.LinkedThreadID, &f.GitBranch, &f.PRURL, &f.CIStatus, &f.AcceptanceStatus)
	if err != nil {
		return
	}
	applyDeliveryFieldsToDto(dto, f)
}

func (s *Service) hydrateWorkItemsDeliveryBatch(ctx context.Context, channelID string, items []protocol.WorkItemDto) {
	if len(items) == 0 {
		return
	}
	if err := s.EnsureProjectSchema(ctx); err != nil {
		return
	}
	h := s.projectDB()
	if h == nil {
		return
	}
	rows, err := h.db.QueryContext(ctx, h.q(`
		SELECT id, COALESCE(project_id, ''), COALESCE(linked_thread_id, ''), COALESCE(git_branch, ''),
		       COALESCE(pr_url, ''), COALESCE(ci_status, ''), COALESCE(acceptance_status, '')
		FROM work_items WHERE channel_id = ?`), channelID)
	if err != nil {
		return
	}
	defer rows.Close()
	byID := make(map[string]WorkItemDeliveryFields, len(items))
	for rows.Next() {
		var id string
		var f WorkItemDeliveryFields
		if rows.Scan(&id, &f.ProjectID, &f.LinkedThreadID, &f.GitBranch, &f.PRURL, &f.CIStatus, &f.AcceptanceStatus) == nil {
			byID[id] = f
		}
	}
	for i := range items {
		if f, ok := byID[items[i].ID]; ok {
			applyDeliveryFieldsToDto(&items[i], f)
		}
	}
}

func applyDeliveryFieldsToDto(dto *protocol.WorkItemDto, f WorkItemDeliveryFields) {
	if f.ProjectID != "" {
		v := f.ProjectID
		dto.ProjectID = &v
	}
	if f.LinkedThreadID != "" {
		v := f.LinkedThreadID
		dto.LinkedThreadID = &v
	}
	if f.GitBranch != "" {
		v := f.GitBranch
		dto.GitBranch = &v
	}
	if f.PRURL != "" {
		v := f.PRURL
		dto.PRURL = &v
	}
	if f.CIStatus != "" {
		v := protocol.WorkItemCiStatus(f.CIStatus)
		dto.CIStatus = &v
	}
	if f.AcceptanceStatus != "" {
		v := protocol.WorkItemAcceptanceStatus(f.AcceptanceStatus)
		dto.AcceptanceStatus = &v
	}
}

func marshalJSONMap(m map[string]json.RawMessage) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil || len(b) == 0 || string(b) == "null" {
		return "{}"
	}
	return string(b)
}

func unmarshalJSONMap(raw string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	if out == nil {
		out = map[string]json.RawMessage{}
	}
	return out
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "duplicate key")
}

func strPtrOrNil(v string) *string {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	return &v
}

func derefStrOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func boolToIntVal(b bool) int {
	if b {
		return 1
	}
	return 0
}

var _ = errors.Is
