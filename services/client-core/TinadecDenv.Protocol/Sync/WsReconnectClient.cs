using System.Buffers;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;

namespace TinadecDenv.Protocol.Sync;

/// <summary>
/// High-level async WebSocket client driver over IWebSocketTransport + WsReconnectStateMachine.
/// Usable identically by Daemon (NativeAOT) and WasmWorker (browser-wasm).
/// </summary>
public sealed class WsReconnectClient
{
    private readonly IWebSocketTransport _transport;
    private readonly WireFrameCodec _codec;
    private readonly WsReconnectStateMachine _stateMachine;
    private readonly TimeProvider _timeProvider;
    private readonly IOutboxStore? _outboxStore;
    private readonly Queue<WireFrame> _pendingFrames = new();

    public WsReconnectClient(
        IWebSocketTransport transport,
        WireFrameCodec? codec = null,
        WsReconnectStateMachine? stateMachine = null,
        TimeProvider? timeProvider = null,
        IOutboxStore? outboxStore = null)
    {
        _transport = transport ?? throw new ArgumentNullException(nameof(transport));
        _codec = codec ?? WireFrameCodec.Default;
        _stateMachine = stateMachine ?? new WsReconnectStateMachine(_codec);
        _timeProvider = timeProvider ?? TimeProvider.System;
        _outboxStore = outboxStore;
    }

    public WsReconnectStateMachine StateMachine => _stateMachine;
    public WsConnectionState State => _stateMachine.State;
    public bool HasPendingFrames => _pendingFrames.Count > 0;

    public async Task<WsInboundResult> ConnectAndAuthenticateAsync(
        Uri endpoint,
        WsHelloOptions helloOptions,
        CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(endpoint);
        ArgumentNullException.ThrowIfNull(helloOptions);

        _pendingFrames.Clear();
        _stateMachine.BeginConnect();
        await _transport.ConnectAsync(endpoint, cancellationToken).ConfigureAwait(false);

        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        var helloBytes = _stateMachine.OnTransportOpened(nowMs, helloOptions);
        await _transport.SendBinaryAsync(helloBytes, cancellationToken).ConfigureAwait(false);

        using var authCts = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
        authCts.CancelAfter(_stateMachine.Policy.AuthTimeoutMs);

        try
        {
            while (true)
            {
                var raw = await _transport.ReceiveBinaryAsync(authCts.Token).ConfigureAwait(false);
                if (raw is null)
                {
                    var disMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
                    _stateMachine.OnTransportDisconnected(disMs, "transport closed during ctrl.hello");
                    throw new WireProtocolException(
                        WireProtocolErrorKind.TruncatedFrame,
                        "WebSocket transport closed before ctrl.hello_ok was received.");
                }

                var frames = DecodeTransportMessageFrames(raw.Value);
                for (var i = 0; i < frames.Count; i++)
                {
                    var frame = frames[i];
                    var recvMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
                    var res = _stateMachine.OnFrameReceived(frame, recvMs);
                    await PersistOutboxChangesAsync(cancellationToken).ConfigureAwait(false);
                    foreach (var outBytes in res.OutboundFrames)
                    {
                        await _transport.SendBinaryAsync(outBytes, cancellationToken).ConfigureAwait(false);
                    }

                    if (res.HelloOk is not null || res.AuthError is not null)
                    {
                        if (res.HelloOk is not null)
                        {
                            for (var j = i + 1; j < frames.Count; j++)
                            {
                                _pendingFrames.Enqueue(frames[j]);
                            }
                        }

                        return res;
                    }
                }
            }
        }
        catch (OperationCanceledException) when (!cancellationToken.IsCancellationRequested)
        {
            var tickMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
            _stateMachine.Tick(tickMs);
            throw new TimeoutException($"ctrl.hello authentication timed out after {_stateMachine.Policy.AuthTimeoutMs} ms.");
        }
    }

