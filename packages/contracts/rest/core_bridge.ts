import { type ConstantGroup, type EnumSchema, type ObjectSchema, T } from "../schema/_dsl.ts";

export const CORE_BRIDGE_DEFAULT_PORT = 48731;
export const CORE_BRIDGE_DEFAULT_URL = "http://127.0.0.1:48731";
export const DISCOVERY_SCHEMA_VERSION = "tinadec.discovery/v1";

export const CORE_BRIDGE_CONSTANTS: readonly ConstantGroup[] = [
  {
    name: "CoreBridgeConstants",
    valueType: "string",
    description: "TinadecCore bridge & tinadec.discovery/v1 constants",
    entries: {
      DefaultUrl: CORE_BRIDGE_DEFAULT_URL,
      DiscoverySchema: DISCOVERY_SCHEMA_VERSION,
      OfficeDeepLinkScheme: "tinadec-office://",
      DenvDeepLinkScheme: "tinadec-denv://",
    },
  },
];

export const DiscoveryProduct = T.Enum("DiscoveryProduct", ["TinadecOffice", "TinadecDenv"]);
export const CoreReadinessStatus = T.Enum("CoreReadinessStatus", [
  "ready",
  "degraded",
  "blocked",
]);
export const CoreReadinessItemStatus = T.Enum("CoreReadinessItemStatus", [
  "ready",
  "degraded",
  "blocked",
  "unavailable",
]);
export const CoreDispatchMode = T.Enum("CoreDispatchMode", [
  "queued",
  "insert",
  "parallel",
]);
export const CoreRunStreamKind = T.Enum("CoreRunStreamKind", [
  "started",
  "delta",
  "answer.started",
  "answer.delta",
  "answer.failed",
  "ack",
  "queued",
  "assigned",
  "steering",
  "context_conflict",
  "control",
  "done",
  "error",
]);

export const DiscoveryManifestDto = T.Object("DiscoveryManifestDto", {
  schema: T.String(),
  product: T.Ref("DiscoveryProduct"),
  version: T.String(),
  install_dir: T.String(),
  core_executable: T.Optional(T.String()),
  core_default_url: T.Optional(T.String()),
  daemon_executable: T.Optional(T.String()),
  daemon_default_url: T.Optional(T.String()),
  deep_link_scheme: T.String(),
  updated_at: T.Int64(),
});

export const CoreHealthResponse = T.Object("CoreHealthResponse", {
  name: T.String(),
  status: T.String(),
  version: T.String(),
  time: T.String(),
});

export const CoreReadinessItem = T.Object("CoreReadinessItem", {
  id: T.String(),
  status: T.Ref("CoreReadinessItemStatus"),
  reason_code: T.Optional(T.String()),
  reason: T.Optional(T.String()),
  action: T.Optional(T.String()),
  checked_at: T.String(),
  data: T.Optional(T.JsonMap()),
});

export const CoreReadinessReceipt = T.Object(
  "CoreReadinessReceipt",
  {
    status: T.Ref("CoreReadinessStatus"),
    checked_at: T.String(),
    items: T.Array(T.Ref("CoreReadinessItem")),
  },
  { description: "Matches TinadecCore GET /api/v1/readiness ReadinessReceipt" },
);

export const CoreAgentDirectoryItemDto = T.Object("CoreAgentDirectoryItemDto", {
  id: T.String(),
  slug: T.String(),
  display_name: T.String(),
  i18n: T.Optional(T.JsonMap()),
  layer: T.String(),
  role: T.String(),
  source_kind: T.String(),
  source_key: T.String(),
  base_prompt_pipeline_id: T.Optional(T.String()),
  provenance: T.Optional(T.JsonAny()),
  managed: T.Bool(),
  writable: T.Bool(),
  enabled: T.Bool(),
  status: T.String(),
  revision: T.Int64(),
  version: T.Int32(),
  current_version_id: T.Optional(T.String()),
  configured_strategy: T.Optional(T.JsonAny()),
  mode_usages: T.Optional(T.Array(T.JsonAny())),
  effective_previews: T.Optional(T.JsonMap()),
  recent_invocation: T.Optional(T.JsonAny()),
  updated_at: T.String(),
  model_binding: T.Optional(T.JsonAny()),
  pack_id: T.Optional(T.String()),
  pack_managed: T.Bool(),
  pack_disabled: T.Bool(),
});

export const CoreAgentPackInstallationDto = T.Object("CoreAgentPackInstallationDto", {
  pack_id: T.String(),
  owner: T.String(),
  product_id: T.String(),
  name: T.String(),
  status: T.String(),
  active_version: T.Optional(T.String()),
  integrity_digest: T.Optional(T.String()),
  revision: T.Int64(),
  installed_at: T.String(),
  updated_at: T.String(),
  default_mode_version_id: T.Optional(T.String()),
});

export const CoreModelOverrideDto = T.Object("CoreModelOverrideDto", {
  provider_instance_id: T.String(),
  model: T.Optional(T.String()),
});

