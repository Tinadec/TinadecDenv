using System.Collections.Concurrent;
using System.Net.Http.Headers;
using System.Runtime.InteropServices;
using System.Text.Json;
using System.Threading.Channels;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon.CoreBridge;
using TinadecDenv.Daemon.P2P;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Protocol;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;
using TinadecDenv.Protocol.P2P;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Daemon.Network;

internal sealed class ChannelConnectionManager : IAsyncDisposable
{
    private readonly SqliteClientCacheStore _cacheStore;
    private readonly SqliteOutboxStore _outboxStore;
    private readonly LocalWsHub _wsHub;
    private readonly DaemonOptions _options;
    private readonly HttpClient _httpClient;
    private readonly bool _ownsHttpClient;
    private readonly ReconnectPolicy? _reconnectPolicy;
    private readonly TimeSpan? _tickInterval;
    private readonly ConcurrentDictionary<string, ChannelActor> _actors = new(StringComparer.Ordinal);
    private readonly CancellationTokenSource _rootCts = new();

    private CoreBridgeService? _coreBridge;
    private P2pTransferService? _p2pService;

    public ChannelConnectionManager(
        SqliteClientCacheStore cacheStore,
        SqliteOutboxStore outboxStore,
        LocalWsHub wsHub,
        DaemonOptions options,
        HttpClient? httpClient = null,
        ReconnectPolicy? reconnectPolicy = null,
        TimeSpan? tickInterval = null)
    {
        _cacheStore = cacheStore ?? throw new ArgumentNullException(nameof(cacheStore));
        _outboxStore = outboxStore ?? throw new ArgumentNullException(nameof(outboxStore));
        _wsHub = wsHub ?? throw new ArgumentNullException(nameof(wsHub));
        _options = options ?? throw new ArgumentNullException(nameof(options));
        _ownsHttpClient = httpClient is null;
        _httpClient = httpClient ?? new HttpClient(new SocketsHttpHandler
        {
            ConnectTimeout = TimeSpan.FromSeconds(3),
        })
        {
            Timeout = TimeSpan.FromSeconds(5),
        };
        _reconnectPolicy = reconnectPolicy;
        _tickInterval = tickInterval;
    }

    public void AttachServices(CoreBridgeService coreBridge, P2pTransferService p2pService)
    {
        _coreBridge = coreBridge;
        _p2pService = p2pService;
    }

    public async Task StartAsync(CancellationToken cancellationToken = default)
    {
        var endpoints = await _cacheStore.ListEndpointsAsync(cancellationToken).ConfigureAwait(false);
        foreach (var endpoint in endpoints)
        {
            await EnsureChannelStartedAsync(endpoint, cancellationToken).ConfigureAwait(false);
        }
    }

    public async Task EnsureChannelStartedAsync(CachedEndpointRecord endpoint, CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(endpoint);
        if (_actors.TryGetValue(endpoint.ChannelId, out var existing))
        {
            await existing.UpdateEndpointAsync(endpoint, cancellationToken).ConfigureAwait(false);
            return;
        }

        var actor = new ChannelActor(
            endpoint,
            _cacheStore,
            _outboxStore,
            _wsHub,
            _options,
            _httpClient,
            () => _coreBridge,
            () => _p2pService,
            _reconnectPolicy,
            _tickInterval);

        if (_actors.TryAdd(endpoint.ChannelId, actor))
        {
            await actor.StartAsync(_rootCts.Token).ConfigureAwait(false);
        }
        else
        {
            await actor.DisposeAsync().ConfigureAwait(false);
            if (_actors.TryGetValue(endpoint.ChannelId, out var winner))
            {
                await winner.UpdateEndpointAsync(endpoint, cancellationToken).ConfigureAwait(false);
            }
        }
    }

    public async Task<OutboxEntry> SendImAsync(
        string channelId,
        ImSendPayload payload,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentNullException.ThrowIfNull(payload);
        payload = payload with { ClientMsgId = string.IsNullOrEmpty(payload.ClientMsgId) ? UuidV7.NewId() : payload.ClientMsgId };
        var existing = await _outboxStore.GetByClientMsgIdAsync(payload.ConversationId, payload.ClientMsgId, cancellationToken).ConfigureAwait(false);
        if (existing is not null) return existing;

        if (_actors.TryGetValue(channelId, out var actor))
        {
            return await actor.SendImAsync(payload, cancellationToken).ConfigureAwait(false);
        }

        // Channel not yet connected; persist into durable outbox as Uncertain.
        var endpoint = await _cacheStore.GetEndpointAsync(channelId, cancellationToken).ConfigureAwait(false);
        if (endpoint is not null)
        {
            await EnsureChannelStartedAsync(endpoint, cancellationToken).ConfigureAwait(false);
            if (_actors.TryGetValue(channelId, out var startedActor))
            {
                return await startedActor.SendImAsync(payload, cancellationToken).ConfigureAwait(false);
            }
        }

        var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
        var sm = new OutboxStateMachine();
        var item = sm.Enqueue(channelId, payload, nowMs);
        var offlineEntry = item.Entry with { State = OutboxState.Uncertain };
        await _outboxStore.EnqueueAsync(offlineEntry, cancellationToken).ConfigureAwait(false);
        await PublishOutboxUpdatedAsync(offlineEntry).ConfigureAwait(false);
        return offlineEntry;
    }

    public Task SendSignalAsync(string channelId, RtcSignalPayload signal, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentNullException.ThrowIfNull(signal);

        if (_actors.TryGetValue(channelId, out var actor))
        {
            var frameBytes = WireJsonCodec.EncodeJsonEventFrame(
                WireFrameCodec.Default,
                WireChannel.Signal,
                WireOp.RtcSignal,
                signal,
                DenvJsonContext.Default.RtcSignalPayload);
            return actor.SendRawFrameAsync(frameBytes, cancellationToken);
        }

        return Task.FromException(new InvalidOperationException($"Channel '{channelId}' is not connected."));
    }

    public Task SendP2pOfferAsync(string channelId, P2pOfferPayload offer, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentNullException.ThrowIfNull(offer);

        if (_actors.TryGetValue(channelId, out var actor))
        {
            var frameBytes = P2pDirectSignalingCodec.EncodeOfferFrame(WireFrameCodec.Default, offer);
            return actor.SendRawFrameAsync(frameBytes, cancellationToken);
        }

        return Task.FromException(new InvalidOperationException($"Channel '{channelId}' is not connected."));
    }

