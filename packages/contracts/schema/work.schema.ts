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
  linked_thread_id: T.Optional(T.Nullable(T.String())),
  git_branch: T.Optional(T.Nullable(T.String())),
  pr_url: T.Optional(T.Nullable(T.String())),
  ci_status: T.Optional(T.Nullable(T.Ref("WorkItemCiStatus"))),
  acceptance_status: T.Optional(T.Nullable(T.Ref("WorkItemAcceptanceStatus"))),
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
  linked_thread_id: T.Optional(T.String()),
  git_branch: T.Optional(T.String()),
  pr_url: T.Optional(T.String()),
  ci_status: T.Optional(T.Ref("WorkItemCiStatus")),
  acceptance_status: T.Optional(T.Ref("WorkItemAcceptanceStatus")),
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
  linked_thread_id: T.Optional(T.Nullable(T.String())),
  git_branch: T.Optional(T.Nullable(T.String())),
  pr_url: T.Optional(T.Nullable(T.String())),
  ci_status: T.Optional(T.Nullable(T.Ref("WorkItemCiStatus"))),
  acceptance_status: T.Optional(T.Nullable(T.Ref("WorkItemAcceptanceStatus"))),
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
  workflow_config_json: T.Optional(T.JsonMap()),
});

export const PatchProjectRequest = T.Object("PatchProjectRequest", {
  slug: T.Optional(T.String()),
  name: T.Optional(T.String()),
  description_md: T.Optional(T.String()),
  default_node_id: T.Optional(T.Nullable(T.String())),
  default_mode_slug: T.Optional(T.String()),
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
];
