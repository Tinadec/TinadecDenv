namespace TinadecDenv.Protocol.Framing;

public enum WireProtocolErrorKind
{
    InvalidMagic = 1,
    UnsupportedVersion = 2,
    InvalidChannelId = 3,
    InvalidFrameType = 4,
    PayloadTooLarge = 5,
    TruncatedFrame = 6,
    CompressionFailed = 7,
    DecompressionFailed = 8,
    DecompressedPayloadTooLarge = 9,
    InvalidJsonPayload = 10,
    InvalidPingPongPayload = 11,
}

public sealed class WireProtocolException : Exception
{
    public WireProtocolErrorKind Kind { get; }

    public WireProtocolException(WireProtocolErrorKind kind, string message, Exception? innerException = null)
        : base(message, innerException)
    {
        Kind = kind;
    }
}
