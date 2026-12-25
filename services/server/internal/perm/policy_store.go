package perm

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

var policySchemaTables = []string{
	// 1. Unified Resource Policies (privacy, inheritance, locks, security level, IM/doc flags)
	`CREATE TABLE IF NOT EXISTS perm_resource_policies (
		channel_id TEXT NOT NULL,
		resource_kind TEXT NOT NULL,
		resource_id TEXT NOT NULL,
		parent_kind TEXT NOT NULL DEFAULT '',
		parent_id TEXT NOT NULL DEFAULT '',
		inherit_parent INTEGER NOT NULL DEFAULT 1,
		is_private INTEGER NOT NULL DEFAULT 0,
		is_locked INTEGER NOT NULL DEFAULT 0,
		security_level TEXT NOT NULL DEFAULT 'internal',
		default_access_level TEXT NOT NULL DEFAULT 'edit',
		protected_content INTEGER NOT NULL DEFAULT 0,
		watermark_enabled INTEGER NOT NULL DEFAULT 0,
		allow_export INTEGER NOT NULL DEFAULT 1,
		slowmode_seconds INTEGER NOT NULL DEFAULT 0,
		allow_everyone_mention INTEGER NOT NULL DEFAULT 1,
		owner_user_id TEXT NOT NULL DEFAULT '',
		conditions_json TEXT NOT NULL DEFAULT '{}',
		updated_by TEXT NOT NULL DEFAULT '',
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (channel_id, resource_kind, resource_id)
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_res_pol_parent ON perm_resource_policies(channel_id, parent_kind, parent_id);`,

	// 2. Unified 3-State Resource Overrides (Allow / Deny / Inherit + Notion 5-tier access_level)
	`CREATE TABLE IF NOT EXISTS perm_resource_overrides (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		resource_kind TEXT NOT NULL,
		resource_id TEXT NOT NULL,
		subject_kind TEXT NOT NULL,
		subject_id TEXT NOT NULL,
		action TEXT NOT NULL DEFAULT '*',
		effect TEXT NOT NULL DEFAULT 'allow',
		access_level TEXT NOT NULL DEFAULT '',
		conditions_json TEXT NOT NULL DEFAULT '{}',
		expires_at BIGINT NOT NULL DEFAULT 0,
		created_by TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_res_ovr_lookup ON perm_resource_overrides(channel_id, resource_kind, resource_id);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_res_ovr_subj ON perm_resource_overrides(channel_id, subject_kind, subject_id);`,

	// 3. IM / Workspace Categories (Slack/Discord hierarchical inheritance)
	`CREATE TABLE IF NOT EXISTS perm_categories (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		name TEXT NOT NULL,
		sort_order INTEGER NOT NULL DEFAULT 0,
		is_private INTEGER NOT NULL DEFAULT 0,
		member_ids_json TEXT NOT NULL DEFAULT '[]',
		role_tag_ids_json TEXT NOT NULL DEFAULT '[]',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_categories_chan ON perm_categories(channel_id, sort_order);`,

	// 4. Expiring Temporary Member Sanctions (Telegram/Discord mute, ban, readonly, slowmode)
	`CREATE TABLE IF NOT EXISTS perm_member_sanctions (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		scope_kind TEXT NOT NULL DEFAULT 'space',
		scope_id TEXT NOT NULL DEFAULT '',
		kind TEXT NOT NULL,
		reason TEXT NOT NULL DEFAULT '',
		expires_at BIGINT NOT NULL DEFAULT 0,
		created_by TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		revoked_at BIGINT NOT NULL DEFAULT 0
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_sanctions_active ON perm_member_sanctions(channel_id, user_id, revoked_at);`,

	// 5. Granular Per-Admin Capabilities (Telegram style)
	`CREATE TABLE IF NOT EXISTS perm_admin_capabilities (
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		capabilities_json TEXT NOT NULL DEFAULT '[]',
		is_anonymous_admin INTEGER NOT NULL DEFAULT 0,
		updated_by TEXT NOT NULL DEFAULT '',
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (channel_id, user_id)
	);`,

	// 6. AI Agent Governance Policies (Multica / Hifox / Teamily)
	`CREATE TABLE IF NOT EXISTS perm_agent_policies (
		channel_id TEXT NOT NULL,
		agent_id TEXT NOT NULL,
		visibility_scope TEXT NOT NULL DEFAULT 'workspace',
		allowed_user_ids_json TEXT NOT NULL DEFAULT '[]',
		allowed_role_tag_ids_json TEXT NOT NULL DEFAULT '[]',
		allowed_department_ids_json TEXT NOT NULL DEFAULT '[]',
		enforce_dual_boundary INTEGER NOT NULL DEFAULT 1,
		memory_scope_mode TEXT NOT NULL DEFAULT 'project_isolated',
		allowed_project_ids_json TEXT NOT NULL DEFAULT '[]',
		allowed_tools_json TEXT NOT NULL DEFAULT '[]',
		denied_tools_json TEXT NOT NULL DEFAULT '[]',
		require_approval_tools_json TEXT NOT NULL DEFAULT '[]',
		worktree_isolated INTEGER NOT NULL DEFAULT 1,
		secret_rotation_only_owner INTEGER NOT NULL DEFAULT 1,
		daily_budget_tokens BIGINT NOT NULL DEFAULT 0,
		monthly_budget_cents BIGINT NOT NULL DEFAULT 0,
		tokens_used_today BIGINT NOT NULL DEFAULT 0,
		spend_used_month_cents BIGINT NOT NULL DEFAULT 0,
		budget_period_key TEXT NOT NULL DEFAULT '',
		updated_by TEXT NOT NULL DEFAULT '',
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (channel_id, agent_id)
	);`,

	// 7. Jira / Linear Workflow Transition Guards & Field-Level Edit Locks
	`CREATE TABLE IF NOT EXISTS perm_workflow_guards (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		project_id TEXT NOT NULL DEFAULT '',
		guard_kind TEXT NOT NULL DEFAULT 'transition',
		from_state TEXT NOT NULL DEFAULT '*',
		to_state TEXT NOT NULL DEFAULT '*',
		field_name TEXT NOT NULL DEFAULT '',
		allowed_roles_json TEXT NOT NULL DEFAULT '[]',
		allowed_role_tag_ids_json TEXT NOT NULL DEFAULT '[]',
		allowed_user_ids_json TEXT NOT NULL DEFAULT '[]',
		require_approval INTEGER NOT NULL DEFAULT 0,
		approver_count INTEGER NOT NULL DEFAULT 0,
		required_fields_json TEXT NOT NULL DEFAULT '[]',
		enabled INTEGER NOT NULL DEFAULT 1,
		created_by TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_wf_guards_chan ON perm_workflow_guards(channel_id, project_id, guard_kind);`,

	// 8. Notion / Lark External Share Links
	`CREATE TABLE IF NOT EXISTS perm_share_links (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		resource_kind TEXT NOT NULL,
		resource_id TEXT NOT NULL,
		token_hash TEXT NOT NULL UNIQUE,
		label TEXT NOT NULL DEFAULT '',
		access_level TEXT NOT NULL DEFAULT 'view',
		password_salt TEXT NOT NULL DEFAULT '',
		password_hash TEXT NOT NULL DEFAULT '',
		allow_download INTEGER NOT NULL DEFAULT 0,
		watermark_enabled INTEGER NOT NULL DEFAULT 1,
		no_index INTEGER NOT NULL DEFAULT 1,
		max_uses INTEGER NOT NULL DEFAULT 0,
		use_count INTEGER NOT NULL DEFAULT 0,
		expires_at BIGINT NOT NULL DEFAULT 0,
		revoked_at BIGINT NOT NULL DEFAULT 0,
		created_by TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_share_links_res ON perm_share_links(channel_id, resource_kind, resource_id);`,

	// 9. Autopilot / Webhook Service Principals (Least-privilege non-human identities)
	`CREATE TABLE IF NOT EXISTS perm_service_principals (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		name TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT 'autopilot',
		token_prefix TEXT NOT NULL,
		token_hash TEXT NOT NULL UNIQUE,
		scopes_json TEXT NOT NULL DEFAULT '[]',
		allowed_project_ids_json TEXT NOT NULL DEFAULT '[]',
		owner_user_id TEXT NOT NULL DEFAULT '',
		rate_limit_per_min INTEGER NOT NULL DEFAULT 60,
		budget_cap_tokens BIGINT NOT NULL DEFAULT 0,
		expires_at BIGINT NOT NULL DEFAULT 0,
		last_used_at BIGINT NOT NULL DEFAULT 0,
		revoked_at BIGINT NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_sp_chan ON perm_service_principals(channel_id, revoked_at);`,

	// 10. Fine-Grained Personal Access Tokens (PAT / API Scopes)
	`CREATE TABLE IF NOT EXISTS perm_api_tokens (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		name TEXT NOT NULL,
		token_prefix TEXT NOT NULL,
		token_hash TEXT NOT NULL UNIQUE,
		scopes_json TEXT NOT NULL DEFAULT '[]',
		allowed_project_ids_json TEXT NOT NULL DEFAULT '[]',
		expires_at BIGINT NOT NULL DEFAULT 0,
		last_used_at BIGINT NOT NULL DEFAULT 0,
		revoked_at BIGINT NOT NULL DEFAULT 0,
		created_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_pat_chan_user ON perm_api_tokens(channel_id, user_id, revoked_at);`,

	// 11. Multi-Step Approval Chains & Temporary Delegation (Lark / Enterprise)
	`CREATE TABLE IF NOT EXISTS perm_approval_chains (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		rule_key TEXT NOT NULL,
		name TEXT NOT NULL,
		resource_kind TEXT NOT NULL DEFAULT '*',
		action_pattern TEXT NOT NULL DEFAULT '*',
		steps_json TEXT NOT NULL DEFAULT '[]',
		delegate_from_user_id TEXT NOT NULL DEFAULT '',
		delegate_to_user_id TEXT NOT NULL DEFAULT '',
		delegate_until BIGINT NOT NULL DEFAULT 0,
		enabled INTEGER NOT NULL DEFAULT 1,
		created_by TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_appr_chains_chan ON perm_approval_chains(channel_id, rule_key);`,

	// 12. One-Click Offboarding Receipts (Lark / Enterprise Compliance)
	`CREATE TABLE IF NOT EXISTS perm_offboarding_events (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		target_user_id TEXT NOT NULL,
		reassign_to_user_id TEXT NOT NULL DEFAULT '',
		executed_by TEXT NOT NULL DEFAULT '',
		summary_json TEXT NOT NULL DEFAULT '{}',
		created_at BIGINT NOT NULL
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_offboard_chan ON perm_offboarding_events(channel_id, created_at DESC);`,

	// 13. Periodic Access Review Campaigns
	`CREATE TABLE IF NOT EXISTS perm_access_reviews (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		title TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'open',
		scope_kind TEXT NOT NULL DEFAULT 'all',
		items_json TEXT NOT NULL DEFAULT '[]',
		due_at BIGINT NOT NULL DEFAULT 0,
		created_by TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		completed_at BIGINT NOT NULL DEFAULT 0
	);`,
	`CREATE INDEX IF NOT EXISTS idx_perm_reviews_chan ON perm_access_reviews(channel_id, created_at DESC);`,
}

