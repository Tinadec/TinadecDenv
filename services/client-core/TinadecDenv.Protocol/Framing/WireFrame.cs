using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.Framing;

public sealed record WireFrame(WireFrameHeader Header, ReadOnlyMemory<byte> Payload)
{
    public byte ChannelId => Header.ChannelId;
    public byte FrameType => Header.FrameType;
    public ushort Flags => Header.Flags;
    public ushort Reserved => Header.Reserved;
    public uint RequestOrStreamId => Header.RequestOrStreamId;
    public bool ExpectAck => Header.ExpectAck;
    public bool IsCompressedZstd => Header.IsCompressedZstd;
    public bool IsError => Header.IsError;

    public static WireFrame Create(
        byte channelId,
        byte frameType,
        ReadOnlyMemory<byte> payload,
        ushort flags = WireFlag.None,
        uint requestOrStreamId = 0,
        ushort reserved = 0)
    {
        var header = new WireFrameHeader(
            (byte)WireProtocol.Magic,
            (byte)WireProtocol.Version,
            channelId,
            frameType,
            flags,
            reserved,
            requestOrStreamId,
            (uint)payload.Length);
        return new WireFrame(header, payload);
    }
}
