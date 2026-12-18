using System.Buffers;
using System.Net.WebSockets;
using TinadecDenv.Protocol.Abstractions;

namespace TinadecDenv.Daemon.Network;

internal sealed class ClientWebSocketTransport : IWebSocketTransport
{
    private static readonly TimeSpan DefaultCloseTimeout = TimeSpan.FromSeconds(1);

    private readonly SemaphoreSlim _sendLock = new(1, 1);
    private readonly string? _bearerToken;
    private readonly TimeSpan _closeTimeout;
    private ClientWebSocket? _socket;
    private WebSocketTransportState _state = WebSocketTransportState.Closed;

    public ClientWebSocketTransport(string? bearerToken = null, TimeSpan? closeTimeout = null)
    {
        _bearerToken = bearerToken;
        _closeTimeout = closeTimeout ?? DefaultCloseTimeout;
    }

    public WebSocketTransportState State => _state;

    public async ValueTask ConnectAsync(Uri endpoint, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(endpoint);

        await DisposeSocketAsync().ConfigureAwait(false);
        _state = WebSocketTransportState.Connecting;

        var ws = new ClientWebSocket();
        if (!string.IsNullOrEmpty(_bearerToken))
        {
            ws.Options.SetRequestHeader("Authorization", $"Bearer {_bearerToken}");
        }

        try
        {
            using var connectCts = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
            connectCts.CancelAfter(TimeSpan.FromSeconds(3));
            await ws.ConnectAsync(endpoint, connectCts.Token).ConfigureAwait(false);
            _socket = ws;
            _state = WebSocketTransportState.Open;
        }
        catch
        {
            _state = WebSocketTransportState.Closed;
            ws.Dispose();
            throw;
        }
    }

    public async ValueTask SendBinaryAsync(ReadOnlyMemory<byte> frameBytes, CancellationToken cancellationToken = default)
    {
        var ws = _socket;
        if (ws is null || ws.State != WebSocketState.Open)
        {
            throw new InvalidOperationException("WebSocket transport is not open.");
        }

        await _sendLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            await ws.SendAsync(frameBytes, WebSocketMessageType.Binary, endOfMessage: true, cancellationToken).ConfigureAwait(false);
        }
        catch (Exception ex) when (ex is WebSocketException or IOException)
        {
            _state = WebSocketTransportState.Closed;
            try
            {
                ws.Abort();
            }
            catch (ObjectDisposedException)
            {
            }
            throw;
        }
        finally
        {
            _sendLock.Release();
        }
    }

    public async ValueTask<ReadOnlyMemory<byte>?> ReceiveBinaryAsync(CancellationToken cancellationToken = default)
    {
        var ws = _socket;
        if (ws is null || ws.State is WebSocketState.Closed or WebSocketState.Aborted)
        {
            _state = WebSocketTransportState.Closed;
            return null;
        }

        var bufferWriter = new ArrayBufferWriter<byte>(4096);
        while (true)
        {
            var memory = bufferWriter.GetMemory(4096);
            ValueWebSocketReceiveResult result;
            try
            {
                result = await ws.ReceiveAsync(memory, cancellationToken).ConfigureAwait(false);
            }
            catch (Exception ex) when (ex is WebSocketException or IOException or ObjectDisposedException)
            {
                _state = WebSocketTransportState.Closed;
                try
                {
                    ws.Abort();
                }
                catch (ObjectDisposedException)
                {
                }
                return null;
            }

            if (result.MessageType == WebSocketMessageType.Close)
            {
                _state = WebSocketTransportState.Closed;
                return null;
            }

            bufferWriter.Advance(result.Count);
            if (result.EndOfMessage)
            {
                return bufferWriter.WrittenMemory;
            }
        }
    }

    public async ValueTask CloseAsync(string? reason = null, CancellationToken cancellationToken = default)
    {
        var ws = _socket;
        if (ws is null)
        {
            _state = WebSocketTransportState.Closed;
            return;
        }

        _state = WebSocketTransportState.Closing;
        try
        {
            if (ws.State == WebSocketState.CloseReceived)
            {
                using var timeoutCts = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
                timeoutCts.CancelAfter(_closeTimeout);
                await ws.CloseOutputAsync(WebSocketCloseStatus.NormalClosure, reason ?? "closing", timeoutCts.Token).ConfigureAwait(false);
            }
            else if (ws.State == WebSocketState.Open)
            {
                using var timeoutCts = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
                timeoutCts.CancelAfter(_closeTimeout);
                await ws.CloseAsync(WebSocketCloseStatus.NormalClosure, reason ?? "closing", timeoutCts.Token).ConfigureAwait(false);
            }
        }
        catch (Exception ex) when (ex is WebSocketException or OperationCanceledException or ObjectDisposedException or IOException)
        {
            try
            {
                ws.Abort();
            }
            catch (ObjectDisposedException)
            {
            }
        }
        finally
        {
            if (ws.State is not WebSocketState.Closed and not WebSocketState.Aborted)
            {
                try
                {
                    ws.Abort();
                }
                catch (ObjectDisposedException)
                {
                }
            }

            _state = WebSocketTransportState.Closed;
            await DisposeSocketAsync().ConfigureAwait(false);
        }
    }

    private ValueTask DisposeSocketAsync()
    {
        var prev = Interlocked.Exchange(ref _socket, null);
        prev?.Dispose();
        return ValueTask.CompletedTask;
    }

    public async ValueTask DisposeAsync()
    {
        await CloseAsync("disposing").ConfigureAwait(false);
        _sendLock.Dispose();
    }
}
