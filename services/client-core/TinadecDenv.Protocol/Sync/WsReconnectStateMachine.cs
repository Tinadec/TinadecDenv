using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Framing;

namespace TinadecDenv.Protocol.Sync;

public enum WsConnectionState
{
    Disconnected = 0,
    Connecting = 1,
    Authenticating = 2,
    Connected = 3,
    Reconnecting = 4,
}

public sealed record WsHelloOptions
{
    public required string Token { get; init; }
    public required string ClientKind { get; init; }
    public required string DeviceId { get; init; }
    public required string DeviceRole { get; init; }
    public WorkerCapabilitiesDto? WorkerCapabilities { get; init; }
}

public sealed record WsTickResult(
    IReadOnlyList<byte[]> OutboundFrames,
    TimeSpan? ReconnectDelay,
    string? DisconnectReason);

public sealed record WsInboundResult(
    IReadOnlyList<byte[]> OutboundFrames,
    CtrlHelloOkPayload? HelloOk,
    CtrlHelloGapPlan? HelloGapPlan,
    ProblemDetails? AuthError,
    ImEventApplyResult? ImEventResult,
    OutboxEntry? ReconciledOutboxEntry,
    WireEnvelope? UnhandledEnvelope,
    WireFrame RawFrame,
    TimeSpan? ReconnectDelay);

/// <summary>
/// Deterministic WebSocket connection, ctrl.hello authentication, heartbeat (25s PING / 10s PONG),
/// exponential backoff, seq gap sync, and outbox replay state machine.
/// </summary>
public sealed class WsReconnectStateMachine
{
    public const uint HelloRequestId = 1;

    private readonly WireFrameCodec _codec;
    private readonly ReconnectPolicy _policy;
    private readonly SeqGapSyncEngine _gapSync;
    private readonly OutboxStateMachine _outbox;

    public WsReconnectStateMachine(
        WireFrameCodec? codec = null,
        ReconnectPolicy? policy = null,
        SeqGapSyncEngine? gapSync = null,
        OutboxStateMachine? outbox = null)
    {
        _codec = codec ?? WireFrameCodec.Default;
        _policy = policy ?? new ReconnectPolicy();
        _gapSync = gapSync ?? new SeqGapSyncEngine();
        _outbox = outbox ?? new OutboxStateMachine();
    }

    public WsConnectionState State { get; private set; } = WsConnectionState.Disconnected;
    public int ReconnectAttempt { get; private set; }
    public long? AuthDeadlineMs { get; private set; }
    public long? NextPingAtMs { get; private set; }
    public long? PongDeadlineMs { get; private set; }
    public bool AwaitingPong { get; private set; }
    public CtrlHelloOkPayload? LastHelloOk { get; private set; }
    public ProblemDetails? LastAuthError { get; private set; }
    public string? LastDisconnectReason { get; private set; }
    public bool IsWorkerDowngraded =>
        LastHelloOk is not null &&
        string.Equals(LastHelloOk.EffectiveDeviceRole, DeviceRoleValues.Viewer, StringComparison.Ordinal) &&
        !string.IsNullOrEmpty(LastHelloOk.DowngradeReason);

    public SeqGapSyncEngine GapSync => _gapSync;
    public OutboxStateMachine Outbox => _outbox;
    public ReconnectPolicy Policy => _policy;

    public void BeginConnect()
    {
        State = WsConnectionState.Connecting;
        AuthDeadlineMs = null;
        NextPingAtMs = null;
        PongDeadlineMs = null;
        AwaitingPong = false;
        LastAuthError = null;
        LastDisconnectReason = null;
    }

