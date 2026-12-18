using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Abstractions;

namespace TinadecDenv.WasmWorker.Core.Stores;

public sealed class BridgeClientCacheStore : IClientCacheStore
{
    private readonly IWorkerHostBridge _bridge;

    public BridgeClientCacheStore(IWorkerHostBridge bridge)
    {
        _bridge = bridge ?? throw new ArgumentNullException(nameof(bridge));
    }

    public async ValueTask UpsertEndpointAsync(CachedEndpointRecord endpoint, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(endpoint);
        var argsJson = JsonSerializer.Serialize(endpoint, WasmWorkerJsonContext.Default.CachedEndpointRecord);
        await _bridge.IdbCallAsync("endpoints.upsert", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<CachedEndpointRecord?> GetEndpointAsync(string channelId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        var argsJson = JsonSerializer.Serialize(new ChannelIdCommandData { ChannelId = channelId }, WasmWorkerJsonContext.Default.ChannelIdCommandData);
        var resJson = await _bridge.IdbCallAsync("endpoints.get", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return null;
        }

        return JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.CachedEndpointRecord);
    }

    public async ValueTask<IReadOnlyList<CachedEndpointRecord>> ListEndpointsAsync(CancellationToken cancellationToken = default)
    {
        var resJson = await _bridge.IdbCallAsync("endpoints.list", "{}", cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return Array.Empty<CachedEndpointRecord>();
        }

        return JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.IReadOnlyListCachedEndpointRecord)
            ?? Array.Empty<CachedEndpointRecord>();
    }

    public async ValueTask UpsertConversationAsync(ConversationDto conversation, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(conversation);
        var argsJson = JsonSerializer.Serialize(conversation, WasmWorkerJsonContext.Default.ConversationDto);
        await _bridge.IdbCallAsync("conversations.upsert", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<IReadOnlyList<ConversationDto>> ListConversationsAsync(string channelId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        var argsJson = JsonSerializer.Serialize(new CacheListConversationsData { ChannelId = channelId }, WasmWorkerJsonContext.Default.CacheListConversationsData);
        var resJson = await _bridge.IdbCallAsync("conversations.list", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return Array.Empty<ConversationDto>();
        }

        return JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.IReadOnlyListConversationDto)
            ?? Array.Empty<ConversationDto>();
    }

    public async ValueTask UpsertMessageAsync(MessageDto message, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(message);
        var argsJson = JsonSerializer.Serialize(message, WasmWorkerJsonContext.Default.MessageDto);
        await _bridge.IdbCallAsync("messages.upsert", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<IReadOnlyList<MessageDto>> ListMessagesAsync(
        string channelId,
        string conversationId,
        long afterSeq = 0,
        int limit = 100,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        var argsJson = JsonSerializer.Serialize(
            new CacheListMessagesData
            {
                ChannelId = channelId,
                ConversationId = conversationId,
                AfterSeq = afterSeq,
                Limit = limit,
            },
            WasmWorkerJsonContext.Default.CacheListMessagesData);
        var resJson = await _bridge.IdbCallAsync("messages.list", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return Array.Empty<MessageDto>();
        }

        return JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.IReadOnlyListMessageDto)
            ?? Array.Empty<MessageDto>();
    }

    public async ValueTask<long> GetConversationSeqAsync(string channelId, string conversationId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        var argsJson = JsonSerializer.Serialize(
            new IdbSeqKeyArgs { ChannelId = channelId, ConversationId = conversationId },
            WasmWorkerJsonContext.Default.IdbSeqKeyArgs);
        var resJson = await _bridge.IdbCallAsync("sync_cursors.get", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return 0;
        }

        var parsed = JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.IdbSeqValueResponse);
        return parsed?.Seq ?? 0;
    }

    public async ValueTask SetConversationSeqAsync(string channelId, string conversationId, long seq, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        var argsJson = JsonSerializer.Serialize(
            new IdbSetSeqArgs { ChannelId = channelId, ConversationId = conversationId, Seq = seq },
            WasmWorkerJsonContext.Default.IdbSetSeqArgs);
        await _bridge.IdbCallAsync("sync_cursors.set", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<IReadOnlyList<ConversationSyncCursor>> GetSyncCursorsAsync(string channelId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        var argsJson = JsonSerializer.Serialize(new ChannelIdCommandData { ChannelId = channelId }, WasmWorkerJsonContext.Default.ChannelIdCommandData);
        var resJson = await _bridge.IdbCallAsync("sync_cursors.list", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return Array.Empty<ConversationSyncCursor>();
        }

        return JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.IReadOnlyListConversationSyncCursor)
            ?? Array.Empty<ConversationSyncCursor>();
    }

    public async ValueTask<long> GetExecCursorAsync(string channelId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        var argsJson = JsonSerializer.Serialize(new ChannelIdCommandData { ChannelId = channelId }, WasmWorkerJsonContext.Default.ChannelIdCommandData);
        var resJson = await _bridge.IdbCallAsync("exec_cursors.get", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return 0;
        }

        var parsed = JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.IdbExecCursorResponse);
        return parsed?.ExecCursor ?? 0;
    }

    public async ValueTask SetExecCursorAsync(string channelId, long execCursor, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        var argsJson = JsonSerializer.Serialize(
            new IdbSetExecCursorArgs { ChannelId = channelId, ExecCursor = execCursor },
            WasmWorkerJsonContext.Default.IdbSetExecCursorArgs);
        await _bridge.IdbCallAsync("exec_cursors.set", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask UpsertTodayInboxItemAsync(TodayInboxItemDto item, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(item);
        var argsJson = JsonSerializer.Serialize(item, WasmWorkerJsonContext.Default.TodayInboxItemDto);
        await _bridge.IdbCallAsync("today_inbox.upsert", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask RemoveTodayInboxItemAsync(string itemId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(itemId);
        var argsJson = JsonSerializer.Serialize(new CacheRemoveTodayInboxData { ItemId = itemId }, WasmWorkerJsonContext.Default.CacheRemoveTodayInboxData);
        await _bridge.IdbCallAsync("today_inbox.remove", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<TodayInboxResponse> GetTodayInboxAsync(CancellationToken cancellationToken = default)
    {
        var resJson = await _bridge.IdbCallAsync("today_inbox.get", "{}", cancellationToken).ConfigureAwait(false);
        if (!string.IsNullOrWhiteSpace(resJson) && resJson != "null")
        {
            var parsed = JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.TodayInboxResponse);
            if (parsed is not null)
            {
                return parsed;
            }
        }

        return new TodayInboxResponse
        {
            Mentions = Array.Empty<TodayInboxItemDto>(),
            PendingApprovals = Array.Empty<TodayInboxItemDto>(),
            DueTodayTasks = Array.Empty<TodayInboxItemDto>(),
            UpdatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
        };
    }
}
