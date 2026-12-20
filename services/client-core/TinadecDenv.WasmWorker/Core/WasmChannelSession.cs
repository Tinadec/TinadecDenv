using System.Buffers;
using System.Text.Json;
using System.Threading.Channels;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;
using TinadecDenv.Protocol.Sync;
using TinadecDenv.WasmWorker.Core.Stores;

namespace TinadecDenv.WasmWorker.Core;

public sealed class WasmChannelSession : IAsyncDisposable
{
    private readonly IClientCacheStore _cacheStore;
    private readonly IOutboxStore _outboxStore;
    private readonly IWorkerHostBridge _bridge;
    private readonly WireFrameCodec _codec;
    private readonly Action<string, string?, JsonElement?, WorkerEventMessage?> _emitEvent;
    private readonly Channel<Func<Task>> _mailbox = Channel.CreateUnbounded<Func<Task>>(new UnboundedChannelOptions
    {
        SingleReader = true,
        SingleWriter = false,
    });
    private readonly Task _mailboxTask;
    private readonly CancellationTokenSource _cts = new();

    private CachedEndpointRecord _endpoint;
    private string _deviceId;
    private string _clientKind;
    private string _deviceRole;
    private readonly WsReconnectStateMachine _stateMachine;
    private readonly BridgeWebSocketTransport _transport;
    private readonly Dictionary<string, long> _gapTargets = new(StringComparer.Ordinal);
    private readonly Dictionary<(int Generation, string ConversationId), Task> _gapFetchTasks = new();
    private int _gapGeneration;
    private CancellationTokenSource _gapCts = new();

    public WasmChannelSession(
        CachedEndpointRecord endpoint,
        IClientCacheStore cacheStore,
        IOutboxStore outboxStore,
        IWorkerHostBridge bridge,
        SeqGapSyncEngine gapSync,
        OutboxStateMachine outbox,
        ReconnectPolicy reconnectPolicy,
        WireFrameCodec codec,
        string deviceId,
        string clientKind,
        string deviceRole,
        Action<string, string?, JsonElement?, WorkerEventMessage?> emitEvent)
    {
        _endpoint = endpoint ?? throw new ArgumentNullException(nameof(endpoint));
        _cacheStore = cacheStore ?? throw new ArgumentNullException(nameof(cacheStore));
        _outboxStore = outboxStore ?? throw new ArgumentNullException(nameof(outboxStore));
        _bridge = bridge ?? throw new ArgumentNullException(nameof(bridge));
        _codec = codec ?? throw new ArgumentNullException(nameof(codec));
        _deviceId = deviceId;
        _clientKind = clientKind;
        _deviceRole = deviceRole;
        _emitEvent = emitEvent ?? throw new ArgumentNullException(nameof(emitEvent));
        _transport = new BridgeWebSocketTransport(endpoint.ChannelId, bridge);
        _stateMachine = new WsReconnectStateMachine(codec, reconnectPolicy, gapSync, outbox);
        _mailboxTask = ProcessMailboxAsync();
    }

    public string ChannelId => _endpoint.ChannelId;
    public CachedEndpointRecord Endpoint => _endpoint;
    public WsConnectionState ConnectionState => _stateMachine.State;
    public int ReconnectAttempt => _stateMachine.ReconnectAttempt;
    public bool IsWorkerDowngraded => _stateMachine.IsWorkerDowngraded;
    public ProblemDetails? LastAuthError => _stateMachine.LastAuthError;
    public string? LastDisconnectReason => _stateMachine.LastDisconnectReason;
    public BridgeWebSocketTransport Transport => _transport;

    public Task<T> EnqueueAsync<T>(Func<Task<T>> action, CancellationToken cancellationToken = default)
    {
        var tcs = new TaskCompletionSource<T>(TaskCreationOptions.RunContinuationsAsynchronously);
        if (!_mailbox.Writer.TryWrite(async () =>
            {
                try
                {
                    var result = await action().ConfigureAwait(false);
                    tcs.TrySetResult(result);
                }
                catch (OperationCanceledException oce)
                {
                    tcs.TrySetCanceled(oce.CancellationToken);
                }
                catch (Exception ex)
                {
                    tcs.TrySetException(ex);
                }
            }))
        {
            tcs.TrySetCanceled(cancellationToken);
        }

        return tcs.Task;
    }

    public Task EnqueueAsync(Func<Task> action, CancellationToken cancellationToken = default)
        => EnqueueAsync(async () =>
        {
            await action().ConfigureAwait(false);
            return true;
        }, cancellationToken);

