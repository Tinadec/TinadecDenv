using System.Runtime.InteropServices.JavaScript;
using System.Runtime.Versioning;
using TinadecDenv.WasmWorker.Core;

namespace TinadecDenv.WasmWorker.Interop;

[SupportedOSPlatform("browser")]
public static partial class WorkerExports
{
    private static readonly WasmWorkerEngine Engine = new(new JsWorkerHostBridge());

    [JSExport]
    public static Task<string> Init(string configJson)
        => Engine.InitAsync(configJson);

    [JSExport]
    public static Task<string> DispatchCommandJson(string commandJson)
        => Engine.DispatchCommandJsonAsync(commandJson);

    [JSExport]
    public static byte[] EncodeFrame(
        int channelId,
        int frameType,
        int flags,
        int requestOrStreamId,
        byte[] payload,
        bool allowCompression)
        => Engine.EncodeFrame(channelId, frameType, flags, requestOrStreamId, payload, allowCompression);

    [JSExport]
    public static string DecodeFrame(byte[] frameBytes)
        => Engine.DecodeFrame(frameBytes);

    [JSExport]
    public static Task<string> OnWebSocketOpened(string channelId, double nowMs)
        => Engine.OnWebSocketOpenedAsync(channelId, nowMs);

    [JSExport]
    public static Task<string> OnWebSocketBinaryMessage(string channelId, byte[] rawBytes, double nowMs)
        => Engine.OnWebSocketBinaryMessageAsync(channelId, rawBytes, nowMs);

    [JSExport]
    public static Task<string> OnWebSocketClosed(string channelId, int closeCode, string reason, double nowMs)
        => Engine.OnWebSocketClosedAsync(channelId, closeCode, reason, nowMs);

    [JSExport]
    public static Task<string> Tick(double nowMs)
        => Engine.TickAsync(nowMs);

    [JSExport]
    public static Task<string> VerifyAndWriteP2pChunk(
        string transferId,
        int chunkIndex,
        byte[] chunkBytes,
        string expectedSha256Hex)
        => Engine.VerifyAndWriteP2pChunkAsync(transferId, chunkIndex, chunkBytes, expectedSha256Hex);
}
