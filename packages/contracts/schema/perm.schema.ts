import { type EnumSchema, type ObjectSchema, T } from "./_dsl.ts";

export const AgentReplyMode = T.Enum("AgentReplyMode", ["mention_only", "autonomous_observe"]);
export const ApprovalTarget = T.Enum("ApprovalTarget", ["owner", "requester"]);
export const AgentState = T.Enum("AgentState", ["active", "disabled"]);
export const PermissionTargetType = T.Enum("PermissionTargetType", ["agent", "role_tag"]);
export const PermissionSubjectKind = T.Enum("PermissionSubjectKind", [
  "user",
  "role_tag",
  "agent",
  "everyone_member",
]);
export const PermissionResourceKind = T.Enum("PermissionResourceKind", [
  "agent",
  "conversation",
  "work_item",
  "milestone",
  "repo_workspace",
]);
export const PermissionDiffOp = T.Enum("PermissionDiffOp", ["add", "remove", "modify"]);

export const RolePermissions = T.Object("RolePermissions", {
  space_admin: T.Array(T.String()),
  chat_access: T.Array(T.String()),
  work_scm: T.Array(T.String()),
  agent_device: T.Array(T.String()),
});

export const RoleTagDto = T.Object("RoleTagDto", {
  id: T.String(),
  channel_id: T.String(),
  name: T.String(),
  color_hex: T.String(),
  permissions: T.Ref("RolePermissions"),
  sort_order: T.Int32(),
  created_at: T.Int64(),
});

export const RoleListResponse = T.Object("RoleListResponse", {
  items: T.Array(T.Ref("RoleTagDto")),
});

export const CreateRoleRequest = T.Object("CreateRoleRequest", {
  name: T.String(),
  color_hex: T.Optional(T.String()),
  permissions: T.Ref("RolePermissions"),
  sort_order: T.Optional(T.Int32()),
});

export const PatchRoleRequest = T.Object("PatchRoleRequest", {
  name: T.Optional(T.String()),
  color_hex: T.Optional(T.String()),
  permissions: T.Optional(T.Ref("RolePermissions")),
  sort_order: T.Optional(T.Int32()),
});

export const GuestVisibilityDto = T.Object("GuestVisibilityDto", {
  user_id: T.Optional(T.String()),
  conversation_ids: T.Array(T.String()),
  work_item_ids: T.Array(T.String()),
  milestone_ids: T.Array(T.String()),
});

export const WorkerDeviceDto = T.Object("WorkerDeviceDto", {
  id: T.String(),
  channel_id: T.String(),
  owner_user_id: T.String(),
  display_name: T.String(),
  os_platform: T.String(),
  role_labels: T.Array(T.String()),
  capabilities: T.JsonMap(),
  buddy_agent_id: T.Optional(T.String()),
  last_seen_at: T.Optional(T.Nullable(T.Int64())),
  is_online: T.Bool(),
  created_at: T.Int64(),
});

export const WorkerDevicesListResponse = T.Object("WorkerDevicesListResponse", {
  items: T.Array(T.Ref("WorkerDeviceDto")),
  max_worker_devices: T.Int32(),
});

export const RegisterWorkerDeviceRequest = T.Object("RegisterWorkerDeviceRequest", {
  id: T.Optional(T.String()),
  display_name: T.String(),
  os_platform: T.String(),
  role_labels: T.Optional(T.Array(T.String())),
  capabilities: T.Optional(T.JsonMap()),
  buddy_agent_id: T.Optional(T.String()),
});

