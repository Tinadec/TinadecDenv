using System.Text.Json;
using System.Text.Json.Serialization;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;
using TinadecDenv.Protocol.Permissions;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.WasmWorker.Core;

public static class WasmWorkerErrorCodes
{
    public const string BadMagic = "bad_magic";
    public const string UnsupportedVersion = "unsupported_version";
    public const string InvalidChannelId = "invalid_channel_id";
    public const string InvalidFrameType = "invalid_frame_type";
    public const string PayloadTooLarge = "payload_too_large";
    public const string TruncatedFrame = "truncated_frame";
    public const string CompressionFailed = "compression_failed";
    public const string DecompressionFailed = "decompression_failed";
    public const string InvalidJsonPayload = "invalid_json_payload";
    public const string InvalidPingPongPayload = "invalid_ping_pong_payload";
    public const string InvalidCommand = "invalid_command";
    public const string UnknownCommand = "unknown_command";
    public const string ChannelNotFound = "channel_not_found";
    public const string WasmWorkerCannotSpawnCore = "wasm_worker_cannot_spawn_core";
    public const string P2pTransferNotFound = "p2p_transfer_not_found";
    public const string P2pChunkInvalid = "p2p_chunk_invalid";
    public const string P2pIncompleteTransfer = "p2p_incomplete_transfer";
    public const string InvalidFileName = "invalid_file_name";
    public const string TransportError = "transport_error";
    public const string WorkerCommandFailed = "worker_command_failed";

    public static string FromWireProtocolError(WireProtocolErrorKind kind) => kind switch
    {
        WireProtocolErrorKind.InvalidMagic => BadMagic,
        WireProtocolErrorKind.UnsupportedVersion => UnsupportedVersion,
        WireProtocolErrorKind.InvalidChannelId => InvalidChannelId,
        WireProtocolErrorKind.InvalidFrameType => InvalidFrameType,
        WireProtocolErrorKind.PayloadTooLarge => PayloadTooLarge,
        WireProtocolErrorKind.DecompressedPayloadTooLarge => PayloadTooLarge,
        WireProtocolErrorKind.TruncatedFrame => TruncatedFrame,
        WireProtocolErrorKind.CompressionFailed => CompressionFailed,
        WireProtocolErrorKind.DecompressionFailed => DecompressionFailed,
        WireProtocolErrorKind.InvalidJsonPayload => InvalidJsonPayload,
        WireProtocolErrorKind.InvalidPingPongPayload => InvalidPingPongPayload,
        _ => InvalidJsonPayload,
    };
}

public static class WasmWorkerEventTypes
{
    public const string WorkerReady = "worker.ready";
    public const string WorkerError = "worker.error";
    public const string WsHelloOk = "ws.hello_ok";
    public const string WsAuthError = "ws.auth_error";
    public const string WsDuplicateIgnored = "ws.duplicate_ignored";
    public const string WsDisconnected = "ws.disconnected";
    public const string ChannelWireEvent = LocalWsEventTypeValues.ChannelWireEvent;
    public const string OutboxQueued = "outbox.queued";
    public const string OutboxUpdated = LocalWsEventTypeValues.OutboxUpdated;
    public const string OutboxDrained = "outbox.drained";
    public const string P2pProgress = LocalWsEventTypeValues.P2pProgress;
    public const string TodayInboxUpdated = LocalWsEventTypeValues.TodayInboxUpdated;
    public const string CoreDelegated = "core.delegated";
}

public static class WasmWorkerOps
{
    public const string ChannelRegister = "channel.register";
    public const string ChannelConnect = "channel.connect";
    public const string ChannelDisconnect = "channel.disconnect";
    public const string ChannelStatus = "channel.status";
    public const string ChannelSendWireFrame = "channel.send_wire_frame";

    public const string ImSend = "im.send";
    public const string ImApplyGapFill = "im.apply_gap_fill";

    public const string OutboxList = "outbox.list";
    public const string OutboxReplay = "outbox.replay";

