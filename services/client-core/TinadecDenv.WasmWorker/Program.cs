using System.Runtime.Versioning;

namespace TinadecDenv.WasmWorker;

[SupportedOSPlatform("browser")]
public static class Program
{
    public static void Main(string[] args)
    {
        // Keep the .NET WebAssembly runtime alive for [JSExport] invocations from denv-wasm-worker.mjs.
    }
}
