namespace TinadecDenv.Protocol.P2P;

/// <summary>
/// Compact bit-packed chunk completion bitmap for .part resume state.
/// </summary>
public sealed class P2pPartBitmap
{
    private readonly byte[] _bytes;

    public P2pPartBitmap(int chunkCount, byte[]? initialBytes = null)
    {
        if (chunkCount < 0)
        {
            throw new ArgumentOutOfRangeException(nameof(chunkCount));
        }

        ChunkCount = chunkCount;
        var expectedByteLen = (chunkCount + 7) >> 3;
        if (initialBytes is null)
        {
            _bytes = new byte[expectedByteLen];
        }
        else
        {
            if (initialBytes.Length != expectedByteLen)
            {
                throw new ArgumentException(
                    $"Expected bitmap length {expectedByteLen} for {chunkCount} chunks, got {initialBytes.Length}.",
                    nameof(initialBytes));
            }

            _bytes = initialBytes.ToArray();
        }
    }

    public int ChunkCount { get; }

    public int CompletedCount
    {
        get
        {
            var count = 0;
            for (var i = 0; i < ChunkCount; i++)
            {
                if (HasChunk(i))
                {
                    count++;
                }
            }

            return count;
        }
    }

    public bool IsComplete => CompletedCount == ChunkCount;

    public bool HasChunk(int index)
    {
        if (index < 0 || index >= ChunkCount)
        {
            throw new ArgumentOutOfRangeException(nameof(index));
        }

        return (_bytes[index >> 3] & (1 << (index & 7))) != 0;
    }

    public void MarkChunk(int index)
    {
        if (index < 0 || index >= ChunkCount)
        {
            throw new ArgumentOutOfRangeException(nameof(index));
        }

        _bytes[index >> 3] |= (byte)(1 << (index & 7));
    }

    public void ClearChunk(int index)
    {
        if (index < 0 || index >= ChunkCount)
        {
            throw new ArgumentOutOfRangeException(nameof(index));
        }

        _bytes[index >> 3] &= (byte)~(1 << (index & 7));
    }

    public IReadOnlyList<int> GetMissingChunks()
    {
        var missing = new List<int>();
        for (var i = 0; i < ChunkCount; i++)
        {
            if (!HasChunk(i))
            {
                missing.Add(i);
            }
        }

        return missing;
    }

    public byte[] ToBytes() => _bytes.ToArray();

    public static P2pPartBitmap FromBytes(int chunkCount, ReadOnlySpan<byte> bytes)
    {
        return new P2pPartBitmap(chunkCount, bytes.ToArray());
    }
}
