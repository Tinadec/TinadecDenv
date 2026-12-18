using System.Buffers;
using System.Buffers.Binary;
using System.Security.Cryptography;
using System.Text;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Framing;

namespace TinadecDenv.Tests;

public sealed class WireFrameCodecTests
{
    [Theory]
    [InlineData(WireChannel.Ctrl, WireFrameKind.JsonEvent, WireFlag.ExpectAck)]
    [InlineData(WireChannel.Im, WireFrameKind.Ack, WireFlag.None)]
    [InlineData(WireChannel.Exec, WireFrameKind.JsonEvent, WireFlag.Error)]
    [InlineData(WireChannel.Stream, WireFrameKind.BinaryChunk, WireFlag.None)]
    [InlineData(WireChannel.Signal, WireFrameKind.Ping, WireFlag.None)]
    [InlineData(WireChannel.Ctrl, WireFrameKind.Pong, WireFlag.None)]
    public void EncodeAndDecode_AllChannelsFrameKindsAndFlags_PreservesExactHeader(
        byte channelId,
        byte frameType,
        ushort flags)
    {
        var codec = WireFrameCodec.Default;
        var payload = "hello-tinadec"u8.ToArray();
        const uint reqId = 0x12345678u;

        var bytes = codec.Encode(channelId, frameType, flags, reqId, payload, allowCompression: false);

        Assert.Equal(16 + payload.Length, bytes.Length);
        Assert.Equal((byte)WireProtocol.Magic, bytes[0]);
        Assert.Equal((byte)WireProtocol.Version, bytes[1]);
        Assert.Equal(channelId, bytes[2]);
        Assert.Equal(frameType, bytes[3]);
        Assert.Equal(flags, BinaryPrimitives.ReadUInt16BigEndian(bytes.AsSpan(4, 2)));
        Assert.Equal((ushort)0, BinaryPrimitives.ReadUInt16BigEndian(bytes.AsSpan(6, 2)));
        Assert.Equal(reqId, BinaryPrimitives.ReadUInt32BigEndian(bytes.AsSpan(8, 4)));
        Assert.Equal((uint)payload.Length, BinaryPrimitives.ReadUInt32BigEndian(bytes.AsSpan(12, 4)));

        var decoded = codec.DecodeSingleFrame(bytes);
        Assert.Equal(channelId, decoded.ChannelId);
        Assert.Equal(frameType, decoded.FrameType);
        Assert.Equal(flags, decoded.Flags);
        Assert.Equal(reqId, decoded.RequestOrStreamId);
        Assert.Equal(payload, decoded.Payload.ToArray());
    }

    [Fact]
    public void Encode_AtOrBelow2048Bytes_DoesNotCompress()
    {
        var codec = WireFrameCodec.Default;
        var payload = Enumerable.Repeat((byte)'A', WireFrameCodec.ZstdThresholdBytes).ToArray();

        var frameBytes = codec.Encode(WireChannel.Im, WireFrameKind.JsonEvent, WireFlag.ExpectAck, 7, payload);
        var flags = BinaryPrimitives.ReadUInt16BigEndian(frameBytes.AsSpan(4, 2));
        Assert.Equal(WireFlag.ExpectAck, flags);
        Assert.False((flags & WireFlag.CompressedZstd) != 0);

        var decoded = codec.DecodeSingleFrame(frameBytes);
        Assert.Equal(payload, decoded.Payload.ToArray());
    }

    [Fact]
    public void Encode_Above2048BytesCompressible_SetsZstdFlagAndRoundTrips()
    {
        var codec = WireFrameCodec.Default;
        var payload = Encoding.UTF8.GetBytes(string.Concat(Enumerable.Repeat("{\"msg\":\"tinadec_denv_payload\"}", 200)));
        Assert.True(payload.Length > WireFrameCodec.ZstdThresholdBytes);

        var frameBytes = codec.Encode(WireChannel.Im, WireFrameKind.JsonEvent, WireFlag.ExpectAck, 42, payload);
        var flags = BinaryPrimitives.ReadUInt16BigEndian(frameBytes.AsSpan(4, 2));
        var wireLen = BinaryPrimitives.ReadUInt32BigEndian(frameBytes.AsSpan(12, 4));

        Assert.True((flags & WireFlag.CompressedZstd) != 0);
        Assert.True((flags & WireFlag.ExpectAck) != 0);
        Assert.True(wireLen < payload.Length);

        var decoded = codec.DecodeSingleFrame(frameBytes);
        Assert.Equal(payload, decoded.Payload.ToArray());
    }

