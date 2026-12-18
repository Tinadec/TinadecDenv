using System.Buffers;
using System.Buffers.Binary;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Abstractions;

namespace TinadecDenv.Protocol.Framing;

/// <summary>
/// 16-byte Big-Endian multiplexed binary frame codec:
/// [Magic=0x44, Version=0x01, ChannelId, FrameType, Flags(u16 BE), Reserved(u16 BE), RequestOrStreamId(u32 BE), PayloadLength(u32 BE)] + Payload.
/// </summary>
public sealed class WireFrameCodec
{
    public const int ZstdThresholdBytes = 2048;
    public const int HeaderSize = (int)WireProtocol.HeaderSize;
    public const int MaxPayloadBytes = (int)WireProtocol.MaxPayloadBytes;

    private readonly IZstdCodec _zstdCodec;
    private readonly int _zstdThresholdBytes;
    private readonly int _maxDecompressedBytes;

    public WireFrameCodec(
        IZstdCodec? zstdCodec = null,
        int zstdThresholdBytes = ZstdThresholdBytes,
        int maxDecompressedBytes = MaxPayloadBytes)
    {
        if (zstdThresholdBytes < 0)
        {
            throw new ArgumentOutOfRangeException(nameof(zstdThresholdBytes));
        }

        if (maxDecompressedBytes <= 0 || maxDecompressedBytes > MaxPayloadBytes)
        {
            throw new ArgumentOutOfRangeException(nameof(maxDecompressedBytes));
        }

        _zstdCodec = zstdCodec ?? ZstdSharpCodec.Shared;
        _zstdThresholdBytes = zstdThresholdBytes;
        _maxDecompressedBytes = maxDecompressedBytes;
    }

    public static WireFrameCodec Default { get; } = new();

    public byte[] Encode(
        byte channelId,
        byte frameType,
        ushort flags,
        uint requestOrStreamId,
        ReadOnlySpan<byte> payload,
        bool allowCompression = true)
    {
        var writer = new ArrayBufferWriter<byte>(HeaderSize + payload.Length);
        WriteFrame(writer, channelId, frameType, flags, requestOrStreamId, payload, allowCompression);
        return writer.WrittenSpan.ToArray();
    }