    public Task SendP2pAnswerAsync(string channelId, P2pAnswerPayload answer, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentNullException.ThrowIfNull(answer);

        if (_actors.TryGetValue(channelId, out var actor))
        {
            var frameBytes = P2pDirectSignalingCodec.EncodeAnswerFrame(WireFrameCodec.Default, answer);
            return actor.SendRawFrameAsync(frameBytes, cancellationToken);
        }

        return Task.FromException(new InvalidOperationException($"Channel '{channelId}' is not connected."));
    }

    public Task SendP2pIceAsync(string channelId, P2pIcePayload ice, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentNullException.ThrowIfNull(ice);

        if (_actors.TryGetValue(channelId, out var actor))
        {
            var frameBytes = P2pDirectSignalingCodec.EncodeIceFrame(WireFrameCodec.Default, ice);
            return actor.SendRawFrameAsync(frameBytes, cancellationToken);
        }

        return Task.FromException(new InvalidOperationException($"Channel '{channelId}' is not connected."));
    }

    public Task SendWireFrameAsync(string channelId, byte[] frameBytes, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(channelId);
        ArgumentNullException.ThrowIfNull(frameBytes);

        if (_actors.TryGetValue(channelId, out var actor))
        {
            return actor.SendRawFrameAsync(frameBytes, cancellationToken);
        }

        return Task.FromException(new InvalidOperationException($"Channel '{channelId}' is not connected."));
    }

    public bool TryGetChannelState(string channelId, out WsConnectionState state)
    {
        if (_actors.TryGetValue(channelId, out var actor))
        {
            state = actor.ConnectionState;
            return true;
        }

        state = WsConnectionState.Disconnected;
        return false;
    }

    internal bool TryGetChannelDiagnostics(string channelId, out WsConnectionState state, out int reconnectAttempt)
    {
        if (_actors.TryGetValue(channelId, out var actor))
        {
            state = actor.ConnectionState;
            reconnectAttempt = actor.ReconnectAttempt;
            return true;
        }

        state = WsConnectionState.Disconnected;
        reconnectAttempt = 0;
        return false;
    }

    private Task PublishOutboxUpdatedAsync(OutboxEntry entry)
    {
        var payload = new OutboxUpdatedEventPayload
        {
            LocalId = entry.LocalId,
            ChannelId = entry.ChannelId,
            ConversationId = entry.ConversationId,
            ClientMsgId = entry.ClientMsgId,
            State = entry.State.ToString().ToLowerInvariant(),
            ServerMessageId = entry.ServerMessageId,
            ServerSeq = entry.ServerSeq,
            ErrorCode = entry.ErrorCode,
            ErrorMessage = entry.ErrorMessage,
        };
        var elem = JsonSerializer.SerializeToElement(payload, DaemonJsonContext.Default.OutboxUpdatedEventPayload);
        return _wsHub.PublishAsync(LocalWsEventTypeValues.OutboxUpdated, entry.ChannelId, elem);
    }

    public async ValueTask DisposeAsync()
    {
        await _rootCts.CancelAsync().ConfigureAwait(false);
        foreach (var (_, actor) in _actors)
        {
            await actor.DisposeAsync().ConfigureAwait(false);
        }

        _actors.Clear();
        _rootCts.Dispose();
        if (_ownsHttpClient)
        {
            _httpClient.Dispose();
        }
    }

    private sealed class ChannelActor : IAsyncDisposable
    {
        private readonly SqliteClientCacheStore _cacheStore;
        private readonly SqliteOutboxStore _outboxStore;
        private readonly LocalWsHub _wsHub;
        private readonly DaemonOptions _options;
        private readonly HttpClient _httpClient;
        private readonly Func<CoreBridgeService?> _getCoreBridge;
        private readonly Func<P2pTransferService?> _getP2pService;
        private readonly ReconnectPolicy _reconnectPolicy;
        private readonly TimeSpan _tickInterval;

        private readonly Channel<ActorCommand> _mailbox = Channel.CreateUnbounded<ActorCommand>(new UnboundedChannelOptions
        {
            SingleReader = true,
            SingleWriter = false,
        });

        private CachedEndpointRecord _endpoint;
        private WsReconnectClient? _wsClient;
        private BufferedTransport? _bufferedTransport;
        private Task? _runTask;
        private CancellationTokenSource? _actorCts;
        private volatile WsConnectionState _connectionState = WsConnectionState.Disconnected;
        private volatile int _reconnectAttempt;

        private abstract record ActorCommand;
        private sealed record UpdateEndpointCommand(CachedEndpointRecord Endpoint) : ActorCommand;
        private sealed record SendImCommand(ImSendPayload Payload, TaskCompletionSource<OutboxEntry> Completion) : ActorCommand;
        private sealed record SendRawFrameCommand(byte[] FrameBytes, TaskCompletionSource Completion) : ActorCommand;
        private sealed record InboundReadyCommand() : ActorCommand;
        private sealed record TickCommand() : ActorCommand;
        private sealed record GapPageCommand(string ConversationId, CancellationToken ConnectionToken) : ActorCommand;
        private sealed record GapPageReceivedCommand(string ConversationId, long AfterSeq, MessagesPageResponse? Page, CancellationToken ConnectionToken) : ActorCommand;
        private readonly Dictionary<string, long> _gapTargets = new(StringComparer.Ordinal);
        private readonly Dictionary<string, Task> _gapFetchTasks = new(StringComparer.Ordinal);

        public ChannelActor(
            CachedEndpointRecord endpoint,
            SqliteClientCacheStore cacheStore,
            SqliteOutboxStore outboxStore,
            LocalWsHub wsHub,
            DaemonOptions options,
            HttpClient httpClient,
            Func<CoreBridgeService?> getCoreBridge,
            Func<P2pTransferService?> getP2pService,
            ReconnectPolicy? reconnectPolicy = null,
            TimeSpan? tickInterval = null)
        {
            _endpoint = endpoint;
            _cacheStore = cacheStore;
            _outboxStore = outboxStore;
            _wsHub = wsHub;
            _options = options;
            _httpClient = httpClient;
            _getCoreBridge = getCoreBridge;
            _getP2pService = getP2pService;
            _reconnectPolicy = reconnectPolicy ?? new ReconnectPolicy();
            _tickInterval = tickInterval ?? TimeSpan.FromSeconds(5);
        }

        public WsConnectionState ConnectionState => _connectionState;
        public int ReconnectAttempt => _reconnectAttempt;

        public Task StartAsync(CancellationToken rootToken)
        {
            _actorCts = CancellationTokenSource.CreateLinkedTokenSource(rootToken);
            _runTask = Task.Run(() => RunActorLoopAsync(_actorCts.Token), _actorCts.Token);
            return Task.CompletedTask;
        }

