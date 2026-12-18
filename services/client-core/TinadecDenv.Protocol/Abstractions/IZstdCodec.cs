namespace TinadecDenv.Protocol.Abstractions;

/// <summary>
/// Platform-agnostic Zstd compression codec (default implementation uses ZstdSharp.Port).
/// </summary>
public interface IZstdCodec
{
    bool IsSupported { get; }

    byte[] Compress(ReadOnlySpan<byte> input);

    byte[] Decompress(ReadOnlySpan<byte> compressed, int maxOutputBytes);
}
