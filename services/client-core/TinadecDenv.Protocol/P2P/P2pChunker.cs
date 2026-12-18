using System.Security.Cryptography;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.P2P;

public sealed record P2pChunkManifest(
    P2pFileOfferDto Offer,
    IReadOnlyList<string> ChunkSha256Hexes);

/// <summary>
/// 256 KiB (262,144 bytes) SHA-256 file chunker and verifier for P2P transfers.
/// Uses System.Security.Cryptography.SHA256 (supported on NativeAOT and Browser WASM).
/// </summary>
public static class P2pChunker
{
    public const int ChunkSizeBytes = LocalApiDefaults.P2pChunkSizeBytes;

    public static int ComputeChunkCount(long sizeBytes, int chunkSizeBytes = ChunkSizeBytes)
    {
        if (sizeBytes < 0)
        {
            throw new ArgumentOutOfRangeException(nameof(sizeBytes), "File size cannot be negative.");
        }

        if (chunkSizeBytes <= 0)
        {
            throw new ArgumentOutOfRangeException(nameof(chunkSizeBytes), "Chunk size must be positive.");
        }

        if (sizeBytes == 0)
        {
            return 0;
        }

        return checked((int)(((sizeBytes - 1) / chunkSizeBytes) + 1));
    }

    public static int GetExpectedChunkLength(long totalSizeBytes, int chunkCount, int chunkIndex, int chunkSizeBytes = ChunkSizeBytes)
    {
        if (totalSizeBytes < 0) throw new ArgumentOutOfRangeException(nameof(totalSizeBytes));
        if (chunkSizeBytes <= 0) throw new ArgumentOutOfRangeException(nameof(chunkSizeBytes));
        if (chunkIndex < 0 || chunkIndex >= chunkCount)
        {
            throw new ArgumentOutOfRangeException(nameof(chunkIndex), $"Chunk index {chunkIndex} out of range [0, {chunkCount}).");
        }

        if (chunkIndex < chunkCount - 1)
        {
            return chunkSizeBytes;
        }

        var precedingBytes = (long)(chunkCount - 1) * chunkSizeBytes;
        var remainder = totalSizeBytes - precedingBytes;
        if (remainder <= 0 || remainder > chunkSizeBytes)
        {
            throw new ArgumentException("Total size does not match chunk count and chunk size.", nameof(totalSizeBytes));
        }

        return (int)remainder;
    }

    public static byte[] ComputeChunkSha256(ReadOnlySpan<byte> chunk)
    {
        return SHA256.HashData(chunk);
    }

    public static string ComputeChunkSha256Hex(ReadOnlySpan<byte> chunk)
    {
        Span<byte> hash = stackalloc byte[32];
        SHA256.HashData(chunk, hash);
        return Convert.ToHexStringLower(hash);
    }

    public static bool VerifyChunkSha256(ReadOnlySpan<byte> chunk, ReadOnlySpan<byte> expectedSha256)
    {
        if (expectedSha256.Length != 32)
        {
            return false;
        }

        Span<byte> actual = stackalloc byte[32];
        SHA256.HashData(chunk, actual);
        return CryptographicOperations.FixedTimeEquals(actual, expectedSha256);
    }

    public static bool VerifyChunkSha256Hex(ReadOnlySpan<byte> chunk, string expectedSha256Hex)
    {
        if (string.IsNullOrEmpty(expectedSha256Hex) || expectedSha256Hex.Length != 64)
        {
            return false;
        }

        try
        {
            var expectedBytes = Convert.FromHexString(expectedSha256Hex);
            return VerifyChunkSha256(chunk, expectedBytes);
        }
        catch (FormatException)
        {
            return false;
        }
    }

    public static async Task<string> ComputeFileSha256HexAsync(Stream stream, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(stream);
        var hash = await SHA256.HashDataAsync(stream, cancellationToken).ConfigureAwait(false);
        return Convert.ToHexStringLower(hash);
    }

    public static async Task<P2pChunkManifest> BuildManifestAsync(
        Stream stream,
        string transferId,
        string fileName,
        string mimeType,
        int chunkSizeBytes = ChunkSizeBytes,
        CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(stream);
        ArgumentException.ThrowIfNullOrEmpty(transferId);
        var sanitizedName = P2pFileNameSanitizer.SanitizeReceiveFileName(fileName);
        ArgumentException.ThrowIfNullOrEmpty(mimeType);
        if (chunkSizeBytes <= 0) throw new ArgumentOutOfRangeException(nameof(chunkSizeBytes));

        using var fileHasher = IncrementalHash.CreateHash(HashAlgorithmName.SHA256);
        var buffer = new byte[chunkSizeBytes];
        var chunkHashes = new List<string>();
        long totalSize = 0;

        while (true)
        {
            var filled = 0;
            while (filled < chunkSizeBytes)
            {
                var read = await stream.ReadAsync(buffer.AsMemory(filled, chunkSizeBytes - filled), cancellationToken).ConfigureAwait(false);
                if (read == 0)
                {
                    break;
                }

                filled += read;
            }

            if (filled == 0)
            {
                break;
            }

            totalSize += filled;
            var chunkSpan = buffer.AsSpan(0, filled);
            fileHasher.AppendData(chunkSpan);
            chunkHashes.Add(ComputeChunkSha256Hex(chunkSpan));
        }

        var fileHashHex = Convert.ToHexStringLower(fileHasher.GetHashAndReset());
        var offer = new P2pFileOfferDto
        {
            TransferId = transferId,
            FileName = sanitizedName,
            MimeType = mimeType,
            SizeBytes = totalSize,
            Sha256Hex = fileHashHex,
            ChunkSizeBytes = chunkSizeBytes,
            ChunkCount = chunkHashes.Count,
        };

        return new P2pChunkManifest(offer, chunkHashes);
    }
}