        public Task UpdateEndpointAsync(CachedEndpointRecord endpoint, CancellationToken ct)
            => _mailbox.Writer.WriteAsync(new UpdateEndpointCommand(endpoint), ct).AsTask();

        public async Task<OutboxEntry> SendImAsync(ImSendPayload payload, CancellationToken ct)
        {
            var tcs = new TaskCompletionSource<OutboxEntry>(TaskCreationOptions.RunContinuationsAsynchronously);
            await _mailbox.Writer.WriteAsync(new SendImCommand(payload, tcs), ct).ConfigureAwait(false);
            return await tcs.Task.WaitAsync(ct).ConfigureAwait(false);
        }

        public async Task SendRawFrameAsync(byte[] frameBytes, CancellationToken ct)
        {
            if (_connectionState != WsConnectionState.Connected)
                throw new InvalidOperationException($"Channel '{_endpoint.ChannelId}' is not connected.");
            var tcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
            await _mailbox.Writer.WriteAsync(new SendRawFrameCommand(frameBytes, tcs), ct).ConfigureAwait(false);
            await tcs.Task.WaitAsync(ct).ConfigureAwait(false);
        }

        private async Task RunActorLoopAsync(CancellationToken ct)
        {
            // Seed SeqGapSyncEngine and OutboxStateMachine from SQLite cache.
            var gapSync = new SeqGapSyncEngine();
            var cursors = await _cacheStore.GetSyncCursorsAsync(_endpoint.ChannelId, ct).ConfigureAwait(false);
            foreach (var cursor in cursors)
            {
                gapSync.SeedConversationCursor(cursor.ConversationId, cursor.AfterSeq);
            }

            var execCursor = await _cacheStore.GetExecCursorAsync(_endpoint.ChannelId, ct).ConfigureAwait(false);
            gapSync.SetExecCursor(execCursor);

            var pendingOutbox = await _outboxStore.GetPendingAsync(_endpoint.ChannelId, ct).ConfigureAwait(false);
            var outbox = new OutboxStateMachine(pendingOutbox);
            var stateMachine = new WsReconnectStateMachine(WireFrameCodec.Default, _reconnectPolicy, gapSync, outbox);

            using var tickTimer = new PeriodicTimer(_tickInterval);
            _ = Task.Run(async () =>
            {
                try
                {
                    while (await tickTimer.WaitForNextTickAsync(ct).ConfigureAwait(false))
                    {
                        await _mailbox.Writer.WriteAsync(new TickCommand(), ct).ConfigureAwait(false);
                    }
                }
                catch (OperationCanceledException)
                {
                }
            }, ct);

            while (!ct.IsCancellationRequested)
            {
                if (!CanConnect(_endpoint))
                {
                    _connectionState = WsConnectionState.Disconnected;
                    _reconnectAttempt = stateMachine.ReconnectAttempt;
                    await DrainCommandsOfflineAsync(stateMachine, ct).ConfigureAwait(false);
                    continue;
                }

                using var connCts = CancellationTokenSource.CreateLinkedTokenSource(ct);
                var rawTransport = new ClientWebSocketTransport(_endpoint.ChannelTicketJwt);
                var buffered = new BufferedTransport(rawTransport, () => _mailbox.Writer.TryWrite(new InboundReadyCommand()));
                var wsClient = new WsReconnectClient(buffered, WireFrameCodec.Default, stateMachine, outboxStore: _outboxStore);
                _bufferedTransport = buffered;
                _wsClient = wsClient;

                TimeSpan? reconnectDelay = null;
                var reconnectForEndpointChange = false;
                var authenticated = false;
                Task? connectTask = null;

                try
                {
                    var wsUri = BuildWsUri(_endpoint.EndpointUrl, _endpoint.ChannelId);
                    var helloOptions = new WsHelloOptions
                    {
                        Token = _endpoint.ChannelTicketJwt ?? string.Empty,
                        ClientKind = _options.ClientKind,
                        DeviceId = _options.DeviceId,
                        DeviceRole = DeviceRoleValues.Worker,
                        WorkerCapabilities = BuildWorkerCapabilities(),
                    };

                    stateMachine.BeginConnect();
                    _connectionState = stateMachine.State;
                    _reconnectAttempt = stateMachine.ReconnectAttempt;

                    // Pre-connect TCP/WS while keeping the mailbox responsive so offline SendImCommands never stall.
                    connectTask = buffered.PreConnectAsync(wsUri, connCts.Token).AsTask();
                    using var preConnectWaitCts = CancellationTokenSource.CreateLinkedTokenSource(connCts.Token);
                    Task<bool>? waitReadTask = null;
                    try
                    {
                        while (!connectTask.IsCompleted && !connCts.IsCancellationRequested)
                        {
                            waitReadTask ??= _mailbox.Reader.WaitToReadAsync(preConnectWaitCts.Token).AsTask();
                            var completed = await Task.WhenAny(connectTask, waitReadTask).ConfigureAwait(false);
                            if (completed != waitReadTask)
                            {
                                break;
                            }

                            bool canRead;
                            try
                            {
                                canRead = await waitReadTask.ConfigureAwait(false);
                            }
                            finally
                            {
                                waitReadTask = null;
                            }

                            if (!canRead || connectTask.IsCompleted)
                            {
                                break;
                            }

                            while (_mailbox.Reader.TryRead(out var pendingCmd))
                            {
                                if (pendingCmd is UpdateEndpointCommand upd)
                                {
                                    var changed =
                                        !string.Equals(_endpoint.EndpointUrl, upd.Endpoint.EndpointUrl, StringComparison.Ordinal) ||
                                        !string.Equals(_endpoint.ChannelTicketJwt, upd.Endpoint.ChannelTicketJwt, StringComparison.Ordinal);
                                    _endpoint = upd.Endpoint;
                                    if (changed)
                                    {
                                        reconnectForEndpointChange = true;
                                        await connCts.CancelAsync().ConfigureAwait(false);
                                        break;
                                    }
                                }
                                else
                                {
                                    await HandleOfflineCommandAsync(pendingCmd, stateMachine, ct).ConfigureAwait(false);
                                }
                            }
                        }
                    }
                    finally
                    {
                        await preConnectWaitCts.CancelAsync().ConfigureAwait(false);
                        if (waitReadTask is not null)
                        {
                            try
                            {
                                await waitReadTask.ConfigureAwait(false);
                            }
                            catch (OperationCanceledException)
                            {
                            }
                        }
                    }

                    await connectTask.ConfigureAwait(false);

                    _connectionState = WsConnectionState.Authenticating;
                    _reconnectAttempt = stateMachine.ReconnectAttempt;
                    var authResult = await wsClient.ConnectAndAuthenticateAsync(wsUri, helloOptions, connCts.Token).ConfigureAwait(false);
                    _connectionState = stateMachine.State;
                    _reconnectAttempt = stateMachine.ReconnectAttempt;
                    authenticated = authResult.HelloOk is not null;
                    var handshake = authResult.HelloOk is { } helloOk
                        ? new WireEnvelope
                        {
                            Op = WireOp.CtrlHelloOk,
                            Data = JsonSerializer.SerializeToElement(helloOk, DenvJsonContext.Default.CtrlHelloOkPayload),
                        }
                        : new WireEnvelope
                        {
                            Op = WireOp.CtrlError,
                            Data = JsonSerializer.SerializeToElement(authResult.AuthError!, DenvJsonContext.Default.ProblemDetails),
                        };
                    await _wsHub.PublishAsync(
                        LocalWsEventTypeValues.ChannelWireEvent,
                        _endpoint.ChannelId,
                        JsonSerializer.SerializeToElement(handshake, DaemonJsonContext.Default.WireEnvelope)).ConfigureAwait(false);

                    if (authResult.AuthError is not null)
                    {
                        reconnectDelay = authResult.ReconnectDelay ?? TimeSpan.FromSeconds(2);
                    }
                    else
                    {
                        // Replay state is durable before WsReconnectClient transmits it; fetch seq gaps next.
                        if (authResult.HelloGapPlan is { ConversationGaps.Count: > 0 } plan)
                        {
                            await FetchAndApplyGapsAsync(plan, stateMachine.GapSync, connCts.Token).ConfigureAwait(false);
                        }

                        while (wsClient.HasPendingFrames && stateMachine.State == WsConnectionState.Connected)
                        {
                            var inbound = await wsClient.ReceiveNextAsync(connCts.Token).ConfigureAwait(false);
                            if (inbound is not null)
                                await HandleInboundResultAsync(inbound, stateMachine.GapSync, buffered, connCts.Token).ConfigureAwait(false);
                        }

                        buffered.StartPump(connCts.Token);

                        // Single-writer actor message loop while connected.
                        while (!connCts.IsCancellationRequested && stateMachine.State == WsConnectionState.Connected)
                        {
                            var cmd = await _mailbox.Reader.ReadAsync(connCts.Token).ConfigureAwait(false);
                            switch (cmd)
                            {
                                case UpdateEndpointCommand upd:
                                    var changed =
                                        !string.Equals(_endpoint.EndpointUrl, upd.Endpoint.EndpointUrl, StringComparison.Ordinal) ||
                                        !string.Equals(_endpoint.ChannelTicketJwt, upd.Endpoint.ChannelTicketJwt, StringComparison.Ordinal);
                                    _endpoint = upd.Endpoint;
                                    if (changed)
                                    {
                                        reconnectForEndpointChange = true;
                                        await connCts.CancelAsync().ConfigureAwait(false);
                                    }
                                    break;

                                case SendImCommand sendIm:
                                    var sendDelay = await HandleOnlineSendImAsync(wsClient, sendIm, connCts.Token).ConfigureAwait(false);
                                    if (sendDelay is not null)
                                    {
                                        reconnectDelay = sendDelay;
                                    }
                                    _connectionState = stateMachine.State;
                                    _reconnectAttempt = stateMachine.ReconnectAttempt;
                                    break;

                                case SendRawFrameCommand rawCmd:
                                    try
                                    {
                                        await buffered.SendBinaryAsync(rawCmd.FrameBytes, connCts.Token).ConfigureAwait(false);
                                        rawCmd.Completion.TrySetResult();
                                    }
                                    catch (Exception ex)
                                    {
                                        rawCmd.Completion.TrySetException(ex);
                                        if (ex is System.Net.WebSockets.WebSocketException or IOException)
                                        {
                                            if (stateMachine.State == WsConnectionState.Connected)
                                            {
                                                var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
                                                reconnectDelay = stateMachine.OnTransportDisconnected(nowMs, ex.Message);
                                            }
                                            _connectionState = stateMachine.State;
                                            _reconnectAttempt = stateMachine.ReconnectAttempt;
                                        }
                                    }
                                    break;

                                case InboundReadyCommand:
                                    while ((buffered.HasBufferedInput || wsClient.HasPendingFrames) && stateMachine.State == WsConnectionState.Connected)
                                    {
                                        var inbound = await wsClient.ReceiveNextAsync(connCts.Token).ConfigureAwait(false);
                                        if (inbound is null)
                                        {
                                            reconnectDelay ??= stateMachine.Policy.GetReconnectDelay(Math.Max(0, stateMachine.ReconnectAttempt - 1));
                                            break;
                                        }

                                        await HandleInboundResultAsync(inbound, stateMachine.GapSync, buffered, connCts.Token).ConfigureAwait(false);
                                    }
                                    _connectionState = stateMachine.State;
                                    _reconnectAttempt = stateMachine.ReconnectAttempt;
                                    break;

                                case GapPageCommand gapPage when !gapPage.ConnectionToken.IsCancellationRequested:
                                    StartGapPage(gapPage.ConversationId, stateMachine.GapSync, gapPage.ConnectionToken);
                                    break;

                                case GapPageReceivedCommand pageReceived when !pageReceived.ConnectionToken.IsCancellationRequested:
                                    await ApplyGapPageAsync(pageReceived, stateMachine).ConfigureAwait(false);
                                    break;

                                case TickCommand:
                                    var tick = await wsClient.TickAsync(connCts.Token).ConfigureAwait(false);
                                    _connectionState = stateMachine.State;
                                    _reconnectAttempt = stateMachine.ReconnectAttempt;
                                    if (tick.ReconnectDelay is not null)
                                    {
                                        reconnectDelay = tick.ReconnectDelay;
                                        await connCts.CancelAsync().ConfigureAwait(false);
                                    }
                                    break;
                            }
                        }
                    }
                }
                catch (OperationCanceledException) when (ct.IsCancellationRequested)
                {
                    break;
                }
                catch (OperationCanceledException) when (reconnectForEndpointChange)
                {
                }
                catch (Exception)
                {
                    if (stateMachine.State is WsConnectionState.Connected or WsConnectionState.Connecting or WsConnectionState.Authenticating)
                    {
                        var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
                        reconnectDelay = stateMachine.OnTransportDisconnected(nowMs, "channel connection interrupted");
                    }
                    else
                    {
                        reconnectDelay ??= stateMachine.Policy.GetReconnectDelay(Math.Max(0, stateMachine.ReconnectAttempt - 1));
                    }

                    _connectionState = stateMachine.State;
                    _reconnectAttempt = stateMachine.ReconnectAttempt;
                }
                finally
                {
                    _wsClient = null;
                    _bufferedTransport = null;
                    _gapTargets.Clear();
                    await connCts.CancelAsync().ConfigureAwait(false);
                    await Task.WhenAll(_gapFetchTasks.Values).ConfigureAwait(false);
                    _gapFetchTasks.Clear();
                    if (connectTask is not null)
                    {
                        try
                        {
                            await connectTask.ConfigureAwait(false);
                        }
                        catch (Exception)
                        {
                        }
                    }
                    await buffered.DisposeAsync().ConfigureAwait(false);
                    if (authenticated)
                    {
                        var disconnected = new WireEnvelope
                        {
                            Op = "ctrl.disconnected",
                            Data = JsonSerializer.SerializeToElement(new ProblemDetails
                            {
                                Code = "transport_disconnected",
                                Message = reconnectForEndpointChange ? "endpoint updated" : stateMachine.LastDisconnectReason ?? "transport disconnected",
                                RequestId = string.Empty,
                                Status = 503,
                            }, DenvJsonContext.Default.ProblemDetails),
                        };
                        await _wsHub.PublishAsync(LocalWsEventTypeValues.ChannelWireEvent, _endpoint.ChannelId,
                            JsonSerializer.SerializeToElement(disconnected, DaemonJsonContext.Default.WireEnvelope)).ConfigureAwait(false);
                    }
                }

                if (ct.IsCancellationRequested)
                {
                    break;
                }

                if (reconnectForEndpointChange)
                {
                    stateMachine.Disconnect(DateTimeOffset.UtcNow.ToUnixTimeMilliseconds());
                    _connectionState = stateMachine.State;
                    _reconnectAttempt = stateMachine.ReconnectAttempt;
                    await PersistOutboxChangesAsync(stateMachine.Outbox, ct).ConfigureAwait(false);
                    continue;
                }

                if (stateMachine.State == WsConnectionState.Reconnecting)
                {
                    _connectionState = stateMachine.State;
                    _reconnectAttempt = stateMachine.ReconnectAttempt;
                    await PersistOutboxChangesAsync(stateMachine.Outbox, ct).ConfigureAwait(false);
                    var waitDelay = reconnectDelay ?? stateMachine.Policy.GetReconnectDelay(Math.Max(0, stateMachine.ReconnectAttempt - 1));
                    await WaitDelayWithOfflineCommandsAsync(waitDelay, stateMachine, ct).ConfigureAwait(false);
                }
            }
        }

