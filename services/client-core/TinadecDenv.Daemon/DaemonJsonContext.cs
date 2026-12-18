using System.Text.Json;
using System.Text.Json.Serialization;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.P2P;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Daemon;

public sealed record LocalApiAuthInfo
{
    [JsonPropertyName("port")]
    public required int Port { get; init; }

    [JsonPropertyName("token")]
    public required string Token { get; init; }

    [JsonPropertyName("pid")]
    public required int Pid { get; init; }

    [JsonPropertyName("started_at")]
    public required long StartedAt { get; init; }

    [JsonPropertyName("data_dir")]
    public required string DataDir { get; init; }

    [JsonPropertyName("inbox_dir")]
    public required string InboxDir { get; init; }
}

public sealed record LocalHealthResponse
{
    [JsonPropertyName("status")]
    public required string Status { get; init; }

    [JsonPropertyName("version")]
    public required string Version { get; init; }

    [JsonPropertyName("port")]
    public required int Port { get; init; }

    [JsonPropertyName("pid")]
    public required int Pid { get; init; }

    [JsonPropertyName("user_id")]
    public required string UserId { get; init; }

    [JsonPropertyName("channels_count")]
    public required int ChannelsCount { get; init; }
}

/// <summary>
/// Daemon-level request payload for POST /local/v1/office/open-session supporting
/// both session_id/run_id and first-class canvas board_id deep-link targets.
/// </summary>
public sealed record DaemonOfficeOpenRequest
{
    [JsonPropertyName("session_id")]
    public string? SessionId { get; init; }

    [JsonPropertyName("run_id")]
    public string? RunId { get; init; }

    [JsonPropertyName("board_id")]
    public string? BoardId { get; init; }
}

public sealed record CoreWakeResponse
{
    [JsonPropertyName("core_url")]
    public required string CoreUrl { get; init; }

    [JsonPropertyName("managed_by_daemon")]
    public required bool ManagedByDaemon { get; init; }

    [JsonPropertyName("ready")]
    public required bool Ready { get; init; }
}

public sealed record TerminalStatusResponse
{
    [JsonPropertyName("installed")]
    public required bool Installed { get; init; }

    [JsonPropertyName("running")]
    public required bool Running { get; init; }

    [JsonPropertyName("managed_by_daemon")]
    public required bool ManagedByDaemon { get; init; }

    [JsonPropertyName("profile")]
    public string? Profile { get; init; }

    [JsonPropertyName("discovery_path")]
    public string? DiscoveryPath { get; init; }

    [JsonPropertyName("executable_path")]
    public string? ExecutablePath { get; init; }

    [JsonPropertyName("node_url")]
    public string? NodeUrl { get; init; }

    [JsonPropertyName("version")]
    public string? Version { get; init; }

    [JsonPropertyName("pid")]
    public int? Pid { get; init; }
}

public sealed record TerminalWakeRequest
{
    [JsonPropertyName("profile")]
    public string? Profile { get; init; }

    [JsonPropertyName("join_code")]
    public string? JoinCode { get; init; }

    [JsonPropertyName("server_url")]
    public string? ServerUrl { get; init; }

    [JsonPropertyName("workspace_path")]
    public string? WorkspacePath { get; init; }

    [JsonPropertyName("node_name")]
    public string? NodeName { get; init; }

    [JsonPropertyName("offline")]
    public bool Offline { get; init; }

    [JsonPropertyName("readiness_probe_url")]
    public string? ReadinessProbeUrl { get; init; }
}

public sealed record P2pTransferRecord
{
    [JsonPropertyName("transfer_id")]
    public required string TransferId { get; init; }

    [JsonPropertyName("direction")]
    public required string Direction { get; init; }

    [JsonPropertyName("status")]
    public required string Status { get; init; }

    [JsonPropertyName("file_name")]
    public required string FileName { get; init; }

    [JsonPropertyName("mime_type")]
    public required string MimeType { get; init; }

    [JsonPropertyName("size_bytes")]
    public required long SizeBytes { get; init; }

    [JsonPropertyName("sha256_hex")]
    public required string Sha256Hex { get; init; }

    [JsonPropertyName("chunk_size_bytes")]
    public required int ChunkSizeBytes { get; init; }

    [JsonPropertyName("chunk_count")]
    public required int ChunkCount { get; init; }

    [JsonPropertyName("saved_path")]
    public string? SavedPath { get; init; }

    [JsonPropertyName("peer_user_id")]
    public string? PeerUserId { get; init; }

    [JsonPropertyName("peer_device_id")]
    public string? PeerDeviceId { get; init; }

    [JsonPropertyName("conversation_id")]
    public string? ConversationId { get; init; }

    [JsonPropertyName("channel_id")]
    public string? ChannelId { get; init; }

    [JsonPropertyName("created_at")]
    public required long CreatedAt { get; init; }

