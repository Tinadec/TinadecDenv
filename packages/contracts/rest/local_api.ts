import { type ConstantGroup, type EnumSchema, type ObjectSchema, T } from "../schema/_dsl.ts";

export const LOCAL_API_DEFAULT_PORT = 48740;
export const LOCAL_API_DEFAULT_URL = "http://127.0.0.1:48740";
export const P2P_CHUNK_SIZE_BYTES = 262_144; // 256 KiB

export const LOCAL_API_CONSTANTS: readonly ConstantGroup[] = [
  {
    name: "LocalApiDefaults",
    valueType: "int32",
    description: "Default loopback ports and P2P chunking constants for denv-clientd",
    entries: {
      DefaultPort: LOCAL_API_DEFAULT_PORT,
      P2pChunkSizeBytes: P2P_CHUNK_SIZE_BYTES,
    },
  },
];

export const LocalWsEventType = T.Enum("LocalWsEventType", [
  "channel.wire_event",
  "outbox.updated",
  "p2p.progress",
  "office.status",
  "today_inbox.updated",
]);

export const TodayInboxItemKind = T.Enum("TodayInboxItemKind", [
  "mention",
  "approval",
  "work_item",
]);

export const P2pTransferStatus = T.Enum("P2pTransferStatus", [
  "offering",
  "transferring",
  "accepted",
  "rejected",
  "completed",
  "failed",
]);

export const LocalWsEvent = T.Object("LocalWsEvent", {
  event_type: T.Ref("LocalWsEventType"),
  channel_id: T.Optional(T.String()),
  payload: T.JsonAny(),
  occurred_at: T.Int64(),
});

export const TodayInboxItemDto = T.Object("TodayInboxItemDto", {
  id: T.String(),
  channel_id: T.String(),
  channel_name: T.String(),
  kind: T.Ref("TodayInboxItemKind"),
  title: T.String(),
  preview_text: T.String(),
  conversation_id: T.Optional(T.String()),
  message_id: T.Optional(T.String()),
  work_item_id: T.Optional(T.String()),
  approval_id: T.Optional(T.String()),
  execution_id: T.Optional(T.String()),
  core_session_id: T.Optional(T.String()),
  core_run_id: T.Optional(T.String()),
  due_at: T.Optional(T.Nullable(T.Int64())),
  created_at: T.Int64(),
});

export const TodayInboxResponse = T.Object("TodayInboxResponse", {
  mentions: T.Array(T.Ref("TodayInboxItemDto")),
  pending_approvals: T.Array(T.Ref("TodayInboxItemDto")),
  due_today_tasks: T.Array(T.Ref("TodayInboxItemDto")),
  updated_at: T.Int64(),
});

export const P2pSendFileRequest = T.Object("P2pSendFileRequest", {
  channel_id: T.Optional(T.String()),
  target_user_id: T.String(),
  target_device_id: T.Optional(T.String()),
  conversation_id: T.String(),
  scope: T.Ref("WireMessageScope"),
  file_path: T.String(),
});

export const P2pSendFileResponse = T.Object("P2pSendFileResponse", {
  transfer_id: T.String(),
  sha256_hex: T.String(),
  size_bytes: T.Int64(),
  chunk_count: T.Int32(),
  status: T.Ref("P2pTransferStatus"),
});

export const P2pAcceptFileRequest = T.Object("P2pAcceptFileRequest", {
  transfer_id: T.String(),
  accept: T.Bool(),
  save_dir: T.Optional(T.String()),
});

export const P2pAcceptFileResponse = T.Object("P2pAcceptFileResponse", {
  transfer_id: T.String(),
  status: T.Ref("P2pTransferStatus"),
  saved_path: T.Optional(T.String()),
});

export const OfficeStatusResponse = T.Object("OfficeStatusResponse", {
  installed: T.Bool(),
  core_running: T.Bool(),
  core_url: T.String(),
  discovery_path: T.Optional(T.String()),
  executable_path: T.Optional(T.String()),
  version: T.Optional(T.String()),
  readiness_status: T.Optional(T.Ref("CoreReadinessStatus")),
  agent_count: T.Optional(T.Int32()),
});

export const OfficeOpenSessionRequest = T.Object("OfficeOpenSessionRequest", {
  session_id: T.Optional(T.String()),
  run_id: T.Optional(T.String()),
});

export const OfficeOpenSessionResponse = T.Object("OfficeOpenSessionResponse", {
  launched: T.Bool(),
  deep_link_url: T.String(),
});

export const LOCAL_API_ENUMS: readonly EnumSchema[] = [
  LocalWsEventType,
  TodayInboxItemKind,
  P2pTransferStatus,
];

export const LOCAL_API_OBJECTS: readonly ObjectSchema[] = [
  LocalWsEvent,
  TodayInboxItemDto,
  TodayInboxResponse,
  P2pSendFileRequest,
  P2pSendFileResponse,
  P2pAcceptFileRequest,
  P2pAcceptFileResponse,
  OfficeStatusResponse,
  OfficeOpenSessionRequest,
  OfficeOpenSessionResponse,
];
