package main

import (
	"fmt"
	"strings"
)

// SchemaManifestVersion tracks the canonical SQLite <-> PostgreSQL migration schema contract.
const SchemaManifestVersion = 3

// LogicalType normalizes SQLite and PostgreSQL column types for parity checking.
type LogicalType string

const (
	TypeText LogicalType = "text"
	TypeInt  LogicalType = "int"
	TypeBool LogicalType = "bool"
)

// ColumnSpec describes a required column in both SQLite and PostgreSQL.
type ColumnSpec struct {
	Name string
	Type LogicalType
}

// ForeignKeySpec describes a referential integrity edge verified post-migration.
type ForeignKeySpec struct {
	Column       string
	ParentTable  string // PG table name
	ParentColumn string
	Nullable     bool
}

// TableSpec defines one table's mapping, topological position, PK, boolean columns, and FKs.
type TableSpec struct {
	SQLiteTable     string
	PGTable         string
	PKColumns       []string
	BoolColumns     map[string]bool
	RequiredColumns []ColumnSpec
	ForeignKeys     []ForeignKeySpec
	Optional        bool
}

// CanonicalSchemaManifest returns the authoritative SQLite <-> PostgreSQL schema manifest
// ordered strictly in dependency topological order (all FK parents precede children).
func CanonicalSchemaManifest() []TableSpec {
	return []TableSpec{
		{
			SQLiteTable: "instance_keys",
			PGTable:     "instance_keys",
			PKColumns:   []string{"key"},
			RequiredColumns: []ColumnSpec{
				{Name: "key", Type: TypeText},
				{Name: "value", Type: TypeText},
				{Name: "updated_at", Type: TypeInt},
			},
		},
		{
			SQLiteTable: "local_users",
			PGTable:     "users",
			PKColumns:   []string{"id"},
			BoolColumns: map[string]bool{"email_verified": true},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "handle", Type: TypeText},
				{Name: "email", Type: TypeText},
				{Name: "email_verified", Type: TypeBool},
				{Name: "password_hash", Type: TypeText},
				{Name: "display_name", Type: TypeText},
				{Name: "state", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
				{Name: "updated_at", Type: TypeInt},
			},
		},
		{
			SQLiteTable: "local_user_sso_identities",
			PGTable:     "user_sso_identities",
			PKColumns:   []string{"provider", "issuer", "subject"},
			RequiredColumns: []ColumnSpec{
				{Name: "provider", Type: TypeText},
				{Name: "subject", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "issuer", Type: TypeText},
				{Name: "linked_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "user_id", ParentTable: "users", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "local_auth_sessions",
			PGTable:     "auth_sessions",
			PKColumns:   []string{"id"},
			BoolColumns: map[string]bool{"rotated": true},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "token_family_id", Type: TypeText},
				{Name: "refresh_token_hash", Type: TypeText},
				{Name: "device_id", Type: TypeText},
				{Name: "expires_at", Type: TypeInt},
				{Name: "rotated", Type: TypeBool},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "user_id", ParentTable: "users", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "user_sessions",
			PGTable:     "user_sessions",
			PKColumns:   []string{"id"},
			Optional:    true,
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "device_id", Type: TypeText},
				{Name: "session_version", Type: TypeInt},
				{Name: "created_at", Type: TypeInt},
				{Name: "last_seen_at", Type: TypeInt},
				{Name: "expires_at", Type: TypeInt},
				{Name: "revoked_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "user_id", ParentTable: "users", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "oidc_states",
			PGTable:     "oidc_states",
			PKColumns:   []string{"state"},
			RequiredColumns: []ColumnSpec{
				{Name: "state", Type: TypeText},
				{Name: "provider", Type: TypeText},
				{Name: "code_challenge", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
				{Name: "expires_at", Type: TypeInt},
			},
		},
		{
			SQLiteTable: "channels",
			PGTable:     "channels",
			PKColumns:   []string{"id"},
			BoolColumns: map[string]bool{"is_public_listed": true},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "name", Type: TypeText},
				{Name: "owner_user_id", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
				{Name: "updated_at", Type: TypeInt},
			},
		},
		{
			SQLiteTable: "channel_members",
			PGTable:     "channel_members",
			PKColumns:   []string{"channel_id", "user_id"},
			RequiredColumns: []ColumnSpec{
				{Name: "channel_id", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "handle", Type: TypeText},
				{Name: "display_name", Type: TypeText},
				{Name: "base_role", Type: TypeText},
				{Name: "joined_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "role_tags",
			PGTable:     "role_tags",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "name", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "member_role_tags",
			PGTable:     "member_role_tags",
			PKColumns:   []string{"channel_id", "user_id", "role_tag_id"},
			RequiredColumns: []ColumnSpec{
				{Name: "channel_id", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "role_tag_id", Type: TypeText},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "role_tag_id", ParentTable: "role_tags", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "worker_devices",
			PGTable:     "worker_devices",
			PKColumns:   []string{"id"},
			BoolColumns: map[string]bool{"is_online": true},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "owner_user_id", Type: TypeText},
				{Name: "device_name", Type: TypeText},
				{Name: "is_online", Type: TypeBool},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "agent_profiles",
			PGTable:     "agent_profiles",
			PKColumns:   []string{"id"},
			BoolColumns: map[string]bool{"is_public_directory": true, "enabled": true},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "owner_user_id", Type: TypeText},
				{Name: "display_name", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "permission_grants",
			PGTable:     "permission_grants",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "subject_kind", Type: TypeText},
				{Name: "subject_id", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "conversations",
			PGTable:     "conversations",
			PKColumns:   []string{"id"},
			BoolColumns: map[string]bool{"is_private": true, "archived": true},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "kind", Type: TypeText},
				{Name: "title", Type: TypeText},
				{Name: "last_seq", Type: TypeInt},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "conversation_members",
			PGTable:     "conversation_members",
			PKColumns:   []string{"conversation_id", "user_id"},
			BoolColumns: map[string]bool{"muted": true},
			RequiredColumns: []ColumnSpec{
				{Name: "conversation_id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "read_seq", Type: TypeInt},
				{Name: "muted", Type: TypeBool},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "conversation_id", ParentTable: "conversations", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "messages",
			PGTable:     "messages",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "conversation_id", Type: TypeText},
				{Name: "seq", Type: TypeInt},
				{Name: "sender_kind", Type: TypeText},
				{Name: "sender_id", Type: TypeText},
				{Name: "kind", Type: TypeText},
				{Name: "body_text", Type: TypeText},
				{Name: "payload_json", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "conversation_id", ParentTable: "conversations", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "message_reactions",
			PGTable:     "message_reactions",
			PKColumns:   []string{"message_id", "user_id", "emoji"},
			RequiredColumns: []ColumnSpec{
				{Name: "message_id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "emoji", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "message_id", ParentTable: "messages", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "work_milestones",
			PGTable:     "work_milestones",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "title", Type: TypeText},
				{Name: "status", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "work_items",
			PGTable:     "work_items",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "title", Type: TypeText},
				{Name: "description_md", Type: TypeText},
				{Name: "status", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "work_item_dependencies",
			PGTable:     "work_item_dependencies",
			PKColumns:   []string{"work_item_id", "depends_on_id"},
			RequiredColumns: []ColumnSpec{
				{Name: "work_item_id", Type: TypeText},
				{Name: "depends_on_id", Type: TypeText},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "work_item_id", ParentTable: "work_items", ParentColumn: "id"},
				{Column: "depends_on_id", ParentTable: "work_items", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "scm_connections",
			PGTable:     "scm_connections",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "provider", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "scm_work_links",
			PGTable:     "scm_work_links",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "work_item_id", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "work_item_id", ParentTable: "work_items", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "agent_dispatches",
			PGTable:     "agent_dispatches",
			PKColumns:   []string{"id"},
			Optional:    true,
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "message_id", Type: TypeText},
				{Name: "execution_id", Type: TypeText},
				{Name: "status", Type: TypeText},
				{Name: "next_retry_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "message_id", ParentTable: "messages", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "task_executions",
			PGTable:     "task_executions",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "conversation_id", Type: TypeText},
				{Name: "status", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "approval_requests",
			PGTable:     "approval_requests",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "status", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "attachments",
			PGTable:     "attachments",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "uploader_id", Type: TypeText},
				{Name: "file_name", Type: TypeText},
				{Name: "mime_type", Type: TypeText},
				{Name: "size_bytes", Type: TypeInt},
				{Name: "sha256_hex", Type: TypeText},
				{Name: "storage_key", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
		},
		{
			SQLiteTable: "attachment_uploads",
			PGTable:     "attachment_uploads",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "uploader_id", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
		},
		{
			SQLiteTable: "media_avatars",
			PGTable:     "media_avatars",
			PKColumns:   []string{"id"},
			Optional:    true,
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "storage_key", Type: TypeText},
				{Name: "content_type", Type: TypeText},
				{Name: "size_bytes", Type: TypeInt},
				{Name: "created_at", Type: TypeInt},
			},
		},
		{
			SQLiteTable: "connector_bindings",
			PGTable:     "connector_bindings",
			PKColumns:   []string{"id"},
			BoolColumns: map[string]bool{"enabled": true},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "conversation_id", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "conversation_id", ParentTable: "conversations", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "connector_message_links",
			PGTable:     "connector_message_links",
			PKColumns:   []string{"binding_id", "external_msg_id"},
			RequiredColumns: []ColumnSpec{
				{Name: "binding_id", Type: TypeText},
				{Name: "external_msg_id", Type: TypeText},
				{Name: "denv_message_id", Type: TypeText},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "binding_id", ParentTable: "connector_bindings", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "channel_invites",
			PGTable:     "channel_invites",
			PKColumns:   []string{"code"},
			RequiredColumns: []ColumnSpec{
				{Name: "code", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "channel_id", ParentTable: "channels", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "webpush_subscriptions",
			PGTable:     "webpush_subscriptions",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "channel_id", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "endpoint", Type: TypeText},
			},
		},
		{
			SQLiteTable: "channel_email_settings",
			PGTable:     "channel_email_settings",
			PKColumns:   []string{"channel_id"},
			BoolColumns: map[string]bool{"enabled": true},
			RequiredColumns: []ColumnSpec{
				{Name: "channel_id", Type: TypeText},
				{Name: "enabled", Type: TypeBool},
			},
		},
		{
			SQLiteTable: "friendships",
			PGTable:     "friendships",
			PKColumns:   []string{"user_a", "user_b"},
			RequiredColumns: []ColumnSpec{
				{Name: "user_a", Type: TypeText},
				{Name: "user_b", Type: TypeText},
				{Name: "status", Type: TypeText},
			},
		},
		{
			SQLiteTable: "dm_conversations",
			PGTable:     "dm_conversations",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "last_seq", Type: TypeInt},
				{Name: "created_at", Type: TypeInt},
			},
		},
		{
			SQLiteTable: "dm_members",
			PGTable:     "dm_members",
			PKColumns:   []string{"dm_id", "user_id"},
			RequiredColumns: []ColumnSpec{
				{Name: "dm_id", Type: TypeText},
				{Name: "user_id", Type: TypeText},
				{Name: "read_seq", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "dm_id", ParentTable: "dm_conversations", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "dm_messages",
			PGTable:     "dm_messages",
			PKColumns:   []string{"id"},
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "dm_id", Type: TypeText},
				{Name: "seq", Type: TypeInt},
				{Name: "sender_id", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
			ForeignKeys: []ForeignKeySpec{
				{Column: "dm_id", ParentTable: "dm_conversations", ParentColumn: "id"},
			},
		},
		{
			SQLiteTable: "selfhost_audit_logs",
			PGTable:     "selfhost_audit_logs",
			PKColumns:   []string{"id"},
			Optional:    true,
			RequiredColumns: []ColumnSpec{
				{Name: "id", Type: TypeText},
				{Name: "seq", Type: TypeInt},
				{Name: "service_instance_id", Type: TypeText},
				{Name: "action", Type: TypeText},
				{Name: "prev_hash", Type: TypeText},
				{Name: "entry_hash", Type: TypeText},
				{Name: "created_at", Type: TypeInt},
			},
		},
	}
}

// ValidateTopologicalOrder ensures every foreign-key parent table appears strictly before its child table.
func ValidateTopologicalOrder(manifest []TableSpec) error {
	seen := make(map[string]int, len(manifest))
	for i, t := range manifest {
		if len(t.PKColumns) == 0 {
			return fmt.Errorf("manifest table %q has no primary key columns", t.PGTable)
		}
		if prevIdx, dup := seen[t.PGTable]; dup {
			return fmt.Errorf("manifest duplicate table %q at index %d and %d", t.PGTable, prevIdx, i)
		}
		seen[t.PGTable] = i
		for _, fk := range t.ForeignKeys {
			if fk.ParentTable == t.PGTable {
				continue // self-referencing FK allowed
			}
			pIdx, ok := seen[fk.ParentTable]
			if !ok || pIdx >= i {
				return fmt.Errorf("topological order violation: table %q depends on %q which has not appeared earlier", t.PGTable, fk.ParentTable)
			}
		}
	}
	return nil
}

// PGFTSRebuildStatements returns the PostgreSQL tsvector GIN index rebuild & analyze SQL statements.
func PGFTSRebuildStatements() []string {
	return []string{
		`CREATE INDEX IF NOT EXISTS idx_messages_tsv_gin ON messages USING GIN (to_tsvector('simple', body_text)) WHERE recalled_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_work_items_tsv_gin ON work_items USING GIN (to_tsvector('simple', title || ' ' || description_md))`,
		`REINDEX INDEX idx_messages_tsv_gin`,
		`REINDEX INDEX idx_work_items_tsv_gin`,
		`ANALYZE messages`,
		`ANALYZE work_items`,
	}
}

func isCompatibleColumnType(rawType string, want LogicalType) bool {
	t := strings.ToLower(strings.TrimSpace(rawType))
	switch want {
	case TypeText:
		return strings.Contains(t, "text") || strings.Contains(t, "char") || strings.Contains(t, "varchar") || strings.Contains(t, "clob") || t == "json" || t == "jsonb"
	case TypeInt:
		return strings.Contains(t, "int") || strings.Contains(t, "serial") || strings.Contains(t, "numeric")
	case TypeBool:
		return strings.Contains(t, "bool") || strings.Contains(t, "int")
	default:
		return true
	}
}
