import { type EnumSchema, type ObjectSchema, T } from "./_dsl.ts";

export const SetupActivateMode = T.Enum("SetupActivateMode", [
  "official_bind",
  "offline_license",
]);
export const InviteRole = T.Enum("InviteRole", ["member", "guest"]);
export const ConversationKind = T.Enum("ConversationKind", [
  "group",
  "announcement",
  "agent_dm",
  "member_dm",
]);
export const ConversationVisibility = T.Enum("ConversationVisibility", ["members", "private"]);
export const MessageSenderKind = T.Enum("MessageSenderKind", [
  "user",
  "agent",
  "connector_external",
  "system",
]);
export const MessageKind = T.Enum("MessageKind", [
  "text",
  "work_card",
  "approval_card",
  "agent_report",
  "file",
  "rtc_event",
  "p2p_file_receipt",
  "call_record",
  "system",
]);
export const SearchScope = T.Enum("SearchScope", ["messages", "work", "files"]);
export const AttachmentScopeKind = T.Enum("AttachmentScopeKind", ["conversation", "work_item"]);
export const PrincipalKind = T.Enum("PrincipalKind", ["user", "agent"]);

export const PrincipalRef = T.Object("PrincipalRef", {
  kind: T.Ref("PrincipalKind"),
  id: T.String(),
});

export const SetupStatusResponse = T.Object("SetupStatusResponse", {
  initialized: T.Bool(),
  host_mode: T.Ref("HostMode"),
  channel_id: T.Optional(T.String()),
  instance_pubkey_hex: T.String(),
  policy: T.Optional(T.Ref("EffectivePolicy")),
});

export const SetupActivateRequest = T.Object("SetupActivateRequest", {
  mode: T.Ref("SetupActivateMode"),
  channel_id: T.Optional(T.String()),
  channel_secret: T.Optional(T.String()),
  name: T.Optional(T.String()),
  description: T.Optional(T.String()),
  official_url: T.Optional(T.String()),
  offline_license: T.Optional(T.Ref("LicensePolicy")),
});

export const SetupActivateResponse = T.Object("SetupActivateResponse", {
  channel: T.Ref("ChannelDto"),
  policy: T.Ref("EffectivePolicy"),
});

export const ImportLicenseRequest = T.Object("ImportLicenseRequest", {
  offline_license: T.Ref("LicensePolicy"),
});

export const ImportLicenseResponse = T.Object("ImportLicenseResponse", {
  policy: T.Ref("EffectivePolicy"),
});