    [Fact]
    public void Encode_Above2048BytesIncompressible_OmitsZstdFlag()
    {
        var codec = WireFrameCodec.Default;
        var randomPayload = RandomNumberGenerator.GetBytes(3000);

        var frameBytes = codec.Encode(WireChannel.Stream, WireFrameKind.BinaryChunk, WireFlag.None, 99, randomPayload);
        var flags = BinaryPrimitives.ReadUInt16BigEndian(frameBytes.AsSpan(4, 2));

        Assert.Equal(WireFlag.None, flags);
        Assert.Equal((uint)randomPayload.Length, BinaryPrimitives.ReadUInt32BigEndian(frameBytes.AsSpan(12, 4)));

        var decoded = codec.DecodeSingleFrame(frameBytes);
        Assert.Equal(randomPayload, decoded.Payload.ToArray());
    }

    [Fact]
    public void EncodeAndDecode_RejectsPayloadExceeding4MiB()
    {
        var codec = WireFrameCodec.Default;
        var oversized = new byte[WireFrameCodec.MaxPayloadBytes + 1];

        var encEx = Assert.Throws<WireProtocolException>(() =>
            codec.Encode(WireChannel.Im, WireFrameKind.BinaryChunk, WireFlag.None, 1, oversized, allowCompression: false));
        Assert.Equal(WireProtocolErrorKind.PayloadTooLarge, encEx.Kind);

        var fakeHeader = new byte[16];
        fakeHeader[0] = (byte)WireProtocol.Magic;
        fakeHeader[1] = (byte)WireProtocol.Version;
        fakeHeader[2] = WireChannel.Im;
        fakeHeader[3] = WireFrameKind.BinaryChunk;
        BinaryPrimitives.WriteUInt32BigEndian(fakeHeader.AsSpan(12, 4), (uint)(WireFrameCodec.MaxPayloadBytes + 1));

        var seq = new ReadOnlySequence<byte>(fakeHeader);
        var decEx = Assert.Throws<WireProtocolException>(() => codec.TryReadFrame(ref seq, out _));
        Assert.Equal(WireProtocolErrorKind.PayloadTooLarge, decEx.Kind);
    }

    [Fact]
    public void Decode_RejectsInvalidMagicVersionChannelFrameTypeTruncatedAndCorruptZstd()
    {
        var codec = WireFrameCodec.Default;
        var valid = codec.Encode(WireChannel.Ctrl, WireFrameKind.Ping, WireFlag.None, 0, ReadOnlySpan<byte>.Empty);

        // Invalid magic
        var badMagic = valid.ToArray();
        badMagic[0] = 0x58;
        Assert.Equal(WireProtocolErrorKind.InvalidMagic, Assert.Throws<WireProtocolException>(() => codec.DecodeSingleFrame(badMagic)).Kind);

        // Unsupported version
        var badVer = valid.ToArray();
        badVer[1] = 0x02;
        Assert.Equal(WireProtocolErrorKind.UnsupportedVersion, Assert.Throws<WireProtocolException>(() => codec.DecodeSingleFrame(badVer)).Kind);

        // Invalid channel
        var badChan = valid.ToArray();
        badChan[2] = 0x09;
        Assert.Equal(WireProtocolErrorKind.InvalidChannelId, Assert.Throws<WireProtocolException>(() => codec.DecodeSingleFrame(badChan)).Kind);

        // Invalid frame type
        var badType = valid.ToArray();
        badType[3] = 0x0F;
        Assert.Equal(WireProtocolErrorKind.InvalidFrameType, Assert.Throws<WireProtocolException>(() => codec.DecodeSingleFrame(badType)).Kind);

        // Truncated header / payload
        Assert.Equal(WireProtocolErrorKind.TruncatedFrame, Assert.Throws<WireProtocolException>(() => codec.DecodeSingleFrame(valid[..10])).Kind);

        // Corrupt Zstd payload
        var corruptZstd = new byte[16 + 12];
        corruptZstd[0] = (byte)WireProtocol.Magic;
        corruptZstd[1] = (byte)WireProtocol.Version;
        corruptZstd[2] = WireChannel.Im;
        corruptZstd[3] = WireFrameKind.JsonEvent;
        BinaryPrimitives.WriteUInt16BigEndian(corruptZstd.AsSpan(4, 2), WireFlag.CompressedZstd);
        BinaryPrimitives.WriteUInt32BigEndian(corruptZstd.AsSpan(12, 4), 12);
        Assert.Equal(WireProtocolErrorKind.DecompressionFailed, Assert.Throws<WireProtocolException>(() => codec.DecodeSingleFrame(corruptZstd)).Kind);
    }

    [Fact]
    public void Decode_RejectsDecompressionBomb()
    {
        // Compress 8 KiB with default ZstdSharp, then decode with a codec capped at 1024 bytes decompressed.
        var bigPayload = new byte[8192];
        var compressed = ZstdSharpCodec.Shared.Compress(bigPayload);
        Assert.True(compressed.Length < 1024);

        var frame = new byte[16 + compressed.Length];
        frame[0] = (byte)WireProtocol.Magic;
        frame[1] = (byte)WireProtocol.Version;
        frame[2] = WireChannel.Im;
        frame[3] = WireFrameKind.BinaryChunk;
        BinaryPrimitives.WriteUInt16BigEndian(frame.AsSpan(4, 2), WireFlag.CompressedZstd);
        BinaryPrimitives.WriteUInt32BigEndian(frame.AsSpan(12, 4), (uint)compressed.Length);
        compressed.CopyTo(frame, 16);

        var strictCodec = new WireFrameCodec(maxDecompressedBytes: 1024);
        var ex = Assert.Throws<WireProtocolException>(() => strictCodec.DecodeSingleFrame(frame));
        Assert.Equal(WireProtocolErrorKind.DecompressedPayloadTooLarge, ex.Kind);
    }