        private async Task<TimeSpan?> HandleOnlineSendImAsync(
            WsReconnectClient wsClient,
            SendImCommand cmd,
            CancellationToken ct)
        {
            try
            {
                var item = await wsClient.SendImAsync(_endpoint.ChannelId, cmd.Payload, ct).ConfigureAwait(false);
                await PublishOutboxEventAsync(item.Entry).ConfigureAwait(false);
                cmd.Completion.TrySetResult(item.Entry);
                return null;
            }
            catch (Exception ex) when (ex is not OperationCanceledException)
            {
                var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
                var delay = wsClient.StateMachine.State == WsConnectionState.Reconnecting
                    ? wsClient.StateMachine.Policy.GetReconnectDelay(Math.Max(0, wsClient.StateMachine.ReconnectAttempt - 1))
                    : wsClient.StateMachine.OnTransportDisconnected(nowMs, ex.Message);
                var existing = wsClient.StateMachine.Outbox.GetByClientMsgId(cmd.Payload.ConversationId, cmd.Payload.ClientMsgId);
                if (existing is not null)
                {
                    try
                    {
                        await PersistOutboxChangesAsync(wsClient.StateMachine.Outbox, ct).ConfigureAwait(false);
                        await PublishOutboxEventAsync(existing).ConfigureAwait(false);
                        cmd.Completion.TrySetResult(existing);
                    }
                    catch (Exception persistenceError)
                    {
                        cmd.Completion.TrySetException(persistenceError);
                        throw;
                    }
                }
                else
                {
                    cmd.Completion.TrySetException(ex);
                }

                return delay;
            }
        }

