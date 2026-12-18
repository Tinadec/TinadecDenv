import { type ConstantGroup, type EnumSchema, type ObjectSchema, T } from "../schema/_dsl.ts";

export const WireOpcode = {
  CtrlHello: "ctrl.hello",
  CtrlHelloOk: "ctrl.hello_ok",
  CtrlError: "ctrl.error",
  ImSend: "im.send",
  ImEvent: "im.event",
  ImReadAck: "im.read_ack",
  ReadAckSync: "read_ack.sync",
  ExecWorkUpdated: "exec.work_updated",
  ExecTaskAssign: "exec.task_assign",
  ExecLeaseRenew: "exec.lease_renew",
  ExecApprovalRequested: "exec.approval_requested",
  ExecApprovalDecided: "exec.approval_decided",
  ExecTaskFinished: "exec.task_finished",
  StreamSubscribe: "stream.subscribe",
  StreamUnsubscribe: "stream.unsubscribe",
  StreamDelta: "stream.delta",
  SignalTyping: "signal.typing",
  TypingUpdate: "typing.update",
  SignalPresence: "signal.presence",
  RtcSignal: "rtc.signal",
  P2pSignal: "p2p.signal",
  // Unified Node Bus & Spatial Canvas frames (Doc 02 / Doc 03)
  NodeManifestSync: "node.manifest_sync",
  SessionDispatch: "session.dispatch",
  SessionSteer: "session.steer",
  SessionCancel: "session.cancel",
  SessionArchive: "session.archive",
  SessionDelta: "session.delta",
  SessionProgress: "session.progress",
  SessionArtifact: "session.artifact",
  SessionComplete: "session.complete",
  SessionError: "session.error",
  InteractionGateRequested: "interaction.gate_requested",
  InteractionGateDecided: "interaction.gate_decided",
  InteractionGateResult: "interaction.gate_result",
  ToolRemoteInvoke: "tool.remote_invoke",
  ToolRemoteResult: "tool.remote_result",
  P2pOffer: "p2p.offer",
  P2pAnswer: "p2p.answer",
  P2pIce: "p2p.ice",
  CanvasOp: "canvas.op",
  CanvasPresence: "canvas.presence",
} as const;

export const WIRE_OPCODE_CONSTANTS: readonly ConstantGroup[] = [
  {
    name: "WireOp",
    valueType: "string",
    description: "All Wire Protocol v1 JSON envelope opcodes across ctrl/im/exec/stream/signal",
    entries: WireOpcode,
  },
];

export const WireMessageScope = T.Enum("WireMessageScope", ["channel", "dm"]);
export const ImEventKind = T.Enum("ImEventKind", [
  "message.created",
  "message.updated",
  "message.recalled",
  "reaction.toggled",
]);
export const ExecWorkChangeKind = T.Enum("ExecWorkChangeKind", [
  "item.created",
  "item.updated",
  "item.deleted",
  "dependency.created",
  "dependency.deleted",
  "milestone.created",
  "milestone.updated",
  "scm.synced",
]);
export const StreamDeltaKind = T.Enum("StreamDeltaKind", [
  "started",
  "delta",
  "answer.delta",
  "tool.started",
  "step.completed",
  "progress",
  "error",
]);
export const StreamDeltaChannel = T.Enum("StreamDeltaChannel", [
  "answer",
  "reasoning",
  "terminal",
]);
export const PresenceSubjectKind = T.Enum("PresenceSubjectKind", [
  "user",
  "device",
  "agent",
]);
export const PresenceStatus = T.Enum("PresenceStatus", [
  "online",
  "busy",
  "away",
  "offline",
]);
export const RtcSignalKind = T.Enum("RtcSignalKind", [
  "offer",
  "answer",
  "ice_candidate",
  "hangup",
  "p2p_file_offer",
  "p2p_file_accept",
  "p2p_file_reject",
  "sfu_join",
  "sfu_leave",
]);