    [Fact]
    public void TryReadFrame_MultiSegmentAndPartialReadOnlySequence_DecodesConcatenatedFrames()
    {
        var codec = WireFrameCodec.Default;
        var frame1 = codec.Encode(WireChannel.Ctrl, WireFrameKind.Ping, WireFlag.None, 1, [1, 2, 3, 4, 5, 6, 7, 8]);
        var frame2 = WireJsonCodec.EncodeJsonEventFrame(
            codec,
            WireChannel.Im,
            WireOp.ImReadAck,
            new ImReadAckPayload { ConversationId = "cnv_01", ReadSeq = 42 },
            DenvJsonContext.Default.ImReadAckPayload,
            requestOrStreamId: 77,
            flags: WireFlag.ExpectAck);

        var combined = frame1.Concat(frame2).ToArray();

        // Partial sequence (missing last 3 bytes of frame2)
        var partialSeq = BuildChunkedSequence(combined[..^3], chunkSize: 5);
        Assert.True(codec.TryReadFrame(ref partialSeq, out var decoded1));
        Assert.NotNull(decoded1);
        Assert.Equal(WireFrameKind.Ping, decoded1.FrameType);
        Assert.False(codec.TryReadFrame(ref partialSeq, out var partial2));
        Assert.Null(partial2);

        // Full multi-segment sequence
        var fullSeq = BuildChunkedSequence(combined, chunkSize: 7);
        Assert.True(codec.TryReadFrame(ref fullSeq, out var f1));
        Assert.True(codec.TryReadFrame(ref fullSeq, out var f2));
        Assert.False(codec.TryReadFrame(ref fullSeq, out _));
        Assert.Equal(0L, fullSeq.Length);

        var env = WireJsonCodec.DecodeEnvelope(f2!);
        Assert.Equal(WireOp.ImReadAck, env.Op);
        var ackPayload = WireJsonCodec.DecodeEnvelopeData(env, DenvJsonContext.Default.ImReadAckPayload);
        Assert.Equal("cnv_01", ackPayload.ConversationId);
        Assert.Equal(42L, ackPayload.ReadSeq);
    }

    [Fact]
    public void WireJsonCodec_PingPongTimestampAndErrorAckRoundTrip()
    {
        var codec = WireFrameCodec.Default;

        var pingBytes = WireJsonCodec.EncodePingFrame(codec, 1_795_762_800_123L);
        var pingFrame = codec.DecodeSingleFrame(pingBytes);
        Assert.Equal(1_795_762_800_123L, WireJsonCodec.ReadPingPongTimestamp(pingFrame));

        var emptyPongBytes = WireJsonCodec.EncodePongFrame(codec, null);
        var emptyPongFrame = codec.DecodeSingleFrame(emptyPongBytes);
        Assert.Null(WireJsonCodec.ReadPingPongTimestamp(emptyPongFrame));

        var problem = new ProblemDetails
        {
            Code = "unauthorized",
            Message = "Invalid ticket",
            RequestId = "req_01",
            Status = 401,
        };
        var errAckBytes = WireJsonCodec.EncodeErrorAckFrame(codec, WireChannel.Ctrl, 1, problem);
        var errAckFrame = codec.DecodeSingleFrame(errAckBytes);
        Assert.True(errAckFrame.IsError);
        var decodedErr = WireJsonCodec.DecodeProblemDetails(errAckFrame);
        Assert.Equal("unauthorized", decodedErr.Code);
        Assert.Equal(401, decodedErr.Status);
    }

    private static ReadOnlySequence<byte> BuildChunkedSequence(byte[] data, int chunkSize)
    {
        Segment? first = null;
        Segment? last = null;

        for (var i = 0; i < data.Length; i += chunkSize)
        {
            var len = Math.Min(chunkSize, data.Length - i);
            var seg = new Segment(data.AsMemory(i, len));
            if (first is null)
            {
                first = seg;
                last = seg;
            }
            else
            {
                last = last!.Append(seg);
            }
        }

        return first is null ? ReadOnlySequence<byte>.Empty : new ReadOnlySequence<byte>(first, 0, last!, last!.Memory.Length);
    }

    private sealed class Segment : ReadOnlySequenceSegment<byte>
    {
        public Segment(ReadOnlyMemory<byte> memory) => Memory = memory;

        public Segment Append(Segment next)
        {
            next.RunningIndex = RunningIndex + Memory.Length;
            Next = next;
            return next;
        }
    }
}