        private async Task HandleInboundResultAsync(
            WsInboundResult inbound,
            SeqGapSyncEngine gapSync,
            BufferedTransport transport,
            CancellationToken ct)
        {
            if (inbound.ImEventResult is { AppliedEvents.Count: > 0 } imResult)
            {
                foreach (var applied in imResult.AppliedEvents)
                {
                    if (applied.Message is not null)
                    {
                        await _cacheStore.UpsertMessageAsync(applied.Message, ct).ConfigureAwait(false);
                        await _cacheStore.SetConversationSeqAsync(_endpoint.ChannelId, applied.ConversationId, applied.Seq, ct).ConfigureAwait(false);
                    }
                }
            }

            if (inbound.ImEventResult?.GapRequest is { } gap)
            {
                await FetchAndApplyConversationGapAsync(gap, gapSync, ct).ConfigureAwait(false);
            }

            if (inbound.ReconciledOutboxEntry is { } outboxEntry)
            {
                await PublishOutboxEventAsync(outboxEntry).ConfigureAwait(false);
            }

            if (inbound.UnhandledEnvelope is { } envelope && inbound.ImEventResult is null)
            {
                var payloadJson = JsonSerializer.SerializeToElement(envelope, DaemonJsonContext.Default.WireEnvelope);
                await _wsHub.PublishAsync(LocalWsEventTypeValues.ChannelWireEvent, _endpoint.ChannelId, payloadJson).ConfigureAwait(false);

                await DispatchEnvelopeAsync(envelope, transport, ct).ConfigureAwait(false);
            }
            else if (inbound.ImEventResult is { AppliedEvents.Count: > 0 })
            {
                foreach (var ev in inbound.ImEventResult.AppliedEvents)
                {
                    var wire = new WireEnvelope
                    {
                        Op = WireOp.ImEvent,
                        Data = JsonSerializer.SerializeToElement(ev, DenvJsonContext.Default.ImEventPayload),
                    };
                    var payloadJson = JsonSerializer.SerializeToElement(wire, DaemonJsonContext.Default.WireEnvelope);
                    await _wsHub.PublishAsync(LocalWsEventTypeValues.ChannelWireEvent, _endpoint.ChannelId, payloadJson).ConfigureAwait(false);
                }
            }
        }

