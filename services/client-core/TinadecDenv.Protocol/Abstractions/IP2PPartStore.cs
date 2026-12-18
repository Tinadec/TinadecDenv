using TinadecDenv.Protocol.P2P;

namespace TinadecDenv.Protocol.Abstractions;

public interface IP2PPartStore
{
    ValueTask InitializePartAsync(P2pPartTransferState state, CancellationToken cancellationToken = default);
    ValueTask<P2pPartTransferState?> LoadStateAsync(string transferId, CancellationToken cancellationToken = default);
    ValueTask WriteChunkAsync(string transferId, int chunkIndex, ReadOnlyMemory<byte> chunkData, CancellationToken cancellationToken = default);
    ValueTask<byte[]?> ReadChunkAsync(string transferId, int chunkIndex, CancellationToken cancellationToken = default);
    ValueTask SaveMetaAsync(P2pPartTransferState state, CancellationToken cancellationToken = default);
    ValueTask<string> FinalizeAsync(string transferId, string sanitizedFileName, CancellationToken cancellationToken = default);
    ValueTask DeletePartAsync(string transferId, CancellationToken cancellationToken = default);
}