    [JsonPropertyName("updated_at")]
    public required long UpdatedAt { get; init; }
}

public sealed record P2pSignalMetadata
{
    [JsonPropertyName("transfer_id")]
    public required string TransferId { get; init; }

    [JsonPropertyName("host")]
    public required string Host { get; init; }

    [JsonPropertyName("tcp_port")]
    public required int TcpPort { get; init; }

    [JsonPropertyName("quic_port")]
    public int? QuicPort { get; init; }

    [JsonPropertyName("session_token")]
    public required string SessionToken { get; init; }

    [JsonPropertyName("chunk_sha256_hexes")]
    public required IReadOnlyList<string> ChunkSha256Hexes { get; init; }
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

public sealed record LocalWsClientCommand
{
    [JsonPropertyName("request_id")]
    public string? RequestId { get; init; }

    [JsonPropertyName("command")]
    public required string Command { get; init; }

    [JsonPropertyName("channel_id")]
    public string? ChannelId { get; init; }

    [JsonPropertyName("conversation_id")]
    public string? ConversationId { get; init; }

    [JsonPropertyName("payload")]
    public JsonElement? Payload { get; init; }
}

public sealed record LocalSendWireFrameCommand
{
    public required string ChannelId { get; init; }
    public required byte WireChannel { get; init; }
    public byte FrameType { get; init; } = WireFrameKind.JsonEvent;
    public ushort Flags { get; init; }
    public uint RequestOrStreamId { get; init; }
    public string? Op { get; init; }
    public JsonElement? Data { get; init; }
    public string? PayloadBase64 { get; init; }
    public bool AllowCompression { get; init; } = true;
}

public sealed record LocalCommandError
{
    public required string Code { get; init; }
    public required string Message { get; init; }
}

public sealed record LocalCommandResult
{
    public required string RequestId { get; init; }
    public required bool Ok { get; init; }
    public LocalCommandError? Error { get; init; }
}

public sealed record OfflineQueuedMessageResponse
{
    [JsonPropertyName("queued")]
    public required bool Queued { get; init; }

    [JsonPropertyName("local_id")]
    public required string LocalId { get; init; }

    [JsonPropertyName("client_msg_id")]
    public required string ClientMsgId { get; init; }

    [JsonPropertyName("state")]
    public required string State { get; init; }
}

public sealed record RegisterChannelEndpointRequest
{
    [JsonPropertyName("channel_id")]
    public string? ChannelId { get; init; }

    [JsonPropertyName("kind")]
    public string? Kind { get; init; }

    [JsonPropertyName("endpoint_url")]
    public required string EndpointUrl { get; init; }

    [JsonPropertyName("channel_ticket_jwt")]
    public string? ChannelTicketJwt { get; init; }

    [JsonPropertyName("ticket_expires_at_ms")]
    public long? TicketExpiresAtMs { get; init; }

    [JsonPropertyName("local_chat_style_override")]
    public string? LocalChatStyleOverride { get; init; }

    [JsonPropertyName("exec_cursor")]
    public long? ExecCursor { get; init; }
}

[JsonSourceGenerationOptions(
    PropertyNamingPolicy = JsonKnownNamingPolicy.SnakeCaseLower,
    DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull)]
[JsonSerializable(typeof(LocalApiAuthInfo))]
[JsonSerializable(typeof(LocalHealthResponse))]
[JsonSerializable(typeof(DaemonOfficeOpenRequest))]
[JsonSerializable(typeof(CoreWakeResponse))]
[JsonSerializable(typeof(TerminalStatusResponse))]
[JsonSerializable(typeof(TerminalWakeRequest))]
[JsonSerializable(typeof(OutboxEntry))]
[JsonSerializable(typeof(IReadOnlyList<OutboxEntry>))]
[JsonSerializable(typeof(CachedEndpointRecord))]
[JsonSerializable(typeof(IReadOnlyList<CachedEndpointRecord>))]
[JsonSerializable(typeof(RegisterChannelEndpointRequest))]
[JsonSerializable(typeof(P2pPartManifest))]
[JsonSerializable(typeof(P2pTransferRecord))]
[JsonSerializable(typeof(P2pSignalMetadata))]
[JsonSerializable(typeof(P2pProgressEventPayload))]
[JsonSerializable(typeof(OutboxUpdatedEventPayload))]
[JsonSerializable(typeof(LocalWsClientCommand))]
[JsonSerializable(typeof(LocalSendWireFrameCommand))]
[JsonSerializable(typeof(LocalCommandResult))]
[JsonSerializable(typeof(OfflineQueuedMessageResponse))]
[JsonSerializable(typeof(WireEnvelope))]
[JsonSerializable(typeof(OfficeStatusResponse))]
[JsonSerializable(typeof(TodayInboxResponse))]
[JsonSerializable(typeof(TodayInboxItemDto))]
public partial class DaemonJsonContext : JsonSerializerContext;