    private async Task ProcessMailboxAsync()
    {
        try
        {
            while (await _mailbox.Reader.WaitToReadAsync(_cts.Token).ConfigureAwait(false))
            {
                while (_mailbox.Reader.TryRead(out var work))
                {
                    await work().ConfigureAwait(false);
                }
            }
        }
        catch (OperationCanceledException)
        {
        }
    }

    public Task UpdateIdentityAsync(string deviceId, string clientKind, string deviceRole)
        => EnqueueAsync(() =>
        {
            if (!string.IsNullOrEmpty(deviceId)) _deviceId = deviceId;
            if (!string.IsNullOrEmpty(clientKind)) _clientKind = clientKind;
            if (!string.IsNullOrEmpty(deviceRole)) _deviceRole = deviceRole;
            return Task.CompletedTask;
        });

    public Task UpdateEndpointAsync(CachedEndpointRecord endpoint, bool reconnectIfChanged)
        => EnqueueAsync(async () =>
        {
            var changed =
                !string.Equals(_endpoint.EndpointUrl, endpoint.EndpointUrl, StringComparison.Ordinal) ||
                !string.Equals(_endpoint.ChannelTicketJwt, endpoint.ChannelTicketJwt, StringComparison.Ordinal);

            _endpoint = endpoint;
            await _cacheStore.UpsertEndpointAsync(endpoint, _cts.Token).ConfigureAwait(false);

            if (changed && reconnectIfChanged && _stateMachine.State != WsConnectionState.Disconnected)
            {
                var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
                _stateMachine.Disconnect(nowMs);
                ResetGapFill();
                await PersistOutboxChangesAsync().ConfigureAwait(false);
                await _transport.CloseAsync("endpoint updated", _cts.Token).ConfigureAwait(false);
                await ConnectInternalAsync().ConfigureAwait(false);
            }
        });

    public Task ConnectAsync(string? overrideEndpointUrl = null, string? overrideTicketJwt = null)
        => EnqueueAsync(async () =>
        {
            if (!string.IsNullOrWhiteSpace(overrideEndpointUrl) || overrideTicketJwt is not null)
            {
                _endpoint = _endpoint with
                {
                    EndpointUrl = string.IsNullOrWhiteSpace(overrideEndpointUrl) ? _endpoint.EndpointUrl : overrideEndpointUrl,
                    ChannelTicketJwt = overrideTicketJwt ?? _endpoint.ChannelTicketJwt,
                };
                await _cacheStore.UpsertEndpointAsync(_endpoint, _cts.Token).ConfigureAwait(false);
            }

            await ConnectInternalAsync().ConfigureAwait(false);
        });

    public Task DisconnectAsync(string? reason = null)
        => EnqueueAsync(async () =>
        {
            var nowMs = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
            _stateMachine.Disconnect(nowMs);
            ResetGapFill();
            await PersistOutboxChangesAsync().ConfigureAwait(false);
            await _transport.CloseAsync(reason ?? "client disconnected", _cts.Token).ConfigureAwait(false);
        });

    public Task<ChannelStatusResponse> GetStatusAsync()
        => EnqueueAsync(() => Task.FromResult(BuildStatusResponse()));

    public Task<WsOpenedResult> OnWebSocketOpenedAsync(long nowMs)
        => EnqueueAsync(async () =>
        {
            _transport.MarkOpened();
            var helloOptions = new WsHelloOptions
            {
                Token = _endpoint.ChannelTicketJwt ?? string.Empty,
                ClientKind = _clientKind,
                DeviceId = _deviceId,
                DeviceRole = _deviceRole,
                WorkerCapabilities = null,
            };

            var helloBytes = _stateMachine.OnTransportOpened(nowMs, helloOptions);
            await _transport.SendBinaryAsync(helloBytes, _cts.Token).ConfigureAwait(false);

            return new WsOpenedResult
            {
                Ok = true,
                ChannelId = _endpoint.ChannelId,
                State = ToStateString(_stateMachine.State),
            };
        });

