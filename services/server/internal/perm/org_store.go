package perm

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"tinadec.dev/denv/server/internal/protocol"
)

var orgSchemaTables = []string{
	`CREATE TABLE IF NOT EXISTS departments (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		parent_id TEXT NOT NULL DEFAULT '',
		name TEXT NOT NULL,
		slug TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		visibility_mode TEXT NOT NULL DEFAULT 'standard',
		allow_parent_lead_inherit INTEGER NOT NULL DEFAULT 1,
		sort_order INTEGER NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_departments_chan_parent ON departments(channel_id, parent_id, sort_order);`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_departments_chan_slug ON departments(channel_id, slug);`,
	`CREATE TABLE IF NOT EXISTS department_members (
		channel_id TEXT NOT NULL,
		department_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT 'member',
		is_primary INTEGER NOT NULL DEFAULT 0,
		title TEXT NOT NULL DEFAULT '',
		joined_at BIGINT NOT NULL,
		PRIMARY KEY (channel_id, department_id, user_id)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_dept_members_user ON department_members(channel_id, user_id);`,
	`CREATE TABLE IF NOT EXISTS delegated_admin_roles (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		name TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		parent_role_id TEXT NOT NULL DEFAULT '',
		capabilities_json TEXT NOT NULL DEFAULT '[]',
		scope_department_ids_json TEXT NOT NULL DEFAULT '[]',
		include_sub_departments INTEGER NOT NULL DEFAULT 1,
		member_user_ids_json TEXT NOT NULL DEFAULT '[]',
		created_by TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_delegated_admin_roles_chan ON delegated_admin_roles(channel_id, updated_at DESC);`,
	`CREATE TABLE IF NOT EXISTS permission_schemes (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		scheme_key TEXT NOT NULL,
		name TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		is_builtin INTEGER NOT NULL DEFAULT 0,
		role_rules_json TEXT NOT NULL DEFAULT '[]',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_permission_schemes_chan_key ON permission_schemes(channel_id, scheme_key);`,
	`CREATE TABLE IF NOT EXISTS project_permission_bindings (
		project_id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		department_id TEXT NOT NULL DEFAULT '',
		scheme_id TEXT NOT NULL DEFAULT '',
		role_bindings_json TEXT NOT NULL DEFAULT '[]',
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_project_perm_bindings_chan_dept ON project_permission_bindings(channel_id, department_id);`,
}

// BuildPGOrgSchemaSQL returns idempotent PostgreSQL DDL statements for Doc 09 Org Hierarchy,
// Delegated Admin Chains, and Permission Schemes.
func BuildPGOrgSchemaSQL() []string {
	out := make([]string, len(orgSchemaTables))
	copy(out, orgSchemaTables)
	return out
}

type orgDBHandle struct {
	db         *sql.DB
	isPostgres bool
	owned      bool
}

func (h *orgDBHandle) q(query string) string {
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

type orgRowScanner interface {
	Scan(dest ...any) error
}

func (s *Service) orgDBHandle() *orgDBHandle {
	s.orgDBMu.Lock()
	defer s.orgDBMu.Unlock()
	if s.orgDB != nil {
		return s.orgDB
	}
	if sq, ok := s.channels.(interface{ DB() *sql.DB }); ok && sq.DB() != nil {
		s.orgDB = &orgDBHandle{db: sq.DB(), isPostgres: false, owned: false}
		return s.orgDB
	}
	if pg, ok := s.channels.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		s.orgDB = &orgDBHandle{db: stdlib.OpenDBFromPool(pg.Pool()), isPostgres: true, owned: true}
		return s.orgDB
	}
	return nil
}

// EnsureOrgSchema idempotently initializes Doc 09 tables on SQLite or PostgreSQL.
func (s *Service) EnsureOrgSchema(ctx context.Context) error {
	h := s.orgDBHandle()
	if h == nil {
		return nil
	}
	s.orgSchemaOnce.Do(func() {
		for _, stmt := range orgSchemaTables {
			if _, err := h.db.ExecContext(ctx, stmt); err != nil {
				s.orgSchemaErr = err
				return
			}
		}
	})
	return s.orgSchemaErr
}

func (s *Service) ensureBuiltinSchemes(ctx context.Context, channelID string) error {
	if err := s.EnsureOrgSchema(ctx); err != nil {
		return err
	}
	h := s.orgDBHandle()
	if h == nil {
		return nil
	}
	type seedDef struct {
		key   string
		name  string
		desc  string
		rules []protocol.PermissionSchemeRoleRuleDto
	}
	seeds := []seedDef{
		{
			key:  "standard_internal",
			name: "Standard Internal Collaboration",
			desc: "Open to department & internal teammates; project admins manage roles and releases.",
			rules: []protocol.PermissionSchemeRoleRuleDto{
				{RoleKey: protocol.ProjectRoleKeyProjectAdmin, Actions: []string{"project.admin", "project.write", "project.read", "issue.write", "issue.accept", "preview.publish", "agent.dispatch"}},
				{RoleKey: protocol.ProjectRoleKeyDeveloper, Actions: []string{"project.read", "issue.write", "agent.dispatch"}},
				{RoleKey: protocol.ProjectRoleKeyViewer, Actions: []string{"project.read"}},
			},
		},
		{
			key:  "confidential_dept",
			name: "Confidential Department Isolation",
			desc: "Strict department boundary: only explicit role bindings can view or operate.",
			rules: []protocol.PermissionSchemeRoleRuleDto{
				{RoleKey: protocol.ProjectRoleKeyProjectAdmin, Actions: []string{"project.admin", "project.write", "project.read", "issue.write", "issue.accept", "agent.dispatch"}},
				{RoleKey: protocol.ProjectRoleKeyDeveloper, Actions: []string{"project.read", "issue.write", "agent.dispatch"}},
				{RoleKey: protocol.ProjectRoleKeyViewer, Actions: []string{"project.read"}},
			},
		},
		{
			key:  "external_guest_collab",
			name: "External Guest Collaboration",
			desc: "Supports project-scoped guests with read/comment visibility and draft-first preview review.",
			rules: []protocol.PermissionSchemeRoleRuleDto{
				{RoleKey: protocol.ProjectRoleKeyProjectAdmin, Actions: []string{"project.admin", "project.write", "project.read", "issue.write", "issue.accept", "preview.publish", "agent.dispatch"}},
				{RoleKey: protocol.ProjectRoleKeyDeveloper, Actions: []string{"project.read", "issue.write", "agent.dispatch"}},
				{RoleKey: protocol.ProjectRoleKeyViewer, Actions: []string{"project.read", "issue.comment"}},
			},
		},
	}

	nowMs := s.clock()
	for _, sd := range seeds {
		var exists string
		err := h.db.QueryRowContext(ctx, h.q(`SELECT id FROM permission_schemes WHERE channel_id = ? AND scheme_key = ?`), channelID, sd.key).Scan(&exists)
		if err == nil && exists != "" {
			continue
		}
		rawRules, _ := json.Marshal(sd.rules)
		_, _ = h.db.ExecContext(ctx, h.q(`
			INSERT INTO permission_schemes (
				id, channel_id, scheme_key, name, description, is_builtin, role_rules_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?)`),
			protocol.NewID(protocol.IdPrefixPermissionScheme), channelID, sd.key, sd.name, sd.desc, string(rawRules), nowMs, nowMs,
		)
	}
	return nil
}
