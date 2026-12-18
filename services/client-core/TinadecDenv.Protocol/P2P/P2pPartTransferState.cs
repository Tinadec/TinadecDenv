using System.Buffers;
using System.Buffers.Binary;
using System.Text;
using System.Text.Json;
using System.Text.Json.Serialization;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.P2P;

public sealed record P2pPartManifest
{
    [JsonPropertyName("transfer_id")]
    public required string TransferId { get; init; }

    [JsonPropertyName("file_name")]
    public required string FileName { get; init; }

    [JsonPropertyName("size_bytes")]
    public required long SizeBytes { get; init; }

    [JsonPropertyName("chunk_size_bytes")]
    public required int ChunkSizeBytes { get; init; }

    [JsonPropertyName("chunk_count")]
    public required int ChunkCount { get; init; }

    [JsonPropertyName("file_sha256_hex")]
    public required string FileSha256Hex { get; init; }

    [JsonPropertyName("chunk_sha256_hexes")]
    public required IReadOnlyList<string> ChunkSha256Hexes { get; init; }

    [JsonPropertyName("bitmap_b64")]
    public required string BitmapB64 { get; init; }
}

/// <summary>
/// Tracks P2P .part receive/resume state, validates per-chunk SHA-256 before writing
/// and setting bitmap bits, and serializes both binary .part.meta and AOT JSON manifests.
/// </summary>
public sealed class P2pPartTransferState
{
    private static ReadOnlySpan<byte> MetaMagic => "DP2P"u8;
    private const byte MetaVersion = 1;

    public P2pPartTransferState(
        string transferId,
        string fileName,
        long sizeBytes,
        int chunkSizeBytes,
        int chunkCount,
        string fileSha256Hex,
        IReadOnlyList<string>? chunkSha256Hexes = null,
        P2pPartBitmap? bitmap = null)
    {
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        FileName = P2pFileNameSanitizer.SanitizeReceiveFileName(fileName);
        if (sizeBytes < 0) throw new ArgumentOutOfRangeException(nameof(sizeBytes));
        if (chunkSizeBytes <= 0) throw new ArgumentOutOfRangeException(nameof(chunkSizeBytes));
        if (chunkCount != P2pChunker.ComputeChunkCount(sizeBytes, chunkSizeBytes))
        {
            throw new ArgumentException("ChunkCount does not match SizeBytes and ChunkSizeBytes.", nameof(chunkCount));
        }

        ArgumentNullException.ThrowIfNull(fileSha256Hex);
        if (chunkSha256Hexes is not null && chunkSha256Hexes.Count != 0 && chunkSha256Hexes.Count != chunkCount)
        {
            throw new ArgumentException("ChunkSha256Hexes length must match ChunkCount when provided.", nameof(chunkSha256Hexes));
        }

        TransferId = transferId;
        SizeBytes = sizeBytes;
        ChunkSizeBytes = chunkSizeBytes;
        ChunkCount = chunkCount;
        FileSha256Hex = NormalizeAndValidateSha256Hex(fileSha256Hex, nameof(fileSha256Hex));
        if (chunkSha256Hexes is not null && chunkSha256Hexes.Count > 0)
        {
            var normalizedHashes = new string[chunkSha256Hexes.Count];
            for (var i = 0; i < chunkSha256Hexes.Count; i++)
            {
                normalizedHashes[i] = NormalizeAndValidateSha256Hex(chunkSha256Hexes[i], $"{nameof(chunkSha256Hexes)}[{i}]");
            }

            ChunkSha256Hexes = Array.AsReadOnly(normalizedHashes);
        }
        else
        {
            ChunkSha256Hexes = Array.Empty<string>();
        }
        Bitmap = bitmap ?? new P2pPartBitmap(chunkCount);
        if (Bitmap.ChunkCount != chunkCount)
        {
            throw new ArgumentException("Bitmap ChunkCount mismatch.", nameof(bitmap));
        }
    }

    public string TransferId { get; }
    public string FileName { get; }
    public long SizeBytes { get; }
    public int ChunkSizeBytes { get; }
    public int ChunkCount { get; }
    public string FileSha256Hex { get; }
    public IReadOnlyList<string> ChunkSha256Hexes { get; }
    public P2pPartBitmap Bitmap { get; }
    public bool IsComplete => Bitmap.IsComplete;