    public Task<WsBinaryResult> OnWebSocketBinaryMessageAsync(byte[] rawBytes, long nowMs)
        => EnqueueAsync(async () =>
        {
            ArgumentNullException.ThrowIfNull(rawBytes);

            if (rawBytes.Length == 0)
            {
                EmitWorkerError(WasmWorkerErrorCodes.TruncatedFrame, "Received empty WebSocket binary frame.");
                return new WsBinaryResult
                {
                    Ok = false,
                    ChannelId = _endpoint.ChannelId,
                    FramesProcessed = 0,
                    State = ToStateString(_stateMachine.State),
                    ErrorCode = WasmWorkerErrorCodes.TruncatedFrame,
                };
            }

            var frames = new List<WireFrame>();
            try
            {
                var seq = new ReadOnlySequence<byte>(rawBytes);
                while (_codec.TryReadFrame(ref seq, out var frame) && frame is not null)
                {
                    frames.Add(frame);
                }

                if (seq.Length > 0)
                {
                    throw new WireProtocolException(
                        WireProtocolErrorKind.TruncatedFrame,
                        $"Trailing {seq.Length} unparsed bytes in WebSocket binary message.");
                }
            }
            catch (WireProtocolException ex)
            {
                var code = WasmWorkerErrorCodes.FromWireProtocolError(ex.Kind);
                EmitWorkerError(code, ex.Message);
                return new WsBinaryResult
                {
                    Ok = false,
                    ChannelId = _endpoint.ChannelId,
                    FramesProcessed = 0,
                    State = ToStateString(_stateMachine.State),
                    ErrorCode = code,
                };
            }

            double? reconnectDelayMs = null;
            var processed = 0;

            foreach (var frame in frames)
            {
                WsInboundResult inbound;
                try
                {
                    inbound = _stateMachine.OnFrameReceived(frame, nowMs);
                }
                catch (WireProtocolException ex)
                {
                    var code = WasmWorkerErrorCodes.FromWireProtocolError(ex.Kind);
                    EmitWorkerError(code, ex.Message);
                    continue;
                }

                processed++;
                await PersistOutboxChangesAsync().ConfigureAwait(false);

                foreach (var outFrame in inbound.OutboundFrames)
                {
                    await SendConnectedFrameAsync(outFrame, nowMs).ConfigureAwait(false);
                }

                if (inbound.ReconnectDelay is { } delay)
                {
                    reconnectDelayMs = delay.TotalMilliseconds;
                }

                await ProcessInboundResultAsync(inbound, nowMs).ConfigureAwait(false);
            }

            return new WsBinaryResult
            {
                Ok = true,
                ChannelId = _endpoint.ChannelId,
                FramesProcessed = processed,
                State = ToStateString(_stateMachine.State),
                ReconnectDelayMs = reconnectDelayMs,
            };
        });

    public Task<WsClosedResult> OnWebSocketClosedAsync(int closeCode, string reason, long nowMs)
        => EnqueueAsync(async () =>
        {
            _transport.MarkClosed();
            ResetGapFill();
            double? reconnectDelayMs = null;
            if (_stateMachine.State != WsConnectionState.Disconnected)
            {
                var delay = _stateMachine.OnTransportDisconnected(
                    nowMs,
                    string.IsNullOrWhiteSpace(reason) ? $"ws closed ({closeCode})" : reason);
                reconnectDelayMs = delay.TotalMilliseconds;
            }

            await PersistOutboxChangesAndNotifyAsync().ConfigureAwait(false);

            _emitEvent(
                WasmWorkerEventTypes.WsDisconnected,
                _endpoint.ChannelId,
                null,
                new WorkerEventMessage
                {
                    Type = WasmWorkerEventTypes.WsDisconnected,
                    ChannelId = _endpoint.ChannelId,
                    OccurredAt = nowMs,
                    Message = reason,
                });

            return new WsClosedResult
            {
                Ok = true,
                ChannelId = _endpoint.ChannelId,
                State = ToStateString(_stateMachine.State),
                ReconnectDelayMs = reconnectDelayMs,
            };
        });

    public Task<ChannelReconnectTrigger?> TickAsync(long nowMs)
        => EnqueueAsync<ChannelReconnectTrigger?>(async () =>
        {
            var tick = _stateMachine.Tick(nowMs);
            await PersistOutboxChangesAndNotifyAsync(nowMs).ConfigureAwait(false);

            foreach (var outFrame in tick.OutboundFrames)
            {
                if (_stateMachine.State == WsConnectionState.Connected)
                {
                    try
                    {
                        await _transport.SendBinaryAsync(outFrame, _cts.Token).ConfigureAwait(false);
                    }
                    catch
                    {
                        var disDelay = _stateMachine.OnTransportDisconnected(nowMs, "ping send failed");
                        await PersistOutboxChangesAndNotifyAsync().ConfigureAwait(false);
                        return new ChannelReconnectTrigger
                        {
                            ChannelId = _endpoint.ChannelId,
                            DelayMs = disDelay.TotalMilliseconds,
                            Reason = "ping send failed",
                        };
                    }
                }
            }

            if (tick.ReconnectDelay is { } delay)
            {
                await PersistOutboxChangesAndNotifyAsync().ConfigureAwait(false);
                _emitEvent(
                    WasmWorkerEventTypes.WsDisconnected,
                    _endpoint.ChannelId,
                    null,
                    new WorkerEventMessage
                    {
                        Type = WasmWorkerEventTypes.WsDisconnected,
                        ChannelId = _endpoint.ChannelId,
                        OccurredAt = nowMs,
                        Message = tick.DisconnectReason,
                    });

                return new ChannelReconnectTrigger
                {
                    ChannelId = _endpoint.ChannelId,
                    DelayMs = delay.TotalMilliseconds,
                    Reason = tick.DisconnectReason,
                };
            }

            return null;
        });