        private async Task DispatchEnvelopeAsync(WireEnvelope envelope, BufferedTransport transport, CancellationToken ct)
        {
            switch (envelope.Op)
            {
                case WireOp.P2pOffer:
                    if (_getP2pService() is { } p2pForOffer)
                    {
                        P2pOfferPayload? offer = null;
                        try
                        {
                            offer = WireJsonCodec.DecodeEnvelopeData(envelope, DenvJsonContext.Default.P2pOfferPayload);
                            await p2pForOffer.HandleP2pOfferAsync(
                                _endpoint.ChannelId,
                                offer,
                                ct,
                                directAnswerSender: (answer, token) =>
                                    transport.SendBinaryAsync(
                                        P2pDirectSignalingCodec.EncodeAnswerFrame(WireFrameCodec.Default, answer),
                                        token).AsTask()).ConfigureAwait(false);
                        }
                        catch (Exception ex) when (ex is ArgumentException or InvalidDataException or FormatException or JsonException or WireProtocolException or UnauthorizedAccessException or IOException)
                        {
                            await PublishP2pSignalingErrorAsync(offer?.SessionId ?? string.Empty, ex.Message).ConfigureAwait(false);
                        }
                    }
                    break;

                case WireOp.P2pAnswer:
                    if (_getP2pService() is { } p2pForAnswer)
                    {
                        P2pAnswerPayload? answer = null;
                        try
                        {
                            answer = WireJsonCodec.DecodeEnvelopeData(envelope, DenvJsonContext.Default.P2pAnswerPayload);
                            await p2pForAnswer.HandleP2pAnswerAsync(_endpoint.ChannelId, answer, ct).ConfigureAwait(false);
                        }
                        catch (Exception ex) when (ex is ArgumentException or InvalidDataException or FormatException or JsonException or WireProtocolException or UnauthorizedAccessException or KeyNotFoundException or IOException)
                        {
                            await PublishP2pSignalingErrorAsync(answer?.SessionId ?? string.Empty, ex.Message).ConfigureAwait(false);
                        }
                    }
                    break;

                case WireOp.P2pIce:
                    if (_getP2pService() is { } p2pForIce)
                    {
                        P2pIcePayload? ice = null;
                        try
                        {
                            ice = WireJsonCodec.DecodeEnvelopeData(envelope, DenvJsonContext.Default.P2pIcePayload);
                            await p2pForIce.HandleP2pIceAsync(_endpoint.ChannelId, ice, ct).ConfigureAwait(false);
                        }
                        catch (Exception ex) when (ex is ArgumentException or InvalidDataException or FormatException or JsonException or WireProtocolException or UnauthorizedAccessException or KeyNotFoundException or IOException)
                        {
                            await PublishP2pSignalingErrorAsync(ice?.SessionId ?? string.Empty, ex.Message).ConfigureAwait(false);
                        }
                    }
                    break;

                case WireOp.RtcSignal:
                    if (_getP2pService() is { } p2p)
                    {
                        RtcSignalPayload? signal = null;
                        try
                        {
                            signal = WireJsonCodec.DecodeEnvelopeData(envelope, DenvJsonContext.Default.RtcSignalPayload);
                            await p2p.HandleIncomingSignalAsync(_endpoint.ChannelId, signal, ct).ConfigureAwait(false);
                        }
                        catch (Exception ex) when (ex is ArgumentException or InvalidDataException or FormatException or JsonException or WireProtocolException or IOException or OverflowException)
                        {
                            var progress = new P2pProgressEventPayload
                            {
                                TransferId = signal?.FileOffer?.TransferId ?? signal?.SessionRef ?? string.Empty,
                                Status = P2pTransferStatusValues.Failed,
                                FileName = signal?.FileOffer?.FileName ?? string.Empty,
                                CompletedChunks = 0,
                                ChunkCount = signal?.FileOffer?.ChunkCount ?? 0,
                                SizeBytes = signal?.FileOffer?.SizeBytes ?? 0,
                                Error = ex.Message,
                            };
                            var elem = JsonSerializer.SerializeToElement(progress, DaemonJsonContext.Default.P2pProgressEventPayload);
                            await _wsHub.PublishAsync(LocalWsEventTypeValues.P2pProgress, _endpoint.ChannelId, elem).ConfigureAwait(false);
                        }
                    }
                    break;
            }
        }

        private Task PublishP2pSignalingErrorAsync(string sessionId, string errorMessage)
        {
            var progress = new P2pProgressEventPayload
            {
                TransferId = sessionId,
                Status = P2pTransferStatusValues.Failed,
                FileName = string.Empty,
                CompletedChunks = 0,
                ChunkCount = 0,
                SizeBytes = 0,
                Error = errorMessage,
            };
            var elem = JsonSerializer.SerializeToElement(progress, DaemonJsonContext.Default.P2pProgressEventPayload);
            return _wsHub.PublishAsync(LocalWsEventTypeValues.P2pProgress, _endpoint.ChannelId, elem);
        }

        private async Task FetchAndApplyGapsAsync(CtrlHelloGapPlan plan, SeqGapSyncEngine gapSync, CancellationToken ct)
        {
            foreach (var gap in plan.ConversationGaps)
            {
                await FetchAndApplyConversationGapAsync(gap, gapSync, ct).ConfigureAwait(false);
            }
        }

        private Task FetchAndApplyConversationGapAsync(GapSyncRequest gap, SeqGapSyncEngine gapSync, CancellationToken ct)
        {
            if (gapSync.GetLocalSeq(gap.ConversationId) >= gap.TargetSeq) return Task.CompletedTask;
            if (_gapTargets.TryGetValue(gap.ConversationId, out var target))
                _gapTargets[gap.ConversationId] = Math.Max(target, gap.TargetSeq);
            else
            {
                _gapTargets[gap.ConversationId] = gap.TargetSeq;
                _mailbox.Writer.TryWrite(new GapPageCommand(gap.ConversationId, ct));
            }
            return Task.CompletedTask;
        }

        private void StartGapPage(string conversationId, SeqGapSyncEngine gapSync, CancellationToken ct)
        {
            if (!_gapTargets.TryGetValue(conversationId, out var target)) return;
            var afterSeq = gapSync.GetLocalSeq(conversationId);
            if (afterSeq >= target)
            {
                _gapTargets.Remove(conversationId);
                return;
            }
            _gapFetchTasks[conversationId] = FetchGapPageAsync(conversationId, afterSeq, _endpoint, ct);
        }