    public static P2pPartTransferState FromOffer(P2pFileOfferDto offer, IReadOnlyList<string>? chunkSha256Hexes = null)
    {
        ArgumentNullException.ThrowIfNull(offer);
        return new P2pPartTransferState(
            offer.TransferId,
            offer.FileName,
            offer.SizeBytes,
            offer.ChunkSizeBytes,
            offer.ChunkCount,
            offer.Sha256Hex,
            chunkSha256Hexes);
    }

    public IReadOnlyList<int> GetMissingChunks() => Bitmap.GetMissingChunks();

    public bool VerifyAndWriteChunk(
        int chunkIndex,
        ReadOnlySpan<byte> data,
        ReadOnlySpan<byte> expectedChunkSha256,
        Action<int, ReadOnlySpan<byte>>? writeChunkAction = null)
    {
        if (chunkIndex < 0 || chunkIndex >= ChunkCount)
        {
            return false;
        }

        var expectedLen = P2pChunker.GetExpectedChunkLength(SizeBytes, ChunkCount, chunkIndex, ChunkSizeBytes);
        if (data.Length != expectedLen)
        {
            return false;
        }

        if (!P2pChunker.VerifyChunkSha256(data, expectedChunkSha256))
        {
            return false;
        }

        writeChunkAction?.Invoke(chunkIndex, data);
        Bitmap.MarkChunk(chunkIndex);
        return true;
    }

    public bool VerifyAndWriteChunk(
        int chunkIndex,
        ReadOnlySpan<byte> data,
        Action<int, ReadOnlySpan<byte>>? writeChunkAction = null)
    {
        if (chunkIndex < 0 || chunkIndex >= ChunkCount || chunkIndex >= ChunkSha256Hexes.Count)
        {
            return false;
        }

        var expectedLen = P2pChunker.GetExpectedChunkLength(SizeBytes, ChunkCount, chunkIndex, ChunkSizeBytes);
        if (data.Length != expectedLen)
        {
            return false;
        }

        if (!P2pChunker.VerifyChunkSha256Hex(data, ChunkSha256Hexes[chunkIndex]))
        {
            return false;
        }

        writeChunkAction?.Invoke(chunkIndex, data);
        Bitmap.MarkChunk(chunkIndex);
        return true;
    }

    public byte[] SerializeBinaryMeta()
    {
        var writer = new ArrayBufferWriter<byte>(256);
        WriteBytes(writer, MetaMagic);
        WriteByte(writer, MetaVersion);
        WriteInt32BE(writer, ChunkSizeBytes);
        WriteInt32BE(writer, ChunkCount);
        WriteInt64BE(writer, SizeBytes);
        WriteStringUtf8(writer, TransferId);
        WriteStringUtf8(writer, FileName);
        WriteStringUtf8(writer, FileSha256Hex);

        WriteInt32BE(writer, ChunkSha256Hexes.Count);
        foreach (var hex in ChunkSha256Hexes)
        {
            WriteStringUtf8(writer, hex);
        }

        var bitmapBytes = Bitmap.ToBytes();
        WriteInt32BE(writer, bitmapBytes.Length);
        WriteBytes(writer, bitmapBytes);

        return writer.WrittenSpan.ToArray();
    }

    public static P2pPartTransferState DeserializeBinaryMeta(ReadOnlySpan<byte> data)
    {
        var offset = 0;
        if (data.Length < 4 + 1 + 4 + 4 + 8)
        {
            throw new FormatException("Truncated .part.meta header.");
        }

        if (!data.Slice(0, 4).SequenceEqual(MetaMagic))
        {
            throw new FormatException("Invalid .part.meta magic header.");
        }

        offset += 4;
        var version = data[offset++];
        if (version != MetaVersion)
        {
            throw new FormatException($"Unsupported .part.meta version {version}.");
        }

        var chunkSizeBytes = ReadInt32BE(data, ref offset);
        var chunkCount = ReadInt32BE(data, ref offset);
        var sizeBytes = ReadInt64BE(data, ref offset);
        var transferId = ReadStringUtf8(data, ref offset);
        var fileName = ReadStringUtf8(data, ref offset);
        var fileSha256Hex = ReadStringUtf8(data, ref offset);

        var hashCount = ReadInt32BE(data, ref offset);
        if (hashCount < 0 || hashCount > chunkCount)
        {
            throw new FormatException($"Invalid chunk hash count {hashCount}.");
        }

        var chunkHashes = new List<string>(hashCount);
        for (var i = 0; i < hashCount; i++)
        {
            chunkHashes.Add(ReadStringUtf8(data, ref offset));
        }

        var bitmapLen = ReadInt32BE(data, ref offset);
        if (bitmapLen < 0 || bitmapLen > data.Length - offset)
        {
            throw new FormatException("Truncated .part.meta bitmap payload.");
        }

        var bitmap = P2pPartBitmap.FromBytes(chunkCount, data.Slice(offset, bitmapLen));
        return new P2pPartTransferState(
            transferId,
            fileName,
            sizeBytes,
            chunkSizeBytes,
            chunkCount,
            fileSha256Hex,
            chunkHashes,
            bitmap);
    }