export const WireEnvelope = T.Object("WireEnvelope", {
  op: T.String(),
  data: T.JsonAny(),
});

export const WorkerCapabilitiesDto = T.Object("WorkerCapabilitiesDto", {
  os: T.String(),
  arch: T.String(),
  core_available: T.Bool(),
  labels: T.Array(T.String()),
  repos: T.Array(T.String()),
});

export const ConversationSyncCursor = T.Object("ConversationSyncCursor", {
  conversation_id: T.String(),
  after_seq: T.Int64(),
});

export const ConversationGapDto = T.Object("ConversationGapDto", {
  conversation_id: T.String(),
  server_last_seq: T.Int64(),
  has_gap: T.Bool(),
});

export const CtrlHelloPayload = T.Object("CtrlHelloPayload", {
  token: T.String(),
  client_kind: T.Ref("ClientKind"),
  device_id: T.String(),
  device_role: T.Ref("DeviceRole"),
  worker_capabilities: T.Optional(T.Ref("WorkerCapabilitiesDto")),
  subscriptions: T.Array(T.Ref("ConversationSyncCursor")),
  exec_cursor: T.Int64(),
});

export const CtrlHelloOkPayload = T.Object("CtrlHelloOkPayload", {
  user: T.Ref("UserSummaryDto"),
  channel_id: T.Optional(T.String()),
  effective_role: T.Ref("BaseRole"),
  effective_device_role: T.Ref("DeviceRole"),
  downgrade_reason: T.Optional(T.String()),
  quota_state: T.Ref("EffectivePolicy"),
  server_time: T.Int64(),
  gaps: T.Array(T.Ref("ConversationGapDto")),
  pending_exec_events: T.Int32(),
});

export const MessageMentionDto = T.Object("MessageMentionDto", {
  kind: T.Ref("PrincipalKind"),
  id: T.String(),
});

export const ImSendPayload = T.Object("ImSendPayload", {
  client_msg_id: T.String(),
  conversation_id: T.String(),
  scope: T.Optional(T.Ref("WireMessageScope")),
  thread_root_id: T.Optional(T.Nullable(T.String())),
  reply_to_id: T.Optional(T.Nullable(T.String())),
  kind: T.Ref("MessageKind"),
  body: T.String(),
  payload_json: T.Optional(T.JsonMap()),
  mentions: T.Optional(T.Array(T.Ref("MessageMentionDto"))),
  attachments: T.Optional(T.Array(T.String())),
});

export const ImSendAckPayload = T.Object("ImSendAckPayload", {
  message_id: T.String(),
  conversation_id: T.String(),
  seq: T.Int64(),
  created_at: T.Int64(),
  deduplicated: T.Optional(T.Bool()),
  dispatches: T.Optional(T.Array(T.Ref("AgentDispatchDto"))),
});

export const ReactionToggleDto = T.Object("ReactionToggleDto", {
  message_id: T.String(),
  emoji: T.String(),
  user_id: T.String(),
  added: T.Bool(),
  counts: T.Map(T.Int32()),
});

export const ImEventPayload = T.Object("ImEventPayload", {
  event_kind: T.Ref("ImEventKind"),
  channel_id: T.Optional(T.String()),
  conversation_id: T.String(),
  seq: T.Int64(),
  message: T.Optional(T.Ref("MessageDto")),
  reaction: T.Optional(T.Ref("ReactionToggleDto")),
});

export const ImReadAckPayload = T.Object("ImReadAckPayload", {
  conversation_id: T.String(),
  scope: T.Optional(T.Ref("WireMessageScope")),
  read_seq: T.Int64(),
  user_id: T.Optional(T.String()),
  updated_at: T.Optional(T.Int64()),
});

export const ReadAckSyncPayload = T.Object("ReadAckSyncPayload", {
  conversation_id: T.String(),
  last_read_seq: T.Int64(),
  source_device_id: T.String(),
  event_id: T.String(),
  updated_at: T.Int64(),
});

