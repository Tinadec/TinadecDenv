using System.Collections.Concurrent;
using System.Text.Json;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.P2P;

namespace TinadecDenv.WasmWorker.Core.Stores;

public sealed class BridgeP2pPartStore : IP2PPartStore
{
    private readonly IWorkerHostBridge _bridge;
    private readonly ConcurrentDictionary<string, P2pPartTransferState> _stateCache = new(StringComparer.Ordinal);

    public BridgeP2pPartStore(IWorkerHostBridge bridge)
    {
        _bridge = bridge ?? throw new ArgumentNullException(nameof(bridge));
    }

    public async ValueTask InitializePartAsync(P2pPartTransferState state, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(state);
        _stateCache[state.TransferId] = state;
        await SaveMetaAsync(state, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<P2pPartTransferState?> LoadStateAsync(string transferId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        if (_stateCache.TryGetValue(transferId, out var cached))
        {
            return cached;
        }

        var argsJson = JsonSerializer.Serialize(new P2pTransferIdData { TransferId = transferId }, WasmWorkerJsonContext.Default.P2pTransferIdData);
        var resJson = await _bridge.IdbCallAsync("p2p_meta.get", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return null;
        }

        var resp = JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.IdbMetaJsonResponse);
        if (string.IsNullOrWhiteSpace(resp?.MetaJson))
        {
            return null;
        }

        var state = P2pPartTransferState.DeserializeJsonMeta(resp.MetaJson);
        _stateCache[transferId] = state;
        return state;
    }

    public async ValueTask WriteChunkAsync(
        string transferId,
        int chunkIndex,
        ReadOnlyMemory<byte> chunkData,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        var state = await LoadStateAsync(transferId, cancellationToken).ConfigureAwait(false);
        var chunkSizeBytes = state?.ChunkSizeBytes ?? P2pChunker.ChunkSizeBytes;
        await _bridge.OpfsWriteChunkAsync(transferId, chunkIndex, chunkSizeBytes, chunkData.ToArray(), cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<byte[]?> ReadChunkAsync(string transferId, int chunkIndex, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        var state = await LoadStateAsync(transferId, cancellationToken).ConfigureAwait(false);
        var chunkSizeBytes = state?.ChunkSizeBytes ?? P2pChunker.ChunkSizeBytes;
        var expectedLength = state is not null && chunkIndex >= 0 && chunkIndex < state.ChunkCount
            ? P2pChunker.GetExpectedChunkLength(state.SizeBytes, state.ChunkCount, chunkIndex, chunkSizeBytes)
            : chunkSizeBytes;

        var data = await _bridge.OpfsReadChunkAsync(transferId, chunkIndex, chunkSizeBytes, expectedLength, cancellationToken).ConfigureAwait(false);
        return data is { Length: > 0 } ? data : null;
    }

    public async ValueTask SaveMetaAsync(P2pPartTransferState state, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(state);
        _stateCache[state.TransferId] = state;
        var metaJson = state.SerializeJsonMeta();
        var argsJson = JsonSerializer.Serialize(
            new IdbMetaJsonArgs { TransferId = state.TransferId, MetaJson = metaJson },
            WasmWorkerJsonContext.Default.IdbMetaJsonArgs);
        await _bridge.IdbCallAsync("p2p_meta.save", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<string> FinalizeAsync(string transferId, string sanitizedFileName, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        var safeName = P2pFileNameSanitizer.SanitizeReceiveFileName(sanitizedFileName);
        var savedPath = await _bridge.OpfsFinalizeAsync(transferId, safeName, cancellationToken).ConfigureAwait(false);
        var argsJson = JsonSerializer.Serialize(new P2pTransferIdData { TransferId = transferId }, WasmWorkerJsonContext.Default.P2pTransferIdData);
        await _bridge.IdbCallAsync("p2p_meta.delete", argsJson, cancellationToken).ConfigureAwait(false);
        _stateCache.TryRemove(transferId, out _);
        return savedPath;
    }

    public async ValueTask DeletePartAsync(string transferId, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        _stateCache.TryRemove(transferId, out _);
        await _bridge.OpfsDeletePartAsync(transferId, cancellationToken).ConfigureAwait(false);
        var argsJson = JsonSerializer.Serialize(new P2pTransferIdData { TransferId = transferId }, WasmWorkerJsonContext.Default.P2pTransferIdData);
        await _bridge.IdbCallAsync("p2p_meta.delete", argsJson, cancellationToken).ConfigureAwait(false);
    }
}