    public const string CacheUpsertConversations = "cache.upsert_conversations";
    public const string CacheListConversations = "cache.list_conversations";
    public const string CacheUpsertMessages = "cache.upsert_messages";
    public const string CacheListMessages = "cache.list_messages";
    public const string CacheUpsertTodayInbox = "cache.upsert_today_inbox";
    public const string CacheRemoveTodayInboxItem = "cache.remove_today_inbox_item";
    public const string CacheGetTodayInbox = "cache.get_today_inbox";

    public const string VaultGet = "vault.get";
    public const string VaultSet = "vault.set";
    public const string VaultDelete = "vault.delete";

    public const string PermEvaluateResource = "perm.evaluate_resource";
    public const string PermEvaluateAgent = "perm.evaluate_agent";

    public const string P2pInitReceive = "p2p.init_receive";
    public const string P2pGetMissingChunks = "p2p.get_missing_chunks";
    public const string P2pFinalize = "p2p.finalize";
    public const string P2pComputeChunkSha256 = "p2p.compute_chunk_sha256";

    public const string CoreSpawnRequested = "core.spawn_requested";
    public const string SpawnCoreAlias = "spawn_core";
}

public sealed record WorkerInitConfig
{
    [JsonPropertyName("user_id")]
    public string UserId { get; init; } = string.Empty;

    [JsonPropertyName("device_id")]
    public string DeviceId { get; init; } = string.Empty;

    [JsonPropertyName("client_kind")]
    public string ClientKind { get; init; } = ClientKindValues.PwaWasm;

    [JsonPropertyName("device_role")]
    public string DeviceRole { get; init; } = DeviceRoleValues.Viewer;

    [JsonPropertyName("channel_id")]
    public string? ChannelId { get; init; }

    [JsonPropertyName("endpoint_url")]
    public string? EndpointUrl { get; init; }

    [JsonPropertyName("ws_url")]
    public string? WsUrl { get; init; }

    [JsonPropertyName("token")]
    public string? Token { get; init; }

    [JsonPropertyName("kind")]
    public string? Kind { get; init; }

    [JsonPropertyName("auto_connect")]
    public bool AutoConnect { get; init; }
}

public sealed record WorkerInitResult
{
    [JsonPropertyName("ok")]
    public required bool Ok { get; init; }

    [JsonPropertyName("user_id")]
    public required string UserId { get; init; }

    [JsonPropertyName("device_id")]
    public required string DeviceId { get; init; }

    [JsonPropertyName("client_kind")]
    public required string ClientKind { get; init; }

    [JsonPropertyName("device_role")]
    public required string DeviceRole { get; init; }

    [JsonPropertyName("restored_endpoints_count")]
    public required int RestoredEndpointsCount { get; init; }

    [JsonPropertyName("restored_outbox_count")]
    public required int RestoredOutboxCount { get; init; }
}

public sealed record WorkerErrorDto
{
    [JsonPropertyName("code")]
    public required string Code { get; init; }

    [JsonPropertyName("message")]
    public required string Message { get; init; }

    [JsonPropertyName("request_id")]
    public string? RequestId { get; init; }
}

public sealed record WorkerCommandEnvelope
{
    [JsonPropertyName("op")]
    public required string Op { get; init; }

    [JsonPropertyName("request_id")]
    public string? RequestId { get; init; }

    [JsonPropertyName("channel_id")]
    public string? ChannelId { get; init; }

    [JsonPropertyName("data")]
    public JsonElement? Data { get; init; }
}

public sealed record WorkerCommandResponse
{
    [JsonPropertyName("ok")]
    public required bool Ok { get; init; }

    [JsonPropertyName("op")]
    public required string Op { get; init; }

    [JsonPropertyName("request_id")]
    public string? RequestId { get; init; }

    [JsonPropertyName("data")]
    public JsonElement? Data { get; init; }

    [JsonPropertyName("error")]
    public WorkerErrorDto? Error { get; init; }
}

public sealed record WorkerEventMessage
{
    [JsonPropertyName("type")]
    public required string Type { get; init; }

    [JsonPropertyName("channel_id")]
    public string? ChannelId { get; init; }

    [JsonPropertyName("occurred_at")]
    public required long OccurredAt { get; init; }