    public async Task<OutboxReplayItem> SendImAsync(
        string channelId,
        ImSendPayload payload,
        CancellationToken cancellationToken = default)
    {
        if (!string.IsNullOrEmpty(payload.ClientMsgId))
        {
            var existing = _stateMachine.Outbox.GetByClientMsgId(payload.ConversationId, payload.ClientMsgId);
            existing ??= _outboxStore is null ? null : await _outboxStore.GetByClientMsgIdAsync(payload.ConversationId, payload.ClientMsgId, cancellationToken).ConfigureAwait(false);
            if (existing is not null)
                return new OutboxReplayItem(existing, System.Text.Json.JsonSerializer.Deserialize(existing.PayloadJson, DenvJsonContext.Default.ImSendPayload)!);
        }
        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        var item = _stateMachine.Outbox.Enqueue(channelId, payload, nowMs, timeProvider: _timeProvider);
        await PersistOutboxChangesAsync(cancellationToken).ConfigureAwait(false);
        var frameBytes = WireJsonCodec.EncodeJsonEventFrame(
            _codec,
            WireChannel.Im,
            WireOp.ImSend,
            item.WirePayload,
            DenvJsonContext.Default.ImSendPayload,
            requestOrStreamId: item.Entry.LastRequestId,
            flags: WireFlag.ExpectAck);

        try
        {
            await _transport.SendBinaryAsync(frameBytes, cancellationToken).ConfigureAwait(false);
        }
        catch (Exception ex) when (ex is not OperationCanceledException)
        {
            _stateMachine.OnTransportDisconnected(_timeProvider.GetUtcNow().ToUnixTimeMilliseconds(), ex.Message);
            await PersistOutboxChangesAsync(cancellationToken).ConfigureAwait(false);
            throw;
        }
        return item;
    }

    public async Task<WsTickResult> TickAsync(CancellationToken cancellationToken = default)
    {
        var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        var tick = _stateMachine.Tick(nowMs);
        await PersistOutboxChangesAsync(cancellationToken).ConfigureAwait(false);
        foreach (var frameBytes in tick.OutboundFrames)
        {
            await _transport.SendBinaryAsync(frameBytes, cancellationToken).ConfigureAwait(false);
        }

        return tick;
    }

    public async Task<WsInboundResult?> ReceiveNextAsync(CancellationToken cancellationToken = default)
    {
        if (!_pendingFrames.TryDequeue(out var frame))
        {
            var raw = await _transport.ReceiveBinaryAsync(cancellationToken).ConfigureAwait(false);
            if (raw is null)
            {
                var nowMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
                _stateMachine.OnTransportDisconnected(nowMs, "transport closed");
                return null;
            }

            var frames = DecodeTransportMessageFrames(raw.Value);
            frame = frames[0];
            for (var i = 1; i < frames.Count; i++)
            {
                _pendingFrames.Enqueue(frames[i]);
            }
        }

        var recvMs = _timeProvider.GetUtcNow().ToUnixTimeMilliseconds();
        var res = _stateMachine.OnFrameReceived(frame, recvMs);
        await PersistOutboxChangesAsync(cancellationToken).ConfigureAwait(false);
        foreach (var outBytes in res.OutboundFrames)
        {
            await _transport.SendBinaryAsync(outBytes, cancellationToken).ConfigureAwait(false);
        }

        return res;
    }

    private ValueTask PersistOutboxChangesAsync(CancellationToken cancellationToken)
        => _outboxStore is null ? ValueTask.CompletedTask
            : _stateMachine.Outbox.PersistChangesAsync(_outboxStore.EnqueueAsync, cancellationToken);

    private List<WireFrame> DecodeTransportMessageFrames(ReadOnlyMemory<byte> raw)
    {
        if (raw.IsEmpty)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.TruncatedFrame,
                $"Frame buffer too short: 0 < {WireFrameCodec.HeaderSize}.");
        }

        var seq = new ReadOnlySequence<byte>(raw);
        var frames = new List<WireFrame>();
        while (_codec.TryReadFrame(ref seq, out var frame) && frame is not null)
        {
            frames.Add(frame);
        }

        if (seq.Length > 0)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.TruncatedFrame,
                $"Trailing {seq.Length} unparsed bytes in WebSocket transport message.");
        }

        return frames;
    }
}
