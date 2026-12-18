using TinadecDenv.Protocol.Abstractions;
using ZstdSharp;

namespace TinadecDenv.Protocol.Framing;

/// <summary>
/// Pure managed Zstd codec powered by ZstdSharp.Port (MIT), compatible with
/// both NativeAOT and net11.0-browser WASM without PlatformNotSupportedException.
/// </summary>
public sealed class ZstdSharpCodec : IZstdCodec
{
    public static ZstdSharpCodec Shared { get; } = new();

    private readonly int _compressionLevel;

    public ZstdSharpCodec(int compressionLevel = 3)
    {
        _compressionLevel = compressionLevel;
    }

    public bool IsSupported => true;

    public byte[] Compress(ReadOnlySpan<byte> input)
    {
        try
        {
            using var compressor = new Compressor(_compressionLevel);
            return compressor.Wrap(input).ToArray();
        }
        catch (Exception ex) when (ex is not WireProtocolException)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.CompressionFailed,
                $"Zstd compression failed: {ex.Message}",
                ex);
        }
    }

    public byte[] Decompress(ReadOnlySpan<byte> compressed, int maxOutputBytes)
    {
        if (maxOutputBytes < 0)
        {
            throw new ArgumentOutOfRangeException(nameof(maxOutputBytes));
        }

        try
        {
            using var inputStream = new MemoryStream(compressed.ToArray(), writable: false);
            using var decompressorStream = new DecompressionStream(inputStream);
            using var outputStream = new MemoryStream();

            var buffer = new byte[Math.Min(16 * 1024, Math.Max(1024, maxOutputBytes + 1))];
            var totalRead = 0;

            while (true)
            {
                var remainingBudget = maxOutputBytes - totalRead;
                // Read up to remainingBudget + 1 bytes so we detect overflow immediately without unbounded allocation.
                var toRead = Math.Min(buffer.Length, remainingBudget + 1);
                var bytesRead = decompressorStream.Read(buffer, 0, toRead);
                if (bytesRead == 0)
                {
                    break;
                }

                totalRead += bytesRead;
                if (totalRead > maxOutputBytes)
                {
                    throw new WireProtocolException(
                        WireProtocolErrorKind.DecompressedPayloadTooLarge,
                        $"Decompressed Zstd payload exceeds maximum allowed size of {maxOutputBytes} bytes.");
                }

                outputStream.Write(buffer, 0, bytesRead);
            }

            return outputStream.ToArray();
        }
        catch (WireProtocolException)
        {
            throw;
        }
        catch (Exception ex)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.DecompressionFailed,
                $"Zstd decompression failed: {ex.Message}",
                ex);
        }
    }
}
