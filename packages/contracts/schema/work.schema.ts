import { type EnumSchema, type ObjectSchema, T } from "./_dsl.ts";

export const WorkItemStatus = T.Enum("WorkItemStatus", [
  "backlog",
  "todo",
  "in_progress",
  "in_review",
  "done",
  "cancelled",
]);
export const WorkItemPriority = T.Enum("WorkItemPriority", [
  "low",
  "medium",
  "high",
  "urgent",
]);
export const DependencyRelationType = T.Enum("DependencyRelationType", [
  "finish_to_start",
  "start_to_start",
  "finish_to_finish",
  "start_to_finish",
]);
export const MilestoneState = T.Enum("MilestoneState", ["open", "closed"]);
export const ScmProvider = T.Enum("ScmProvider", ["github", "cnb", "gitee", "gitlab"]);
export const ScmLinkKind = T.Enum("ScmLinkKind", ["issue", "pull_request"]);
export const WorkItemCiStatus = T.Enum("WorkItemCiStatus", ["pending", "passed", "failed"]);
export const WorkItemAcceptanceStatus = T.Enum("WorkItemAcceptanceStatus", [
  "pending",
  "approved",
  "changes_requested",
]);
export const AutopilotTriggerKind = T.Enum("AutopilotTriggerKind", [
  "cron",
  "scm_issue",
  "scm_pr_comment",
  "scm_ci_failed",
]);
export const ProjectGovernanceMode = T.Enum("ProjectGovernanceMode", [
  "lightweight",
  "structured",
]);
export const WorkItemKind = T.Enum("WorkItemKind", [
  "epic",
  "story",
  "task",
  "bug",
  "subtask",
]);
export const WakeupTriggerKind = T.Enum("WakeupTriggerKind", [
  "scheduled_at",
  "dependency_resolved",
  "ci_finished",
]);
export const WakeupStatus = T.Enum("WakeupStatus", [
  "pending",
  "fired",
  "cancelled",
]);
export const KnowledgeCardKind = T.Enum("KnowledgeCardKind", [
  "repo_wiki",
  "architecture",
  "rule",
  "decision",
  "living_memory",
]);
export const ProjectAssetKind = T.Enum("ProjectAssetKind", [
  "pr",
  "preview",
  "spec",
  "doc",
  "canvas",
  "report",
  "artifact",
]);
export const SquadRoleKind = T.Enum("SquadRoleKind", [
  "delivery",
  "project_assistant",
  "review",
]);
export const AgentInvokeScope = T.Enum("AgentInvokeScope", [
  "owner_only",
  "authorized_teammates",
  "project_shared",
]);
export const DispatchLifecycleStatus = T.Enum("DispatchLifecycleStatus", [
  "queued",
  "claimed",
  "worktree_ready",
  "running",
  "in_review",
  "done",
  "blocked",
  "failed",
]);
export const ExecutionPhase = T.Enum("ExecutionPhase", [
  "planning",
  "executing",
  "awaiting_approval",
]);
export const ExecutionTerminalStatus = T.Enum("ExecutionTerminalStatus", [
  "completed",
  "failed",
  "cancelled",
]);
export const ExecutionStatus = T.Enum("ExecutionStatus", [
  "queued",
  "running",
  "awaiting_approval",
  "completed",
  "failed",
  "cancelled",
]);
export const ApprovalRiskLevel = T.Enum("ApprovalRiskLevel", [
  "low",
  "medium",
  "high",
  "elevated",
  "critical",
]);
export const ApprovalDecisionValue = T.Enum("ApprovalDecisionValue", ["approved", "rejected"]);
export const ApprovalScopeValue = T.Enum("ApprovalScopeValue", ["once", "run"]);
export const ApprovalStatusValue = T.Enum("ApprovalStatusValue", [
  "pending",
  "approved",
  "rejected",
  "expired",
]);

