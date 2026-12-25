import { type ConstantGroup, type EnumSchema, type ObjectSchema, T } from "./_dsl.ts";

// Unified Node Bus, Work Threads, Interaction Gates, Remote Tool & P2P Signaling contracts (Doc 02).

export const NodeBusFrameType = {
  NodeHello: "node.hello",
  NodeWelcome: "node.welcome",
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

export const NODE_BUS_CONSTANTS: readonly ConstantGroup[] = [
  {
    name: "NodeBusFrame",
    valueType: "string",
    description: "Unified Node Bus WebSocket frame type constants (Doc 02)",
    entries: NodeBusFrameType,
  },
];

export const NodeRing = T.Enum("NodeRing", ["hand", "brain", "office"]);
export const ExternalAgentAdapterKind = T.Enum("ExternalAgentAdapterKind", [
  "acp",
  "cli_stdio",
]);
export const SessionExecutorKind = T.Enum("SessionExecutorKind", [
  "tinadec_mode",
  "external_cli",
]);
export const WorkThreadStatus = T.Enum("WorkThreadStatus", [
  "active",
  "running",
  "awaiting_gate",
  "completed",
  "failed",
]);
export const InteractionGateKind = T.Enum("InteractionGateKind", [
  "tool_approval",
  "diff_approval",
  "plan_confirm",
  "spec_confirm",
  "supervision_review",
  "browser_handoff",
  "agent_question",
]);
export const InteractionGateDecision = T.Enum("InteractionGateDecision", [
  "pending",
  "approved",
  "rejected",
  "answered",
  "expired",
]);
export const SessionProgressKind = T.Enum("SessionProgressKind", [
  "task_graph",
  "worker_assigned",
  "plan_updated",
]);
export const SessionArtifactKind = T.Enum("SessionArtifactKind", [
  "diff",
  "file",
  "image",
  "pr",
  "canvas_ref",
]);
export const P2pTransportHint = T.Enum("P2pTransportHint", [
  "lan",
  "tailscale",
  "ice",
  "relay",
]);

export const NodeProbeDto = T.Object(
  "NodeProbeDto",
  {
    os: T.String(),
    arch: T.String(),
    cpu_cores: T.Optional(T.Int32()),
    memory_mb: T.Optional(T.Int64()),
    gpu_names: T.Optional(T.Array(T.String())),
    toolchains: T.Optional(T.Array(T.String())),
    hostname: T.Optional(T.String()),
    extra: T.Optional(T.JsonMap()),
  },
  { description: "Auto-discovered hardware and toolchain environment probe reported by a node" },
);

export const NodeWorkspaceDto = T.Object(
  "NodeWorkspaceDto",
  {
    node_id: T.String(),
    project_id: T.String(),
    space_id: T.String(),
    name: T.String(),
    root_summary: T.String(),
    sync_enabled: T.Bool(),
    updated_at: T.Int64(),
  },
  { description: "Authorized workspace directory published by a connected node" },
);

export const NodeModeDto = T.Object(
  "NodeModeDto",
  {
    node_id: T.String(),
    mode_version_id: T.String(),
    space_id: T.String(),
    slug: T.String(),
    display_name: T.String(),
    runtime_policy: T.String(),
    capabilities: T.Array(T.String()),
    updated_at: T.Int64(),
  },
  { description: "Published TinadecCore DmaEA agent mode exposed by a node" },
);

export const NodeExternalAgentDto = T.Object(
  "NodeExternalAgentDto",
  {
    node_id: T.String(),
    agent_id: T.String(),
    space_id: T.String(),
    adapter_kind: T.Ref("ExternalAgentAdapterKind"),
    display_name: T.String(),
    version: T.String(),
    capabilities: T.Array(T.String()),
    available: T.Bool(),
    updated_at: T.Int64(),
  },
  { description: "Local external Agent CLI (e.g. Claude Code, Codex, OpenCode, ACP) bridged by a node" },
);

export const NodeCompanionSummaryDto = T.Object(
  "NodeCompanionSummaryDto",
  {
    companion_id: T.String(),
    node_id: T.String(),
    space_id: T.Optional(T.String()),
    name: T.String(),
    avatar: T.Optional(T.String()),
    role_summary: T.Optional(T.String()),
    capabilities: T.Array(T.String()),
    online: T.Bool(),
    paused: T.Bool(),
    recruitment_mode: T.Optional(T.String()),
    sync_enabled: T.Bool(),
    updated_at: T.Int64(),
  },
  { description: "Companion entry synchronized over the Unified Node Bus" },
);

export const NodeCatalogNodeDto = T.Object(
  "NodeCatalogNodeDto",
  {
    node_id: T.String(),
    node_name: T.String(),
    space_id: T.String(),
    ring: T.Ref("NodeRing"),
    online: T.Bool(),
    paused: T.Bool(),
    provider_proxy_enabled: T.Bool(),
    probe: T.Optional(T.Ref("NodeProbeDto")),
    tools_hand: T.Optional(T.Array(T.String())),
    version: T.Optional(T.String()),
    last_seen_at: T.Int64(),
  },
  { description: "Connected node summary in a space catalog" },
);

export const NodeManifestSyncPayload = T.Object(
  "NodeManifestSyncPayload",
  {
    node_id: T.String(),
    space_id: T.Optional(T.String()),
    full: T.Bool(),
    ring: T.Ref("NodeRing"),
    probe: T.Optional(T.Ref("NodeProbeDto")),
    tools_hand: T.Array(T.String()),
    workspaces: T.Array(T.Ref("NodeWorkspaceDto")),
    modes: T.Array(T.Ref("NodeModeDto")),
    external_agents: T.Array(T.Ref("NodeExternalAgentDto")),
    companions: T.Array(T.Ref("NodeCompanionSummaryDto")),
    provider_proxy: T.Bool(),
  },
  { description: "node.manifest_sync payload declaring ring, hardware probe, tools, workspaces, modes, external agents, and companions" },
);

export const WorkThreadDto = T.Object(
  "WorkThreadDto",
  {
    thread_id: T.String(),
    space_id: T.String(),
    parent_conversation_id: T.String(),
    root_message_id: T.Optional(T.String()),
    title: T.String(),
    node_id: T.String(),
    project_id: T.String(),
    office_session_id: T.Optional(T.String()),
    executor_kind: T.Optional(T.Ref("SessionExecutorKind")),
    mode_version_id: T.Optional(T.String()),
    mode_slug: T.Optional(T.String()),
    external_agent_id: T.Optional(T.String()),
    actor_companion_id: T.Optional(T.String()),
    status: T.Ref("WorkThreadStatus"),
    archived: T.Bool(),
    archived_at: T.Int64(),
    created_by_user_id: T.String(),
    created_at: T.Int64(),
    updated_at: T.Int64(),
  },
  { description: "Collapsible and archivable work sub-thread nested under a parent group conversation" },
);

export const InteractionGateDto = T.Object(
  "InteractionGateDto",
  {
    gate_id: T.String(),
    space_id: T.String(),
    conversation_id: T.String(),
    thread_id: T.Optional(T.String()),
    dispatch_id: T.String(),
    node_id: T.String(),
    office_session_id: T.Optional(T.String()),
    gate_kind: T.Ref("InteractionGateKind"),
    title: T.String(),
    summary: T.Optional(T.String()),
    payload_json: T.JsonMap(),
    nonce: T.String(),
    expires_at: T.Int64(),
    decision: T.Ref("InteractionGateDecision"),
    decision_payload_json: T.Optional(T.JsonMap()),
    decided_by_user_id: T.Optional(T.String()),
    decision_idempotency_key: T.Optional(T.String()),
    created_at: T.Int64(),
    decided_at: T.Int64(),
  },
  { description: "Unified interaction gate (tool/diff approval, plan/spec confirm, supervision review, browser handoff, agent question)" },
);

export const SessionDispatchAttachmentDto = T.Object("SessionDispatchAttachmentDto", {
  attachment_id: T.String(),
  name: T.String(),
  mime_type: T.Optional(T.String()),
  uri: T.Optional(T.String()),
  size_bytes: T.Optional(T.Int64()),
});

export const SessionDispatchPayload = T.Object(
  "SessionDispatchPayload",
  {
    dispatch_id: T.String(),
    binding_key: T.Optional(T.String()),
    thread_id: T.String(),
    conversation_id: T.String(),
    project_id: T.String(),
    executor_kind: T.Ref("SessionExecutorKind"),
    mode_version_id: T.Optional(T.String()),
    mode_slug: T.Optional(T.String()),
    external_agent_id: T.Optional(T.String()),
    office_session_id: T.Optional(T.String()),
    actor_companion_id: T.Optional(T.String()),
    caller_role: T.Optional(T.String()),
    permission_mode: T.String(),
    text: T.String(),
    attachments: T.Optional(T.Array(T.Ref("SessionDispatchAttachmentDto"))),
  },
  { description: "session.dispatch payload routing work to either a TinadecCore mode or a local external CLI adapter" },
);

export const SessionSteerPayload = T.Object(
  "SessionSteerPayload",
  {
    dispatch_id: T.String(),
    thread_id: T.String(),
    office_session_id: T.String(),
    guidance: T.String(),
  },
  { description: "session.steer payload injecting lossless mid-run steering guidance" },
);

export const SessionCancelPayload = T.Object(
  "SessionCancelPayload",
  {
    dispatch_id: T.String(),
    thread_id: T.String(),
    office_session_id: T.String(),
    reason: T.Optional(T.String()),
  },
  { description: "session.cancel payload aborting an active run" },
);

export const SessionArchivePayload = T.Object(
  "SessionArchivePayload",
  {
    thread_id: T.String(),
    office_session_id: T.String(),
    archived: T.Bool(),
  },
  { description: "session.archive payload synchronizing archive/unarchive state with the node" },
);

export const SessionDeltaPayload = T.Object(
  "SessionDeltaPayload",
  {
    dispatch_id: T.String(),
    thread_id: T.String(),
    office_session_id: T.String(),
    run_id: T.String(),
    delta: T.String(),
    seq: T.Int64(),
  },
  { description: "session.delta streaming text increment payload" },
);

export const SessionProgressPayload = T.Object(
  "SessionProgressPayload",
  {
    dispatch_id: T.String(),
    thread_id: T.String(),
    kind: T.Ref("SessionProgressKind"),
    payload: T.JsonMap(),
  },
  { description: "session.progress payload for task graph, worker assignment, and plan updates" },
);

export const SessionArtifactPayload = T.Object(
  "SessionArtifactPayload",
  {
    dispatch_id: T.String(),
    thread_id: T.String(),
    artifact_id: T.String(),
    kind: T.Ref("SessionArtifactKind"),
    title: T.String(),
    uri_or_blob_id: T.String(),
    meta: T.Optional(T.JsonMap()),
  },
  { description: "session.artifact payload referencing code diffs, files, images, PRs, or canvas boards" },
);

export const SessionCompletePayload = T.Object(
  "SessionCompletePayload",
  {
    dispatch_id: T.String(),
    thread_id: T.String(),
    office_session_id: T.String(),
    summary: T.String(),
    artifacts: T.Optional(T.Array(T.Ref("SessionArtifactPayload"))),
    session_ref: T.Optional(T.String()),
  },
  { description: "session.complete terminal payload triggering memory writeback" },
);

export const SessionErrorPayload = T.Object(
  "SessionErrorPayload",
  {
    dispatch_id: T.String(),
    thread_id: T.String(),
    office_session_id: T.Optional(T.String()),
    code: T.String(),
    message: T.String(),
  },
  { description: "session.error terminal failure payload" },
);

export const InteractionGateRequestedPayload = T.Object(
  "InteractionGateRequestedPayload",
  {
    gate_id: T.String(),
    space_id: T.Optional(T.String()),
    conversation_id: T.Optional(T.String()),
    thread_id: T.Optional(T.String()),
    dispatch_id: T.String(),
    office_session_id: T.Optional(T.String()),
    gate_kind: T.Ref("InteractionGateKind"),
    title: T.String(),
    summary: T.Optional(T.String()),
    nonce: T.String(),
    expires_at: T.Int64(),
    payload: T.JsonMap(),
  },
  { description: "interaction.gate_requested frame emitted by a node awaiting human confirmation" },
);

export const InteractionGateDecidedPayload = T.Object(
  "InteractionGateDecidedPayload",
  {
    gate_id: T.String(),
    nonce: T.String(),
    decision: T.Ref("InteractionGateDecision"),
    decision_payload: T.Optional(T.JsonMap()),
    decided_by_user_id: T.String(),
    idempotency_key: T.String(),
    decided_at: T.Int64(),
  },
  { description: "interaction.gate_decided frame dispatched by Denv after anti-TOCTOU nonce/idempotency check" },
);

export const InteractionGateResultPayload = T.Object(
  "InteractionGateResultPayload",
  {
    gate_id: T.String(),
    ok: T.Bool(),
    error_code: T.Optional(T.String()),
    error_message: T.Optional(T.String()),
  },
  { description: "interaction.gate_result acknowledgment emitted by the node after resuming/applying the gate decision" },
);

export const ToolRemoteInvokePayload = T.Object(
  "ToolRemoteInvokePayload",
  {
    call_id: T.String(),
    lease_token: T.String(),
    target_workspace_id: T.String(),
    tool_id: T.String(),
    caller_role: T.Optional(T.String()),
    args: T.JsonMap(),
  },
  { description: "tool.remote_invoke frame delegating sandboxed tool execution to a Ring 0/1/2 node" },
);

export const ToolRemoteResultPayload = T.Object(
  "ToolRemoteResultPayload",
  {
    call_id: T.String(),
    ok: T.Bool(),
    preview: T.Optional(T.String()),
    output_json: T.Optional(T.JsonAny()),
    error_code: T.Optional(T.String()),
    error_message: T.Optional(T.String()),
  },
  { description: "tool.remote_result frame returning bounded output from remote tool execution" },
);

export const P2pOfferPayload = T.Object(
  "P2pOfferPayload",
  {
    session_id: T.String(),
    target_node_id: T.String(),
    transport_hint: T.Ref("P2pTransportHint"),
    ticket: T.String(),
    sdp_or_endpoint: T.String(),
  },
  { description: "p2p.offer control-plane signaling frame initiating a direct encrypted data-plane channel" },
);

export const P2pAnswerPayload = T.Object(
  "P2pAnswerPayload",
  {
    session_id: T.String(),
    target_node_id: T.String(),
    transport_hint: T.Ref("P2pTransportHint"),
    ticket: T.String(),
    sdp_or_endpoint: T.String(),
  },
  { description: "p2p.answer control-plane signaling frame accepting a direct data-plane channel" },
);

export const P2pIcePayload = T.Object(
  "P2pIcePayload",
  {
    session_id: T.String(),
    target_node_id: T.String(),
    transport_hint: T.Ref("P2pTransportHint"),
    ticket: T.String(),
    sdp_or_endpoint: T.String(),
    sdp_mid: T.Optional(T.String()),
    sdp_mline_index: T.Optional(T.Int32()),
  },
  { description: "p2p.ice candidate exchange frame for NAT traversal" },
);

// REST Request / Response DTOs (Doc 02 §4)

export const SpaceCatalogResponse = T.Object("SpaceCatalogResponse", {
  space_id: T.String(),
  nodes: T.Array(T.Ref("NodeCatalogNodeDto")),
  companions: T.Array(T.Ref("NodeCompanionSummaryDto")),
  workspaces: T.Array(T.Ref("NodeWorkspaceDto")),
  modes: T.Array(T.Ref("NodeModeDto")),
  external_agents: T.Array(T.Ref("NodeExternalAgentDto")),
});

export const WorkThreadsListResponse = T.Object("WorkThreadsListResponse", {
  items: T.Array(T.Ref("WorkThreadDto")),
});

export const CreateWorkThreadRequest = T.Object("CreateWorkThreadRequest", {
  title: T.Optional(T.String()),
  root_message_id: T.Optional(T.String()),
  node_id: T.String(),
  project_id: T.String(),
  executor_kind: T.Optional(T.Ref("SessionExecutorKind")),
  mode_version_id: T.Optional(T.String()),
  mode_slug: T.Optional(T.String()),
  external_agent_id: T.Optional(T.String()),
  actor_companion_id: T.Optional(T.String()),
  permission_mode: T.Optional(T.String()),
  text: T.String(),
  attachments: T.Optional(T.Array(T.Ref("SessionDispatchAttachmentDto"))),
});

export const CreateWorkThreadResponse = T.Object("CreateWorkThreadResponse", {
  thread: T.Ref("WorkThreadDto"),
  dispatch_id: T.String(),
});

export const ArchiveWorkThreadResponse = T.Object("ArchiveWorkThreadResponse", {
  thread: T.Ref("WorkThreadDto"),
});

export const DecideInteractionGateRequest = T.Object("DecideInteractionGateRequest", {
  decision: T.Ref("InteractionGateDecision"),
  nonce: T.String(),
  idempotency_key: T.String(),
  decision_payload: T.Optional(T.JsonMap()),
});

export const DecideInteractionGateResponse = T.Object("DecideInteractionGateResponse", {
  ok: T.Bool(),
  already_decided: T.Bool(),
  notified_node: T.Bool(),
  gate: T.Ref("InteractionGateDto"),
});

export const NODE_BUS_ENUMS: readonly EnumSchema[] = [
  NodeRing,
  ExternalAgentAdapterKind,
  SessionExecutorKind,
  WorkThreadStatus,
  InteractionGateKind,
  InteractionGateDecision,
  SessionProgressKind,
  SessionArtifactKind,
  P2pTransportHint,
];

export const NODE_BUS_OBJECTS: readonly ObjectSchema[] = [
  NodeProbeDto,
  NodeWorkspaceDto,
  NodeModeDto,
  NodeExternalAgentDto,
  NodeCompanionSummaryDto,
  NodeCatalogNodeDto,
  NodeManifestSyncPayload,
  WorkThreadDto,
  InteractionGateDto,
  SessionDispatchAttachmentDto,
  SessionDispatchPayload,
  SessionSteerPayload,
  SessionCancelPayload,
  SessionArchivePayload,
  SessionDeltaPayload,
  SessionProgressPayload,
  SessionArtifactPayload,
  SessionCompletePayload,
  SessionErrorPayload,
  InteractionGateRequestedPayload,
  InteractionGateDecidedPayload,
  InteractionGateResultPayload,
  ToolRemoteInvokePayload,
  ToolRemoteResultPayload,
  P2pOfferPayload,
  P2pAnswerPayload,
  P2pIcePayload,
  SpaceCatalogResponse,
  WorkThreadsListResponse,
  CreateWorkThreadRequest,
  CreateWorkThreadResponse,
  ArchiveWorkThreadResponse,
  DecideInteractionGateRequest,
  DecideInteractionGateResponse,
];
