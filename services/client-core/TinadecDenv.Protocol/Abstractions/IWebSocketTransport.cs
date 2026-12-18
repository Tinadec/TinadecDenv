namespace TinadecDenv.Protocol.Abstractions;

public enum WebSocketTransportState
{
    Closed = 0,
    Connecting = 1,
    Open = 2,
    Closing = 3,
}

public interface IWebSocketTransport : IAsyncDisposable
{
    WebSocketTransportState State { get; }

    ValueTask ConnectAsync(Uri endpoint, CancellationToken cancellationToken = default);

    ValueTask SendBinaryAsync(ReadOnlyMemory<byte> frameBytes, CancellationToken cancellationToken = default);

    ValueTask<ReadOnlyMemory<byte>?> ReceiveBinaryAsync(CancellationToken cancellationToken = default);

    ValueTask CloseAsync(string? reason = null, CancellationToken cancellationToken = default);
}