// BuildPGPolicySchemaSQL returns idempotent DDL statements for the unified P0/P1/P2 policy engine.
func BuildPGPolicySchemaSQL() []string {
	out := make([]string, len(policySchemaTables))
	copy(out, policySchemaTables)
	return out
}

// EnsurePolicySchema idempotently creates all unified P0/P1/P2 tables on SQLite or PostgreSQL.
func (s *Service) EnsurePolicySchema(ctx context.Context) error {
	h := s.orgDBHandle()
	if h == nil {
		return nil
	}
	s.policySchemaOnce.Do(func() {
		for _, stmt := range policySchemaTables {
			if _, err := h.db.ExecContext(ctx, stmt); err != nil {
				s.policySchemaErr = err
				return
			}
		}
	})
	return s.policySchemaErr
}

func newPolicyID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s_%s", prefix, hex.EncodeToString(b[:]))
}

func newOpaqueToken(prefix string) (plaintext, tokenPrefix, tokenHash string) {
	var b [24]byte
	_, _ = rand.Read(b[:])
	plaintext = prefix + "_" + hex.EncodeToString(b[:])
	if len(plaintext) >= 12 {
		tokenPrefix = plaintext[:12]
	} else {
		tokenPrefix = plaintext
	}
	sum := sha256.Sum256([]byte(plaintext))
	tokenHash = hex.EncodeToString(sum[:])
	return plaintext, tokenPrefix, tokenHash
}

func hashSecretWithSalt(secret string) (salt, hash string) {
	if strings.TrimSpace(secret) == "" {
		return "", ""
	}
	var sb [16]byte
	_, _ = rand.Read(sb[:])
	salt = hex.EncodeToString(sb[:])
	sum := sha256.Sum256([]byte(salt + ":" + secret))
	hash = hex.EncodeToString(sum[:])
	return salt, hash
}

func verifySecretWithSalt(secret, salt, expectedHash string) bool {
	if expectedHash == "" {
		return true
	}
	sum := sha256.Sum256([]byte(salt + ":" + secret))
	return hex.EncodeToString(sum[:]) == expectedHash
}

func marshalStringSlice(in []string) string {
	if len(in) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(in)
	return string(b)
}

func unmarshalStringSlice(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	var out []string
	if json.Unmarshal([]byte(raw), &out) != nil || out == nil {
		return []string{}
	}
	return out
}

func marshalJSONMap(in map[string]any) string {
	if len(in) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(in)
	return string(b)
}

func unmarshalJSONMap(raw string) map[string]any {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}
	}
	var out map[string]any
	if json.Unmarshal([]byte(raw), &out) != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