    public Task<OutboxEntry> SendImAsync(ImSendPayload payload, long nowMs, bool forceOffline)
        => EnqueueAsync(async () =>
        {
            ArgumentNullException.ThrowIfNull(payload);
            if (!string.IsNullOrEmpty(payload.ClientMsgId))
            {
                var existing = _stateMachine.Outbox.GetByClientMsgId(payload.ConversationId, payload.ClientMsgId)
                    ?? await _outboxStore.GetByClientMsgIdAsync(payload.ConversationId, payload.ClientMsgId, _cts.Token).ConfigureAwait(false);
                if (existing is not null) return existing;
            }

            if (!forceOffline && _stateMachine.State == WsConnectionState.Connected)
            {
                var item = _stateMachine.Outbox.Enqueue(_endpoint.ChannelId, payload, nowMs);
                var frameBytes = WireJsonCodec.EncodeJsonEventFrame(
                    _codec,
                    WireChannel.Im,
                    WireOp.ImSend,
                    item.WirePayload,
                    DenvJsonContext.Default.ImSendPayload,
                    requestOrStreamId: item.Entry.LastRequestId,
                    flags: WireFlag.ExpectAck);

                await PersistOutboxChangesAsync().ConfigureAwait(false);
                try
                {
                    await _transport.SendBinaryAsync(frameBytes, _cts.Token).ConfigureAwait(false);
                    EmitOutboxUpdated(item.Entry, nowMs);
                    return item.Entry;
                }
                catch (Exception ex) when (ex is not OperationCanceledException)
                {
                    _stateMachine.OnTransportDisconnected(nowMs, ex.Message);
                    var uncertain = _stateMachine.Outbox.GetByLocalId(item.Entry.LocalId) ?? (item.Entry with { State = OutboxState.Uncertain });
                    await PersistOutboxChangesAsync().ConfigureAwait(false);
                    EmitOutboxQueued(uncertain, nowMs);
                    EmitOutboxUpdated(uncertain, nowMs);
                    return uncertain;
                }
            }
            else
            {
                var item = _stateMachine.Outbox.Enqueue(_endpoint.ChannelId, payload, nowMs);
                var offlineEntry = _stateMachine.Outbox.MarkUncertain(item.Entry.LocalId, nowMs);
                await PersistOutboxChangesAsync().ConfigureAwait(false);
                EmitOutboxQueued(offlineEntry, nowMs);
                EmitOutboxUpdated(offlineEntry, nowMs);
                return offlineEntry;
            }
        });

    public Task<OutboxReplayResponse> ReplayOutboxAsync(long nowMs)
        => EnqueueAsync(async () =>
        {
            if (_stateMachine.State != WsConnectionState.Connected)
            {
                var pending = await _outboxStore.GetPendingAsync(_endpoint.ChannelId, _cts.Token).ConfigureAwait(false);
                return new OutboxReplayResponse
                {
                    ChannelId = _endpoint.ChannelId,
                    ReplayedCount = 0,
                    Entries = pending,
                };
            }

            var replays = _stateMachine.Outbox.PrepareReplayOnReconnect(nowMs);
            var entries = new List<OutboxEntry>(replays.Count);
            await PersistOutboxChangesAsync().ConfigureAwait(false);
            foreach (var replay in replays)
            {
                var frameBytes = WireJsonCodec.EncodeJsonEventFrame(
                    _codec,
                    WireChannel.Im,
                    WireOp.ImSend,
                    replay.WirePayload,
                    DenvJsonContext.Default.ImSendPayload,
                    requestOrStreamId: replay.Entry.LastRequestId,
                    flags: WireFlag.ExpectAck);

                await SendConnectedFrameAsync(frameBytes, nowMs).ConfigureAwait(false);
                EmitOutboxUpdated(replay.Entry, nowMs);
                entries.Add(replay.Entry);
            }

            return new OutboxReplayResponse
            {
                ChannelId = _endpoint.ChannelId,
                ReplayedCount = entries.Count,
                Entries = entries,
            };
        });