export const ChannelDto = T.Object("ChannelDto", {
  id: T.String(),
  name: T.String(),
  description: T.String(),
  avatar_url: T.Optional(T.String()),
  default_chat_style: T.Ref("ChatStyle"),
  owner_user_id: T.String(),
  last_official_sync_at: T.Optional(T.Nullable(T.Int64())),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const ChannelGetResponse = T.Object("ChannelGetResponse", {
  channel: T.Ref("ChannelDto"),
  policy: T.Ref("EffectivePolicy"),
});

export const ChannelPatchRequest = T.Object("ChannelPatchRequest", {
  name: T.Optional(T.String()),
  description: T.Optional(T.String()),
  avatar_url: T.Optional(T.String()),
  default_chat_style: T.Optional(T.Ref("ChatStyle")),
});

export const ChannelPatchResponse = T.Object("ChannelPatchResponse", {
  channel: T.Ref("ChannelDto"),
});

export const CreateInviteRequest = T.Object("CreateInviteRequest", {
  base_role: T.Ref("InviteRole"),
  max_uses: T.Optional(T.Int32()),
  expires_in_sec: T.Optional(T.Int64()),
  visible_conversation_ids: T.Optional(T.Array(T.String())),
  visible_work_item_ids: T.Optional(T.Array(T.String())),
});

export const InviteResponse = T.Object("InviteResponse", {
  invite_id: T.String(),
  invite_code: T.String(),
  invite_url: T.String(),
  base_role: T.Ref("InviteRole"),
  expires_at: T.Optional(T.Nullable(T.Int64())),
});

export const JoinChannelRequest = T.Object("JoinChannelRequest", {
  invite_code: T.String(),
  handle: T.Optional(T.String()),
  display_name: T.Optional(T.String()),
  avatar_url: T.Optional(T.String()),
});

export const ChannelMemberDto = T.Object("ChannelMemberDto", {
  channel_id: T.String(),
  user_id: T.String(),
  base_role: T.Ref("BaseRole"),
  role_tag_ids: T.Array(T.String()),
  display_name: T.String(),
  avatar_url: T.String(),
  joined_at: T.Int64(),
});

export const JoinChannelResponse = T.Object("JoinChannelResponse", {
  member: T.Ref("ChannelMemberDto"),
  channel: T.Ref("ChannelDto"),
});

export const ConversationDto = T.Object("ConversationDto", {
  id: T.String(),
  channel_id: T.String(),
  kind: T.Ref("ConversationKind"),
  title: T.String(),
  avatar_url: T.Optional(T.String()),
  visibility: T.Ref("ConversationVisibility"),
  last_seq: T.Int64(),
  read_seq: T.Int64(),
  mention_unread: T.Int32(),
  last_preview_text: T.Optional(T.String()),
  last_message_at: T.Optional(T.Nullable(T.Int64())),
  pinned: T.Bool(),
  muted: T.Bool(),
  notification_pref: T.Optional(T.String()),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const ConversationsListResponse = T.Object("ConversationsListResponse", {
  items: T.Array(T.Ref("ConversationDto")),
});

// Only confirmed dissolutions among the caller's requested conversation IDs.
export const ConversationDeletionsResponse = T.Object("ConversationDeletionsResponse", {
  channel_id: T.String(),
  user_id: T.String(),
  conversation_ids: T.Array(T.String()),
});

export const CreateConversationRequest = T.Object("CreateConversationRequest", {
  kind: T.Ref("ConversationKind"),
  title: T.String(),
  avatar_url: T.Optional(T.String()),
  visibility: T.Optional(T.Ref("ConversationVisibility")),
  member_refs: T.Optional(T.Array(T.Ref("PrincipalRef"))),
  autonomous_agent_ids: T.Optional(T.Array(T.String())),
});

export const AgentDispatchStatus = T.Enum("AgentDispatchStatus", [
  "pending", "dispatching", "retrying", "queued", "running", "awaiting_approval", "completed", "failed", "cancelled",
]);

export const AgentDispatchDto = T.Object("AgentDispatchDto", {
  id: T.String(),
  message_id: T.String(),
  target_id: T.String(),
  target_name: T.String(),
  runtime: T.String(),
  status: T.Ref("AgentDispatchStatus"),
  execution_id: T.String(),
  attempts: T.Int32(),
  error_code: T.String(),
  next_retry_at: T.Int64(),
  updated_at: T.Int64(),
});

export const AgentDispatchList = T.Object("AgentDispatchList", {
  items: T.Array(T.Ref("AgentDispatchDto")),
});

export const MessageDto = T.Object("MessageDto", {
  id: T.String(),
  channel_id: T.String(),
  conversation_id: T.String(),
  seq: T.Int64(),
  sender_kind: T.Ref("MessageSenderKind"),
  sender_id: T.String(),
  client_msg_id: T.String(),
  thread_root_id: T.Optional(T.Nullable(T.String())),
  reply_to_id: T.Optional(T.Nullable(T.String())),
  kind: T.Ref("MessageKind"),
  body_text: T.String(),
  payload_json: T.JsonMap(),
  created_at: T.Int64(),
  edited_at: T.Optional(T.Nullable(T.Int64())),
  recalled_at: T.Optional(T.Nullable(T.Int64())),
  dispatches: T.Optional(T.Array(T.Ref("AgentDispatchDto"))),
});

export const MessagesPageResponse = T.Object("MessagesPageResponse", {
  items: T.Array(T.Ref("MessageDto")),
  has_more: T.Bool(),
  has_more_before: T.Optional(T.Bool()),
  has_more_after: T.Optional(T.Bool()),
  next_after_seq: T.Optional(T.Int64()),
  next_before_seq: T.Optional(T.Int64()),
  target_seq: T.Optional(T.Int64()),
  target_status: T.Optional(T.String()),
});

export const ThreadResponse = T.Object("ThreadResponse", {
  root_message: T.Ref("MessageDto"),
  replies: T.Array(T.Ref("MessageDto")),
  linked_work_items: T.Array(T.Ref("WorkItemDto")),
  has_more: T.Bool(),
});

export const AttachmentDto = T.Object("AttachmentDto", {
  id: T.String(),
  channel_id: T.String(),
  uploader_id: T.String(),
  file_name: T.String(),
  mime_type: T.String(),
  size_bytes: T.Int64(),
  sha256_hex: T.String(),
  scope_kind: T.Ref("AttachmentScopeKind"),
  scope_id: T.String(),
  created_at: T.Int64(),
  storage_backend: T.Optional(T.String()),
  external_url: T.Optional(T.String()),
  media_url: T.Optional(T.String()),
  download_url: T.Optional(T.String()),
  media_token: T.Optional(T.String()),
  media_token_expires_at: T.Optional(T.Int64()),
});

export const SearchMessageHighlightDto = T.Object("SearchMessageHighlightDto", {
  message_id: T.String(),
  conversation_id: T.String(),
  seq: T.Int64(),
  sender_id: T.String(),
  created_at: T.Int64(),
  snippet: T.String(),
  match_start: T.Int32(),
  match_end: T.Int32(),
});

export const SearchResponse = T.Object("SearchResponse", {
  messages: T.Optional(T.Array(T.Ref("MessageDto"))),
  work_items: T.Optional(T.Array(T.Ref("WorkItemDto"))),
  files: T.Optional(T.Array(T.Ref("AttachmentDto"))),
  highlights: T.Optional(T.Array(T.Ref("SearchMessageHighlightDto"))),
  next_cursor: T.Optional(T.String()),
});

export const CHANNEL_ENUMS: readonly EnumSchema[] = [
  SetupActivateMode,
  InviteRole,
  ConversationKind,
  ConversationVisibility,
  MessageSenderKind,
  MessageKind,
  SearchScope,
  AttachmentScopeKind,
  PrincipalKind,
  AgentDispatchStatus,
];

export const CHANNEL_OBJECTS: readonly ObjectSchema[] = [
  PrincipalRef,
  SetupStatusResponse,
  SetupActivateRequest,
  SetupActivateResponse,
  ImportLicenseRequest,
  ImportLicenseResponse,
  ChannelDto,
  ChannelGetResponse,
  ChannelPatchRequest,
  ChannelPatchResponse,
  CreateInviteRequest,
  InviteResponse,
  JoinChannelRequest,
  ChannelMemberDto,
  JoinChannelResponse,
  ConversationDto,
  ConversationsListResponse,
  ConversationDeletionsResponse,
  CreateConversationRequest,
  AgentDispatchDto,
  AgentDispatchList,
  MessageDto,
  MessagesPageResponse,
  ThreadResponse,
  AttachmentDto,
  SearchMessageHighlightDto,
  SearchResponse,
];