    [JsonPropertyName("payload")]
    public JsonElement? Payload { get; init; }

    [JsonPropertyName("code")]
    public string? Code { get; init; }

    [JsonPropertyName("message")]
    public string? Message { get; init; }

    [JsonPropertyName("ok")]
    public bool? Ok { get; init; }

    [JsonPropertyName("error_code")]
    public string? ErrorCode { get; init; }

    [JsonPropertyName("delegated_to")]
    public string? DelegatedTo { get; init; }

    [JsonPropertyName("local_id")]
    public string? LocalId { get; init; }

    [JsonPropertyName("client_msg_id")]
    public string? ClientMsgId { get; init; }

    [JsonPropertyName("conversation_id")]
    public string? ConversationId { get; init; }

    [JsonPropertyName("state")]
    public string? State { get; init; }

    [JsonPropertyName("seq")]
    public long? Seq { get; init; }
}

public sealed record DecodedFrameResult
{
    [JsonPropertyName("ok")]
    public required bool Ok { get; init; }

    [JsonPropertyName("channel_id")]
    public int? ChannelId { get; init; }

    [JsonPropertyName("frame_type")]
    public int? FrameType { get; init; }

    [JsonPropertyName("flags")]
    public int? Flags { get; init; }

    [JsonPropertyName("request_or_stream_id")]
    public uint? RequestOrStreamId { get; init; }

    [JsonPropertyName("payload_base64")]
    public string? PayloadBase64 { get; init; }

    [JsonPropertyName("envelope")]
    public WireEnvelope? Envelope { get; init; }

    [JsonPropertyName("error")]
    public WorkerErrorDto? Error { get; init; }
}

public sealed record RegisterChannelCommandData
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("kind")]
    public string Kind { get; init; } = HostModeValues.Selfhost;

    [JsonPropertyName("endpoint_url")]
    public required string EndpointUrl { get; init; }

    [JsonPropertyName("channel_ticket_jwt")]
    public string? ChannelTicketJwt { get; init; }

    [JsonPropertyName("ticket_expires_at_ms")]
    public long? TicketExpiresAtMs { get; init; }

    [JsonPropertyName("local_chat_style_override")]
    public string? LocalChatStyleOverride { get; init; }

    [JsonPropertyName("exec_cursor")]
    public long ExecCursor { get; init; }
}

public sealed record ChannelConnectCommandData
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("endpoint_url")]
    public string? EndpointUrl { get; init; }

    [JsonPropertyName("channel_ticket_jwt")]
    public string? ChannelTicketJwt { get; init; }
}

public sealed record ChannelIdCommandData
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }
}

public sealed record ChannelStatusResponse
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("state")]
    public required string State { get; init; }

    [JsonPropertyName("reconnect_attempt")]
    public required int ReconnectAttempt { get; init; }

    [JsonPropertyName("is_worker_downgraded")]
    public required bool IsWorkerDowngraded { get; init; }

    [JsonPropertyName("endpoint_url")]
    public string? EndpointUrl { get; init; }

    [JsonPropertyName("last_disconnect_reason")]
    public string? LastDisconnectReason { get; init; }

    [JsonPropertyName("last_auth_error")]
    public ProblemDetails? LastAuthError { get; init; }
}

public sealed record SendWireFrameCommandData
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("wire_channel")]
    public required byte WireChannel { get; init; }

    [JsonPropertyName("frame_type")]
    public byte FrameType { get; init; } = WireFrameKind.JsonEvent;

    [JsonPropertyName("flags")]
    public ushort Flags { get; init; } = WireFlag.None;

    [JsonPropertyName("request_or_stream_id")]
    public uint RequestOrStreamId { get; init; }

    [JsonPropertyName("op")]
    public string? Op { get; init; }

    [JsonPropertyName("data")]
    public JsonElement? Data { get; init; }

    [JsonPropertyName("payload_base64")]
    public string? PayloadBase64 { get; init; }

    [JsonPropertyName("allow_compression")]
    public bool AllowCompression { get; init; } = true;
}

