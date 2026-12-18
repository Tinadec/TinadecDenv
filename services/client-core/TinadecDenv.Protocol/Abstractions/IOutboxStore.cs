using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Protocol.Abstractions;

public interface IOutboxStore
{
    ValueTask EnqueueAsync(OutboxEntry entry, CancellationToken cancellationToken = default);
    ValueTask<OutboxEntry?> GetByLocalIdAsync(string localId, CancellationToken cancellationToken = default);
    ValueTask<OutboxEntry?> GetByClientMsgIdAsync(string conversationId, string clientMsgId, CancellationToken cancellationToken = default);
    ValueTask<IReadOnlyList<OutboxEntry>> GetPendingAsync(string? channelId = null, CancellationToken cancellationToken = default);
    ValueTask UpdateAsync(OutboxEntry entry, CancellationToken cancellationToken = default);
    ValueTask DeleteAsync(string localId, CancellationToken cancellationToken = default);
}