    public Task SendRawWireFrameAsync(byte[] frameBytes)
        => EnqueueAsync(async () =>
        {
            if (_stateMachine.State != WsConnectionState.Connected)
                throw new InvalidOperationException($"Channel '{_endpoint.ChannelId}' is not connected.");
            await SendConnectedFrameAsync(frameBytes, DateTimeOffset.UtcNow.ToUnixTimeMilliseconds()).ConfigureAwait(false);
        });

    private async Task SendConnectedFrameAsync(byte[] frameBytes, long nowMs)
    {
        try
        {
            await _transport.SendBinaryAsync(frameBytes, _cts.Token).ConfigureAwait(false);
        }
        catch (Exception ex) when (ex is not OperationCanceledException)
        {
            _stateMachine.OnTransportDisconnected(nowMs, ex.Message);
            await PersistOutboxChangesAndNotifyAsync(nowMs).ConfigureAwait(false);
            throw;
        }
    }

    public Task<ImApplyGapFillResponse> ApplyGapFillMessagesAsync(string conversationId, IReadOnlyList<MessageDto> messages)
        => EnqueueAsync(async () =>
        {
            var applied = _stateMachine.GapSync.ApplyGapFillMessages(conversationId, messages, _endpoint.ChannelId);
            foreach (var ev in applied)
            {
                if (ev.Message is not null)
                {
                    await _cacheStore.UpsertMessageAsync(ev.Message, _cts.Token).ConfigureAwait(false);
                }
            }

            var localSeq = _stateMachine.GapSync.GetLocalSeq(conversationId);
            if (applied.Count > 0)
            {
                await _cacheStore.SetConversationSeqAsync(_endpoint.ChannelId, conversationId, localSeq, _cts.Token).ConfigureAwait(false);
            }

            return new ImApplyGapFillResponse
            {
                ChannelId = _endpoint.ChannelId,
                ConversationId = conversationId,
                AppliedCount = applied.Count,
                LocalSeq = localSeq,
            };
        });

    private async Task ConnectInternalAsync()
    {
        if (string.IsNullOrWhiteSpace(_endpoint.EndpointUrl))
        {
            return;
        }

        var wsUri = BuildWsUri(_endpoint.EndpointUrl, _endpoint.ChannelId);
        ResetGapFill();
        _stateMachine.BeginConnect();
        await _transport.ConnectAsync(wsUri, _cts.Token).ConfigureAwait(false);
    }

    private async Task ProcessInboundResultAsync(WsInboundResult inbound, long nowMs)
    {
        if (inbound.AuthError is { } authErr)
        {
            var errElem = JsonSerializer.SerializeToElement(authErr, WasmWorkerJsonContext.Default.ProblemDetails);
            _emitEvent(
                WasmWorkerEventTypes.WsAuthError,
                _endpoint.ChannelId,
                errElem,
                new WorkerEventMessage
                {
                    Type = WasmWorkerEventTypes.WsAuthError,
                    ChannelId = _endpoint.ChannelId,
                    OccurredAt = nowMs,
                    Payload = errElem,
                    Code = authErr.Code,
                    Message = authErr.Message,
                });
        }

        if (inbound.HelloOk is { } helloOk)
        {
            var helloElem = JsonSerializer.SerializeToElement(helloOk, WasmWorkerJsonContext.Default.CtrlHelloOkPayload);
            _emitEvent(
                WasmWorkerEventTypes.WsHelloOk,
                _endpoint.ChannelId,
                helloElem,
                new WorkerEventMessage
                {
                    Type = WasmWorkerEventTypes.WsHelloOk,
                    ChannelId = _endpoint.ChannelId,
                    OccurredAt = nowMs,
                    Payload = helloElem,
                });

            if (inbound.HelloGapPlan is { ConversationGaps.Count: > 0 } plan)
            {
                foreach (var gap in plan.ConversationGaps)
                {
                    await FetchAndApplyConversationGapAsync(gap, nowMs).ConfigureAwait(false);
                }
            }
        }

        if (inbound.ImEventResult is { } imRes)
        {
            if (imRes.Outcome == ImEventApplyOutcome.Duplicate)
            {
                var dupSeq = inbound.UnhandledEnvelope is { } env
                    ? WireJsonCodec.DecodeEnvelopeData(env, DenvJsonContext.Default.ImEventPayload).Seq
                    : imRes.CurrentLocalSeq;
                var dupConv = inbound.UnhandledEnvelope is { } env2
                    ? WireJsonCodec.DecodeEnvelopeData(env2, DenvJsonContext.Default.ImEventPayload).ConversationId
                    : string.Empty;

                _emitEvent(
                    WasmWorkerEventTypes.WsDuplicateIgnored,
                    _endpoint.ChannelId,
                    null,
                    new WorkerEventMessage
                    {
                        Type = WasmWorkerEventTypes.WsDuplicateIgnored,
                        ChannelId = _endpoint.ChannelId,
                        OccurredAt = nowMs,
                        ConversationId = dupConv,
                        Seq = dupSeq,
                    });
            }

            foreach (var applied in imRes.AppliedEvents)
            {
                if (applied.Message is not null)
                {
                    await _cacheStore.UpsertMessageAsync(applied.Message, _cts.Token).ConfigureAwait(false);
                    await _cacheStore.SetConversationSeqAsync(_endpoint.ChannelId, applied.ConversationId, applied.Seq, _cts.Token).ConfigureAwait(false);
                }
            }

            if (imRes.GapRequest is { } gap)
            {
                await FetchAndApplyConversationGapAsync(gap, nowMs).ConfigureAwait(false);
            }
        }

        if (inbound.ReconciledOutboxEntry is { } reconciled)
        {
            EmitOutboxUpdated(reconciled, nowMs);
            if (reconciled.State == OutboxState.Sent)
            {
                EmitOutboxDrained(reconciled, nowMs);
            }
        }

        if (inbound.UnhandledEnvelope is { } envelope)
        {
            if (inbound.ImEventResult is null || inbound.ImEventResult.AppliedEvents.Count > 0)
            {
                if (inbound.ImEventResult is { AppliedEvents.Count: > 0 })
                {
                    foreach (var ev in inbound.ImEventResult.AppliedEvents)
                    {
                        var wire = new WireEnvelope
                        {
                            Op = WireOp.ImEvent,
                            Data = JsonSerializer.SerializeToElement(ev, DenvJsonContext.Default.ImEventPayload),
                        };
                        var wireElem = JsonSerializer.SerializeToElement(wire, WasmWorkerJsonContext.Default.WireEnvelope);
                        _emitEvent(WasmWorkerEventTypes.ChannelWireEvent, _endpoint.ChannelId, wireElem, null);
                    }
                }
                else
                {
                    var envElem = JsonSerializer.SerializeToElement(envelope, WasmWorkerJsonContext.Default.WireEnvelope);
                    _emitEvent(WasmWorkerEventTypes.ChannelWireEvent, _endpoint.ChannelId, envElem, null);
                }
            }
        }
    }