export const WorkItemDto = T.Object("WorkItemDto", {
  id: T.String(),
  channel_id: T.String(),
  title: T.String(),
  description_md: T.String(),
  status: T.Ref("WorkItemStatus"),
  priority: T.Ref("WorkItemPriority"),
  assignee_kind: T.Optional(T.Nullable(T.Ref("PrincipalKind"))),
  assignee_id: T.Optional(T.Nullable(T.String())),
  reviewer_user_id: T.Optional(T.Nullable(T.String())),
  milestone_id: T.Optional(T.Nullable(T.String())),
  start_at: T.Optional(T.Nullable(T.Int64())),
  due_at: T.Optional(T.Nullable(T.Int64())),
  progress_pct: T.Int32(),
  board_order: T.Int32(),
  labels: T.Array(T.String()),
  source_conversation_id: T.Optional(T.Nullable(T.String())),
  source_message_ids: T.Optional(T.Array(T.String())),
  project_id: T.Optional(T.Nullable(T.String())),
  issue_kind: T.Optional(T.Ref("WorkItemKind")),
  parent_id: T.Optional(T.Nullable(T.String())),
  linked_thread_id: T.Optional(T.Nullable(T.String())),
  git_branch: T.Optional(T.Nullable(T.String())),
  pr_url: T.Optional(T.Nullable(T.String())),
  preview_url: T.Optional(T.Nullable(T.String())),
  ci_status: T.Optional(T.Nullable(T.Ref("WorkItemCiStatus"))),
  acceptance_status: T.Optional(T.Nullable(T.Ref("WorkItemAcceptanceStatus"))),
  invoke_scope: T.Optional(T.Nullable(T.Ref("AgentInvokeScope"))),
  created_by: T.String(),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const WorkMilestoneDto = T.Object("WorkMilestoneDto", {
  id: T.String(),
  channel_id: T.String(),
  title: T.String(),
  target_date: T.Int64(),
  state: T.Ref("MilestoneState"),
  created_at: T.Int64(),
});

export const WorkItemDependencyDto = T.Object("WorkItemDependencyDto", {
  id: T.String(),
  channel_id: T.String(),
  predecessor_id: T.String(),
  successor_id: T.String(),
  relation_type: T.Ref("DependencyRelationType"),
  created_at: T.Int64(),
});

export const ScmWorkLinkDto = T.Object("ScmWorkLinkDto", {
  id: T.String(),
  channel_id: T.String(),
  work_item_id: T.String(),
  scm_connection_id: T.String(),
  provider: T.Ref("ScmProvider"),
  link_kind: T.Ref("ScmLinkKind"),
  external_number: T.Int64(),
  external_url: T.String(),
  external_state: T.String(),
  ci_status: T.Optional(T.String()),
  updated_at: T.Int64(),
});

export const WorkViewsQueryResponse = T.Object("WorkViewsQueryResponse", {
  items: T.Array(T.Ref("WorkItemDto")),
  milestones: T.Array(T.Ref("WorkMilestoneDto")),
  dependencies: T.Array(T.Ref("WorkItemDependencyDto")),
  scm_links: T.Array(T.Ref("ScmWorkLinkDto")),
});

export const CreateWorkItemRequest = T.Object("CreateWorkItemRequest", {
  title: T.String(),
  description_md: T.Optional(T.String()),
  status: T.Optional(T.Ref("WorkItemStatus")),
  priority: T.Optional(T.Ref("WorkItemPriority")),
  assignee_kind: T.Optional(T.Ref("PrincipalKind")),
  assignee_id: T.Optional(T.String()),
  reviewer_user_id: T.Optional(T.String()),
  milestone_id: T.Optional(T.String()),
  start_at: T.Optional(T.Int64()),
  due_at: T.Optional(T.Int64()),
  progress_pct: T.Optional(T.Int32()),
  board_order: T.Optional(T.Int32()),
  labels: T.Optional(T.Array(T.String())),
  source_conversation_id: T.Optional(T.String()),
  source_message_ids: T.Optional(T.Array(T.String())),
  project_id: T.Optional(T.String()),
  issue_kind: T.Optional(T.Ref("WorkItemKind")),
  parent_id: T.Optional(T.String()),
  linked_thread_id: T.Optional(T.String()),
  git_branch: T.Optional(T.String()),
  pr_url: T.Optional(T.String()),
  preview_url: T.Optional(T.String()),
  ci_status: T.Optional(T.Ref("WorkItemCiStatus")),
  acceptance_status: T.Optional(T.Ref("WorkItemAcceptanceStatus")),
  invoke_scope: T.Optional(T.Ref("AgentInvokeScope")),
  create_scm_issue: T.Optional(T.Bool()),
  scm_connection_id: T.Optional(T.String()),
});

export const PatchWorkItemRequest = T.Object("PatchWorkItemRequest", {
  title: T.Optional(T.String()),
  description_md: T.Optional(T.String()),
  status: T.Optional(T.Ref("WorkItemStatus")),
  priority: T.Optional(T.Ref("WorkItemPriority")),
  assignee_kind: T.Optional(T.Nullable(T.Ref("PrincipalKind"))),
  assignee_id: T.Optional(T.Nullable(T.String())),
  reviewer_user_id: T.Optional(T.Nullable(T.String())),
  milestone_id: T.Optional(T.Nullable(T.String())),
  start_at: T.Optional(T.Nullable(T.Int64())),
  due_at: T.Optional(T.Nullable(T.Int64())),
  progress_pct: T.Optional(T.Int32()),
  board_order: T.Optional(T.Int32()),
  labels: T.Optional(T.Array(T.String())),
  project_id: T.Optional(T.Nullable(T.String())),
  issue_kind: T.Optional(T.Ref("WorkItemKind")),
  parent_id: T.Optional(T.Nullable(T.String())),
  linked_thread_id: T.Optional(T.Nullable(T.String())),
  git_branch: T.Optional(T.Nullable(T.String())),
  pr_url: T.Optional(T.Nullable(T.String())),
  preview_url: T.Optional(T.Nullable(T.String())),
  ci_status: T.Optional(T.Nullable(T.Ref("WorkItemCiStatus"))),
  acceptance_status: T.Optional(T.Nullable(T.Ref("WorkItemAcceptanceStatus"))),
  invoke_scope: T.Optional(T.Nullable(T.Ref("AgentInvokeScope"))),
});

export const CreateWorkDependencyRequest = T.Object("CreateWorkDependencyRequest", {
  predecessor_id: T.String(),
  successor_id: T.String(),
  relation_type: T.Optional(T.Ref("DependencyRelationType")),
});

export const WorkMilestonesListResponse = T.Object("WorkMilestonesListResponse", {
  items: T.Array(T.Ref("WorkMilestoneDto")),
});

export const CreateWorkMilestoneRequest = T.Object("CreateWorkMilestoneRequest", {
  title: T.String(),
  target_date: T.Int64(),
  state: T.Optional(T.Ref("MilestoneState")),
});

export const ScmConnectionDto = T.Object("ScmConnectionDto", {
  id: T.String(),
  channel_id: T.String(),
  provider: T.Ref("ScmProvider"),
  base_url: T.String(),
  repo_full_name: T.String(),
  sync_issues: T.Bool(),
  sync_prs: T.Bool(),
  created_at: T.Int64(),
});

export const CreateScmConnectionRequest = T.Object("CreateScmConnectionRequest", {
  provider: T.Ref("ScmProvider"),
  base_url: T.String(),
  repo_full_name: T.String(),
  access_token: T.String(),
  webhook_secret: T.Optional(T.String()),
  sync_issues: T.Optional(T.Bool()),
  sync_prs: T.Optional(T.Bool()),
});

export const CreateScmConnectionResponse = T.Object("CreateScmConnectionResponse", {
  connection: T.Ref("ScmConnectionDto"),
  webhook_url: T.String(),
  webhook_secret: T.String(),
});

export const ScmWebhookResponse = T.Object("ScmWebhookResponse", {
  accepted: T.Bool(),
  processed_events: T.Int32(),
});

export const TaskExecutionDto = T.Object("TaskExecutionDto", {
  id: T.String(),
  channel_id: T.String(),
  work_item_id: T.Optional(T.Nullable(T.String())),
  conversation_id: T.String(),
  trigger_message_id: T.Optional(T.Nullable(T.String())),
  agent_id: T.String(),
  worker_device_id: T.String(),
  requester_user_id: T.String(),
  approval_target: T.Ref("ApprovalTarget"),
  lease_id: T.String(),
  phase: T.Ref("ExecutionPhase"),
  status: T.Ref("ExecutionStatus"),
  core_session_id: T.Optional(T.String()),
  core_run_id: T.Optional(T.String()),
  progress_pct: T.Int32(),
  result_summary_md: T.Optional(T.String()),
  lease_expires_at: T.Int64(),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const ApprovalRequestDto = T.Object("ApprovalRequestDto", {
  id: T.String(),
  channel_id: T.String(),
  execution_id: T.String(),
  conversation_id: T.String(),
  work_item_id: T.Optional(T.Nullable(T.String())),
  core_permission_req_id: T.String(),
  core_approval_id: T.Optional(T.String()),
  tool_name: T.String(),
  params_summary: T.JsonMap(),
  risk_level: T.Ref("ApprovalRiskLevel"),
  eligible_approver_ids: T.Array(T.String()),
  status: T.Ref("ApprovalStatusValue"),
  decision: T.Optional(T.Ref("ApprovalDecisionValue")),
  decided_by_user_id: T.Optional(T.String()),
  decision_reason: T.Optional(T.String()),
  decided_at: T.Optional(T.Nullable(T.Int64())),
  created_at: T.Int64(),
});

// First-class Project, SCM Binding (GitHub/CNB/Gitee/GitLab), and Autopilot Rule DTOs (Doc 06)

export const ProjectDto = T.Object(
  "ProjectDto",
  {
    id: T.String(),
    channel_id: T.String(),
    space_id: T.String(),
    slug: T.String(),
    name: T.String(),
    description_md: T.String(),
    default_node_id: T.Optional(T.String()),
    default_mode_slug: T.String(),
    governance_mode: T.Optional(T.Ref("ProjectGovernanceMode")),
    require_spec_review: T.Optional(T.Bool()),
    department_id: T.Optional(T.String()),
    permission_scheme_id: T.Optional(T.String()),
    workflow_config_json: T.JsonMap(),
    archived: T.Bool(),
    created_at: T.Int64(),
    updated_at: T.Int64(),
  },
  { description: "First-class Denv project owning work items, SCM bindings, and autopilot rules" },
);

export const ProjectsListResponse = T.Object("ProjectsListResponse", {
  items: T.Array(T.Ref("ProjectDto")),
});

export const CreateProjectRequest = T.Object("CreateProjectRequest", {
  space_id: T.String(),
  slug: T.String(),
  name: T.String(),
  description_md: T.Optional(T.String()),
  default_node_id: T.Optional(T.String()),
  default_mode_slug: T.Optional(T.String()),
  governance_mode: T.Optional(T.Ref("ProjectGovernanceMode")),
  require_spec_review: T.Optional(T.Bool()),
  department_id: T.Optional(T.String()),
  permission_scheme_id: T.Optional(T.String()),
  workflow_config_json: T.Optional(T.JsonMap()),
});

export const PatchProjectRequest = T.Object("PatchProjectRequest", {
  slug: T.Optional(T.String()),
  name: T.Optional(T.String()),
  description_md: T.Optional(T.String()),
  default_node_id: T.Optional(T.Nullable(T.String())),
  default_mode_slug: T.Optional(T.String()),
  governance_mode: T.Optional(T.Ref("ProjectGovernanceMode")),
  require_spec_review: T.Optional(T.Bool()),
  department_id: T.Optional(T.Nullable(T.String())),
  permission_scheme_id: T.Optional(T.Nullable(T.String())),
  workflow_config_json: T.Optional(T.JsonMap()),
  archived: T.Optional(T.Bool()),
});

export const ProjectScmBindingDto = T.Object(
  "ProjectScmBindingDto",
  {
    id: T.String(),
    project_id: T.String(),
    provider: T.Ref("ScmProvider"),
    base_url: T.String(),
    repo_full_name: T.String(),
    credential_ref: T.String(),
    sync_issues: T.Bool(),
    sync_prs: T.Bool(),
    sync_ci: T.Bool(),
    webhook_secret_ref: T.Optional(T.String()),
    created_at: T.Int64(),
  },
  { description: "Project-to-SCM repository binding supporting GitHub, CNB (cnb.cool), Gitee, and GitLab" },
);

export const ProjectScmBindingsListResponse = T.Object("ProjectScmBindingsListResponse", {
  items: T.Array(T.Ref("ProjectScmBindingDto")),
});

export const CreateProjectScmBindingRequest = T.Object("CreateProjectScmBindingRequest", {
  provider: T.Ref("ScmProvider"),
  base_url: T.String(),
  repo_full_name: T.String(),
  access_token: T.String(),
  webhook_secret: T.Optional(T.String()),
  sync_issues: T.Optional(T.Bool()),
  sync_prs: T.Optional(T.Bool()),
  sync_ci: T.Optional(T.Bool()),
});

export const PatchProjectScmBindingRequest = T.Object("PatchProjectScmBindingRequest", {
  base_url: T.Optional(T.String()),
  repo_full_name: T.Optional(T.String()),
  access_token: T.Optional(T.String()),
  webhook_secret: T.Optional(T.String()),
  sync_issues: T.Optional(T.Bool()),
  sync_prs: T.Optional(T.Bool()),
  sync_ci: T.Optional(T.Bool()),
});

export const CreateProjectScmBindingResponse = T.Object("CreateProjectScmBindingResponse", {
  binding: T.Ref("ProjectScmBindingDto"),
  webhook_url: T.String(),
});

export const ProjectAutopilotRuleDto = T.Object(
  "ProjectAutopilotRuleDto",
  {
    id: T.String(),
    project_id: T.String(),
    name: T.String(),
    trigger_kind: T.Ref("AutopilotTriggerKind"),
    trigger_config_json: T.JsonMap(),
    target_node_id: T.Optional(T.String()),
    target_mode_slug: T.String(),
    target_squad_id: T.Optional(T.String()),
    enabled: T.Bool(),
    created_at: T.Int64(),
  },
  { description: "Automated cron or SCM-event trigger rule dispatching project work to nodes/squads" },
);

export const ProjectAutopilotRulesListResponse = T.Object("ProjectAutopilotRulesListResponse", {
  items: T.Array(T.Ref("ProjectAutopilotRuleDto")),
});

export const CreateProjectAutopilotRuleRequest = T.Object("CreateProjectAutopilotRuleRequest", {
  name: T.String(),
  trigger_kind: T.Ref("AutopilotTriggerKind"),
  trigger_config_json: T.JsonMap(),
  target_node_id: T.Optional(T.String()),
  target_mode_slug: T.Optional(T.String()),
  target_squad_id: T.Optional(T.String()),
  enabled: T.Optional(T.Bool()),
});

export const PatchProjectAutopilotRuleRequest = T.Object("PatchProjectAutopilotRuleRequest", {
  name: T.Optional(T.String()),
  trigger_kind: T.Optional(T.Ref("AutopilotTriggerKind")),
  trigger_config_json: T.Optional(T.JsonMap()),
  target_node_id: T.Optional(T.Nullable(T.String())),
  target_mode_slug: T.Optional(T.String()),
  target_squad_id: T.Optional(T.Nullable(T.String())),
  enabled: T.Optional(T.Bool()),
});

// Doc 07: Acceptance Loop, Issue Wakeups, Repo Wiki Knowledge Cards, Project Assets, Squads & Assistant Digest

export const WorkItemAcceptanceRequest = T.Object("WorkItemAcceptanceRequest", {
  decision: T.Ref("WorkItemAcceptanceStatus"),
  comment_md: T.Optional(T.String()),
  auto_archive_thread: T.Optional(T.Bool()),
  auto_rerun_on_reject: T.Optional(T.Bool()),
});

export const WorkItemAcceptanceResponse = T.Object("WorkItemAcceptanceResponse", {
  item: T.Ref("WorkItemDto"),
  rerun_dispatch_id: T.Optional(T.String()),
  archived_thread_id: T.Optional(T.String()),
  recorded_comment_md: T.Optional(T.String()),
});

export const WorkItemWakeupDto = T.Object("WorkItemWakeupDto", {
  id: T.String(),
  channel_id: T.String(),
  project_id: T.Optional(T.String()),
  work_item_id: T.String(),
  trigger_kind: T.Ref("WakeupTriggerKind"),
  trigger_at: T.Optional(T.Int64()),
  watch_work_item_id: T.Optional(T.String()),
  prompt_md: T.String(),
  target_node_id: T.Optional(T.String()),
  target_mode_slug: T.String(),
  status: T.Ref("WakeupStatus"),
  fired_dispatch_id: T.Optional(T.String()),
  created_by_user_id: T.String(),
  created_at: T.Int64(),
  fired_at: T.Optional(T.Int64()),
});

export const WorkItemWakeupsListResponse = T.Object("WorkItemWakeupsListResponse", {
  items: T.Array(T.Ref("WorkItemWakeupDto")),
});

export const CreateWorkItemWakeupRequest = T.Object("CreateWorkItemWakeupRequest", {
  trigger_kind: T.Ref("WakeupTriggerKind"),
  trigger_at: T.Optional(T.Int64()),
  watch_work_item_id: T.Optional(T.String()),
  prompt_md: T.String(),
  target_node_id: T.Optional(T.String()),
  target_mode_slug: T.Optional(T.String()),
});

export const ProjectKnowledgeCardDto = T.Object("ProjectKnowledgeCardDto", {
  id: T.String(),
  project_id: T.String(),
  channel_id: T.String(),
  kind: T.Ref("KnowledgeCardKind"),
  title: T.String(),
  content_md: T.String(),
  source_ref: T.Optional(T.String()),
  auto_inject: T.Bool(),
  created_by: T.String(),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const ProjectKnowledgeCardsListResponse = T.Object("ProjectKnowledgeCardsListResponse", {
  items: T.Array(T.Ref("ProjectKnowledgeCardDto")),
});

export const CreateProjectKnowledgeCardRequest = T.Object("CreateProjectKnowledgeCardRequest", {
  kind: T.Ref("KnowledgeCardKind"),
  title: T.String(),
  content_md: T.String(),
  source_ref: T.Optional(T.String()),
  auto_inject: T.Optional(T.Bool()),
});

export const PatchProjectKnowledgeCardRequest = T.Object("PatchProjectKnowledgeCardRequest", {
  kind: T.Optional(T.Ref("KnowledgeCardKind")),
  title: T.Optional(T.String()),
  content_md: T.Optional(T.String()),
  source_ref: T.Optional(T.Nullable(T.String())),
  auto_inject: T.Optional(T.Bool()),
});

export const ProjectAssetDto = T.Object("ProjectAssetDto", {
  id: T.String(),
  project_id: T.String(),
  channel_id: T.String(),
  kind: T.Ref("ProjectAssetKind"),
  title: T.String(),
  summary: T.String(),
  uri_or_blob_id: T.String(),
  work_item_id: T.Optional(T.String()),
  thread_id: T.Optional(T.String()),
  created_by: T.String(),
  created_at: T.Int64(),
});

export const ProjectAssetsListResponse = T.Object("ProjectAssetsListResponse", {
  items: T.Array(T.Ref("ProjectAssetDto")),
});

export const CreateProjectAssetRequest = T.Object("CreateProjectAssetRequest", {
  kind: T.Ref("ProjectAssetKind"),
  title: T.String(),
  summary: T.Optional(T.String()),
  uri_or_blob_id: T.String(),
  work_item_id: T.Optional(T.String()),
  thread_id: T.Optional(T.String()),
});

export const ProjectSquadDto = T.Object("ProjectSquadDto", {
  id: T.String(),
  project_id: T.String(),
  channel_id: T.String(),
  name: T.String(),
  role_kind: T.Ref("SquadRoleKind"),
  leader_id: T.String(),
  member_refs: T.Array(T.String()),
  invoke_scope: T.Ref("AgentInvokeScope"),
  description_md: T.String(),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const ProjectSquadsListResponse = T.Object("ProjectSquadsListResponse", {
  items: T.Array(T.Ref("ProjectSquadDto")),
});

export const CreateProjectSquadRequest = T.Object("CreateProjectSquadRequest", {
  name: T.String(),
  role_kind: T.Optional(T.Ref("SquadRoleKind")),
  leader_id: T.String(),
  member_refs: T.Optional(T.Array(T.String())),
  invoke_scope: T.Optional(T.Ref("AgentInvokeScope")),
  description_md: T.Optional(T.String()),
});

export const PatchProjectSquadRequest = T.Object("PatchProjectSquadRequest", {
  name: T.Optional(T.String()),
  role_kind: T.Optional(T.Ref("SquadRoleKind")),
  leader_id: T.Optional(T.String()),
  member_refs: T.Optional(T.Array(T.String())),
  invoke_scope: T.Optional(T.Ref("AgentInvokeScope")),
  description_md: T.Optional(T.String()),
});

export const ProjectAssistantDigestResponse = T.Object("ProjectAssistantDigestResponse", {
  project_id: T.String(),
  generated_at: T.Int64(),
  summary_md: T.String(),
  total_items: T.Int32(),
  in_progress_count: T.Int32(),
  in_review_count: T.Int32(),
  blocked_count: T.Int32(),
  pending_acceptance_count: T.Int32(),
  failing_ci_count: T.Int32(),
  highlights: T.Array(T.String()),
});

export const DispatchContextPackResponse = T.Object("DispatchContextPackResponse", {
  project_id: T.Optional(T.String()),
  work_item_id: T.String(),
  require_spec_review: T.Bool(),
  knowledge_cards: T.Array(T.Ref("ProjectKnowledgeCardDto")),
  recent_assets: T.Array(T.Ref("ProjectAssetDto")),
  subtask_titles: T.Array(T.String()),
  assembled_prompt_md: T.String(),
});

export const IssueTrackerConnectorInfoDto = T.Object("IssueTrackerConnectorInfoDto", {
  id: T.String(),
  name: T.String(),
  capabilities: T.Array(T.String()),
});

export const IssueTrackerConnectorsResponse = T.Object("IssueTrackerConnectorsResponse", {
  items: T.Array(T.Ref("IssueTrackerConnectorInfoDto")),
});

// --- Doc 08: Unified Companion Policies, 3-Tier Agent Self-Config, Live Squad Dispatch, Repo Wiki Bootstrap & Issue Tracker Sync ---

export const CompanionOwnershipKind = T.Enum("CompanionOwnershipKind", [
  "personal_mounted",
  "project_shared",
]);

export const CompanionTopologyMode = T.Enum("CompanionTopologyMode", [
  "unified_soul",
  "per_device_clone",
]);

export const MemorySharePolicy = T.Enum("MemorySharePolicy", [
  "private_only",
  "project_shared_read",
  "bidirectional_project_sync",
  "custom_tags",
]);

export const CompanionPresetKind = T.Enum("CompanionPresetKind", [
  "personal_companion",
  "team_collab_companion",
  "project_shared_assistant",
  "device_dedicated_clone",
]);

export const CompanionProfilePolicyDto = T.Object("CompanionProfilePolicyDto", {
  id: T.String(),
  channel_id: T.String(),
  companion_id: T.String(),
  display_name: T.String(),
  project_id: T.Optional(T.String()),
  owner_user_id: T.String(),
  ownership_kind: T.Ref("CompanionOwnershipKind"),
  topology_mode: T.Ref("CompanionTopologyMode"),
  memory_policy: T.Ref("MemorySharePolicy"),
  shared_memory_tags: T.Array(T.String()),
  invoke_scope: T.Ref("AgentInvokeScope"),
  authorized_user_ids: T.Array(T.String()),
  default_mode_slug: T.String(),
  allowed_modes: T.Array(T.String()),
  allowed_external_agents: T.Array(T.String()),
  preferred_node_ids: T.Array(T.String()),
  fallback_to_online_pool: T.Bool(),
  preset_kind: T.Optional(T.Ref("CompanionPresetKind")),
  persona_summary: T.String(),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const CompanionPoliciesListResponse = T.Object("CompanionPoliciesListResponse", {
  items: T.Array(T.Ref("CompanionProfilePolicyDto")),
});

export const UpsertCompanionPolicyRequest = T.Object("UpsertCompanionPolicyRequest", {
  display_name: T.Optional(T.String()),
  project_id: T.Optional(T.String()),
  ownership_kind: T.Optional(T.Ref("CompanionOwnershipKind")),
  topology_mode: T.Optional(T.Ref("CompanionTopologyMode")),
  memory_policy: T.Optional(T.Ref("MemorySharePolicy")),
  shared_memory_tags: T.Optional(T.Array(T.String())),
  invoke_scope: T.Optional(T.Ref("AgentInvokeScope")),
  authorized_user_ids: T.Optional(T.Array(T.String())),
  default_mode_slug: T.Optional(T.String()),
  allowed_modes: T.Optional(T.Array(T.String())),
  allowed_external_agents: T.Optional(T.Array(T.String())),
  preferred_node_ids: T.Optional(T.Array(T.String())),
  fallback_to_online_pool: T.Optional(T.Bool()),
  preset_kind: T.Optional(T.Ref("CompanionPresetKind")),
  persona_summary: T.Optional(T.String()),
});

export const ProjectAssistantConfigDto = T.Object("ProjectAssistantConfigDto", {
  project_id: T.String(),
  channel_id: T.String(),
  enabled: T.Bool(),
  assistant_companion_id: T.Optional(T.String()),
  target_conversation_id: T.Optional(T.String()),
  alert_on_ci_failed: T.Bool(),
  alert_on_blocked_minutes: T.Int32(),
  alert_on_pending_acceptance: T.Int32(),
  daily_digest_cron: T.String(),
  last_notified_at: T.Int64(),
  updated_at: T.Int64(),
});

export const PatchProjectAssistantConfigRequest = T.Object("PatchProjectAssistantConfigRequest", {
  enabled: T.Optional(T.Bool()),
  assistant_companion_id: T.Optional(T.String()),
  target_conversation_id: T.Optional(T.String()),
  alert_on_ci_failed: T.Optional(T.Bool()),
  alert_on_blocked_minutes: T.Optional(T.Int32()),
  alert_on_pending_acceptance: T.Optional(T.Int32()),
  daily_digest_cron: T.Optional(T.String()),
});

export const ConfigDiffEntryDto = T.Object("ConfigDiffEntryDto", {
  target: T.String(),
  field: T.String(),
  before_value: T.String(),
  after_value: T.String(),
  reason: T.String(),
});

export const CompileAgentConfigRequest = T.Object("CompileAgentConfigRequest", {
  instruction_text: T.String(),
  project_id: T.Optional(T.String()),
  companion_id: T.Optional(T.String()),
});

export const CompileAgentConfigResponse = T.Object("CompileAgentConfigResponse", {
  plan_id: T.String(),
  summary_md: T.String(),
  diffs: T.Array(T.Ref("ConfigDiffEntryDto")),
  companion_id: T.Optional(T.String()),
  project_id: T.Optional(T.String()),
  compiled_companion_policy: T.Optional(T.Ref("UpsertCompanionPolicyRequest")),
  compiled_project_patch: T.Optional(T.Ref("PatchProjectRequest")),
  compiled_assistant_config: T.Optional(T.Ref("PatchProjectAssistantConfigRequest")),
});

export const ApplyAgentConfigRequest = T.Object("ApplyAgentConfigRequest", {
  plan_id: T.String(),
  companion_id: T.Optional(T.String()),
  project_id: T.Optional(T.String()),
  compiled_companion_policy: T.Optional(T.Ref("UpsertCompanionPolicyRequest")),
  compiled_project_patch: T.Optional(T.Ref("PatchProjectRequest")),
  compiled_assistant_config: T.Optional(T.Ref("PatchProjectAssistantConfigRequest")),
});

export const ApplyAgentConfigResponse = T.Object("ApplyAgentConfigResponse", {
  ok: T.Bool(),
  applied_targets: T.Array(T.String()),
  companion_policy: T.Optional(T.Ref("CompanionProfilePolicyDto")),
  project: T.Optional(T.Ref("ProjectDto")),
  assistant_config: T.Optional(T.Ref("ProjectAssistantConfigDto")),
});

export const TriggerSquadDispatchRequest = T.Object("TriggerSquadDispatchRequest", {
  work_item_id: T.Optional(T.String()),
  conversation_id: T.Optional(T.String()),
  prompt_md: T.String(),
  node_id: T.Optional(T.String()),
  mode_slug: T.Optional(T.String()),
});

export const TriggerSquadDispatchResponse = T.Object("TriggerSquadDispatchResponse", {
  dispatch_id: T.String(),
  squad_id: T.String(),
  leader_id: T.String(),
  thread_id: T.Optional(T.String()),
  node_id: T.Optional(T.String()),
  status: T.Ref("DispatchLifecycleStatus"),
  dispatched_live: T.Bool(),
});

export const BootstrapRepoWikiRequest = T.Object("BootstrapRepoWikiRequest", {
  node_id: T.Optional(T.String()),
  conversation_id: T.Optional(T.String()),
  focus_paths: T.Optional(T.Array(T.String())),
});

export const BootstrapRepoWikiResponse = T.Object("BootstrapRepoWikiResponse", {
  dispatch_id: T.String(),
  thread_id: T.Optional(T.String()),
  dispatched_live: T.Bool(),
});

export const PostAssistantDigestResponse = T.Object("PostAssistantDigestResponse", {
  posted: T.Bool(),
  conversation_id: T.String(),
  message_id: T.Optional(T.String()),
  digest: T.Ref("ProjectAssistantDigestResponse"),
});

export const IssueTrackerWebhookSyncResponse = T.Object("IssueTrackerWebhookSyncResponse", {
  provider: T.String(),
  external_key: T.String(),
  work_item: T.Ref("WorkItemDto"),
  created: T.Bool(),
});

export const WORK_ENUMS: readonly EnumSchema[] = [
  WorkItemStatus,
  WorkItemPriority,
  DependencyRelationType,
  MilestoneState,
  ScmProvider,
  ScmLinkKind,
  WorkItemCiStatus,
  WorkItemAcceptanceStatus,
  AutopilotTriggerKind,
  ProjectGovernanceMode,
  WorkItemKind,
  WakeupTriggerKind,
  WakeupStatus,
  KnowledgeCardKind,
  ProjectAssetKind,
  SquadRoleKind,
  AgentInvokeScope,
  CompanionOwnershipKind,
  CompanionTopologyMode,
  MemorySharePolicy,
  CompanionPresetKind,
  DispatchLifecycleStatus,
  ExecutionPhase,
  ExecutionTerminalStatus,
  ExecutionStatus,
  ApprovalRiskLevel,
  ApprovalDecisionValue,
  ApprovalScopeValue,
  ApprovalStatusValue,
];

export const WORK_OBJECTS: readonly ObjectSchema[] = [
  WorkItemDto,
  WorkMilestoneDto,
  WorkItemDependencyDto,
  ScmWorkLinkDto,
  WorkViewsQueryResponse,
  CreateWorkItemRequest,
  PatchWorkItemRequest,
  CreateWorkDependencyRequest,
  WorkMilestonesListResponse,
  CreateWorkMilestoneRequest,
  ScmConnectionDto,
  CreateScmConnectionRequest,
  CreateScmConnectionResponse,
  ScmWebhookResponse,
  TaskExecutionDto,
  ApprovalRequestDto,
  ProjectDto,
  ProjectsListResponse,
  CreateProjectRequest,
  PatchProjectRequest,
  ProjectScmBindingDto,
  ProjectScmBindingsListResponse,
  CreateProjectScmBindingRequest,
  PatchProjectScmBindingRequest,
  CreateProjectScmBindingResponse,
  ProjectAutopilotRuleDto,
  ProjectAutopilotRulesListResponse,
  CreateProjectAutopilotRuleRequest,
  PatchProjectAutopilotRuleRequest,
  WorkItemAcceptanceRequest,
  WorkItemAcceptanceResponse,
  WorkItemWakeupDto,
  WorkItemWakeupsListResponse,
  CreateWorkItemWakeupRequest,
  ProjectKnowledgeCardDto,
  ProjectKnowledgeCardsListResponse,
  CreateProjectKnowledgeCardRequest,
  PatchProjectKnowledgeCardRequest,
  ProjectAssetDto,
  ProjectAssetsListResponse,
  CreateProjectAssetRequest,
  ProjectSquadDto,
  ProjectSquadsListResponse,
  CreateProjectSquadRequest,
  PatchProjectSquadRequest,
  ProjectAssistantDigestResponse,
  DispatchContextPackResponse,
  IssueTrackerConnectorInfoDto,
  IssueTrackerConnectorsResponse,
  CompanionProfilePolicyDto,
  CompanionPoliciesListResponse,
  UpsertCompanionPolicyRequest,
  ProjectAssistantConfigDto,
  PatchProjectAssistantConfigRequest,
  ConfigDiffEntryDto,
  CompileAgentConfigRequest,
  CompileAgentConfigResponse,
  ApplyAgentConfigRequest,
  ApplyAgentConfigResponse,
  TriggerSquadDispatchRequest,
  TriggerSquadDispatchResponse,
  BootstrapRepoWikiRequest,
  BootstrapRepoWikiResponse,
  PostAssistantDigestResponse,
  IssueTrackerWebhookSyncResponse,
];
