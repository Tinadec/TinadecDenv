# Denv Unified Permissions Architecture RFC (P0 · P1 · P2)

> Synthesizes the best permission primitives from **Hifox, Multica, Lark/Feishu, Slack, Telegram, Discord, Notion, Teamily, Jira, and Linear** into a single auditable RBAC + ABAC + Hierarchical Inheritance engine with zero duplicate silos.

## 1. Unified 5-Tuple Model

Every authorization check evaluates:

- **Effect**: `allow` | `deny` (3-state override adds `inherit`)
- **Subject**: `user` | `guest` | `department` | `role_tag` | `project_role` | `agent` | `service_principal` | `external_link` | `everyone_member`
- **Resource**: `tenant` → `space` → `department` / `category` / `project` → `conversation` / `work_item` / `milestone` / `doc` / `knowledge_card` / `canvas_board` / `asset` / `memory_scope` / `rtc_meeting` / `rtc_notes` / `agent` / `automation` / `secret` / `device`
- **Action**: Fine-grained capability token (e.g. `project.read`, `issue.transition`, `doc.suggest`, `im.mention_everyone`, `agent.invoke`, `secret.rotate`, `admin.delete_messages`)
- **Conditions**: `expires_at`, `approval_required`, `approver_count`, `budget_cap_tokens`, `budget_cap_cents`, `protected_content`, `workflow_state`, `security_level`, `allow_download`, `watermark_enabled`

## 2. Deterministic Conflict Resolution Order

1. **Member / Resource State Gate** — disabled agent, revoked token, suspended member, locked document/page.
2. **Active Sanctions** — temporary mute, ban, or read-only penalty (`perm_member_sanctions`, auto-expired by `expires_at`).
3. **Explicit Deny** — direct deny override on the resource or inherited from an ancestor.
4. **Private Container Dual Boundary (AI Agent Safety)** — inside a private project/container, executing an agent requires `actor ∈ container` **AND** `agent.owner ∈ container`.
5. **Direct Resource Override** — 3-state ACL entry (`allow` / `deny` / `inherit`) matching user, role tag, department, or agent.
6. **Conditional Constraints** — approval gate, budget circuit breaker (`daily_budget_tokens` / `monthly_budget_cents`), workflow transition guard, field-level edit lock, Notion 5-tier level (`view < comment < suggest < edit < admin`).
7. **Hierarchy & Delegated Authority** — owner/admin base role, Discord-style `sort_order` anti-escalation ladder, Feishu-style `delegated_admin_roles` subtree attenuation, Jira-style `permission_schemes` project bindings.
8. **Parent Inheritance** — category → conversation, project → work/doc/board/asset/memory, parent doc → child doc (unless `inherit_parent = false`).
9. **Default Policy** — fail-closed (`deny`) for private containers, guests, high-security items, and unshared agents; baseline allow for standard internal members on non-private resources.

Every evaluation emits a structured `PolicyDecision` with full `trace[]` entries so the UI can explain *"Why can't I perform this action?"*.

## 3. Phased Rollout Covered in This Implementation

- **P0 (Foundation + Hardening)**:
  - Fix `DELETE /api/v1/roles/{id}` PostgreSQL `501` bug (`s.permSvc.DeleteRoleTag`).
  - Enforce `sort_order` anti-escalation across role CRUD and assignment.
  - Enforce private project isolation, `permission_schemes`, `delegated_admin_roles`, and security levels at runtime in `projects`, `work`, `canvas`, `rtc_notes`, and `channel_im`.
  - Enforce Agent visibility scope, private-project dual boundary, memory scope isolation, secret rotation owner lock, and token/cost budget circuit breakers.
- **P1 (Collaboration Depth)**:
  - IM categories with hierarchical inheritance, 3-state conversation overrides, slowmode, `@everyone` / thread / react / upload flags, protected content (no-forward/watermark).
  - Telegram-style granular per-admin capabilities and expiring temporary sanctions (mute / ban / readonly).
  - Notion 5-tier ACL (`view / comment / suggest / edit / admin`), tree inheritance break, page locks, and external share links (hashed password, expiry, max uses, download/watermark/no-index controls).
  - Jira/Linear workflow transition guards, required fields, quorum approval flag, field-level edit locks, and issue security levels.
- **P2 (Enterprise Governance)**:
  - Enforce department `visibility_mode` (`standard`, `hidden`, `leader_only`, `executive_protected`) across member directories.
  - Atomic one-click offboarding (`POST /api/v1/org/offboard`) with ownership reassignment, grant/role stripping, and token revocation.
  - Least-privilege `service_principals` (Autopilot/Webhook) and scoped Personal Access Tokens (`perm_api_tokens`, plaintext returned once, SHA-256 stored).
  - Multi-step approval chains with temporary delegation (`perm_approval_chains`).
  - Periodic access review campaigns (`perm_access_reviews`).
  - Live `explain` and `impact-preview` APIs wired into the Client Web UI.

## 4. Compatibility & Safety

- Dual SQLite & PostgreSQL DDL using `orgDBHandle.q(...)` placeholder translation.
- All new tables are additive and idempotent (`CREATE TABLE IF NOT EXISTS`).
- Existing public/member workflows continue to pass unchanged when no private/deny/guard rule restricts them.
- All token/password secrets are stored strictly as SHA-256 hashes (salted for share-link passwords).