export const AgentProfileDto = T.Object("AgentProfileDto", {
  id: T.String(),
  channel_id: T.String(),
  owner_user_id: T.String(),
  worker_device_id: T.String(),
  core_agent_slug: T.String(),
  handle: T.String(),
  display_name: T.String(),
  avatar_pet_key: T.String(),
  bio_card: T.JsonMap(),
  default_reply_mode: T.Ref("AgentReplyMode"),
  approval_target: T.Ref("ApprovalTarget"),
  state: T.Ref("AgentState"),
  trusted_peer_ids: T.Optional(T.Array(T.String())),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const AgentProfilesListResponse = T.Object("AgentProfilesListResponse", {
  items: T.Array(T.Ref("AgentProfileDto")),
});

export const CreateAgentProfileRequest = T.Object("CreateAgentProfileRequest", {
  worker_device_id: T.String(),
  core_agent_slug: T.String(),
  handle: T.String(),
  display_name: T.String(),
  avatar_pet_key: T.Optional(T.String()),
  bio_card: T.Optional(T.JsonMap()),
  default_reply_mode: T.Optional(T.Ref("AgentReplyMode")),
  approval_target: T.Optional(T.Ref("ApprovalTarget")),
});

export const PatchAgentCardRequest = T.Object("PatchAgentCardRequest", {
  display_name: T.Optional(T.String()),
  avatar_pet_key: T.Optional(T.String()),
  bio_card: T.Optional(T.JsonMap()),
  default_reply_mode: T.Optional(T.Ref("AgentReplyMode")),
  approval_target: T.Optional(T.Ref("ApprovalTarget")),
  trusted_peer_ids: T.Optional(T.Array(T.String())),
  state: T.Optional(T.Ref("AgentState")),
});

export const PermissionGrantDto = T.Object("PermissionGrantDto", {
  id: T.Optional(T.String()),
  channel_id: T.Optional(T.String()),
  subject_kind: T.Ref("PermissionSubjectKind"),
  subject_id: T.String(),
  resource_kind: T.Ref("PermissionResourceKind"),
  resource_id: T.String(),
  actions: T.Array(T.String()),
  constraints: T.JsonMap(),
  source_prompt: T.Optional(T.String()),
  created_by: T.Optional(T.String()),
  created_at: T.Optional(T.Int64()),
});

export const PermissionDiffEntry = T.Object("PermissionDiffEntry", {
  op: T.Ref("PermissionDiffOp"),
  subject_kind: T.String(),
  subject_id: T.String(),
  resource_kind: T.String(),
  resource_id: T.String(),
  before_actions: T.Optional(T.Array(T.String())),
  after_actions: T.Optional(T.Array(T.String())),
  constraints: T.Optional(T.JsonMap()),
  summary: T.String(),
});

export const CompileNlPermissionsRequest = T.Object("CompileNlPermissionsRequest", {
  target_type: T.Ref("PermissionTargetType"),
  target_id: T.String(),
  instruction: T.String(),
});

export const CompileNlPermissionsResponse = T.Object("CompileNlPermissionsResponse", {
  proposed_grants: T.Array(T.Ref("PermissionGrantDto")),
  diff_summary: T.Array(T.Ref("PermissionDiffEntry")),
  warnings: T.Array(T.String()),
  source_prompt: T.String(),
});

export const PutPermissionGrantsRequest = T.Object("PutPermissionGrantsRequest", {
  target_type: T.Ref("PermissionTargetType"),
  target_id: T.String(),
  source_prompt: T.Optional(T.String()),
  grants: T.Array(T.Ref("PermissionGrantDto")),
});

export const PermissionGrantsResponse = T.Object("PermissionGrantsResponse", {
  items: T.Array(T.Ref("PermissionGrantDto")),
});

export const PERM_ENUMS: readonly EnumSchema[] = [
  AgentReplyMode,
  ApprovalTarget,
  AgentState,
  PermissionTargetType,
  PermissionSubjectKind,
  PermissionResourceKind,
  PermissionDiffOp,
];

export const PERM_OBJECTS: readonly ObjectSchema[] = [
  RolePermissions,
  RoleTagDto,
  RoleListResponse,
  CreateRoleRequest,
  PatchRoleRequest,
  GuestVisibilityDto,
  WorkerDeviceDto,
  WorkerDevicesListResponse,
  RegisterWorkerDeviceRequest,
  AgentProfileDto,
  AgentProfilesListResponse,
  CreateAgentProfileRequest,
  PatchAgentCardRequest,
  PermissionGrantDto,
  PermissionDiffEntry,
  CompileNlPermissionsRequest,
  CompileNlPermissionsResponse,
  PutPermissionGrantsRequest,
  PermissionGrantsResponse,
];
