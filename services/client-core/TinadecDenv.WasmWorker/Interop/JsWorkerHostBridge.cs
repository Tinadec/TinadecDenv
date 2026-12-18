using System.Runtime.Versioning;
using TinadecDenv.WasmWorker.Core;

namespace TinadecDenv.WasmWorker.Interop;

[SupportedOSPlatform("browser")]
internal sealed class JsWorkerHostBridge : IWorkerHostBridge
{
    public void EmitWorkerEvent(string eventJson)
        => WorkerHostImports.EmitWorkerEvent(eventJson);

    public Task WsConnectAsync(string channelId, string wsUrl, CancellationToken cancellationToken = default)
        => WorkerHostImports.WsConnectAsync(channelId, wsUrl);

    public Task WsSendBinaryAsync(string channelId, byte[] frameBytes, CancellationToken cancellationToken = default)
        => WorkerHostImports.WsSendBinaryAsync(channelId, frameBytes);

    public Task WsCloseAsync(string channelId, int closeCode, string reason, CancellationToken cancellationToken = default)
        => WorkerHostImports.WsCloseAsync(channelId, closeCode, reason);

    public Task<string> IdbCallAsync(string op, string argsJson, CancellationToken cancellationToken = default)
        => WorkerHostImports.IdbCallAsync(op, argsJson);

    public Task OpfsWriteChunkAsync(
        string transferId,
        int chunkIndex,
        int chunkSizeBytes,
        byte[] data,
        CancellationToken cancellationToken = default)
        => WorkerHostImports.OpfsWriteChunkAsync(transferId, chunkIndex, chunkSizeBytes, data);

    public async Task<byte[]?> OpfsReadChunkAsync(
        string transferId,
        int chunkIndex,
        int chunkSizeBytes,
        int expectedLength,
        CancellationToken cancellationToken = default)
    {
        var base64 = await WorkerHostImports.OpfsReadChunkAsync(transferId, chunkIndex, chunkSizeBytes, expectedLength)
            .ConfigureAwait(false);
        return string.IsNullOrEmpty(base64) ? null : Convert.FromBase64String(base64);
    }

    public Task<string> OpfsFinalizeAsync(string transferId, string sanitizedFileName, CancellationToken cancellationToken = default)
        => WorkerHostImports.OpfsFinalizeAsync(transferId, sanitizedFileName);

    public Task OpfsDeletePartAsync(string transferId, CancellationToken cancellationToken = default)
        => WorkerHostImports.OpfsDeletePartAsync(transferId);

    public Task<string> HttpFetchJsonAsync(string requestJson, CancellationToken cancellationToken = default)
        => WorkerHostImports.HttpFetchJsonAsync(requestJson);
}