export const CoreCreateSessionRequest = T.Object("CoreCreateSessionRequest", {
  view_mode: T.Optional(T.String()),
  project_id: T.Optional(T.String()),
  title: T.Optional(T.String()),
  mode_version_id: T.Optional(T.String()),
  meeting_model_override: T.Optional(T.Ref("CoreModelOverrideDto")),
  permission_mode: T.Optional(T.String()),
  space_options: T.Optional(T.JsonMap()),
  conversation_node_key: T.Optional(T.String()),
  origin: T.Optional(T.String()),
  board_task_id: T.Optional(T.String()),
});

export const CoreSessionDto = T.Object("CoreSessionDto", {
  id: T.String(),
  storage_id: T.Optional(T.String()),
  project_id: T.Optional(T.String()),
  title: T.Optional(T.String()),
  status: T.String(),
  view_mode: T.String(),
  origin: T.Optional(T.String()),
  board_task_id: T.Optional(T.String()),
  mode_version_id: T.Optional(T.String()),
  conversation_node_key: T.Optional(T.String()),
  conversation_template_slug: T.Optional(T.String()),
  meeting_model_override: T.Optional(T.Ref("CoreModelOverrideDto")),
  permission_mode: T.String(),
  space_options: T.Optional(T.JsonMap()),
  settings_revision: T.Int32(),
  has_update: T.Bool(),
  latest_mode_version_id: T.Optional(T.String()),
  summary: T.Optional(T.String()),
  history_revision: T.Int32(),
  created_at: T.String(),
  updated_at: T.String(),
  lifecycle_status: T.String(),
  trashed_at: T.Optional(T.String()),
});

export const CoreInteractionRequest = T.Object("CoreInteractionRequest", {
  content: T.Optional(T.String()),
  client_message_id: T.Optional(T.String()),
  client_request_id: T.Optional(T.String()),
  mode_version_id: T.Optional(T.String()),
  permission_mode: T.Optional(T.String()),
  dispatch_mode: T.Optional(T.Ref("CoreDispatchMode")),
  target_run_id: T.Optional(T.String()),
  expected_context_revision: T.Optional(T.Int32()),
  expected_settings_revision: T.Optional(T.Int32()),
  meeting_model_override: T.Optional(T.Ref("CoreModelOverrideDto")),
  clear_meeting_model_override: T.Optional(T.Bool()),
  space_options: T.Optional(T.JsonMap()),
  attachment_ids: T.Optional(T.Array(T.String())),
  staged_attachment_ids: T.Optional(T.Array(T.String())),
  interrupt: T.Optional(T.Bool()),
  interface_locale: T.Optional(T.String()),
});

export const CoreInteractionResponse = T.Object("CoreInteractionResponse", {
  interaction_id: T.String(),
  session_id: T.String(),
  run_id: T.Optional(T.String()),
  turn_id: T.Optional(T.String()),
  message_id: T.Optional(T.String()),
  dispatch_mode: T.Optional(T.String()),
  status: T.String(),
  mode_version_id: T.Optional(T.String()),
  meeting_model_override: T.Optional(T.Ref("CoreModelOverrideDto")),
  client_message_id: T.String(),
  context_revision: T.Int32(),
  stream_cursor: T.Optional(T.Int64()),
  correlation_id: T.String(),
  client_request_id: T.Optional(T.String()),
  enqueued_seq: T.Optional(T.Int64()),
  stage: T.Optional(T.String()),
  idempotent_replay: T.Optional(T.Bool()),
});

export const CoreRunStreamEventDto = T.Object("CoreRunStreamEventDto", {
  run_id: T.String(),
  turn_id: T.String(),
  message_id: T.Optional(T.String()),
  seq: T.Int64(),
  purpose: T.String(),
  kind: T.Ref("CoreRunStreamKind"),
  occurred_at: T.String(),
  delta: T.Optional(T.String()),
  usage: T.Optional(T.JsonAny()),
  finish_reason: T.Optional(T.String()),
  error_category: T.Optional(T.String()),
  safe_error_message: T.Optional(T.String()),
});

export const CoreEventEnvelopeDto = T.Object("CoreEventEnvelopeDto", {
  version: T.String(),
  event_id: T.String(),
  event_type: T.String(),
  timestamp: T.String(),
  session_id: T.Optional(T.String()),
  run_id: T.Optional(T.String()),
  payload: T.JsonMap(),
});

export const CorePermissionRequestDto = T.Object("CorePermissionRequestDto", {
  id: T.String(),
  tenant_id: T.Optional(T.String()),
  workspace_id: T.Optional(T.String()),
  subject_principal_id: T.Optional(T.String()),
  subject_agent_instance_id: T.Optional(T.String()),
  parent_agent_instance_id: T.Optional(T.String()),
  capability: T.String(),
  action: T.String(),
  resource: T.Optional(T.String()),
  run_id: T.Optional(T.String()),
  task_id: T.Optional(T.String()),
  risk: T.String(),
  expected_cost: T.Optional(T.Float64()),
  status: T.String(),
  authorization_decision_id: T.Optional(T.String()),
  capability_grant_id: T.Optional(T.String()),
  capability_lease_id: T.Optional(T.String()),
  decided_by_device_id: T.Optional(T.String()),
  decided_by_device_name: T.Optional(T.String()),
  expires_at: T.Optional(T.String()),
  created_at: T.String(),
  updated_at: T.String(),
});

