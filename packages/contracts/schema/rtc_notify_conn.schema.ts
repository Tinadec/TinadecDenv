import { type EnumSchema, type ObjectSchema, T } from "./_dsl.ts";

export const RtcMediaKind = T.Enum("RtcMediaKind", ["audio", "audio_screen"]);
export const EmailInboundMode = T.Enum("EmailInboundMode", ["imap", "webhook", "disabled"]);
export const ConnectorPlatform = T.Enum("ConnectorPlatform", [
  "email",
  "qq",
  "wechat",
  "wecom",
  "lark",
  "dingtalk",
  "discord",
  "slack",
  "telegram",
]);
export const ConnectorSyncMode = T.Enum("ConnectorSyncMode", [
  "bidirectional",
  "inbound_only",
  "outbound_only",
]);

export const IceServerDto = T.Object("IceServerDto", {
  urls: T.Array(T.String()),
  username: T.Optional(T.String()),
  credential: T.Optional(T.String()),
});

export const CreateRtcRoomRequest = T.Object("CreateRtcRoomRequest", {
  conversation_id: T.String(),
  media_kind: T.Ref("RtcMediaKind"),
});

export const RtcRoomResponse = T.Object("RtcRoomResponse", {
  room_id: T.String(),
  conversation_id: T.String(),
  ice_servers: T.Array(T.Ref("IceServerDto")),
  participants: T.Array(T.String()),
});

export const TurnCredentialsResponse = T.Object("TurnCredentialsResponse", {
  ice_servers: T.Array(T.Ref("IceServerDto")),
  expires_at: T.Int64(),
});

export const WebPushKeysDto = T.Object("WebPushKeysDto", {
  p256dh: T.String(),
  auth: T.String(),
});

export const WebPushSubscribeRequest = T.Object("WebPushSubscribeRequest", {
  endpoint: T.String(),
  keys: T.Ref("WebPushKeysDto"),
  device_id: T.Optional(T.String()),
});

export const WebPushSubscribeResponse = T.Object("WebPushSubscribeResponse", {
  subscribed: T.Bool(),
});

export const EmailSettingsRequest = T.Object("EmailSettingsRequest", {
  smtp_host: T.String(),
  smtp_port: T.Int32(),
  smtp_user: T.String(),
  smtp_password: T.Optional(T.String()),
  from_address: T.String(),
  use_tls: T.Bool(),
  inbound_mode: T.Ref("EmailInboundMode"),
  imap_host: T.Optional(T.String()),
  imap_port: T.Optional(T.Int32()),
  imap_user: T.Optional(T.String()),
  imap_password: T.Optional(T.String()),
  inbound_webhook_secret: T.Optional(T.String()),
  test_recipient: T.Optional(T.String()),
});

export const EmailSettingsResponse = T.Object("EmailSettingsResponse", {
  configured: T.Bool(),
  test_sent: T.Optional(T.Bool()),
});

export const ConnectorBindingDto = T.Object("ConnectorBindingDto", {
  id: T.String(),
  channel_id: T.String(),
  platform: T.Ref("ConnectorPlatform"),
  conversation_id: T.String(),
  external_channel_id: T.String(),
  sync_mode: T.Ref("ConnectorSyncMode"),
  enabled: T.Bool(),
  created_at: T.Int64(),
});

export const ConnectorsListResponse = T.Object("ConnectorsListResponse", {
  items: T.Array(T.Ref("ConnectorBindingDto")),
});

export const UpsertConnectorRequest = T.Object("UpsertConnectorRequest", {
  conversation_id: T.String(),
  external_channel_id: T.String(),
  credentials: T.Map(T.String()),
  sync_mode: T.Optional(T.Ref("ConnectorSyncMode")),
  enabled: T.Optional(T.Bool()),
});

export const RTC_NOTIFY_CONN_ENUMS: readonly EnumSchema[] = [
  RtcMediaKind,
  EmailInboundMode,
  ConnectorPlatform,
  ConnectorSyncMode,
];

export const RTC_NOTIFY_CONN_OBJECTS: readonly ObjectSchema[] = [
  IceServerDto,
  CreateRtcRoomRequest,
  RtcRoomResponse,
  TurnCredentialsResponse,
  WebPushKeysDto,
  WebPushSubscribeRequest,
  WebPushSubscribeResponse,
  EmailSettingsRequest,
  EmailSettingsResponse,
  ConnectorBindingDto,
  ConnectorsListResponse,
  UpsertConnectorRequest,
];
