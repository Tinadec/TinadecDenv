import { type EnumSchema, type ObjectSchema, T } from "./_dsl.ts";

export const FriendRequestAction = T.Enum("FriendRequestAction", ["accept", "reject", "block"]);
export const FriendRequestState = T.Enum("FriendRequestState", [
  "pending",
  "accepted",
  "blocked",
]);
export const DmKind = T.Enum("DmKind", ["direct", "small_group"]);
export const DmMessageKind = T.Enum("DmMessageKind", [
  "text",
  "p2p_file_receipt",
  "call_record",
  "system",
]);
export const DirectoryKind = T.Enum("DirectoryKind", ["all", "channel", "agent"]);

export const FriendRequestCreateRequest = T.Object("FriendRequestCreateRequest", {
  target_identifier: T.String(),
});

export const FriendRequestUpdateRequest = T.Object("FriendRequestUpdateRequest", {
  action: T.Ref("FriendRequestAction"),
});

export const FriendRequestDto = T.Object("FriendRequestDto", {
  id: T.String(),
  requester_id: T.String(),
  target_user_id: T.String(),
  state: T.Ref("FriendRequestState"),
  user: T.Ref("UserSummaryDto"),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const FriendItemDto = T.Object("FriendItemDto", {
  user: T.Ref("UserSummaryDto"),
  dm_conversation_id: T.Optional(T.String()),
  since_at: T.Int64(),
});

export const FriendsListResponse = T.Object("FriendsListResponse", {
  friends: T.Array(T.Ref("FriendItemDto")),
  incoming_requests: T.Array(T.Ref("FriendRequestDto")),
  outgoing_requests: T.Array(T.Ref("FriendRequestDto")),
  blocked: T.Array(T.Ref("UserSummaryDto")),
});

export const DmMemberDto = T.Object("DmMemberDto", {
  user_id: T.String(),
  user: T.Optional(T.Ref("UserSummaryDto")),
  joined_at: T.Int64(),
  read_seq: T.Int64(),
});

export const DmMessageDto = T.Object("DmMessageDto", {
  id: T.String(),
  dm_id: T.String(),
  seq: T.Int64(),
  sender_id: T.String(),
  client_msg_id: T.String(),
  kind: T.Ref("DmMessageKind"),
  body_json: T.JsonMap(),
  created_at: T.Int64(),
  edited_at: T.Optional(T.Nullable(T.Int64())),
  recalled_at: T.Optional(T.Nullable(T.Int64())),
});

export const DmConversationDto = T.Object("DmConversationDto", {
  id: T.String(),
  kind: T.Ref("DmKind"),
  pair_key: T.Optional(T.String()),
  last_seq: T.Int64(),
  updated_at: T.Int64(),
  created_at: T.Int64(),
  members: T.Array(T.Ref("DmMemberDto")),
  last_message: T.Optional(T.Ref("DmMessageDto")),
});

export const DmListResponse = T.Object("DmListResponse", {
  items: T.Array(T.Ref("DmConversationDto")),
});

export const CreateDmRequest = T.Object("CreateDmRequest", {
  kind: T.Optional(T.Ref("DmKind")),
  member_user_ids: T.Array(T.String()),
});

export const DmMessagesPageResponse = T.Object("DmMessagesPageResponse", {
  items: T.Array(T.Ref("DmMessageDto")),
  has_more: T.Bool(),
  next_after_seq: T.Optional(T.Int64()),
  next_before_seq: T.Optional(T.Int64()),
});

export const RegisterChannelRequest = T.Object("RegisterChannelRequest", {
  name: T.String(),
  description: T.Optional(T.String()),
  host_mode: T.Ref("HostMode"),
  endpoint_url: T.Optional(T.String()),
  is_public_listed: T.Optional(T.Bool()),
});

export const RegisteredChannelDto = T.Object("RegisteredChannelDto", {
  id: T.String(),
  owner_user_id: T.String(),
  name: T.String(),
  description: T.String(),
  host_mode: T.Ref("HostMode"),
  endpoint_url: T.Optional(T.String()),
  is_public_listed: T.Bool(),
  plan_tier: T.Ref("PlanTier"),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const RegisterChannelResponse = T.Object("RegisterChannelResponse", {
  channel: T.Ref("RegisteredChannelDto"),
  channel_secret: T.String(),
  quota_token_jwt: T.String(),
});

export const ChannelHeartbeatRequest = T.Object("ChannelHeartbeatRequest", {
  channel_secret: T.Optional(T.String()),
  instance_pubkey_hex: T.String(),
  instance_version: T.String(),
  reported_members: T.Int32(),
  reported_workers: T.Int32(),
});

export const ChannelHeartbeatResponse = T.Object("ChannelHeartbeatResponse", {
  quota_token_jwt: T.String(),
  policy: T.Ref("EffectivePolicy"),
});

export const PublicChannelDto = T.Object("PublicChannelDto", {
  id: T.String(),
  name: T.String(),
  description: T.String(),
  host_mode: T.Ref("HostMode"),
  endpoint_url: T.Optional(T.String()),
  member_count: T.Int32(),
  agent_count: T.Int32(),
});

export const PublicAgentCardDto = T.Object("PublicAgentCardDto", {
  id: T.String(),
  channel_id: T.String(),
  channel_name: T.String(),
  handle: T.String(),
  display_name: T.String(),
  avatar_pet_key: T.String(),
  bio_card: T.JsonMap(),
});

export const PublicDirectoryResponse = T.Object("PublicDirectoryResponse", {
  channels: T.Array(T.Ref("PublicChannelDto")),
  agents: T.Array(T.Ref("PublicAgentCardDto")),
  next_cursor: T.Optional(T.String()),
});

export const HUB_ENUMS: readonly EnumSchema[] = [
  FriendRequestAction,
  FriendRequestState,
  DmKind,
  DmMessageKind,
  DirectoryKind,
];

export const HUB_OBJECTS: readonly ObjectSchema[] = [
  FriendRequestCreateRequest,
  FriendRequestUpdateRequest,
  FriendRequestDto,
  FriendItemDto,
  FriendsListResponse,
  DmMemberDto,
  DmMessageDto,
  DmConversationDto,
  DmListResponse,
  CreateDmRequest,
  DmMessagesPageResponse,
  RegisterChannelRequest,
  RegisteredChannelDto,
  RegisterChannelResponse,
  ChannelHeartbeatRequest,
  ChannelHeartbeatResponse,
  PublicChannelDto,
  PublicAgentCardDto,
  PublicDirectoryResponse,
];