    private void ResetGapFill()
    {
        _gapGeneration++;
        _gapTargets.Clear();
        _gapCts.Cancel();
        _gapCts.Dispose();
        _gapCts = CancellationTokenSource.CreateLinkedTokenSource(_cts.Token);
    }

    private Task FetchAndApplyConversationGapAsync(GapSyncRequest gap, long nowMs)
    {
        if (string.IsNullOrWhiteSpace(_endpoint.EndpointUrl) || _stateMachine.GapSync.GetLocalSeq(gap.ConversationId) >= gap.TargetSeq)
            return Task.CompletedTask;
        if (_gapTargets.TryGetValue(gap.ConversationId, out var target))
            _gapTargets[gap.ConversationId] = Math.Max(target, gap.TargetSeq);
        else
        {
            _gapTargets[gap.ConversationId] = gap.TargetSeq;
            StartGapPage(gap.ConversationId, nowMs);
        }
        return Task.CompletedTask;
    }

    private void StartGapPage(string conversationId, long nowMs)
    {
        var afterSeq = _stateMachine.GapSync.GetLocalSeq(conversationId);
        if (afterSeq >= _gapTargets[conversationId])
        {
            _gapTargets.Remove(conversationId);
            return;
        }
        _gapFetchTasks[(_gapGeneration, conversationId)] = FetchGapPageAsync(conversationId, afterSeq, nowMs, _gapGeneration, _endpoint, _gapCts.Token);
    }

