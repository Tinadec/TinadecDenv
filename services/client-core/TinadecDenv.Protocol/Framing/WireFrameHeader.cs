using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.Framing;

public readonly record struct WireFrameHeader(
    byte Magic,
    byte Version,
    byte ChannelId,
    byte FrameType,
    ushort Flags,
    ushort Reserved,
    uint RequestOrStreamId,
    uint PayloadLength)
{
    public bool ExpectAck => (Flags & WireFlag.ExpectAck) != 0;
    public bool IsCompressedZstd => (Flags & WireFlag.CompressedZstd) != 0;
    public bool IsError => (Flags & WireFlag.Error) != 0;

    public static bool IsValidChannelId(byte channelId) => channelId switch
    {
        WireChannel.Ctrl => true,
        WireChannel.Im => true,
        WireChannel.Exec => true,
        WireChannel.Stream => true,
        WireChannel.Signal => true,
        _ => false,
    };

    public static bool IsValidFrameType(byte frameType) => frameType switch
    {
        WireFrameKind.JsonEvent => true,
        WireFrameKind.Ack => true,
        WireFrameKind.BinaryChunk => true,
        WireFrameKind.Ping => true,
        WireFrameKind.Pong => true,
        _ => false,
    };
}
