using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.Abstractions;

public sealed record CachedEndpointRecord
{
    public required string ChannelId { get; init; }
    public required string Kind { get; init; }
    public required string EndpointUrl { get; init; }
    public string? ChannelTicketJwt { get; init; }
    public long? TicketExpiresAtMs { get; init; }
    public string? LocalChatStyleOverride { get; init; }
    public long ExecCursor { get; init; }
}

public interface IClientCacheStore
{
    ValueTask UpsertEndpointAsync(CachedEndpointRecord endpoint, CancellationToken cancellationToken = default);
    ValueTask<CachedEndpointRecord?> GetEndpointAsync(string channelId, CancellationToken cancellationToken = default);
    ValueTask<IReadOnlyList<CachedEndpointRecord>> ListEndpointsAsync(CancellationToken cancellationToken = default);

    ValueTask UpsertConversationAsync(ConversationDto conversation, CancellationToken cancellationToken = default);
    ValueTask<IReadOnlyList<ConversationDto>> ListConversationsAsync(string channelId, CancellationToken cancellationToken = default);

    ValueTask UpsertMessageAsync(MessageDto message, CancellationToken cancellationToken = default);
    ValueTask<IReadOnlyList<MessageDto>> ListMessagesAsync(
        string channelId,
        string conversationId,
        long afterSeq = 0,
        int limit = 100,
        CancellationToken cancellationToken = default);

    ValueTask<long> GetConversationSeqAsync(string channelId, string conversationId, CancellationToken cancellationToken = default);
    ValueTask SetConversationSeqAsync(string channelId, string conversationId, long seq, CancellationToken cancellationToken = default);

    ValueTask<IReadOnlyList<ConversationSyncCursor>> GetSyncCursorsAsync(string channelId, CancellationToken cancellationToken = default);
    ValueTask<long> GetExecCursorAsync(string channelId, CancellationToken cancellationToken = default);
    ValueTask SetExecCursorAsync(string channelId, long execCursor, CancellationToken cancellationToken = default);

    ValueTask UpsertTodayInboxItemAsync(TodayInboxItemDto item, CancellationToken cancellationToken = default);
    ValueTask RemoveTodayInboxItemAsync(string itemId, CancellationToken cancellationToken = default);
    ValueTask<TodayInboxResponse> GetTodayInboxAsync(CancellationToken cancellationToken = default);
}