    public byte[] OnTransportOpened(long nowMs, WsHelloOptions helloOptions)
    {
        ArgumentNullException.ThrowIfNull(helloOptions);

        State = WsConnectionState.Authenticating;
        AuthDeadlineMs = nowMs + _policy.AuthTimeoutMs;
        NextPingAtMs = null;
        PongDeadlineMs = null;
        AwaitingPong = false;
        LastAuthError = null;

        var helloPayload = new CtrlHelloPayload
        {
            Token = helloOptions.Token,
            ClientKind = helloOptions.ClientKind,
            DeviceId = helloOptions.DeviceId,
            DeviceRole = helloOptions.DeviceRole,
            WorkerCapabilities = helloOptions.WorkerCapabilities,
            Subscriptions = _gapSync.BuildSubscriptions(),
            ExecCursor = _gapSync.ExecCursor,
        };

        return WireJsonCodec.EncodeJsonEventFrame(
            _codec,
            WireChannel.Ctrl,
            WireOp.CtrlHello,
            helloPayload,
            DenvJsonContext.Default.CtrlHelloPayload,
            requestOrStreamId: HelloRequestId,
            flags: WireFlag.ExpectAck);
    }

    public WsInboundResult OnFrameReceived(WireFrame frame, long nowMs)
    {
        ArgumentNullException.ThrowIfNull(frame);

        var outbound = new List<byte[]>();

        // Handle ctrl.hello ACK during Authenticating
        if (State == WsConnectionState.Authenticating &&
            frame.ChannelId == WireChannel.Ctrl &&
            frame.FrameType == WireFrameKind.Ack &&
            frame.RequestOrStreamId == HelloRequestId)
        {
            if (frame.IsError)
            {
                var problem = WireJsonCodec.DecodeProblemDetails(frame);
                LastAuthError = problem;
                var delay = TransitionToReconnecting(nowMs, $"ctrl.hello rejected: {problem.Code} ({problem.Message})");
                return new WsInboundResult(
                    outbound,
                    null,
                    null,
                    problem,
                    null,
                    null,
                    null,
                    frame,
                    delay);
            }

            var helloOk = WireJsonCodec.DecodePayload(frame, DenvJsonContext.Default.CtrlHelloOkPayload);
            LastHelloOk = helloOk;
            LastAuthError = null;
            State = WsConnectionState.Connected;
            ReconnectAttempt = 0;
            AuthDeadlineMs = null;
            AwaitingPong = false;
            PongDeadlineMs = null;
            NextPingAtMs = nowMs + _policy.PingIntervalMs;

            var gapPlan = _gapSync.ProcessHelloOk(helloOk);

            // Replay any Uncertain / unsent Outbox entries with immutable ClientMsgId
            var replays = _outbox.PrepareReplayOnReconnect(nowMs);
            foreach (var replay in replays)
            {
                outbound.Add(WireJsonCodec.EncodeJsonEventFrame(
                    _codec,
                    WireChannel.Im,
                    WireOp.ImSend,
                    replay.WirePayload,
                    DenvJsonContext.Default.ImSendPayload,
                    requestOrStreamId: replay.Entry.LastRequestId,
                    flags: WireFlag.ExpectAck));
            }

            return new WsInboundResult(
                outbound,
                helloOk,
                gapPlan,
                null,
                null,
                null,
                null,
                frame,
                null);
        }

        // Handle PING / PONG on Ctrl channel
        if (frame.ChannelId == WireChannel.Ctrl && frame.FrameType == WireFrameKind.Pong)
        {
            AwaitingPong = false;
            PongDeadlineMs = null;
            NextPingAtMs = nowMs + _policy.PingIntervalMs;
            return new WsInboundResult(outbound, null, null, null, null, null, null, frame, null);
        }

        if (frame.ChannelId == WireChannel.Ctrl && frame.FrameType == WireFrameKind.Ping)
        {
            var ts = WireJsonCodec.ReadPingPongTimestamp(frame);
            outbound.Add(WireJsonCodec.EncodePongFrame(_codec, ts, frame.RequestOrStreamId));
            return new WsInboundResult(outbound, null, null, null, null, null, null, frame, null);
        }

        // Handle IM ACK
        if (frame.ChannelId == WireChannel.Im && frame.FrameType == WireFrameKind.Ack)
        {
            OutboxEntry? reconciled;
            if (frame.IsError)
            {
                var problem = WireJsonCodec.DecodeProblemDetails(frame);
                reconciled = _outbox.OnAckError(frame.RequestOrStreamId, problem, nowMs);
            }
            else
            {
                var ack = WireJsonCodec.DecodePayload(frame, DenvJsonContext.Default.ImSendAckPayload);
                reconciled = _outbox.OnAckSuccess(frame.RequestOrStreamId, ack, nowMs);
            }

            return new WsInboundResult(outbound, null, null, null, null, reconciled, null, frame, null);
        }

        // Handle JsonEvent frames
        if (frame.FrameType == WireFrameKind.JsonEvent)
        {
            var envelope = WireJsonCodec.DecodeEnvelope(frame);
            if (frame.ChannelId == WireChannel.Im &&
                string.Equals(envelope.Op, WireOp.ImEvent, StringComparison.Ordinal))
            {
                var imEvent = WireJsonCodec.DecodeEnvelopeData(envelope, DenvJsonContext.Default.ImEventPayload);
                var applyResult = _gapSync.ApplyImEvent(imEvent);
                var reconciled = _outbox.OnImEventReceived(imEvent, nowMs);
                return new WsInboundResult(outbound, null, null, null, applyResult, reconciled, envelope, frame, null);
            }

            if (frame.ChannelId == WireChannel.Ctrl &&
                string.Equals(envelope.Op, WireOp.CtrlError, StringComparison.Ordinal))
            {
                var problem = WireJsonCodec.DecodeEnvelopeData(envelope, DenvJsonContext.Default.ProblemDetails);
                LastAuthError = problem;
                return new WsInboundResult(outbound, null, null, problem, null, null, envelope, frame, null);
            }

            return new WsInboundResult(outbound, null, null, null, null, null, envelope, frame, null);
        }

        return new WsInboundResult(outbound, null, null, null, null, null, null, frame, null);
    }