        private async Task FetchGapPageAsync(string conversationId, long afterSeq, CachedEndpointRecord endpoint, CancellationToken ct)
        {
            MessagesPageResponse? page = null;
            try
            {
                var baseUrl = endpoint.EndpointUrl.TrimEnd('/');
                var url = $"{baseUrl}/api/v1/conversations/{Uri.EscapeDataString(conversationId)}/messages?after_seq={afterSeq}&limit=200";
                using var req = new HttpRequestMessage(HttpMethod.Get, url);
                if (!string.IsNullOrEmpty(endpoint.ChannelTicketJwt))
                    req.Headers.Authorization = new AuthenticationHeaderValue("Bearer", endpoint.ChannelTicketJwt);
                using var resp = await _httpClient.SendAsync(req, ct).ConfigureAwait(false);
                if (resp.IsSuccessStatusCode)
                {
                    var json = await resp.Content.ReadAsStringAsync(ct).ConfigureAwait(false);
                    page = JsonSerializer.Deserialize(json, DenvJsonContext.Default.MessagesPageResponse);
                }
            }
            catch (OperationCanceledException) when (ct.IsCancellationRequested)
            {
                return;
            }
            catch (Exception ex) when (ex is HttpRequestException or OperationCanceledException or JsonException or IOException)
            {
            }
            _mailbox.Writer.TryWrite(new GapPageReceivedCommand(conversationId, afterSeq, page, ct));
        }

        private async Task ApplyGapPageAsync(GapPageReceivedCommand received, WsReconnectStateMachine stateMachine)
        {
            var conversationId = received.ConversationId;
            var ct = received.ConnectionToken;
            _gapFetchTasks.Remove(conversationId);
            if (!_gapTargets.ContainsKey(conversationId)) return;
            var gapSync = stateMachine.GapSync;
            if (received.Page is not { Items.Count: > 0 } page)
            {
                _gapTargets.Remove(conversationId);
                return;
            }
            var applied = gapSync.ApplyGapFillMessages(conversationId, page.Items, _endpoint.ChannelId);
            foreach (var ev in applied)
            {
                if (ev.Message is not null)
                    await _cacheStore.UpsertMessageAsync(ev.Message, ct).ConfigureAwait(false);
                if (stateMachine.Outbox.OnImEventReceived(ev, DateTimeOffset.UtcNow.ToUnixTimeMilliseconds()) is { } reconciled)
                {
                    await PersistOutboxChangesAsync(stateMachine.Outbox, ct).ConfigureAwait(false);
                    await PublishOutboxEventAsync(reconciled).ConfigureAwait(false);
                }
                var wire = new WireEnvelope
                {
                    Op = WireOp.ImEvent,
                    Data = JsonSerializer.SerializeToElement(ev, DenvJsonContext.Default.ImEventPayload),
                };
                await _wsHub.PublishAsync(LocalWsEventTypeValues.ChannelWireEvent, _endpoint.ChannelId,
                    JsonSerializer.SerializeToElement(wire, DaemonJsonContext.Default.WireEnvelope)).ConfigureAwait(false);
            }
            var cursor = gapSync.GetLocalSeq(conversationId);
            await _cacheStore.SetConversationSeqAsync(_endpoint.ChannelId, conversationId, cursor, ct).ConfigureAwait(false);
            await PersistOutboxChangesAsync(stateMachine.Outbox, ct).ConfigureAwait(false);
            if (cursor > received.AfterSeq && cursor < _gapTargets[conversationId] && page.HasMore)
                _mailbox.Writer.TryWrite(new GapPageCommand(conversationId, ct));
            else
                _gapTargets.Remove(conversationId);
        }

        private async Task DrainCommandsOfflineAsync(WsReconnectStateMachine sm, CancellationToken ct)
        {
            var cmd = await _mailbox.Reader.ReadAsync(ct).ConfigureAwait(false);
            await HandleOfflineCommandAsync(cmd, sm, ct).ConfigureAwait(false);
        }

        private async Task WaitDelayWithOfflineCommandsAsync(TimeSpan delay, WsReconnectStateMachine sm, CancellationToken ct)
        {
            using var delayCts = CancellationTokenSource.CreateLinkedTokenSource(ct);
            delayCts.CancelAfter(delay);
            while (!delayCts.IsCancellationRequested)
            {
                try
                {
                    var cmd = await _mailbox.Reader.ReadAsync(delayCts.Token).ConfigureAwait(false);
                    var endpointChanged = await HandleOfflineCommandAsync(cmd, sm, ct).ConfigureAwait(false);
                    if (endpointChanged)
                    {
                        break;
                    }
                }
                catch (OperationCanceledException) when (!ct.IsCancellationRequested)
                {
                    break;
                }
            }
        }

        private async Task<bool> HandleOfflineCommandAsync(ActorCommand cmd, WsReconnectStateMachine sm, CancellationToken ct)
        {
            switch (cmd)
            {
                case UpdateEndpointCommand upd:
                    var changed =
                        !string.Equals(_endpoint.EndpointUrl, upd.Endpoint.EndpointUrl, StringComparison.Ordinal) ||
                        !string.Equals(_endpoint.ChannelTicketJwt, upd.Endpoint.ChannelTicketJwt, StringComparison.Ordinal);
                    _endpoint = upd.Endpoint;
                    return changed;

                case SendImCommand sendIm:
                    var existing = sm.Outbox.GetByClientMsgId(sendIm.Payload.ConversationId, sendIm.Payload.ClientMsgId)
                        ?? await _outboxStore.GetByClientMsgIdAsync(sendIm.Payload.ConversationId, sendIm.Payload.ClientMsgId, ct).ConfigureAwait(false);
                    if (existing is not null)
                    {
                        sendIm.Completion.TrySetResult(existing);
                        return false;
                    }
                    var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
                    var item = sm.Outbox.Enqueue(_endpoint.ChannelId, sendIm.Payload, nowMs);
                    sm.Outbox.OnTransportDisconnected(nowMs);
                    var persisted = sm.Outbox.GetByLocalId(item.Entry.LocalId) ?? (item.Entry with { State = OutboxState.Uncertain });
                    await PersistOutboxChangesAsync(sm.Outbox, ct).ConfigureAwait(false);
                    await PublishOutboxEventAsync(persisted).ConfigureAwait(false);
                    sendIm.Completion.TrySetResult(persisted);
                    return false;

                case SendRawFrameCommand rawCmd:
                    rawCmd.Completion.TrySetException(new InvalidOperationException($"Channel '{_endpoint.ChannelId}' is not connected."));
                    return false;
            }

            return false;
        }

