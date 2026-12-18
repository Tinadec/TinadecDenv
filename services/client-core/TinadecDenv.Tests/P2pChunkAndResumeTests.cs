using System.Buffers.Binary;
using System.Security.Cryptography;
using System.Text;
using TinadecDenv.Protocol.P2P;

namespace TinadecDenv.Tests;

public sealed class P2pChunkAndResumeTests
{
    [Fact]
    public async Task ChunkingAndResumeBitmap_VerifiesSha256AndCompletesAcrossInterruptions()
    {
        // 2 full chunks (256 KiB each) + 1 partial chunk (12,345 bytes)
        const int totalSize = (P2pChunker.ChunkSizeBytes * 2) + 12_345;
        var sourceData = RandomNumberGenerator.GetBytes(totalSize);
        await using var sourceStream = new MemoryStream(sourceData, writable: false);

        var manifest = await P2pChunker.BuildManifestAsync(
            sourceStream,
            transferId: "xfr_01",
            fileName: "build-artifact.tar.gz",
            mimeType: "application/gzip");

        Assert.Equal(P2pChunker.ChunkSizeBytes, manifest.Offer.ChunkSizeBytes);
        Assert.Equal(3, manifest.Offer.ChunkCount);
        Assert.Equal(totalSize, manifest.Offer.SizeBytes);
        Assert.Equal(3, manifest.ChunkSha256Hexes.Count);

        var state = P2pPartTransferState.FromOffer(manifest.Offer, manifest.ChunkSha256Hexes);
        Assert.Equal([0, 1, 2], state.GetMissingChunks());

        var assembled = new byte[totalSize];

        void WriteToTarget(int idx, ReadOnlySpan<byte> chunk)
        {
            chunk.CopyTo(assembled.AsSpan(idx * P2pChunker.ChunkSizeBytes));
        }

        // Write chunk 0 & chunk 2 out of order; tamper chunk 1 and verify rejection
        var chunk0 = sourceData.AsSpan(0, P2pChunker.ChunkSizeBytes);
        var chunk2 = sourceData.AsSpan(P2pChunker.ChunkSizeBytes * 2, 12_345);
        var tamperedChunk1 = sourceData.AsSpan(P2pChunker.ChunkSizeBytes, P2pChunker.ChunkSizeBytes).ToArray();
        tamperedChunk1[100] ^= 0xFF;

        Assert.True(state.VerifyAndWriteChunk(0, chunk0, WriteToTarget));
        Assert.False(state.VerifyAndWriteChunk(1, tamperedChunk1, WriteToTarget));
        Assert.True(state.VerifyAndWriteChunk(2, chunk2, WriteToTarget));
        Assert.Equal([1], state.GetMissingChunks());
        Assert.False(state.IsComplete);

        // Persist binary .part.meta & JSON meta, reload, and resume missing chunk 1
        var binMeta = state.SerializeBinaryMeta();
        var reloadedBin = P2pPartTransferState.DeserializeBinaryMeta(binMeta);
        Assert.Equal([1], reloadedBin.GetMissingChunks());

        var jsonMeta = state.SerializeJsonMeta();
        var reloadedJson = P2pPartTransferState.DeserializeJsonMeta(jsonMeta);
        Assert.Equal([1], reloadedJson.GetMissingChunks());

        var chunk1 = sourceData.AsSpan(P2pChunker.ChunkSizeBytes, P2pChunker.ChunkSizeBytes);
        Assert.True(reloadedBin.VerifyAndWriteChunk(1, chunk1, WriteToTarget));
        Assert.True(reloadedBin.IsComplete);
        Assert.Empty(reloadedBin.GetMissingChunks());

        await using var assembledStream = new MemoryStream(assembled, writable: false);
        var actualFileHash = await P2pChunker.ComputeFileSha256HexAsync(assembledStream);
        Assert.Equal(manifest.Offer.Sha256Hex, actualFileHash);
    }

    [Fact]
    public void ComputeChunkCount_HandlesZeroExactAndOverflowSafeBoundaries()
    {
        Assert.Equal(0, P2pChunker.ComputeChunkCount(0));
        Assert.Equal(1, P2pChunker.ComputeChunkCount(1));
        Assert.Equal(1, P2pChunker.ComputeChunkCount(P2pChunker.ChunkSizeBytes));
        Assert.Equal(2, P2pChunker.ComputeChunkCount(P2pChunker.ChunkSizeBytes + 1));

        Assert.Equal(int.MaxValue, P2pChunker.ComputeChunkCount((long)int.MaxValue * 262_144, 262_144));
        Assert.Throws<OverflowException>(() => P2pChunker.ComputeChunkCount(long.MaxValue, int.MaxValue));
        Assert.Throws<OverflowException>(() => P2pChunker.ComputeChunkCount(long.MaxValue, P2pChunker.ChunkSizeBytes));
    }

