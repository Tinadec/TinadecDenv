namespace TinadecDenv.WasmWorker.Core;

/// <summary>
/// Platform-agnostic bridge between WasmWorker's C# core and the host environment
/// (Browser JS Web Worker via [JSImport] in production; in-memory/Kestrel test host in xUnit).
/// </summary>
public interface IWorkerHostBridge
{
    void EmitWorkerEvent(string eventJson);

    Task WsConnectAsync(string channelId, string wsUrl, CancellationToken cancellationToken = default);

    Task WsSendBinaryAsync(string channelId, byte[] frameBytes, CancellationToken cancellationToken = default);

    Task WsCloseAsync(string channelId, int closeCode, string reason, CancellationToken cancellationToken = default);

    Task<string> IdbCallAsync(string op, string argsJson, CancellationToken cancellationToken = default);

    Task OpfsWriteChunkAsync(
        string transferId,
        int chunkIndex,
        int chunkSizeBytes,
        byte[] data,
        CancellationToken cancellationToken = default);

    Task<byte[]?> OpfsReadChunkAsync(
        string transferId,
        int chunkIndex,
        int chunkSizeBytes,
        int expectedLength,
        CancellationToken cancellationToken = default);

    Task<string> OpfsFinalizeAsync(
        string transferId,
        string sanitizedFileName,
        CancellationToken cancellationToken = default);

    Task OpfsDeletePartAsync(string transferId, CancellationToken cancellationToken = default);

    Task<string> HttpFetchJsonAsync(string requestJson, CancellationToken cancellationToken = default);
}
