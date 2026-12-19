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
  "department",
  "department_subtree",
  "department_head",
]);
export const PermissionResourceKind = T.Enum("PermissionResourceKind", [
  "agent",
  "conversation",
  "work_item",
  "milestone",
  "repo_workspace",
  "department",
  "project",
  "companion",
  "node_pool",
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

// --- Doc 09: Org Hierarchy (Department Tree), Feishu-Style Delegated Admin Chains & Jira/QwenWork Permission Schemes ---

export const DepartmentVisibilityMode = T.Enum("DepartmentVisibilityMode", [
  "standard",
  "confidential",
]);

export const DepartmentMemberRole = T.Enum("DepartmentMemberRole", [
  "head",
  "sub_admin",
  "member",
]);

export const DelegatedCapability = T.Enum("DelegatedCapability", [
  "dept.manage_members",
  "dept.manage_structure",
  "dept.delegate_permissions",
  "dept.manage_projects",
  "dept.manage_agents_nodes",
  "dept.approve_gates",
  "dept.publish_preview",
]);

export const ProjectRoleKey = T.Enum("ProjectRoleKey", [
  "project_admin",
  "developer",
  "viewer",
]);

export const DepartmentMemberDto = T.Object("DepartmentMemberDto", {
  department_id: T.String(),
  user_id: T.String(),
  role: T.Ref("DepartmentMemberRole"),
  is_primary: T.Bool(),
  title: T.String(),
  joined_at: T.Int64(),
});

export const DepartmentDto = T.Object("DepartmentDto", {
  id: T.String(),
  channel_id: T.String(),
  parent_id: T.Optional(T.String()),
  name: T.String(),
  slug: T.String(),
  description: T.String(),
  visibility_mode: T.Ref("DepartmentVisibilityMode"),
  allow_parent_lead_inherit: T.Bool(),
  sort_order: T.Int32(),
  head_user_ids: T.Array(T.String()),
  members: T.Array(T.Ref("DepartmentMemberDto")),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const DepartmentsListResponse = T.Object("DepartmentsListResponse", {
  items: T.Array(T.Ref("DepartmentDto")),
});

export const CreateDepartmentRequest = T.Object("CreateDepartmentRequest", {
  parent_id: T.Optional(T.String()),
  name: T.String(),
  slug: T.Optional(T.String()),
  description: T.Optional(T.String()),
  visibility_mode: T.Optional(T.Ref("DepartmentVisibilityMode")),
  allow_parent_lead_inherit: T.Optional(T.Bool()),
  sort_order: T.Optional(T.Int32()),
});

export const PatchDepartmentRequest = T.Object("PatchDepartmentRequest", {
  parent_id: T.Optional(T.Nullable(T.String())),
  name: T.Optional(T.String()),
  description: T.Optional(T.String()),
  visibility_mode: T.Optional(T.Ref("DepartmentVisibilityMode")),
  allow_parent_lead_inherit: T.Optional(T.Bool()),
  sort_order: T.Optional(T.Int32()),
});

export const AssignDepartmentMemberRequest = T.Object("AssignDepartmentMemberRequest", {
  user_id: T.String(),
  role: T.Optional(T.Ref("DepartmentMemberRole")),
  is_primary: T.Optional(T.Bool()),
  title: T.Optional(T.String()),
});

export const DelegatedAdminRoleDto = T.Object("DelegatedAdminRoleDto", {
  id: T.String(),
  channel_id: T.String(),
  name: T.String(),
  description: T.String(),
  parent_role_id: T.Optional(T.String()),
  capabilities: T.Array(T.Ref("DelegatedCapability")),
  scope_department_ids: T.Array(T.String()),
  include_sub_departments: T.Bool(),
  member_user_ids: T.Array(T.String()),
  created_by: T.String(),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const DelegatedAdminRolesListResponse = T.Object("DelegatedAdminRolesListResponse", {
  items: T.Array(T.Ref("DelegatedAdminRoleDto")),
});

export const CreateDelegatedAdminRoleRequest = T.Object("CreateDelegatedAdminRoleRequest", {
  name: T.String(),
  description: T.Optional(T.String()),
  parent_role_id: T.Optional(T.String()),
  capabilities: T.Array(T.Ref("DelegatedCapability")),
  scope_department_ids: T.Array(T.String()),
  include_sub_departments: T.Optional(T.Bool()),
  member_user_ids: T.Optional(T.Array(T.String())),
});

export const PatchDelegatedAdminRoleRequest = T.Object("PatchDelegatedAdminRoleRequest", {
  name: T.Optional(T.String()),
  description: T.Optional(T.String()),
  capabilities: T.Optional(T.Array(T.Ref("DelegatedCapability"))),
  scope_department_ids: T.Optional(T.Array(T.String())),
  include_sub_departments: T.Optional(T.Bool()),
  member_user_ids: T.Optional(T.Array(T.String())),
});

export const PermissionSchemeRoleRuleDto = T.Object("PermissionSchemeRoleRuleDto", {
  role_key: T.Ref("ProjectRoleKey"),
  actions: T.Array(T.String()),
});

export const PermissionSchemeDto = T.Object("PermissionSchemeDto", {
  id: T.String(),
  channel_id: T.String(),
  key: T.String(),
  name: T.String(),
  description: T.String(),
  is_builtin: T.Bool(),
  role_rules: T.Array(T.Ref("PermissionSchemeRoleRuleDto")),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const PermissionSchemesListResponse = T.Object("PermissionSchemesListResponse", {
  items: T.Array(T.Ref("PermissionSchemeDto")),
});

export const CreatePermissionSchemeRequest = T.Object("CreatePermissionSchemeRequest", {
  key: T.String(),
  name: T.String(),
  description: T.Optional(T.String()),
  role_rules: T.Array(T.Ref("PermissionSchemeRoleRuleDto")),
});

export const PatchPermissionSchemeRequest = T.Object("PatchPermissionSchemeRequest", {
  name: T.Optional(T.String()),
  description: T.Optional(T.String()),
  role_rules: T.Optional(T.Array(T.Ref("PermissionSchemeRoleRuleDto"))),
});

export const ProjectRoleBindingDto = T.Object("ProjectRoleBindingDto", {
  role_key: T.Ref("ProjectRoleKey"),
  subject_kind: T.Ref("PermissionSubjectKind"),
  subject_id: T.String(),
});

export const ProjectPermissionBindingDto = T.Object("ProjectPermissionBindingDto", {
  project_id: T.String(),
  channel_id: T.String(),
  department_id: T.Optional(T.String()),
  scheme_id: T.String(),
  role_bindings: T.Array(T.Ref("ProjectRoleBindingDto")),
  updated_at: T.Int64(),
});

export const PutProjectPermissionBindingRequest = T.Object("PutProjectPermissionBindingRequest", {
  department_id: T.Optional(T.Nullable(T.String())),
  scheme_id: T.String(),
  role_bindings: T.Array(T.Ref("ProjectRoleBindingDto")),
});

export const EffectiveDelegatedGrantDto = T.Object("EffectiveDelegatedGrantDto", {
  source_role_id: T.String(),
  source_role_name: T.String(),
  capabilities: T.Array(T.Ref("DelegatedCapability")),
  governed_department_ids: T.Array(T.String()),
});

export const EffectivePermissionsSummaryResponse = T.Object("EffectivePermissionsSummaryResponse", {
  user_id: T.String(),
  base_role: T.Ref("BaseRole"),
  is_org_admin: T.Bool(),
  member_department_ids: T.Array(T.String()),
  head_department_ids: T.Array(T.String()),
  governed_department_ids: T.Array(T.String()),
  effective_capabilities: T.Array(T.Ref("DelegatedCapability")),
  delegated_grants: T.Array(T.Ref("EffectiveDelegatedGrantDto")),
});

export const CompileOrgDelegationRequest = T.Object("CompileOrgDelegationRequest", {
  instruction: T.String(),
});

export const CompileOrgDelegationResponse = T.Object("CompileOrgDelegationResponse", {
  plan_id: T.String(),
  summary_md: T.String(),
  diff_summary: T.Array(T.Ref("PermissionDiffEntry")),
  warnings: T.Array(T.String()),
  proposed_role: T.Optional(T.Ref("CreateDelegatedAdminRoleRequest")),
  confidential_department_ids: T.Array(T.String()),
});

export const ApplyOrgDelegationRequest = T.Object("ApplyOrgDelegationRequest", {
  plan_id: T.String(),
  proposed_role: T.Optional(T.Ref("CreateDelegatedAdminRoleRequest")),
  confidential_department_ids: T.Optional(T.Array(T.String())),
});

export const ApplyOrgDelegationResponse = T.Object("ApplyOrgDelegationResponse", {
  ok: T.Bool(),
  created_role: T.Optional(T.Ref("DelegatedAdminRoleDto")),
  updated_confidential_department_ids: T.Array(T.String()),
});

export const PERM_ENUMS: readonly EnumSchema[] = [
  AgentReplyMode,
  ApprovalTarget,
  AgentState,
  PermissionTargetType,
  PermissionSubjectKind,
  PermissionResourceKind,
  PermissionDiffOp,
  DepartmentVisibilityMode,
  DepartmentMemberRole,
  DelegatedCapability,
  ProjectRoleKey,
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
  DepartmentMemberDto,
  DepartmentDto,
  DepartmentsListResponse,
  CreateDepartmentRequest,
  PatchDepartmentRequest,
  AssignDepartmentMemberRequest,
  DelegatedAdminRoleDto,
  DelegatedAdminRolesListResponse,
  CreateDelegatedAdminRoleRequest,
  PatchDelegatedAdminRoleRequest,
  PermissionSchemeRoleRuleDto,
  PermissionSchemeDto,
  PermissionSchemesListResponse,
  CreatePermissionSchemeRequest,
  PatchPermissionSchemeRequest,
  ProjectRoleBindingDto,
  ProjectPermissionBindingDto,
  PutProjectPermissionBindingRequest,
  EffectiveDelegatedGrantDto,
  EffectivePermissionsSummaryResponse,
  CompileOrgDelegationRequest,
  CompileOrgDelegationResponse,
  ApplyOrgDelegationRequest,
  ApplyOrgDelegationResponse,
];
