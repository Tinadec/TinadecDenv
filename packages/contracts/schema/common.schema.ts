import { type ConstantGroup, type EnumSchema, type ObjectSchema, T } from "./_dsl.ts";

export const ID_PREFIXES = {
  user: "usr_",
  session: "ses_",
  dm_conversation: "dmc_",
  dm_message: "dmm_",
  channel: "chn_",
  role_tag: "rol_",
  worker_device: "dev_",
  agent_profile: "agt_",
  permission_grant: "grt_",
  conversation: "cnv_",
  message: "msg_",
  milestone: "mls_",
  work_item: "wrk_",
  work_dependency: "dep_",
  scm_connection: "scm_",
  scm_work_link: "swl_",
  task_execution: "exc_",
  approval_request: "apr_",
  attachment: "att_",
  connector_binding: "con_",
  invite: "inv_",
  request: "req_",
  lease: "lse_",
  rtc_room: "rtc_",
  project: "prj_",
  project_scm_binding: "psb_",
  project_autopilot_rule: "par_",
  work_thread: "wth_",
  interaction_gate: "gat_",
  canvas_board: "brd_",
  project_knowledge_card: "pkc_",
  project_asset: "pas_",
  project_squad: "sqd_",
  work_item_wakeup: "wkp_",
  work_item_comment: "wcm_",
  companion_policy: "cpl_",
  config_plan: "cfg_",
  department: "dpt_",
  delegated_admin_role: "dar_",
  permission_scheme: "psc_",
} as const;

export const COMMON_CONSTANTS: readonly ConstantGroup[] = [
  {
    name: "IdPrefix",
    valueType: "string",
    description: "Prefixed UUIDv7 entity identifier prefixes",
    entries: {
      User: ID_PREFIXES.user,
      Session: ID_PREFIXES.session,
      DmConversation: ID_PREFIXES.dm_conversation,
      DmMessage: ID_PREFIXES.dm_message,
      Channel: ID_PREFIXES.channel,
      RoleTag: ID_PREFIXES.role_tag,
      WorkerDevice: ID_PREFIXES.worker_device,
      AgentProfile: ID_PREFIXES.agent_profile,
      PermissionGrant: ID_PREFIXES.permission_grant,
      Conversation: ID_PREFIXES.conversation,
      Message: ID_PREFIXES.message,
      Milestone: ID_PREFIXES.milestone,
      WorkItem: ID_PREFIXES.work_item,
      WorkDependency: ID_PREFIXES.work_dependency,
      ScmConnection: ID_PREFIXES.scm_connection,
      ScmWorkLink: ID_PREFIXES.scm_work_link,
      TaskExecution: ID_PREFIXES.task_execution,
      ApprovalRequest: ID_PREFIXES.approval_request,
      Attachment: ID_PREFIXES.attachment,
      ConnectorBinding: ID_PREFIXES.connector_binding,
      Invite: ID_PREFIXES.invite,
      Request: ID_PREFIXES.request,
      Lease: ID_PREFIXES.lease,
      RtcRoom: ID_PREFIXES.rtc_room,
      Project: ID_PREFIXES.project,
      ProjectScmBinding: ID_PREFIXES.project_scm_binding,
      ProjectAutopilotRule: ID_PREFIXES.project_autopilot_rule,
      WorkThread: ID_PREFIXES.work_thread,
      InteractionGate: ID_PREFIXES.interaction_gate,
      CanvasBoard: ID_PREFIXES.canvas_board,
      ProjectKnowledgeCard: ID_PREFIXES.project_knowledge_card,
      ProjectAsset: ID_PREFIXES.project_asset,
      ProjectSquad: ID_PREFIXES.project_squad,
      WorkItemWakeup: ID_PREFIXES.work_item_wakeup,
      WorkItemComment: ID_PREFIXES.work_item_comment,
      CompanionPolicy: ID_PREFIXES.companion_policy,
      ConfigPlan: ID_PREFIXES.config_plan,
      Department: ID_PREFIXES.department,
      DelegatedAdminRole: ID_PREFIXES.delegated_admin_role,
      PermissionScheme: ID_PREFIXES.permission_scheme,
    },
  },
];