export const ExecWorkUpdatedPayload = T.Object("ExecWorkUpdatedPayload", {
  channel_id: T.String(),
  change_kind: T.Ref("ExecWorkChangeKind"),
  work_item: T.Optional(T.Ref("WorkItemDto")),
  work_item_id: T.Optional(T.String()),
  dependency: T.Optional(T.Ref("WorkItemDependencyDto")),
  dependency_id: T.Optional(T.String()),
  milestone: T.Optional(T.Ref("WorkMilestoneDto")),
});

export const ExecTaskAssignPayload = T.Object("ExecTaskAssignPayload", {
  execution_id: T.String(),
  channel_id: T.String(),
  work_item_id: T.Optional(T.Nullable(T.String())),
  conversation_id: T.String(),
  trigger_message_id: T.Optional(T.Nullable(T.String())),
  agent_id: T.String(),
  core_agent_slug: T.String(),
  worker_device_id: T.String(),
  requester_user_id: T.String(),
  approval_target: T.Ref("ApprovalTarget"),
  prompt: T.String(),
  workspace_hint: T.Optional(T.String()),
  lease_id: T.String(),
  lease_token: T.String(),
  expires_in_sec: T.Int32(),
});

export const ExecLeaseRenewPayload = T.Object("ExecLeaseRenewPayload", {
  execution_id: T.String(),
  lease_id: T.String(),
  lease_token: T.String(),
  phase: T.Ref("ExecutionPhase"),
  core_session_id: T.Optional(T.String()),
  core_run_id: T.Optional(T.String()),
  progress_pct: T.Optional(T.Int32()),
});

export const ExecApprovalRequestedPayload = T.Object("ExecApprovalRequestedPayload", {
  approval_id: T.Optional(T.String()),
  execution_id: T.String(),
  channel_id: T.String(),
  conversation_id: T.String(),
  work_item_id: T.Optional(T.Nullable(T.String())),
  core_permission_req_id: T.String(),
  core_approval_id: T.Optional(T.String()),
  core_session_id: T.Optional(T.String()),
  core_run_id: T.Optional(T.String()),
  tool_name: T.String(),
  params_summary: T.JsonMap(),
  risk_level: T.Ref("ApprovalRiskLevel"),
  eligible_approver_ids: T.Array(T.String()),
  card_message_id: T.Optional(T.String()),
  created_at: T.Int64(),
});

export const ExecApprovalDecidedPayload = T.Object("ExecApprovalDecidedPayload", {
  approval_id: T.String(),
  execution_id: T.String(),
  core_permission_req_id: T.String(),
  decision: T.Ref("ApprovalDecisionValue"),
  scope: T.Optional(T.Ref("ApprovalScopeValue")),
  reason: T.Optional(T.String()),
  idempotency_key: T.String(),
  decided_by_user_id: T.Optional(T.String()),
  decided_at: T.Optional(T.Int64()),
});

export const ExecutionArtifactDto = T.Object("ExecutionArtifactDto", {
  kind: T.String(),
  title: T.String(),
  url: T.Optional(T.String()),
  path: T.Optional(T.String()),
});

export const ExecTaskFinishedPayload = T.Object("ExecTaskFinishedPayload", {
  execution_id: T.String(),
  channel_id: T.String(),
  work_item_id: T.Optional(T.Nullable(T.String())),
  conversation_id: T.String(),
  status: T.Ref("ExecutionTerminalStatus"),
  core_session_id: T.Optional(T.String()),
  core_run_id: T.Optional(T.String()),
  result_summary_md: T.String(),
  artifacts: T.Optional(T.Array(T.Ref("ExecutionArtifactDto"))),
  error_code: T.Optional(T.String()),
  error_message: T.Optional(T.String()),
  finished_at: T.Int64(),
});