    public string SerializeJsonMeta()
    {
        var manifest = new P2pPartManifest
        {
            TransferId = TransferId,
            FileName = FileName,
            SizeBytes = SizeBytes,
            ChunkSizeBytes = ChunkSizeBytes,
            ChunkCount = ChunkCount,
            FileSha256Hex = FileSha256Hex,
            ChunkSha256Hexes = ChunkSha256Hexes,
            BitmapB64 = Convert.ToBase64String(Bitmap.ToBytes()),
        };

        return JsonSerializer.Serialize(manifest, ProtocolJsonContext.Default.P2pPartManifest);
    }

    public static P2pPartTransferState DeserializeJsonMeta(string json)
    {
        ArgumentException.ThrowIfNullOrEmpty(json);
        var manifest = JsonSerializer.Deserialize(json, ProtocolJsonContext.Default.P2pPartManifest)
            ?? throw new FormatException("Failed to deserialize P2pPartManifest JSON.");
        var bitmapBytes = Convert.FromBase64String(manifest.BitmapB64);
        var bitmap = new P2pPartBitmap(manifest.ChunkCount, bitmapBytes);
        return new P2pPartTransferState(
            manifest.TransferId,
            manifest.FileName,
            manifest.SizeBytes,
            manifest.ChunkSizeBytes,
            manifest.ChunkCount,
            manifest.FileSha256Hex,
            manifest.ChunkSha256Hexes,
            bitmap);
    }

    private static void WriteByte(IBufferWriter<byte> writer, byte value)
    {
        var span = writer.GetSpan(1);
        span[0] = value;
        writer.Advance(1);
    }

    private static void WriteBytes(IBufferWriter<byte> writer, ReadOnlySpan<byte> bytes)
    {
        var span = writer.GetSpan(bytes.Length);
        bytes.CopyTo(span);
        writer.Advance(bytes.Length);
    }

    private static void WriteInt32BE(IBufferWriter<byte> writer, int value)
    {
        var span = writer.GetSpan(4);
        BinaryPrimitives.WriteInt32BigEndian(span, value);
        writer.Advance(4);
    }

    private static void WriteInt64BE(IBufferWriter<byte> writer, long value)
    {
        var span = writer.GetSpan(8);
        BinaryPrimitives.WriteInt64BigEndian(span, value);
        writer.Advance(8);
    }

    private static void WriteStringUtf8(IBufferWriter<byte> writer, string value)
    {
        var bytes = Encoding.UTF8.GetBytes(value);
        WriteInt32BE(writer, bytes.Length);
        WriteBytes(writer, bytes);
    }

    private static int ReadInt32BE(ReadOnlySpan<byte> data, ref int offset)
    {
        if (data.Length - offset < 4) throw new FormatException("Unexpected end of .part.meta.");
        var val = BinaryPrimitives.ReadInt32BigEndian(data.Slice(offset, 4));
        offset += 4;
        return val;
    }

    private static long ReadInt64BE(ReadOnlySpan<byte> data, ref int offset)
    {
        if (data.Length - offset < 8) throw new FormatException("Unexpected end of .part.meta.");
        var val = BinaryPrimitives.ReadInt64BigEndian(data.Slice(offset, 8));
        offset += 8;
        return val;
    }

    private static string ReadStringUtf8(ReadOnlySpan<byte> data, ref int offset)
    {
        var len = ReadInt32BE(data, ref offset);
        if (len < 0 || len > data.Length - offset) throw new FormatException("Invalid string length in .part.meta.");
        var str = Encoding.UTF8.GetString(data.Slice(offset, len));
        offset += len;
        return str;
    }

    private static string NormalizeAndValidateSha256Hex(string hex, string fieldName)
    {
        if (string.IsNullOrEmpty(hex) || hex.Length != 64)
        {
            throw new FormatException($"Invalid SHA-256 hex length for {fieldName}.");
        }

        for (var i = 0; i < hex.Length; i++)
        {
            if (!char.IsAsciiHexDigit(hex[i]))
            {
                throw new FormatException($"Invalid SHA-256 hex character in {fieldName}.");
            }
        }

        return hex.ToLowerInvariant();
    }
}