export const ClientKind = T.Enum("ClientKind", ["web", "mygo_desktop", "mygo_mobile"]);
export const DeviceRole = T.Enum("DeviceRole", ["worker", "viewer"]);
export const HostMode = T.Enum("HostMode", ["selfhost", "official_cloud"]);
export const PlanTier = T.Enum("PlanTier", ["free", "pro_expanded", "enterprise_custom"]);
export const LicenseState = T.Enum("LicenseState", ["active", "grace", "readonly_expired"]);
export const LicenseSource = T.Enum("LicenseSource", [
  "offline_license",
  "official_quota_token",
  "free_default",
]);
export const ChatStyle = T.Enum("ChatStyle", ["bubble", "compact"]);
export const BaseRole = T.Enum("BaseRole", ["owner", "admin", "member", "guest"]);

export const ProblemDetails = T.Object(
  "ProblemDetails",
  {
    code: T.String(),
    message: T.String(),
    details: T.Optional(T.JsonMap()),
    request_id: T.String(),
    type: T.Optional(T.String()),
    title: T.Optional(T.String()),
    status: T.Optional(T.Int32()),
    detail: T.Optional(T.String()),
    instance: T.Optional(T.String()),
  },
  { description: "RFC 9457 Problem Details error envelope" },
);

export const ServerHealthResponse = T.Object(
  "ServerHealthResponse",
  {
    status: T.String(),
    service: T.String(),
    mode: T.Ref("HostMode"),
    time: T.Int64(),
    server_version: T.String(),
    protocol_version: T.Int32(),
  },
  { description: "Static server health and compile-time version metadata" },
);

export const DeleteResult = T.Object("DeleteResult", {
  deleted: T.Bool(),
  id: T.String(),
});

export const UserSummaryDto = T.Object("UserSummaryDto", {
  id: T.String(),
  handle: T.String(),
  display_name: T.String(),
  avatar_url: T.String(),
  status_text: T.Optional(T.String()),
});

export const LicensePayload = T.Object("LicensePayload", {
  channel_id: T.String(),
  instance_pubkey_hex: T.String(),
  plan_tier: T.Ref("PlanTier"),
  max_members: T.Int32(),
  max_worker_devices: T.Int32(),
  relay_enabled: T.Bool(),
  allow_local_auth: T.Bool(),
  grace_days: T.Int32(),
  issued_at: T.Int64(),
  expires_at: T.Optional(T.Nullable(T.Int64())),
});

export const LicensePolicy = T.Object("LicensePolicy", {
  payload: T.Ref("LicensePayload"),
  signature_b64: T.String(),
  key_id: T.Optional(T.String()),
});

export const SignedQuotaToken = T.Object("SignedQuotaToken", {
  sub: T.String(),
  iss: T.String(),
  instance_pubkey_hex: T.String(),
  plan_tier: T.Ref("PlanTier"),
  max_members: T.Int32(),
  max_worker_devices: T.Int32(),
  relay_enabled: T.Bool(),
  allow_local_auth: T.Bool(),
  grace_days: T.Int32(),
  issued_at: T.Int64(),
  grace_until: T.Int64(),
  exp: T.Int64(),
});

export const EffectivePolicy = T.Object("EffectivePolicy", {
  channel_id: T.String(),
  state: T.Ref("LicenseState"),
  source: T.Ref("LicenseSource"),
  plan_tier: T.Ref("PlanTier"),
  singleton_lock: T.Bool(),
  max_members: T.Int32(),
  max_worker_devices: T.Int32(),
  current_members: T.Int32(),
  current_workers: T.Int32(),
  relay_enabled: T.Bool(),
  allow_local_auth: T.Bool(),
  grace_until: T.Optional(T.Nullable(T.Int64())),
  expires_at: T.Optional(T.Nullable(T.Int64())),
});

export const COMMON_ENUMS: readonly EnumSchema[] = [
  ClientKind,
  DeviceRole,
  HostMode,
  PlanTier,
  LicenseState,
  LicenseSource,
  ChatStyle,
  BaseRole,
];

export const COMMON_OBJECTS: readonly ObjectSchema[] = [
  ProblemDetails,
  ServerHealthResponse,
  DeleteResult,
  UserSummaryDto,
  LicensePayload,
  LicensePolicy,
  SignedQuotaToken,
  EffectivePolicy,
];