    private async Task FetchGapPageAsync(string conversationId, long afterSeq, long nowMs, int generation, CachedEndpointRecord endpoint, CancellationToken cancellationToken)
    {
        MessagesPageResponse? page = null;
        string? error = null;
        try
        {
            var baseUrl = BuildHttpBaseUrl(endpoint.EndpointUrl);
            var url = $"{baseUrl}/api/v1/conversations/{Uri.EscapeDataString(conversationId)}/messages?after_seq={afterSeq}&limit=200";
            Dictionary<string, string>? headers = null;
            if (!string.IsNullOrEmpty(endpoint.ChannelTicketJwt))
            {
                headers = new Dictionary<string, string>(StringComparer.Ordinal)
                {
                    ["Authorization"] = $"Bearer {endpoint.ChannelTicketJwt}",
                };
            }

            var reqJson = JsonSerializer.Serialize(
                new HostHttpFetchRequest
                {
                    Method = "GET",
                    Url = url,
                    Headers = headers,
                },
                WasmWorkerJsonContext.Default.HostHttpFetchRequest);

            var respJson = await _bridge.HttpFetchJsonAsync(reqJson, cancellationToken).ConfigureAwait(false);
            if (!string.IsNullOrWhiteSpace(respJson))
            {
                var resp = JsonSerializer.Deserialize(respJson, WasmWorkerJsonContext.Default.HostHttpFetchResponse);
                if (resp is { Ok: true } && !string.IsNullOrWhiteSpace(resp.BodyText))
                    page = JsonSerializer.Deserialize(resp.BodyText, WasmWorkerJsonContext.Default.MessagesPageResponse);
            }
        }
        catch (OperationCanceledException) when (cancellationToken.IsCancellationRequested)
        {
        }
        catch (Exception ex)
        {
            error = ex.Message;
        }
        _mailbox.Writer.TryWrite(async () =>
        {
            _gapFetchTasks.Remove((generation, conversationId));
            if (generation != _gapGeneration || _cts.IsCancellationRequested) return;
            if (error is not null)
                EmitWorkerError(WasmWorkerErrorCodes.TransportError, $"Gap fill failed for conversation '{conversationId}': {error}");
            if (page is not { Items.Count: > 0 })
            {
                _gapTargets.Remove(conversationId);
                return;
            }
            var applied = _stateMachine.GapSync.ApplyGapFillMessages(conversationId, page.Items, _endpoint.ChannelId);
            foreach (var ev in applied)
            {
                if (ev.Message is not null)
                {
                    await _cacheStore.UpsertMessageAsync(ev.Message, _cts.Token).ConfigureAwait(false);
                }

                var wire = new WireEnvelope
                {
                    Op = WireOp.ImEvent,
                    Data = JsonSerializer.SerializeToElement(ev, DenvJsonContext.Default.ImEventPayload),
                };
                var wireElem = JsonSerializer.SerializeToElement(wire, WasmWorkerJsonContext.Default.WireEnvelope);
                _emitEvent(WasmWorkerEventTypes.ChannelWireEvent, _endpoint.ChannelId, wireElem, null);
                if (_stateMachine.Outbox.OnImEventReceived(ev, nowMs) is { } reconciled)
                {
                    await PersistOutboxChangesAsync().ConfigureAwait(false);
                    EmitOutboxUpdated(reconciled, nowMs);
                    EmitOutboxDrained(reconciled, nowMs);
                }
            }

            var cursor = _stateMachine.GapSync.GetLocalSeq(conversationId);
            await _cacheStore.SetConversationSeqAsync(_endpoint.ChannelId, conversationId, cursor, _cts.Token).ConfigureAwait(false);
            await PersistOutboxChangesAsync().ConfigureAwait(false);
            if (cursor > afterSeq && cursor < _gapTargets[conversationId] && page.HasMore)
                StartGapPage(conversationId, nowMs);
            else
                _gapTargets.Remove(conversationId);
        });
    }

    private Task PersistOutboxChangesAsync()
        => _stateMachine.Outbox.PersistChangesAsync(_outboxStore.EnqueueAsync, _cts.Token).AsTask();

    private Task PersistOutboxChangesAndNotifyAsync(long? nowMs = null)
    {
        if (!_stateMachine.Outbox.HasPendingChanges) return Task.CompletedTask;
        var ts = nowMs ?? DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
        return _stateMachine.Outbox.PersistChangesAsync(async (entry, ct) =>
        {
            await _outboxStore.EnqueueAsync(entry, ct).ConfigureAwait(false);
            EmitOutboxUpdated(entry, ts);
        }, _cts.Token).AsTask();
    }

