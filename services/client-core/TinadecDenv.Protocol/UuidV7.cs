using System.Buffers.Binary;
using System.Security.Cryptography;

namespace TinadecDenv.Protocol;

/// <summary>
/// RFC 9562 UUIDv7 generator with optional entity prefix (e.g. "msg_", "cnv_").
/// Uses RandomNumberGenerator so it is safe on both NativeAOT and Browser WASM.
/// </summary>
public static class UuidV7
{
    public static Guid NewGuid(TimeProvider? timeProvider = null)
    {
        var utcNow = (timeProvider ?? TimeProvider.System).GetUtcNow();
        var unixMs = utcNow.ToUnixTimeMilliseconds();
        if (unixMs < 0)
        {
            unixMs = 0;
        }

        Span<byte> bytes = stackalloc byte[16];
        RandomNumberGenerator.Fill(bytes);

        // 48-bit big-endian Unix timestamp in milliseconds in bytes 0..5.
        Span<byte> ts = stackalloc byte[8];
        BinaryPrimitives.WriteInt64BigEndian(ts, unixMs);
        ts[2..8].CopyTo(bytes[0..6]);

        // Set version = 7 (0111) in high nibble of byte 6.
        bytes[6] = (byte)((bytes[6] & 0x0F) | 0x70);

        // Set variant = RFC 4122 / 9562 (10xx) in top two bits of byte 8.
        bytes[8] = (byte)((bytes[8] & 0x3F) | 0x80);

        return new Guid(bytes, bigEndian: true);
    }

    public static string NewId(string? prefix = null, TimeProvider? timeProvider = null)
    {
        var guidText = NewGuid(timeProvider).ToString("D");
        return string.IsNullOrEmpty(prefix) ? guidText : string.Concat(prefix, guidText);
    }
}
