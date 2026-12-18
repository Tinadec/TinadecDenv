using System.Text.Json.Serialization;

namespace TinadecDenv.Protocol.Sync;

public enum OutboxState
{
    Sending = 0,
    Uncertain = 1,
    Sent = 2,
    Rejected = 3,
}

public sealed record OutboxEntry
{
    [JsonPropertyName("local_id")]
    public required string LocalId { get; init; }

    [JsonPropertyName("channel_id")]
    public required string ChannelId { get; init; }

    [JsonPropertyName("conversation_id")]
    public required string ConversationId { get; init; }

    [JsonPropertyName("scope")]
    public required string Scope { get; init; }

    [JsonPropertyName("client_msg_id")]
    public required string ClientMsgId { get; init; }

    [JsonPropertyName("payload_json")]
    public required string PayloadJson { get; init; }

    [JsonPropertyName("state")]
    public OutboxState State { get; init; } = OutboxState.Sending;

    [JsonPropertyName("retry_count")]
    public int RetryCount { get; init; }

    [JsonPropertyName("last_request_id")]
    public uint LastRequestId { get; init; }

    [JsonPropertyName("ack_timeout_at_ms")]
    public long AckTimeoutAtMs { get; init; }

    [JsonPropertyName("created_at_ms")]
    public required long CreatedAtMs { get; init; }

    [JsonPropertyName("updated_at_ms")]
    public required long UpdatedAtMs { get; init; }

    [JsonPropertyName("server_message_id")]
    public string? ServerMessageId { get; init; }

    [JsonPropertyName("server_seq")]
    public long? ServerSeq { get; init; }

    [JsonPropertyName("error_code")]
    public string? ErrorCode { get; init; }

    [JsonPropertyName("error_message")]
    public string? ErrorMessage { get; init; }
}