    private void EmitOutboxQueued(OutboxEntry entry, long nowMs)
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
        var elem = JsonSerializer.SerializeToElement(payload, WasmWorkerJsonContext.Default.OutboxUpdatedEventPayload);
        _emitEvent(
            WasmWorkerEventTypes.OutboxQueued,
            entry.ChannelId,
            elem,
            new WorkerEventMessage
            {
                Type = WasmWorkerEventTypes.OutboxQueued,
                ChannelId = entry.ChannelId,
                OccurredAt = nowMs,
                Payload = elem,
                LocalId = entry.LocalId,
                ClientMsgId = entry.ClientMsgId,
                ConversationId = entry.ConversationId,
                State = payload.State,
            });
    }

    private void EmitOutboxUpdated(OutboxEntry entry, long nowMs)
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
        var elem = JsonSerializer.SerializeToElement(payload, WasmWorkerJsonContext.Default.OutboxUpdatedEventPayload);
        _emitEvent(
            WasmWorkerEventTypes.OutboxUpdated,
            entry.ChannelId,
            elem,
            new WorkerEventMessage
            {
                Type = WasmWorkerEventTypes.OutboxUpdated,
                ChannelId = entry.ChannelId,
                OccurredAt = nowMs,
                Payload = elem,
                LocalId = entry.LocalId,
                ClientMsgId = entry.ClientMsgId,
                ConversationId = entry.ConversationId,
                State = payload.State,
                Seq = entry.ServerSeq,
            });
    }

    private void EmitOutboxDrained(OutboxEntry entry, long nowMs)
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
        var elem = JsonSerializer.SerializeToElement(payload, WasmWorkerJsonContext.Default.OutboxUpdatedEventPayload);
        _emitEvent(
            WasmWorkerEventTypes.OutboxDrained,
            entry.ChannelId,
            elem,
            new WorkerEventMessage
            {
                Type = WasmWorkerEventTypes.OutboxDrained,
                ChannelId = entry.ChannelId,
                OccurredAt = nowMs,
                Payload = elem,
                LocalId = entry.LocalId,
                ClientMsgId = entry.ClientMsgId,
                ConversationId = entry.ConversationId,
                State = payload.State,
                Seq = entry.ServerSeq,
            });
    }

    private void EmitWorkerError(string code, string message)
    {
        var err = new WorkerErrorDto { Code = code, Message = message };
        var elem = JsonSerializer.SerializeToElement(err, WasmWorkerJsonContext.Default.WorkerErrorDto);
        _emitEvent(
            WasmWorkerEventTypes.WorkerError,
            _endpoint.ChannelId,
            elem,
            new WorkerEventMessage
            {
                Type = WasmWorkerEventTypes.WorkerError,
                ChannelId = _endpoint.ChannelId,
                OccurredAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                Payload = elem,
                Code = code,
                Message = message,
            });
    }

    private ChannelStatusResponse BuildStatusResponse() => new()
    {
        ChannelId = _endpoint.ChannelId,
        State = ToStateString(_stateMachine.State),
        ReconnectAttempt = _stateMachine.ReconnectAttempt,
        IsWorkerDowngraded = _stateMachine.IsWorkerDowngraded,
        EndpointUrl = _endpoint.EndpointUrl,
        LastDisconnectReason = _stateMachine.LastDisconnectReason,
        LastAuthError = _stateMachine.LastAuthError,
    };

    private static string ToStateString(WsConnectionState state) => state switch
    {
        WsConnectionState.Disconnected => "disconnected",
        WsConnectionState.Connecting => "connecting",
        WsConnectionState.Authenticating => "authenticating",
        WsConnectionState.Connected => "connected",
        WsConnectionState.Reconnecting => "reconnecting",
        _ => "disconnected",
    };

    public static Uri BuildWsUri(string endpointUrl, string? channelId = null)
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

        if (!string.IsNullOrWhiteSpace(channelId) &&
            !string.Equals(channelId, "official_home", StringComparison.OrdinalIgnoreCase) &&
            !string.Equals(channelId, "home", StringComparison.OrdinalIgnoreCase) &&
            !string.Equals(channelId, "chn_default", StringComparison.OrdinalIgnoreCase))
        {
            var query = System.Web.HttpUtility.ParseQueryString(builder.Query);
            query["channel_id"] = channelId;
            builder.Query = query.ToString();
        }
        return builder.Uri;
    }

    public static string BuildHttpBaseUrl(string endpointUrl)
    {
        var builder = new UriBuilder(endpointUrl);
        builder.Scheme = builder.Scheme.ToLowerInvariant() switch
        {
            "wss" => "https",
            "ws" => "http",
            var s => s,
        };
        var path = builder.Path.TrimEnd('/');
        if (path.EndsWith(ApiRoute.WireWs, StringComparison.OrdinalIgnoreCase))
        {
            path = path[..^ApiRoute.WireWs.Length];
        }

        builder.Path = path;
        builder.Query = string.Empty;
        builder.Fragment = string.Empty;
        return builder.Uri.ToString().TrimEnd('/');
    }

    public async ValueTask DisposeAsync()
    {
        await _cts.CancelAsync().ConfigureAwait(false);
        _mailbox.Writer.TryComplete();
        try
        {
            await _mailboxTask.ConfigureAwait(false);
        }
        catch (OperationCanceledException)
        {
        }
        await Task.WhenAll(_gapFetchTasks.Values).ConfigureAwait(false);

        await _transport.DisposeAsync().ConfigureAwait(false);
        _gapCts.Dispose();
        _cts.Dispose();
    }
}