    [Fact]
    public async Task PartMeta_RejectsCorruptHexAndOverflowBitmapLength_AndVerifyAndWriteChunkIsSafe()
    {
        var sourceData = RandomNumberGenerator.GetBytes(1024);
        await using var sourceStream = new MemoryStream(sourceData, writable: false);
        var manifest = await P2pChunker.BuildManifestAsync(
            sourceStream,
            transferId: "xfr_hex",
            fileName: "sample.bin",
            mimeType: "application/octet-stream");

        var validHex = manifest.Offer.Sha256Hex;
        var invalidHex = "NOT_HEX_CORRUPTED";
        var invalid64Hex = new string('z', 64);

        // Constructor rejects invalid FileSha256Hex and ChunkSha256Hexes
        Assert.Throws<FormatException>(() => new P2pPartTransferState(
            "xfr_hex", "sample.bin", 1024, P2pChunker.ChunkSizeBytes, 1, invalidHex, [validHex]));
        Assert.Throws<FormatException>(() => new P2pPartTransferState(
            "xfr_hex", "sample.bin", 1024, P2pChunker.ChunkSizeBytes, 1, validHex, [invalidHex]));
        Assert.Throws<FormatException>(() => new P2pPartTransferState(
            "xfr_hex", "sample.bin", 1024, P2pChunker.ChunkSizeBytes, 1, validHex, [invalid64Hex]));

        // DeserializeJsonMeta rejects corrupted hex
        var state = P2pPartTransferState.FromOffer(manifest.Offer, manifest.ChunkSha256Hexes);
        var validJson = state.SerializeJsonMeta();
        var corruptChunkJson = validJson.Replace(manifest.ChunkSha256Hexes[0], invalidHex, StringComparison.Ordinal);
        Assert.Throws<FormatException>(() => P2pPartTransferState.DeserializeJsonMeta(corruptChunkJson));

        var corruptFileJson = validJson.Replace(manifest.Offer.Sha256Hex, invalid64Hex, StringComparison.Ordinal);
        Assert.Throws<FormatException>(() => P2pPartTransferState.DeserializeJsonMeta(corruptFileJson));

        // DeserializeBinaryMeta rejects corrupted chunk hex (same length 64 so string length header matches)
        var binMeta = state.SerializeBinaryMeta();
        var binCorruptHex = (byte[])binMeta.Clone();
        var hexBytes = Encoding.ASCII.GetBytes(manifest.ChunkSha256Hexes[0]);
        var idx = binCorruptHex.AsSpan().LastIndexOf(hexBytes);
        Assert.True(idx > 0);
        binCorruptHex[idx] = (byte)'G';
        Assert.Throws<FormatException>(() => P2pPartTransferState.DeserializeBinaryMeta(binCorruptHex));

        // DeserializeBinaryMeta rejects corrupt bitmapLen = int.MaxValue with FormatException (no int overflow)
        var binCorruptBitmapLen = (byte[])binMeta.Clone();
        var bitmapLenOffset = binMeta.Length - 1 - 4; // 1 byte bitmap + 4 byte bitmapLen
        BinaryPrimitives.WriteInt32BigEndian(binCorruptBitmapLen.AsSpan(bitmapLenOffset, 4), int.MaxValue);
        Assert.Throws<FormatException>(() => P2pPartTransferState.DeserializeBinaryMeta(binCorruptBitmapLen));

        // VerifyAndWriteChunk and P2pChunker.VerifyChunkSha256Hex handle invalid/missing hashes safely without throwing
        Assert.False(P2pChunker.VerifyChunkSha256Hex(sourceData, invalidHex));
        Assert.False(P2pChunker.VerifyChunkSha256Hex(sourceData, invalid64Hex));
        Assert.False(state.VerifyAndWriteChunk(0, sourceData, new byte[] { 1, 2, 3 }));

        var noChunkHashesState = P2pPartTransferState.FromOffer(manifest.Offer, chunkSha256Hexes: null);
        Assert.False(noChunkHashesState.VerifyAndWriteChunk(0, sourceData));
    }

    [Theory]
    [InlineData("report.pdf")]
    [InlineData("archive.v1.2.tar.gz")]
    [InlineData("测试文档.docx")]
    public void SanitizeReceiveFileName_AcceptsSafeLeafNames(string fileName)
    {
        Assert.Equal(fileName, P2pFileNameSanitizer.SanitizeReceiveFileName(fileName));
    }

    [Theory]
    [InlineData("")]
    [InlineData("   ")]
    [InlineData("..")]
    [InlineData("../secret.txt")]
    [InlineData("..\\secret.txt")]
    [InlineData("foo/bar.txt")]
    [InlineData("foo\\bar.txt")]
    [InlineData("C:\\Windows\\System32\\cmd.exe")]
    [InlineData("\\\\server\\share\\file.bin")]
    [InlineData("bad\0name.txt")]
    [InlineData("bad\nname.txt")]
    [InlineData("CON")]
    [InlineData("nul.txt")]
    [InlineData("trailing.")]
    [InlineData("trailing ")]
    public void SanitizeReceiveFileName_RejectsTraversalAndUnsafeNames(string unsafeName)
    {
        Assert.Throws<ArgumentException>(() => P2pFileNameSanitizer.SanitizeReceiveFileName(unsafeName));
    }
}