        private Task PersistOutboxChangesAsync(OutboxStateMachine outbox, CancellationToken ct)
            => outbox.PersistChangesAsync(_outboxStore.EnqueueAsync, ct).AsTask();

        private Task PublishOutboxEventAsync(OutboxEntry entry)
        {
            var payload = new OutboxUpdatedEventPayload
            {
                LocalId = entry.LocalId,
                ChannelId = entry.ChannelId,
                ConversationId = entry.ConversationId,
                ClientMsgId = entry.ClientMsgId,
                State = entry.State.ToString().ToLowerInvariant(),
                ServerMessageId = entry.ServerMessageId,
                ServerSeq = entry.ServerSeq,
                ErrorCode = entry.ErrorCode,
                ErrorMessage = entry.ErrorMessage,
            };
            var elem = JsonSerializer.SerializeToElement(payload, DaemonJsonContext.Default.OutboxUpdatedEventPayload);
            return _wsHub.PublishAsync(LocalWsEventTypeValues.OutboxUpdated, entry.ChannelId, elem);
        }

        private static bool CanConnect(CachedEndpointRecord endpoint)
            => !string.IsNullOrWhiteSpace(endpoint.EndpointUrl) &&
               Uri.TryCreate(endpoint.EndpointUrl, UriKind.Absolute, out var uri) &&
               (uri.Scheme is "http" or "https" or "ws" or "wss");

        private static Uri BuildWsUri(string endpointUrl, string channelId)
        {
            var builder = new UriBuilder(endpointUrl);
            builder.Scheme = builder.Scheme.ToLowerInvariant() switch
            {
                "https" => "wss",
                "http" => "ws",
                var s => s,
            };
            var path = builder.Path.TrimEnd('/');
            if (!path.EndsWith(ApiRoute.WireWs, StringComparison.OrdinalIgnoreCase))
            {
                builder.Path = $"{path}{ApiRoute.WireWs}";
            }

            var query = System.Web.HttpUtility.ParseQueryString(builder.Query);
            query["channel_id"] = channelId;
            builder.Query = query.ToString();
            return builder.Uri;
        }

        private WorkerCapabilitiesDto BuildWorkerCapabilities()
        {
            var os = OperatingSystem.IsWindows() ? "windows" : OperatingSystem.IsMacOS() ? "macos" : "linux";
            var arch = RuntimeInformation.OSArchitecture.ToString().ToLowerInvariant();
            return new WorkerCapabilitiesDto
            {
                Os = os,
                Arch = arch,
                CoreAvailable = _getCoreBridge() is not null,
                Labels = ["desktop-aot"],
                Repos = [],
            };
        }

        public async ValueTask DisposeAsync()
        {
            if (_actorCts is not null)
            {
                await _actorCts.CancelAsync().ConfigureAwait(false);
            }

            _mailbox.Writer.TryComplete();
            if (_runTask is not null)
            {
                try
                {
                    await _runTask.ConfigureAwait(false);
                }
                catch (OperationCanceledException)
                {
                }
            }

            _actorCts?.Dispose();
        }
    }

    private sealed class BufferedTransport : IWebSocketTransport
    {
        private readonly ClientWebSocketTransport _inner;
        private readonly Action _onInputAvailable;
        private readonly Channel<ReadOnlyMemory<byte>?> _inbound = Channel.CreateUnbounded<ReadOnlyMemory<byte>?>(new UnboundedChannelOptions
        {
            SingleReader = true,
            SingleWriter = true,
        });
        private readonly Queue<ReadOnlyMemory<byte>?> _peekBuffer = new();
        private Task? _pumpTask;

        public BufferedTransport(ClientWebSocketTransport inner, Action onInputAvailable)
        {
            _inner = inner;
            _onInputAvailable = onInputAvailable;
        }

        public WebSocketTransportState State => _inner.State;

        public bool HasBufferedInput
        {
            get
            {
                while (_inbound.Reader.TryRead(out var item))
                {
                    _peekBuffer.Enqueue(item);
                }

                return _peekBuffer.Count > 0;
            }
        }

        public ValueTask PreConnectAsync(Uri endpoint, CancellationToken cancellationToken = default)
            => _inner.ConnectAsync(endpoint, cancellationToken);

        public ValueTask ConnectAsync(Uri endpoint, CancellationToken cancellationToken = default)
            => _inner.State == WebSocketTransportState.Open
                ? ValueTask.CompletedTask
                : _inner.ConnectAsync(endpoint, cancellationToken);

        public ValueTask SendBinaryAsync(ReadOnlyMemory<byte> frameBytes, CancellationToken cancellationToken = default)
            => _inner.SendBinaryAsync(frameBytes, cancellationToken);

        public void StartPump(CancellationToken cancellationToken)
        {
            _pumpTask = Task.Run(async () =>
            {
                try
                {
                    while (!cancellationToken.IsCancellationRequested)
                    {
                        var frame = await _inner.ReceiveBinaryAsync(cancellationToken).ConfigureAwait(false);
                        await _inbound.Writer.WriteAsync(frame, cancellationToken).ConfigureAwait(false);
                        _onInputAvailable();
                        if (frame is null)
                        {
                            break;
                        }
                    }
                }
                catch (OperationCanceledException)
                {
                }
                catch
                {
                    _inbound.Writer.TryWrite(null);
                    _onInputAvailable();
                }
            }, cancellationToken);
        }

        public async ValueTask<ReadOnlyMemory<byte>?> ReceiveBinaryAsync(CancellationToken cancellationToken = default)
        {
            if (_peekBuffer.TryDequeue(out var peeked))
            {
                return peeked;
            }

            if (_pumpTask is null)
            {
                return await _inner.ReceiveBinaryAsync(cancellationToken).ConfigureAwait(false);
            }

            return await _inbound.Reader.ReadAsync(cancellationToken).ConfigureAwait(false);
        }

        public ValueTask CloseAsync(string? reason = null, CancellationToken cancellationToken = default)
            => _inner.CloseAsync(reason, cancellationToken);

        public async ValueTask DisposeAsync()
        {
            await _inner.DisposeAsync().ConfigureAwait(false);
            _inbound.Writer.TryComplete();
            if (_pumpTask is not null)
            {
                try
                {
                    await _pumpTask.ConfigureAwait(false);
                }
                catch (OperationCanceledException)
                {
                }
            }
        }
    }
}