    public void WriteFrame(
        IBufferWriter<byte> writer,
        byte channelId,
        byte frameType,
        ushort flags,
        uint requestOrStreamId,
        ReadOnlySpan<byte> payload,
        bool allowCompression = true)
    {
        ArgumentNullException.ThrowIfNull(writer);

        if (!WireFrameHeader.IsValidChannelId(channelId))
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.InvalidChannelId,
                $"Invalid channel ID: 0x{channelId:X2}.");
        }

        if (!WireFrameHeader.IsValidFrameType(frameType))
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.InvalidFrameType,
                $"Invalid frame type: 0x{frameType:X2}.");
        }

        if (payload.Length > MaxPayloadBytes)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.PayloadTooLarge,
                $"Payload length {payload.Length} exceeds maximum {MaxPayloadBytes} bytes.");
        }

        var effectiveFlags = (ushort)(flags & ~WireFlag.CompressedZstd);
        ReadOnlySpan<byte> wirePayload = payload;
        byte[]? compressedBuffer = null;

        if (allowCompression && payload.Length > _zstdThresholdBytes && _zstdCodec.IsSupported)
        {
            compressedBuffer = _zstdCodec.Compress(payload);
            if (compressedBuffer.Length < payload.Length && compressedBuffer.Length <= MaxPayloadBytes)
            {
                wirePayload = compressedBuffer;
                effectiveFlags |= WireFlag.CompressedZstd;
            }
        }

        var span = writer.GetSpan(HeaderSize + wirePayload.Length);
        span[0] = (byte)WireProtocol.Magic;
        span[1] = (byte)WireProtocol.Version;
        span[2] = channelId;
        span[3] = frameType;
        BinaryPrimitives.WriteUInt16BigEndian(span.Slice(4, 2), effectiveFlags);
        BinaryPrimitives.WriteUInt16BigEndian(span.Slice(6, 2), 0);
        BinaryPrimitives.WriteUInt32BigEndian(span.Slice(8, 4), requestOrStreamId);
        BinaryPrimitives.WriteUInt32BigEndian(span.Slice(12, 4), (uint)wirePayload.Length);
        wirePayload.CopyTo(span.Slice(HeaderSize, wirePayload.Length));
        writer.Advance(HeaderSize + wirePayload.Length);
    }

    public bool TryReadFrame(ref ReadOnlySequence<byte> buffer, out WireFrame? frame)
    {
        frame = null;
        if (buffer.Length < HeaderSize)
        {
            return false;
        }

        Span<byte> headerBytes = stackalloc byte[HeaderSize];
        buffer.Slice(0, HeaderSize).CopyTo(headerBytes);

        var header = ParseAndValidateHeader(headerBytes);
        var totalLength = HeaderSize + (long)header.PayloadLength;
        if (buffer.Length < totalLength)
        {
            return false;
        }

        var payloadSequence = buffer.Slice(HeaderSize, header.PayloadLength);
        byte[] rawPayload;
        if (header.PayloadLength == 0)
        {
            rawPayload = Array.Empty<byte>();
        }
        else if (payloadSequence.IsSingleSegment)
        {
            rawPayload = payloadSequence.FirstSpan.ToArray();
        }
        else
        {
            rawPayload = payloadSequence.ToArray();
        }

        buffer = buffer.Slice(totalLength);

        var finalPayload = DecodePayloadBytes(header, rawPayload);
        frame = new WireFrame(header, finalPayload);
        return true;
    }

    public WireFrame DecodeSingleFrame(ReadOnlySpan<byte> data)
    {
        if (data.Length < HeaderSize)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.TruncatedFrame,
                $"Frame buffer too short: {data.Length} < {HeaderSize}.");
        }

        var header = ParseAndValidateHeader(data[..HeaderSize]);
        var totalLength = HeaderSize + (long)header.PayloadLength;
        if (data.Length < totalLength)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.TruncatedFrame,
                $"Truncated frame payload: have {data.Length - HeaderSize} bytes, expected {header.PayloadLength}.");
        }

        var wirePayload = data.Slice(HeaderSize, (int)header.PayloadLength);
        var finalPayload = DecodePayloadBytes(header, wirePayload);
        return new WireFrame(header, finalPayload);
    }

    public static WireFrameHeader ParseAndValidateHeader(ReadOnlySpan<byte> headerBytes)
    {
        if (headerBytes.Length < HeaderSize)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.TruncatedFrame,
                $"Header buffer too short: {headerBytes.Length} < {HeaderSize}.");
        }

        var magic = headerBytes[0];
        if (magic != WireProtocol.Magic)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.InvalidMagic,
                $"Invalid magic byte: expected 0x{WireProtocol.Magic:X2}, got 0x{magic:X2}.");
        }

        var version = headerBytes[1];
        if (version != WireProtocol.Version)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.UnsupportedVersion,
                $"Unsupported wire version: expected 0x{WireProtocol.Version:X2}, got 0x{version:X2}.");
        }

        var channelId = headerBytes[2];
        if (!WireFrameHeader.IsValidChannelId(channelId))
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.InvalidChannelId,
                $"Unknown ChannelId: 0x{channelId:X2}.");
        }

        var frameType = headerBytes[3];
        if (!WireFrameHeader.IsValidFrameType(frameType))
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.InvalidFrameType,
                $"Unknown FrameType: 0x{frameType:X2}.");
        }

        var flags = BinaryPrimitives.ReadUInt16BigEndian(headerBytes.Slice(4, 2));
        var reserved = BinaryPrimitives.ReadUInt16BigEndian(headerBytes.Slice(6, 2));
        var requestOrStreamId = BinaryPrimitives.ReadUInt32BigEndian(headerBytes.Slice(8, 4));
        var payloadLength = BinaryPrimitives.ReadUInt32BigEndian(headerBytes.Slice(12, 4));

        if (payloadLength > MaxPayloadBytes)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.PayloadTooLarge,
                $"Frame payload length {payloadLength} exceeds maximum {MaxPayloadBytes} bytes.");
        }

        return new WireFrameHeader(
            magic,
            version,
            channelId,
            frameType,
            flags,
            reserved,
            requestOrStreamId,
            payloadLength);
    }

    private ReadOnlyMemory<byte> DecodePayloadBytes(WireFrameHeader header, ReadOnlySpan<byte> wirePayload)
    {
        if (!header.IsCompressedZstd)
        {
            return wirePayload.ToArray();
        }

        if (!_zstdCodec.IsSupported)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.DecompressionFailed,
                "Received Zstd-compressed frame, but Zstd decompression is not supported by the configured codec.");
        }

        return _zstdCodec.Decompress(wirePayload, _maxDecompressedBytes);
    }
}
