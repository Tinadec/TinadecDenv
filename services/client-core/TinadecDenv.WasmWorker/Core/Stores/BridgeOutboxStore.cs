using System.Text.Json;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.WasmWorker.Core.Stores;

public sealed class BridgeOutboxStore : IOutboxStore
{
    private readonly IWorkerHostBridge _bridge;

    public BridgeOutboxStore(IWorkerHostBridge bridge)
    {
        _bridge = bridge ?? throw new ArgumentNullException(nameof(bridge));
    }

    public async ValueTask EnqueueAsync(OutboxEntry entry, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(entry);
        var argsJson = JsonSerializer.Serialize(entry, WasmWorkerJsonContext.Default.OutboxEntry);
        await _bridge.IdbCallAsync("outbox.enqueue", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<OutboxEntry?> GetByLocalIdAsync(string localId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(localId);
        var argsJson = JsonSerializer.Serialize(new IdbLocalIdArgs { LocalId = localId }, WasmWorkerJsonContext.Default.IdbLocalIdArgs);
        var resJson = await _bridge.IdbCallAsync("outbox.get_by_local_id", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return null;
        }

        return JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.OutboxEntry);
    }

    public async ValueTask<OutboxEntry?> GetByClientMsgIdAsync(string conversationId, string clientMsgId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        ArgumentException.ThrowIfNullOrEmpty(clientMsgId);
        var argsJson = JsonSerializer.Serialize(
            new IdbClientMsgIdArgs { ConversationId = conversationId, ClientMsgId = clientMsgId },
            WasmWorkerJsonContext.Default.IdbClientMsgIdArgs);
        var resJson = await _bridge.IdbCallAsync("outbox.get_by_client_msg_id", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return null;
        }

        return JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.OutboxEntry);
    }

    public async ValueTask<IReadOnlyList<OutboxEntry>> GetPendingAsync(string? channelId = null, CancellationToken cancellationToken = default)
    {
        var argsJson = JsonSerializer.Serialize(new IdbOptionalChannelArgs { ChannelId = channelId }, WasmWorkerJsonContext.Default.IdbOptionalChannelArgs);
        var resJson = await _bridge.IdbCallAsync("outbox.get_pending", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return Array.Empty<OutboxEntry>();
        }

        return JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.IReadOnlyListOutboxEntry)
            ?? Array.Empty<OutboxEntry>();
    }

    public async ValueTask UpdateAsync(OutboxEntry entry, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(entry);
        var argsJson = JsonSerializer.Serialize(entry, WasmWorkerJsonContext.Default.OutboxEntry);
        await _bridge.IdbCallAsync("outbox.update", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask DeleteAsync(string localId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(localId);
        var argsJson = JsonSerializer.Serialize(new IdbLocalIdArgs { LocalId = localId }, WasmWorkerJsonContext.Default.IdbLocalIdArgs);
        await _bridge.IdbCallAsync("outbox.delete", argsJson, cancellationToken).ConfigureAwait(false);
    }
}
