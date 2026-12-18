using System.Runtime.InteropServices.JavaScript;
using System.Runtime.Versioning;

namespace TinadecDenv.WasmWorker.Interop;

[SupportedOSPlatform("browser")]
internal static partial class WorkerHostImports
{
    [JSImport("EmitWorkerEvent", "denv_host")]
    internal static partial void EmitWorkerEvent(string eventJson);

    [JSImport("WsConnectAsync", "denv_host")]
    internal static partial Task WsConnectAsync(string channelId, string wsUrl);

    [JSImport("WsSendBinaryAsync", "denv_host")]
    internal static partial Task WsSendBinaryAsync(string channelId, byte[] frameBytes);

    [JSImport("WsCloseAsync", "denv_host")]
    internal static partial Task WsCloseAsync(string channelId, int closeCode, string reason);

    [JSImport("IdbCallAsync", "denv_host")]
    internal static partial Task<string> IdbCallAsync(string op, string argsJson);

    [JSImport("OpfsWriteChunkAsync", "denv_host")]
    internal static partial Task OpfsWriteChunkAsync(string transferId, int chunkIndex, int chunkSizeBytes, byte[] data);

    [JSImport("OpfsReadChunkAsync", "denv_host")]
    internal static partial Task<string> OpfsReadChunkAsync(string transferId, int chunkIndex, int chunkSizeBytes, int expectedLength);

    [JSImport("OpfsFinalizeAsync", "denv_host")]
    internal static partial Task<string> OpfsFinalizeAsync(string transferId, string sanitizedFileName);

    [JSImport("OpfsDeletePartAsync", "denv_host")]
    internal static partial Task OpfsDeletePartAsync(string transferId);

    [JSImport("HttpFetchJsonAsync", "denv_host")]
    internal static partial Task<string> HttpFetchJsonAsync(string requestJson);
}