public sealed record ImSendCommandData
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("payload")]
    public required ImSendPayload Payload { get; init; }

    [JsonPropertyName("now_ms")]
    public long? NowMs { get; init; }

    [JsonPropertyName("force_offline")]
    public bool ForceOffline { get; init; }
}

public sealed record ImApplyGapFillCommandData
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("conversation_id")]
    public required string ConversationId { get; init; }

    [JsonPropertyName("messages")]
    public required IReadOnlyList<MessageDto> Messages { get; init; }
}

public sealed record ImApplyGapFillResponse
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("conversation_id")]
    public required string ConversationId { get; init; }

    [JsonPropertyName("applied_count")]
    public required int AppliedCount { get; init; }

    [JsonPropertyName("local_seq")]
    public required long LocalSeq { get; init; }
}

public sealed record OutboxReplayCommandData
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("now_ms")]
    public long? NowMs { get; init; }
}

public sealed record OutboxReplayResponse
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("replayed_count")]
    public required int ReplayedCount { get; init; }

    [JsonPropertyName("entries")]
    public required IReadOnlyList<OutboxEntry> Entries { get; init; }
}

public sealed record OutboxUpdatedEventPayload
{
    [JsonPropertyName("local_id")]
    public required string LocalId { get; init; }

    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("conversation_id")]
    public required string ConversationId { get; init; }

    [JsonPropertyName("client_msg_id")]
    public required string ClientMsgId { get; init; }

    [JsonPropertyName("state")]
    public required string State { get; init; }

    [JsonPropertyName("server_message_id")]
    public string? ServerMessageId { get; init; }

    [JsonPropertyName("server_seq")]
    public long? ServerSeq { get; init; }

    [JsonPropertyName("error_code")]
    public string? ErrorCode { get; init; }

    [JsonPropertyName("error_message")]
    public string? ErrorMessage { get; init; }
}

public sealed record CacheUpsertConversationsData
{
    [JsonPropertyName("conversations")]
    public required IReadOnlyList<ConversationDto> Conversations { get; init; }
}

public sealed record CacheListConversationsData
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }
}

public sealed record CacheUpsertMessagesData
{
    [JsonPropertyName("messages")]
    public required IReadOnlyList<MessageDto> Messages { get; init; }
}

public sealed record CacheListMessagesData
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("conversation_id")]
    public required string ConversationId { get; init; }

    [JsonPropertyName("after_seq")]
    public long AfterSeq { get; init; }

    [JsonPropertyName("limit")]
    public int Limit { get; init; } = 100;
}

public sealed record CacheUpsertTodayInboxData
{
    [JsonPropertyName("item")]
    public required TodayInboxItemDto Item { get; init; }
}

public sealed record CacheRemoveTodayInboxData
{
    [JsonPropertyName("item_id")]
    public required string ItemId { get; init; }
}

public sealed record VaultKeyValueData
{
    [JsonPropertyName("key")]
    public required string Key { get; init; }

    [JsonPropertyName("value")]
    public string? Value { get; init; }
}

public sealed record VaultGetResponse
{
    [JsonPropertyName("key")]
    public required string Key { get; init; }

    [JsonPropertyName("value")]
    public string? Value { get; init; }

    [JsonPropertyName("found")]
    public required bool Found { get; init; }
}

public sealed record PermEvaluateResourceData
{
    [JsonPropertyName("context")]
    public required PermissionContext Context { get; init; }

    [JsonPropertyName("branch")]
    public required string Branch { get; init; }

    [JsonPropertyName("resource_kind")]
    public required string ResourceKind { get; init; }

    [JsonPropertyName("resource_id")]
    public required string ResourceId { get; init; }

    [JsonPropertyName("action")]
    public required string Action { get; init; }

    [JsonPropertyName("conversation_visibility")]
    public string? ConversationVisibility { get; init; }

    [JsonPropertyName("milestone_id")]
    public string? MilestoneId { get; init; }
}

public sealed record PermEvaluateAgentData
{
    [JsonPropertyName("context")]
    public required PermissionContext Context { get; init; }

    [JsonPropertyName("agent_id")]
    public required string AgentId { get; init; }

    [JsonPropertyName("action")]
    public required string Action { get; init; }