export const StreamSubscribePayload = T.Object("StreamSubscribePayload", {
  execution_id: T.String(),
  stream_id: T.Optional(T.UInt32()),
});

export const StreamUnsubscribePayload = T.Object("StreamUnsubscribePayload", {
  execution_id: T.String(),
});

export const StreamDeltaPayload = T.Object("StreamDeltaPayload", {
  execution_id: T.String(),
  seq: T.Int64(),
  kind: T.Ref("StreamDeltaKind"),
  channel: T.Optional(T.Ref("StreamDeltaChannel")),
  delta: T.Optional(T.String()),
  tool_name: T.Optional(T.String()),
  progress_pct: T.Optional(T.Int32()),
  occurred_at: T.Int64(),
});

export const SignalTypingPayload = T.Object("SignalTypingPayload", {
  conversation_id: T.String(),
  scope: T.Optional(T.Ref("WireMessageScope")),
  user_id: T.Optional(T.String()),
  display_name: T.Optional(T.String()),
  is_typing: T.Bool(),
  ttl_ms: T.Optional(T.Int32()),
  expires_at: T.Optional(T.Int64()),
});

export const SignalPresencePayload = T.Object("SignalPresencePayload", {
  subject_kind: T.Ref("PresenceSubjectKind"),
  subject_id: T.String(),
  status: T.Ref("PresenceStatus"),
  status_text: T.Optional(T.String()),
  updated_at: T.Optional(T.Int64()),
});

export const RtcIceCandidateDto = T.Object("RtcIceCandidateDto", {
  candidate: T.String(),
  sdp_mid: T.Optional(T.String()),
  sdp_mline_index: T.Optional(T.Int32()),
});

export const P2pFileOfferDto = T.Object("P2pFileOfferDto", {
  transfer_id: T.String(),
  file_name: T.String(),
  mime_type: T.String(),
  size_bytes: T.Int64(),
  sha256_hex: T.String(),
  chunk_size_bytes: T.Int32(),
  chunk_count: T.Int32(),
});

export const RtcSignalPayload = T.Object("RtcSignalPayload", {
  kind: T.Ref("RtcSignalKind"),
  session_ref: T.String(),
  room_id: T.Optional(T.String()),
  conversation_id: T.Optional(T.String()),
  from_user_id: T.Optional(T.String()),
  from_device_id: T.Optional(T.String()),
  to_user_id: T.Optional(T.String()),
  to_device_id: T.Optional(T.String()),
  sdp: T.Optional(T.String()),
  candidate: T.Optional(T.Ref("RtcIceCandidateDto")),
  file_offer: T.Optional(T.Ref("P2pFileOfferDto")),
});

export const WIRE_ENUMS: readonly EnumSchema[] = [
  WireMessageScope,
  ImEventKind,
  ExecWorkChangeKind,
  StreamDeltaKind,
  StreamDeltaChannel,
  PresenceSubjectKind,
  PresenceStatus,
  RtcSignalKind,
];

export const WIRE_OBJECTS: readonly ObjectSchema[] = [
  WireEnvelope,
  WorkerCapabilitiesDto,
  ConversationSyncCursor,
  ConversationGapDto,
  CtrlHelloPayload,
  CtrlHelloOkPayload,
  MessageMentionDto,
  ImSendPayload,
  ImSendAckPayload,
  ReactionToggleDto,
  ImEventPayload,
  ImReadAckPayload,
  ReadAckSyncPayload,
  ExecWorkUpdatedPayload,
  ExecTaskAssignPayload,
  ExecLeaseRenewPayload,
  ExecApprovalRequestedPayload,
  ExecApprovalDecidedPayload,
  ExecutionArtifactDto,
  ExecTaskFinishedPayload,
  StreamSubscribePayload,
  StreamUnsubscribePayload,
  StreamDeltaPayload,
  SignalTypingPayload,
  SignalPresencePayload,
  RtcIceCandidateDto,
  P2pFileOfferDto,
  RtcSignalPayload,
];