export const CorePermissionDecisionRequest = T.Object("CorePermissionDecisionRequest", {
  approve: T.Bool(),
  approver_agent_instance_id: T.Optional(T.String()),
  approval_delegation_id: T.Optional(T.String()),
  reason: T.Optional(T.String()),
});

export const CorePermissionDecisionResponse = T.Object("CorePermissionDecisionResponse", {
  request: T.Ref("CorePermissionRequestDto"),
  decision: T.JsonAny(),
  grant: T.Optional(T.JsonAny()),
  lease: T.Optional(T.JsonAny()),
});

export const CoreRememberRuleDto = T.Object("CoreRememberRuleDto", {
  kind: T.String(),
  pattern: T.Optional(T.String()),
  scope: T.Optional(T.String()),
});

export const CoreApprovalDto = T.Object("CoreApprovalDto", {
  id: T.String(),
  session_id: T.Optional(T.String()),
  run_id: T.Optional(T.String()),
  task_id: T.Optional(T.String()),
  project_id: T.Optional(T.String()),
  agent_instance_id: T.Optional(T.String()),
  execution_id: T.Optional(T.String()),
  kind: T.String(),
  tool_id: T.String(),
  risk: T.String(),
  summary: T.Optional(T.String()),
  summary_code: T.Optional(T.String()),
  arguments: T.Optional(T.String()),
  command: T.Optional(T.String()),
  cwd: T.Optional(T.String()),
  resource_path: T.Optional(T.String()),
  status: T.String(),
  request_hash: T.Optional(T.String()),
  consumed_by_execution_id: T.Optional(T.String()),
  decision: T.Optional(T.String()),
  decision_reason: T.Optional(T.String()),
  decided_by_device_id: T.Optional(T.String()),
  decided_by_device_name: T.Optional(T.String()),
  decided_at: T.Optional(T.String()),
  consumed_at: T.Optional(T.String()),
  expires_at: T.Optional(T.String()),
  created_at: T.String(),
  updated_at: T.String(),
});

export const CoreApprovalDecisionRequest = T.Object("CoreApprovalDecisionRequest", {
  decision: T.Ref("ApprovalDecisionValue"),
  reason: T.Optional(T.String()),
  scope: T.Optional(T.Ref("ApprovalScopeValue")),
  remember_rule: T.Optional(T.Ref("CoreRememberRuleDto")),
});

export const CoreApprovalDecisionResponse = T.Object("CoreApprovalDecisionResponse", {
  id: T.String(),
  status: T.String(),
  decided_at: T.Optional(T.String()),
  scope: T.Optional(T.String()),
  run_scope_released: T.Optional(T.Bool()),
  pre_authorization_id: T.Optional(T.String()),
  capability_grant_id: T.Optional(T.String()),
  created_rule_id: T.Optional(T.String()),
  decision_reason: T.Optional(T.String()),
  decided_by_device_id: T.Optional(T.String()),
  decided_by_device_name: T.Optional(T.String()),
  user_tool_action_id: T.Optional(T.String()),
  action: T.Optional(T.String()),
});

export const CORE_BRIDGE_ENUMS: readonly EnumSchema[] = [
  DiscoveryProduct,
  CoreReadinessStatus,
  CoreReadinessItemStatus,
  CoreDispatchMode,
  CoreRunStreamKind,
];

export const CORE_BRIDGE_OBJECTS: readonly ObjectSchema[] = [
  DiscoveryManifestDto,
  CoreHealthResponse,
  CoreReadinessItem,
  CoreReadinessReceipt,
  CoreAgentDirectoryItemDto,
  CoreAgentPackInstallationDto,
  CoreModelOverrideDto,
  CoreCreateSessionRequest,
  CoreSessionDto,
  CoreInteractionRequest,
  CoreInteractionResponse,
  CoreRunStreamEventDto,
  CoreEventEnvelopeDto,
  CorePermissionRequestDto,
  CorePermissionDecisionRequest,
  CorePermissionDecisionResponse,
  CoreRememberRuleDto,
  CoreApprovalDto,
  CoreApprovalDecisionRequest,
  CoreApprovalDecisionResponse,
];

export const CORE_BRIDGE_COLLECTION_SERIALIZABLES: readonly string[] = [
  "IReadOnlyList<CoreAgentDirectoryItemDto>",
  "IReadOnlyList<CoreAgentPackInstallationDto>",
  "IReadOnlyList<CorePermissionRequestDto>",
  "IReadOnlyList<CoreApprovalDto>",
];