    public WsTickResult Tick(long nowMs)
    {
        IReadOnlyList<byte[]> outbound = Array.Empty<byte[]>();

        // Check outbox ACK timeouts regardless of current state (Sending -> Uncertain)
        _outbox.OnAckTimeout(nowMs);

        if (State == WsConnectionState.Authenticating && AuthDeadlineMs is not null && nowMs >= AuthDeadlineMs.Value)
        {
            const string reason = "ctrl.hello authentication timeout";
            var delay = TransitionToReconnecting(nowMs, reason);
            return new WsTickResult(outbound, delay, reason);
        }

        if (State == WsConnectionState.Connected)
        {
            if (AwaitingPong && PongDeadlineMs is not null && nowMs >= PongDeadlineMs.Value)
            {
                const string reason = "heartbeat PONG timeout";
                var delay = TransitionToReconnecting(nowMs, reason);
                return new WsTickResult(outbound, delay, reason);
            }

            if (!AwaitingPong && NextPingAtMs is not null && nowMs >= NextPingAtMs.Value)
            {
                outbound = [WireJsonCodec.EncodePingFrame(_codec, nowMs)];
                AwaitingPong = true;
                PongDeadlineMs = nowMs + _policy.PongTimeoutMs;
                NextPingAtMs = null;
            }
        }

        return new WsTickResult(outbound, null, null);
    }

    public TimeSpan OnTransportDisconnected(long nowMs, string? reason = null)
    {
        return TransitionToReconnecting(nowMs, reason ?? "transport disconnected");
    }

    public void Disconnect(long nowMs)
    {
        State = WsConnectionState.Disconnected;
        AuthDeadlineMs = null;
        NextPingAtMs = null;
        PongDeadlineMs = null;
        AwaitingPong = false;
        ReconnectAttempt = 0;
        _outbox.OnTransportDisconnected(nowMs);
    }

    private TimeSpan TransitionToReconnecting(long nowMs, string reason)
    {
        State = WsConnectionState.Reconnecting;
        AuthDeadlineMs = null;
        NextPingAtMs = null;
        PongDeadlineMs = null;
        AwaitingPong = false;
        LastDisconnectReason = reason;
        _outbox.OnTransportDisconnected(nowMs);

        var delay = _policy.GetReconnectDelay(ReconnectAttempt);
        ReconnectAttempt++;
        return delay;
    }
}
