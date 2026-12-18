import { type EnumSchema, type ObjectSchema, T } from "./_dsl.ts";

// Isomorphic Spatial Canvas LWW contracts keyed by first-class board_id (Doc 03 §3).

export const CanvasObjectKind = T.Enum("CanvasObjectKind", [
  "work",
  "section",
  "sticky",
  "text",
  "drawing",
  "media",
  "connector",
  "board",
]);

export const CanvasCollaboratorRole = T.Enum("CanvasCollaboratorRole", ["human", "ai"]);

export const CanvasOwnerKind = T.Enum("CanvasOwnerKind", [
  "project",
  "channel",
  "space",
  "personal",
]);

export const CanvasLwwTimestamp = T.Object(
  "CanvasLwwTimestamp",
  {
    lamport: T.Int64(),
    writer_id: T.String(),
  },
  { description: "Logical LWW timestamp ordered by (lamport, writer_id)" },
);

export const CanvasViewport = T.Object("CanvasViewport", {
  x: T.Float64(),
  y: T.Float64(),
  zoom: T.Float64(),
});

export const CanvasObjectDto = T.Object(
  "CanvasObjectDto",
  {
    id: T.String(),
    kind: T.Ref("CanvasObjectKind"),
    parent_id: T.Optional(T.Nullable(T.String())),
    sort_key: T.String(),
    x: T.Float64(),
    y: T.Float64(),
    width: T.Float64(),
    height: T.Float64(),
    rotation: T.Float64(),
    props: T.JsonMap(),
    prop_timestamps: T.Map(T.Ref("CanvasLwwTimestamp")),
    deleted: T.Bool(),
    deleted_ts: T.Optional(T.Nullable(T.Ref("CanvasLwwTimestamp"))),
    updated_at_unix_ms: T.Int64(),
  },
  { description: "Authoritative spatial board object projection with property-level LWW timestamps" },
);

export const CanvasOp = T.Object(
  "CanvasOp",
  {
    board_id: T.String(),
    client_op_id: T.String(),
    object_id: T.String(),
    kind: T.Optional(T.Ref("CanvasObjectKind")),
    parent_id: T.Optional(T.Nullable(T.String())),
    has_parent_id: T.Optional(T.Bool()),
    sort_key: T.Optional(T.String()),
    x: T.Optional(T.Float64()),
    y: T.Optional(T.Float64()),
    width: T.Optional(T.Float64()),
    height: T.Optional(T.Float64()),
    rotation: T.Optional(T.Float64()),
    props: T.Optional(T.JsonMap()),
    timestamps: T.Optional(T.Map(T.Ref("CanvasLwwTimestamp"))),
    deleted: T.Optional(T.Bool()),
    deleted_ts: T.Optional(T.Nullable(T.Ref("CanvasLwwTimestamp"))),
    actor_role: T.Optional(T.Ref("CanvasCollaboratorRole")),
    proposal_only: T.Optional(T.Bool()),
  },
  { description: "Property-level LWW spatial board mutation operation keyed by board_id" },
);

export const CanvasRejectedOp = T.Object("CanvasRejectedOp", {
  client_op_id: T.String(),
  object_id: T.String(),
  code: T.String(),
  message: T.String(),
});

export const CanvasCommentReply = T.Object("CanvasCommentReply", {
  reply_id: T.String(),
  author_id: T.String(),
  author_name: T.String(),
  author_kind: T.Ref("CanvasCollaboratorRole"),
  body: T.String(),
  mentions: T.Array(T.String()),
  created_at_unix_ms: T.Int64(),
});

export const CanvasCommentPin = T.Object("CanvasCommentPin", {
  pin_id: T.String(),
  board_id: T.String(),
  object_id: T.Optional(T.Nullable(T.String())),
  x: T.Float64(),
  y: T.Float64(),
  author_id: T.String(),
  author_name: T.String(),
  author_kind: T.Ref("CanvasCollaboratorRole"),
  body: T.String(),
  mentions: T.Array(T.String()),
  replies: T.Array(T.Ref("CanvasCommentReply")),
  resolved: T.Bool(),
  created_at_unix_ms: T.Int64(),
  updated_at_unix_ms: T.Int64(),
});

export const CanvasCollaboratorPresence = T.Object("CanvasCollaboratorPresence", {
  client_id: T.String(),
  display_name: T.String(),
  color: T.String(),
  role: T.Ref("CanvasCollaboratorRole"),
  agent_instance_id: T.Optional(T.String()),
  status: T.Optional(T.String()),
  cursor_x: T.Optional(T.Float64()),
  cursor_y: T.Optional(T.Float64()),
  selection: T.Array(T.String()),
  dragging_object_ids: T.Optional(T.Array(T.String())),
  viewport: T.Optional(T.Ref("CanvasViewport")),
  active_tool: T.Optional(T.String()),
  following_client_id: T.Optional(T.String()),
  updated_at_unix_ms: T.Int64(),
});

export const BoardDocument = T.Object(
  "BoardDocument",
  {
    board_id: T.String(),
    title: T.String(),
    owner_kind: T.Ref("CanvasOwnerKind"),
    space_id: T.Optional(T.String()),
    project_id: T.Optional(T.String()),
    channel_id: T.Optional(T.String()),
    seq: T.Int64(),
    objects: T.Map(T.Ref("CanvasObjectDto")),
    comments: T.Array(T.Ref("CanvasCommentPin")),
    collaborators: T.Array(T.Ref("CanvasCollaboratorPresence")),
    created_at_unix_ms: T.Int64(),
    updated_at_unix_ms: T.Int64(),
  },
  { description: "First-class authoritative spatial board document keyed by board_id (decoupled from session_id)" },
);

export const CanvasOpsRequest = T.Object("CanvasOpsRequest", {
  board_id: T.String(),
  client_id: T.String(),
  base_seq: T.Int64(),
  ops: T.Array(T.Ref("CanvasOp")),
});

export const CanvasOpsResponse = T.Object("CanvasOpsResponse", {
  board_id: T.String(),
  seq: T.Int64(),
  accepted_op_ids: T.Array(T.String()),
  rejected_ops: T.Array(T.Ref("CanvasRejectedOp")),
  objects: T.Map(T.Ref("CanvasObjectDto")),
});

export const CanvasOpBroadcastPayload = T.Object(
  "CanvasOpBroadcastPayload",
  {
    board_id: T.String(),
    seq: T.Int64(),
    client_id: T.String(),
    ops: T.Array(T.Ref("CanvasOp")),
  },
  { description: "canvas.op live broadcast payload carrying accepted LWW mutations for a board" },
);

export const CanvasPresencePayload = T.Object(
  "CanvasPresencePayload",
  {
    board_id: T.String(),
    collaborator: T.Ref("CanvasCollaboratorPresence"),
  },
  { description: "canvas.presence live cursor, viewport, selection, and drag-lock broadcast payload" },
);

export const CANVAS_ENUMS: readonly EnumSchema[] = [
  CanvasObjectKind,
  CanvasCollaboratorRole,
  CanvasOwnerKind,
];

export const CANVAS_OBJECTS: readonly ObjectSchema[] = [
  CanvasLwwTimestamp,
  CanvasViewport,
  CanvasObjectDto,
  CanvasOp,
  CanvasRejectedOp,
  CanvasCommentReply,
  CanvasCommentPin,
  CanvasCollaboratorPresence,
  BoardDocument,
  CanvasOpsRequest,
  CanvasOpsResponse,
  CanvasOpBroadcastPayload,
  CanvasPresencePayload,
];