    [JsonPropertyName("secondary_resource_kind")]
    public string? SecondaryResourceKind { get; init; }

    [JsonPropertyName("secondary_resource_id")]
    public string? SecondaryResourceId { get; init; }
}

public sealed record P2pInitReceiveData
{
    [JsonPropertyName("offer")]
    public required P2pFileOfferDto Offer { get; init; }

    [JsonPropertyName("chunk_sha256_hexes")]
    public IReadOnlyList<string>? ChunkSha256Hexes { get; init; }
}

public sealed record P2pTransferIdData
{
    [JsonPropertyName("transfer_id")]
    public required string TransferId { get; init; }
}

public sealed record P2pComputeChunkSha256Data
{
    [JsonPropertyName("data_base64")]
    public required string DataBase64 { get; init; }
}

public sealed record P2pComputeChunkSha256Response
{
    [JsonPropertyName("sha256_hex")]
    public required string Sha256Hex { get; init; }

    [JsonPropertyName("size_bytes")]
    public required int SizeBytes { get; init; }
}

public sealed record P2pMissingChunksResponse
{
    [JsonPropertyName("transfer_id")]
    public required string TransferId { get; init; }

    [JsonPropertyName("file_name")]
    public required string FileName { get; init; }

    [JsonPropertyName("chunk_count")]
    public required int ChunkCount { get; init; }

    [JsonPropertyName("completed_chunks")]
    public required int CompletedChunks { get; init; }

    [JsonPropertyName("is_complete")]
    public required bool IsComplete { get; init; }

    [JsonPropertyName("missing_chunks")]
    public required IReadOnlyList<int> MissingChunks { get; init; }
}

public sealed record P2pVerifyChunkResult
{
    [JsonPropertyName("ok")]
    public required bool Ok { get; init; }

    [JsonPropertyName("transfer_id")]
    public required string TransferId { get; init; }

    [JsonPropertyName("chunk_index")]
    public required int ChunkIndex { get; init; }

    [JsonPropertyName("completed_chunks")]
    public required int CompletedChunks { get; init; }

    [JsonPropertyName("chunk_count")]
    public required int ChunkCount { get; init; }

    [JsonPropertyName("is_complete")]
    public required bool IsComplete { get; init; }

    [JsonPropertyName("error_code")]
    public string? ErrorCode { get; init; }

    [JsonPropertyName("error_message")]
    public string? ErrorMessage { get; init; }
}

public sealed record P2pFinalizeResponse
{
    [JsonPropertyName("ok")]
    public required bool Ok { get; init; }

    [JsonPropertyName("transfer_id")]
    public required string TransferId { get; init; }

    [JsonPropertyName("file_name")]
    public required string FileName { get; init; }

    [JsonPropertyName("size_bytes")]
    public required long SizeBytes { get; init; }

    [JsonPropertyName("sha256_hex")]
    public required string Sha256Hex { get; init; }

    [JsonPropertyName("saved_path")]
    public string? SavedPath { get; init; }

    [JsonPropertyName("error_code")]
    public string? ErrorCode { get; init; }

    [JsonPropertyName("error_message")]
    public string? ErrorMessage { get; init; }
}

public sealed record P2pProgressEventPayload
{
    [JsonPropertyName("transfer_id")]
    public required string TransferId { get; init; }

    [JsonPropertyName("status")]
    public required string Status { get; init; }

    [JsonPropertyName("file_name")]
    public required string FileName { get; init; }

    [JsonPropertyName("completed_chunks")]
    public required int CompletedChunks { get; init; }

    [JsonPropertyName("chunk_count")]
    public required int ChunkCount { get; init; }

    [JsonPropertyName("size_bytes")]
    public required long SizeBytes { get; init; }

    [JsonPropertyName("saved_path")]
    public string? SavedPath { get; init; }

    [JsonPropertyName("error")]
    public string? Error { get; init; }
}

public sealed record CoreDelegatedPayload
{
    [JsonPropertyName("type")]
    public string Type { get; init; } = WasmWorkerEventTypes.CoreDelegated;

