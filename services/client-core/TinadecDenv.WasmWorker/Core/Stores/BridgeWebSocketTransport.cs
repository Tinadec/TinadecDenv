using System.Threading.Channels;
using TinadecDenv.Protocol.Abstractions;

namespace TinadecDenv.WasmWorker.Core.Stores;

public sealed class BridgeWebSocketTransport : IWebSocketTransport
{
    private readonly string _channelId;
    private readonly IWorkerHostBridge _bridge;
    private Channel<ReadOnlyMemory<byte>?> _inbound = CreateInboundChannel();
    private volatile WebSocketTransportState _state = WebSocketTransportState.Closed;

    public BridgeWebSocketTransport(string channelId, IWorkerHostBridge bridge)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        _channelId = channelId;
        _bridge = bridge ?? throw new ArgumentNullException(nameof(bridge));
    }

    public WebSocketTransportState State => _state;

    public async ValueTask ConnectAsync(Uri endpoint, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(endpoint);
        _inbound = CreateInboundChannel();
        _state = WebSocketTransportState.Connecting;
        await _bridge.WsConnectAsync(_channelId, endpoint.ToString(), cancellationToken).ConfigureAwait(false);
    }

    public void MarkOpened()
    {
        _state = WebSocketTransportState.Open;
    }

    public void EnqueueInboundBinary(ReadOnlyMemory<byte> rawBytes)
    {
        _inbound.Writer.TryWrite(rawBytes);
    }

    public void MarkClosed()
    {
        _state = WebSocketTransportState.Closed;
        _inbound.Writer.TryWrite(null);
    }

    public async ValueTask SendBinaryAsync(ReadOnlyMemory<byte> frameBytes, CancellationToken cancellationToken = default)
    {
        await _bridge.WsSendBinaryAsync(_channelId, frameBytes.ToArray(), cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask<ReadOnlyMemory<byte>?> ReceiveBinaryAsync(CancellationToken cancellationToken = default)
    {
        return await _inbound.Reader.ReadAsync(cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask CloseAsync(string? reason = null, CancellationToken cancellationToken = default)
    {
        if (_state == WebSocketTransportState.Closed)
        {
            return;
        }

        _state = WebSocketTransportState.Closing;
        try
        {
            await _bridge.WsCloseAsync(_channelId, 1000, reason ?? "closed", cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            MarkClosed();
        }
    }

    public ValueTask DisposeAsync()
    {
        _inbound.Writer.TryComplete();
        _state = WebSocketTransportState.Closed;
        return ValueTask.CompletedTask;
    }

    private static Channel<ReadOnlyMemory<byte>?> CreateInboundChannel() =>
        Channel.CreateUnbounded<ReadOnlyMemory<byte>?>(new UnboundedChannelOptions
        {
            SingleReader = false,
            SingleWriter = false,
        });
}