    [JsonPropertyName("ok")]
    public bool Ok { get; init; }

    [JsonPropertyName("error_code")]
    public required string ErrorCode { get; init; }

    [JsonPropertyName("delegated_to")]
    public required string DelegatedTo { get; init; }

    [JsonPropertyName("reason")]
    public string? Reason { get; init; }
}

public sealed record WsOpenedResult
{
    [JsonPropertyName("ok")]
    public required bool Ok { get; init; }

    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("state")]
    public required string State { get; init; }
}

public sealed record WsBinaryResult
{
    [JsonPropertyName("ok")]
    public required bool Ok { get; init; }

    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("frames_processed")]
    public required int FramesProcessed { get; init; }

    [JsonPropertyName("state")]
    public required string State { get; init; }

    [JsonPropertyName("reconnect_delay_ms")]
    public double? ReconnectDelayMs { get; init; }

    [JsonPropertyName("error_code")]
    public string? ErrorCode { get; init; }
}

public sealed record WsClosedResult
{
    [JsonPropertyName("ok")]
    public required bool Ok { get; init; }

    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("state")]
    public required string State { get; init; }

    [JsonPropertyName("reconnect_delay_ms")]
    public double? ReconnectDelayMs { get; init; }
}

public sealed record ChannelReconnectTrigger
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("delay_ms")]
    public required double DelayMs { get; init; }

    [JsonPropertyName("reason")]
    public string? Reason { get; init; }
}

public sealed record TickSummaryResult
{
    [JsonPropertyName("ok")]
    public required bool Ok { get; init; }

    [JsonPropertyName("now_ms")]
    public required long NowMs { get; init; }

    [JsonPropertyName("channels_ticked")]
    public required int ChannelsTicked { get; init; }

    [JsonPropertyName("reconnect_triggers")]
    public required IReadOnlyList<ChannelReconnectTrigger> ReconnectTriggers { get; init; }
}

public sealed record IdbSeqKeyArgs
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("conversation_id")]
    public required string ConversationId { get; init; }
}

public sealed record IdbSetSeqArgs
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("conversation_id")]
    public required string ConversationId { get; init; }

    [JsonPropertyName("seq")]
    public required long Seq { get; init; }
}

public sealed record IdbSeqValueResponse
{
    [JsonPropertyName("seq")]
    public long Seq { get; init; }
}

public sealed record IdbSetExecCursorArgs
{
    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("exec_cursor")]
    public required long ExecCursor { get; init; }
}

public sealed record IdbExecCursorResponse
{
    [JsonPropertyName("exec_cursor")]
    public long ExecCursor { get; init; }
}

public sealed record IdbLocalIdArgs
{
    [JsonPropertyName("local_id")]
    public required string LocalId { get; init; }
}

public sealed record IdbClientMsgIdArgs
{
    [JsonPropertyName("conversation_id")]
    public required string ConversationId { get; init; }

    [JsonPropertyName("client_msg_id")]
    public required string ClientMsgId { get; init; }
}

public sealed record IdbOptionalChannelArgs
{
    [JsonPropertyName("channel_id")]
    public string? ChannelId { get; init; }
}

public sealed record IdbMetaJsonArgs
{
    [JsonPropertyName("transfer_id")]
    public required string TransferId { get; init; }

    [JsonPropertyName("meta_json")]
    public required string MetaJson { get; init; }
}

public sealed record IdbMetaJsonResponse
{
    [JsonPropertyName("meta_json")]
    public string? MetaJson { get; init; }
}

public sealed record HostHttpFetchRequest
{
    [JsonPropertyName("method")]
    public required string Method { get; init; }

    [JsonPropertyName("url")]
    public required string Url { get; init; }

    [JsonPropertyName("headers")]
    public Dictionary<string, string>? Headers { get; init; }

    [JsonPropertyName("body")]
    public string? Body { get; init; }
}

public sealed record HostHttpFetchResponse
{
    [JsonPropertyName("status")]
    public int Status { get; init; }

    [JsonPropertyName("ok")]
    public bool Ok { get; init; }

    [JsonPropertyName("body_text")]
    public string? BodyText { get; init; }
}
