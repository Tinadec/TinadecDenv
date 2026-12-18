using System.Collections.Concurrent;
using System.Text;
using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;
using TinadecDenv.Protocol.P2P;
using TinadecDenv.Protocol.Permissions;
using TinadecDenv.Protocol.Sync;
using TinadecDenv.WasmWorker.Core.Stores;

namespace TinadecDenv.WasmWorker.Core;

public sealed class WasmWorkerEngine : IAsyncDisposable
{
    private readonly IWorkerHostBridge _bridge;
    private readonly BridgeClientCacheStore _cacheStore;
    private readonly BridgeOutboxStore _outboxStore;
    private readonly BridgeP2pPartStore _p2pPartStore;
    private readonly BridgeSecretVault _secretVault;
    private readonly WireFrameCodec _codec;
    private readonly ReconnectPolicy _reconnectPolicy;
    private readonly ConcurrentDictionary<string, WasmChannelSession> _sessions = new(StringComparer.Ordinal);
    private readonly SemaphoreSlim _initGate = new(1, 1);

    private string _userId = string.Empty;
    private string _deviceId = string.Empty;
    private string _clientKind = ClientKindValues.PwaWasm;
    private string _deviceRole = DeviceRoleValues.Viewer;

    public WasmWorkerEngine(
        IWorkerHostBridge bridge,
        WireFrameCodec? codec = null,
        ReconnectPolicy? reconnectPolicy = null)
    {
        _bridge = bridge ?? throw new ArgumentNullException(nameof(bridge));
        _codec = codec ?? WireFrameCodec.Default;
        _reconnectPolicy = reconnectPolicy ?? new ReconnectPolicy();
        _cacheStore = new BridgeClientCacheStore(bridge);
        _outboxStore = new BridgeOutboxStore(bridge);
        _p2pPartStore = new BridgeP2pPartStore(bridge);
        _secretVault = new BridgeSecretVault(bridge);
    }

    public IClientCacheStore CacheStore => _cacheStore;
    public IOutboxStore OutboxStore => _outboxStore;
    public IP2PPartStore P2pPartStore => _p2pPartStore;
    public ISecretVault SecretVault => _secretVault;

    public async Task<string> InitAsync(string configJson, CancellationToken cancellationToken = default)
    {
        await _initGate.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            WorkerInitConfig? config;
            try
            {
                config = string.IsNullOrWhiteSpace(configJson)
                    ? new WorkerInitConfig()
                    : JsonSerializer.Deserialize(configJson, WasmWorkerJsonContext.Default.WorkerInitConfig);
            }
            catch (JsonException ex)
            {
                EmitWorkerError(null, WasmWorkerErrorCodes.InvalidJsonPayload, $"Invalid init config JSON: {ex.Message}");
                return JsonSerializer.Serialize(
                    new WorkerInitResult
                    {
                        Ok = false,
                        UserId = _userId,
                        DeviceId = _deviceId,
                        ClientKind = _clientKind,
                        DeviceRole = _deviceRole,
                        RestoredEndpointsCount = 0,
                        RestoredOutboxCount = 0,
                    },
                    WasmWorkerJsonContext.Default.WorkerInitResult);
            }

            config ??= new WorkerInitConfig();
            _userId = config.UserId;
            _deviceId = string.IsNullOrEmpty(config.DeviceId) ? $"dev_{Guid.CreateVersion7():N}" : config.DeviceId;
            _clientKind = string.IsNullOrEmpty(config.ClientKind) ? ClientKindValues.PwaWasm : config.ClientKind;
            _deviceRole = string.IsNullOrEmpty(config.DeviceRole) ? DeviceRoleValues.Viewer : config.DeviceRole;

            var endpoints = await _cacheStore.ListEndpointsAsync(cancellationToken).ConfigureAwait(false);
            var pendingOutbox = await _outboxStore.GetPendingAsync(null, cancellationToken).ConfigureAwait(false);
            var outboxByChannel = pendingOutbox
                .GroupBy(static e => e.ChannelId, StringComparer.Ordinal)
                .ToDictionary(static g => g.Key, static g => g.ToList(), StringComparer.Ordinal);

            foreach (var endpoint in endpoints)
            {
                outboxByChannel.TryGetValue(endpoint.ChannelId, out var channelOutbox);
                await EnsureSessionHydratedAsync(endpoint, channelOutbox, cancellationToken).ConfigureAwait(false);
            }

            var initialUrl = !string.IsNullOrWhiteSpace(config.EndpointUrl) ? config.EndpointUrl : config.WsUrl;
            if (!string.IsNullOrWhiteSpace(config.ChannelId) && !string.IsNullOrWhiteSpace(initialUrl))
            {
                var initEndpoint = new CachedEndpointRecord
                {
                    ChannelId = config.ChannelId,
                    Kind = string.IsNullOrEmpty(config.Kind) ? HostModeValues.Selfhost : config.Kind,
                    EndpointUrl = initialUrl,
                    ChannelTicketJwt = config.Token,
                };
                outboxByChannel.TryGetValue(initEndpoint.ChannelId, out var initOutbox);
                var session = await EnsureSessionHydratedAsync(initEndpoint, initOutbox, cancellationToken).ConfigureAwait(false);
                await session.UpdateEndpointAsync(initEndpoint, reconnectIfChanged: false).ConfigureAwait(false);
                if (config.AutoConnect && !string.IsNullOrWhiteSpace(initEndpoint.EndpointUrl))
                {
                    await session.ConnectAsync().ConfigureAwait(false);
                }
            }

            var result = new WorkerInitResult
            {
                Ok = true,
                UserId = _userId,
                DeviceId = _deviceId,
                ClientKind = _clientKind,
                DeviceRole = _deviceRole,
                RestoredEndpointsCount = _sessions.Count,
                RestoredOutboxCount = pendingOutbox.Count,
            };

            var resultElem = JsonSerializer.SerializeToElement(result, WasmWorkerJsonContext.Default.WorkerInitResult);
            EmitEvent(WasmWorkerEventTypes.WorkerReady, null, resultElem, null);

            return JsonSerializer.Serialize(result, WasmWorkerJsonContext.Default.WorkerInitResult);
        }
        finally
        {
            _initGate.Release();
        }
    }

    public byte[] EncodeFrame(
        int channelId,
        int frameType,
        int flags,
        int requestOrStreamId,
        byte[] payload,
        bool allowCompression = true)
    {
        ArgumentNullException.ThrowIfNull(payload);

        if (channelId is < 0 or > byte.MaxValue)
        {
            throw new WireProtocolException(WireProtocolErrorKind.InvalidChannelId, $"ChannelId {channelId} out of byte range.");
        }

        if (frameType is < 0 or > byte.MaxValue)
        {
            throw new WireProtocolException(WireProtocolErrorKind.InvalidFrameType, $"FrameType {frameType} out of byte range.");
        }

        if (flags is < 0 or > ushort.MaxValue)
        {
            throw new ArgumentOutOfRangeException(nameof(flags), "Flags must fit in ushort.");
        }

        if (requestOrStreamId < 0)
        {
            throw new ArgumentOutOfRangeException(nameof(requestOrStreamId), "RequestOrStreamId cannot be negative.");
        }

        return _codec.Encode(
            (byte)channelId,
            (byte)frameType,
            (ushort)flags,
            (uint)requestOrStreamId,
            payload,
            allowCompression);
    }

    public string DecodeFrame(byte[] frameBytes, bool emitErrorEvent = false)
    {
        if (frameBytes is null)
        {
            var err = new WorkerErrorDto
            {
                Code = WasmWorkerErrorCodes.TruncatedFrame,
                Message = "Frame buffer is null.",
            };
            if (emitErrorEvent)
            {
                EmitWorkerError(null, err.Code, err.Message);
            }

            return JsonSerializer.Serialize(
                new DecodedFrameResult { Ok = false, Error = err },
                WasmWorkerJsonContext.Default.DecodedFrameResult);
        }

        try
        {
            var frame = _codec.DecodeSingleFrame(frameBytes);
            WireEnvelope? envelope = null;
            if (frame.FrameType is WireFrameKind.JsonEvent or WireFrameKind.Ack && !frame.Payload.IsEmpty)
            {
                try
                {
                    envelope = JsonSerializer.Deserialize(frame.Payload.Span, WasmWorkerJsonContext.Default.WireEnvelope);
                    if (string.IsNullOrEmpty(envelope?.Op))
                    {
                        envelope = null;
                    }
                }
                catch (JsonException)
                {
                    envelope = null;
                }
            }

            var res = new DecodedFrameResult
            {
                Ok = true,
                ChannelId = frame.ChannelId,
                FrameType = frame.FrameType,
                Flags = frame.Flags,
                RequestOrStreamId = frame.RequestOrStreamId,
                PayloadBase64 = Convert.ToBase64String(frame.Payload.Span),
                Envelope = envelope,
            };
            return JsonSerializer.Serialize(res, WasmWorkerJsonContext.Default.DecodedFrameResult);
        }
        catch (WireProtocolException ex)
        {
            var code = WasmWorkerErrorCodes.FromWireProtocolError(ex.Kind);
            if (emitErrorEvent)
            {
                EmitWorkerError(null, code, ex.Message);
            }

            var res = new DecodedFrameResult
            {
                Ok = false,
                Error = new WorkerErrorDto
                {
                    Code = code,
                    Message = ex.Message,
                },
            };
            return JsonSerializer.Serialize(res, WasmWorkerJsonContext.Default.DecodedFrameResult);
        }
    }

    public async Task<string> OnWebSocketOpenedAsync(string channelId, double nowMs, CancellationToken cancellationToken = default)
    {
        if (!_sessions.TryGetValue(channelId, out var session))
        {
            EmitWorkerError(channelId, WasmWorkerErrorCodes.ChannelNotFound, $"Channel '{channelId}' is not registered.");
            return JsonSerializer.Serialize(
                new WsOpenedResult { Ok = false, ChannelId = channelId, State = "disconnected" },
                WasmWorkerJsonContext.Default.WsOpenedResult);
        }

        var result = await session.OnWebSocketOpenedAsync((long)nowMs).ConfigureAwait(false);
        return JsonSerializer.Serialize(result, WasmWorkerJsonContext.Default.WsOpenedResult);
    }

    public async Task<string> OnWebSocketBinaryMessageAsync(string channelId, byte[] rawBytes, double nowMs, CancellationToken cancellationToken = default)
    {
        if (!_sessions.TryGetValue(channelId, out var session))
        {
            EmitWorkerError(channelId, WasmWorkerErrorCodes.ChannelNotFound, $"Channel '{channelId}' is not registered.");
            return JsonSerializer.Serialize(
                new WsBinaryResult
                {
                    Ok = false,
                    ChannelId = channelId,
                    FramesProcessed = 0,
                    State = "disconnected",
                    ErrorCode = WasmWorkerErrorCodes.ChannelNotFound,
                },
                WasmWorkerJsonContext.Default.WsBinaryResult);
        }

        var result = await session.OnWebSocketBinaryMessageAsync(rawBytes, (long)nowMs).ConfigureAwait(false);
        return JsonSerializer.Serialize(result, WasmWorkerJsonContext.Default.WsBinaryResult);
    }

    public async Task<string> OnWebSocketClosedAsync(string channelId, int closeCode, string reason, double nowMs, CancellationToken cancellationToken = default)
    {
        if (!_sessions.TryGetValue(channelId, out var session))
        {
            return JsonSerializer.Serialize(
                new WsClosedResult { Ok = false, ChannelId = channelId, State = "disconnected" },
                WasmWorkerJsonContext.Default.WsClosedResult);
        }

        var result = await session.OnWebSocketClosedAsync(closeCode, reason, (long)nowMs).ConfigureAwait(false);
        return JsonSerializer.Serialize(result, WasmWorkerJsonContext.Default.WsClosedResult);
    }

    public async Task<string> TickAsync(double nowMs, CancellationToken cancellationToken = default)
    {
        var now = (long)nowMs;
        var triggers = new List<ChannelReconnectTrigger>();
        var ticked = 0;

        foreach (var session in _sessions.Values)
        {
            var trigger = await session.TickAsync(now).ConfigureAwait(false);
            ticked++;
            if (trigger is not null)
            {
                triggers.Add(trigger);
            }
        }

        var summary = new TickSummaryResult
        {
            Ok = true,
            NowMs = now,
            ChannelsTicked = ticked,
            ReconnectTriggers = triggers,
        };
        return JsonSerializer.Serialize(summary, WasmWorkerJsonContext.Default.TickSummaryResult);
    }

    public async Task<string> VerifyAndWriteP2pChunkAsync(
        string transferId,
        int chunkIndex,
        byte[] chunkBytes,
        string expectedSha256Hex,
        CancellationToken cancellationToken = default)
    {
        if (string.IsNullOrWhiteSpace(transferId) || chunkBytes is null)
        {
            return JsonSerializer.Serialize(
                new P2pVerifyChunkResult
                {
                    Ok = false,
                    TransferId = transferId ?? string.Empty,
                    ChunkIndex = chunkIndex,
                    CompletedChunks = 0,
                    ChunkCount = 0,
                    IsComplete = false,
                    ErrorCode = WasmWorkerErrorCodes.P2pChunkInvalid,
                    ErrorMessage = "Missing transfer_id or chunk_bytes.",
                },
                WasmWorkerJsonContext.Default.P2pVerifyChunkResult);
        }

        var state = await _p2pPartStore.LoadStateAsync(transferId, cancellationToken).ConfigureAwait(false);
        if (state is null)
        {
            return JsonSerializer.Serialize(
                new P2pVerifyChunkResult
                {
                    Ok = false,
                    TransferId = transferId,
                    ChunkIndex = chunkIndex,
                    CompletedChunks = 0,
                    ChunkCount = 0,
                    IsComplete = false,
                    ErrorCode = WasmWorkerErrorCodes.P2pTransferNotFound,
                    ErrorMessage = $"P2P transfer '{transferId}' not found.",
                },
                WasmWorkerJsonContext.Default.P2pVerifyChunkResult);
        }

        var effectiveHex = string.IsNullOrWhiteSpace(expectedSha256Hex) &&
                           chunkIndex >= 0 &&
                           chunkIndex < state.ChunkSha256Hexes.Count
            ? state.ChunkSha256Hexes[chunkIndex]
            : expectedSha256Hex;

        if (chunkIndex < 0 || chunkIndex >= state.ChunkCount)
        {
            return JsonSerializer.Serialize(
                BuildChunkErrorResult(state, chunkIndex, $"Chunk index {chunkIndex} out of range [0, {state.ChunkCount})."),
                WasmWorkerJsonContext.Default.P2pVerifyChunkResult);
        }

        var expectedLen = P2pChunker.GetExpectedChunkLength(state.SizeBytes, state.ChunkCount, chunkIndex, state.ChunkSizeBytes);
        if (chunkBytes.Length != expectedLen)
        {
            return JsonSerializer.Serialize(
                BuildChunkErrorResult(state, chunkIndex, $"Expected {expectedLen} bytes for chunk {chunkIndex}, got {chunkBytes.Length}."),
                WasmWorkerJsonContext.Default.P2pVerifyChunkResult);
        }

        if (!P2pChunker.VerifyChunkSha256Hex(chunkBytes, effectiveHex))
        {
            return JsonSerializer.Serialize(
                BuildChunkErrorResult(state, chunkIndex, $"SHA-256 verification failed for chunk {chunkIndex}."),
                WasmWorkerJsonContext.Default.P2pVerifyChunkResult);
        }

        await _p2pPartStore.WriteChunkAsync(transferId, chunkIndex, chunkBytes, cancellationToken).ConfigureAwait(false);

        var expectedHashBytes = Convert.FromHexString(effectiveHex);
        var marked = state.VerifyAndWriteChunk(chunkIndex, chunkBytes, expectedHashBytes, writeChunkAction: null);
        if (!marked)
        {
            return JsonSerializer.Serialize(
                BuildChunkErrorResult(state, chunkIndex, "Failed to update chunk bitmap."),
                WasmWorkerJsonContext.Default.P2pVerifyChunkResult);
        }

        await _p2pPartStore.SaveMetaAsync(state, cancellationToken).ConfigureAwait(false);

        var progress = new P2pProgressEventPayload
        {
            TransferId = state.TransferId,
            Status = P2pTransferStatusValues.Transferring,
            FileName = state.FileName,
            CompletedChunks = state.Bitmap.CompletedCount,
            ChunkCount = state.ChunkCount,
            SizeBytes = state.SizeBytes,
        };
        var progressElem = JsonSerializer.SerializeToElement(progress, WasmWorkerJsonContext.Default.P2pProgressEventPayload);
        EmitEvent(WasmWorkerEventTypes.P2pProgress, null, progressElem, null);

        var res = new P2pVerifyChunkResult
        {
            Ok = true,
            TransferId = state.TransferId,
            ChunkIndex = chunkIndex,
            CompletedChunks = state.Bitmap.CompletedCount,
            ChunkCount = state.ChunkCount,
            IsComplete = state.IsComplete,
        };
        return JsonSerializer.Serialize(res, WasmWorkerJsonContext.Default.P2pVerifyChunkResult);
    }

    public async Task<string> DispatchCommandJsonAsync(string commandJson, CancellationToken cancellationToken = default)
    {
        if (string.IsNullOrWhiteSpace(commandJson))
        {
            return SerializeErrorResponse(string.Empty, null, WasmWorkerErrorCodes.InvalidCommand, "Command JSON cannot be empty.");
        }

        WorkerCommandEnvelope? cmd;
        try
        {
            cmd = JsonSerializer.Deserialize(commandJson, WasmWorkerJsonContext.Default.WorkerCommandEnvelope);
        }
        catch (JsonException ex)
        {
            EmitWorkerError(null, WasmWorkerErrorCodes.InvalidJsonPayload, $"Invalid command JSON: {ex.Message}");
            return SerializeErrorResponse(string.Empty, null, WasmWorkerErrorCodes.InvalidJsonPayload, ex.Message);
        }

        if (cmd is null || string.IsNullOrWhiteSpace(cmd.Op))
        {
            return SerializeErrorResponse(string.Empty, cmd?.RequestId, WasmWorkerErrorCodes.InvalidCommand, "Command 'op' is required.");
        }

        try
        {
            return cmd.Op switch
            {
                WasmWorkerOps.ChannelRegister => await HandleChannelRegisterAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.ChannelConnect => await HandleChannelConnectAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.ChannelDisconnect => await HandleChannelDisconnectAsync(cmd).ConfigureAwait(false),
                WasmWorkerOps.ChannelStatus => await HandleChannelStatusAsync(cmd).ConfigureAwait(false),
                WasmWorkerOps.ChannelSendWireFrame => await HandleSendWireFrameAsync(cmd).ConfigureAwait(false),

                WasmWorkerOps.ImSend => await HandleImSendAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.ImApplyGapFill => await HandleImApplyGapFillAsync(cmd).ConfigureAwait(false),

                WasmWorkerOps.OutboxList => await HandleOutboxListAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.OutboxReplay => await HandleOutboxReplayAsync(cmd).ConfigureAwait(false),

                WasmWorkerOps.CacheUpsertConversations => await HandleCacheUpsertConversationsAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.CacheListConversations => await HandleCacheListConversationsAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.CacheUpsertMessages => await HandleCacheUpsertMessagesAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.CacheListMessages => await HandleCacheListMessagesAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.CacheUpsertTodayInbox => await HandleCacheUpsertTodayInboxAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.CacheRemoveTodayInboxItem => await HandleCacheRemoveTodayInboxAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.CacheGetTodayInbox => await HandleCacheGetTodayInboxAsync(cmd, cancellationToken).ConfigureAwait(false),

                WasmWorkerOps.VaultGet => await HandleVaultGetAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.VaultSet => await HandleVaultSetAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.VaultDelete => await HandleVaultDeleteAsync(cmd, cancellationToken).ConfigureAwait(false),

                WasmWorkerOps.PermEvaluateResource => HandlePermEvaluateResource(cmd),
                WasmWorkerOps.PermEvaluateAgent => HandlePermEvaluateAgent(cmd),

                WasmWorkerOps.P2pInitReceive => await HandleP2pInitReceiveAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.P2pGetMissingChunks => await HandleP2pGetMissingChunksAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.P2pFinalize => await HandleP2pFinalizeAsync(cmd, cancellationToken).ConfigureAwait(false),
                WasmWorkerOps.P2pComputeChunkSha256 => HandleP2pComputeChunkSha256(cmd),

                WasmWorkerOps.CoreSpawnRequested or WasmWorkerOps.SpawnCoreAlias => HandleCoreSpawnRequested(cmd),

                _ => SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.UnknownCommand, $"Unknown worker command '{cmd.Op}'."),
            };
        }
        catch (JsonException ex)
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.InvalidJsonPayload, ex.Message);
        }
        catch (FormatException ex)
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.InvalidJsonPayload, ex.Message);
        }
        catch (WireProtocolException ex)
        {
            var code = WasmWorkerErrorCodes.FromWireProtocolError(ex.Kind);
            EmitWorkerError(cmd.ChannelId, code, ex.Message);
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, code, ex.Message);
        }
        catch (ArgumentException ex)
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.InvalidCommand, ex.Message);
        }
        catch (Exception ex) when (ex is InvalidOperationException or System.Net.WebSockets.WebSocketException)
        {
            EmitWorkerError(cmd.ChannelId, WasmWorkerErrorCodes.TransportError, ex.Message);
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.TransportError, ex.Message);
        }
        catch (Exception ex) when (ex is not OperationCanceledException)
        {
            EmitWorkerError(cmd.ChannelId, WasmWorkerErrorCodes.WorkerCommandFailed, ex.Message);
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.WorkerCommandFailed, ex.Message);
        }
    }

    private async Task<string> HandleChannelRegisterAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.RegisterChannelCommandData);
        var endpoint = new CachedEndpointRecord
        {
            ChannelId = data.ChannelId,
            Kind = string.IsNullOrEmpty(data.Kind) ? HostModeValues.Selfhost : data.Kind,
            EndpointUrl = data.EndpointUrl,
            ChannelTicketJwt = data.ChannelTicketJwt,
            TicketExpiresAtMs = data.TicketExpiresAtMs,
            LocalChatStyleOverride = data.LocalChatStyleOverride,
            ExecCursor = data.ExecCursor,
        };

        await _cacheStore.UpsertEndpointAsync(endpoint, ct).ConfigureAwait(false);
        var pending = await _outboxStore.GetPendingAsync(endpoint.ChannelId, ct).ConfigureAwait(false);
        var session = await EnsureSessionHydratedAsync(endpoint, pending, ct).ConfigureAwait(false);
        await session.UpdateEndpointAsync(endpoint, reconnectIfChanged: true).ConfigureAwait(false);

        var status = await session.GetStatusAsync().ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, status, WasmWorkerJsonContext.Default.ChannelStatusResponse);
    }

    private async Task<string> HandleChannelConnectAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.ChannelConnectCommandData);
        if (!_sessions.TryGetValue(data.ChannelId, out var session))
        {
            var stored = await _cacheStore.GetEndpointAsync(data.ChannelId, ct).ConfigureAwait(false);
            if (stored is null)
            {
                if (string.IsNullOrWhiteSpace(data.EndpointUrl))
                {
                    return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.ChannelNotFound, $"Channel '{data.ChannelId}' is not registered.");
                }

                stored = new CachedEndpointRecord
                {
                    ChannelId = data.ChannelId,
                    Kind = HostModeValues.Selfhost,
                    EndpointUrl = data.EndpointUrl,
                    ChannelTicketJwt = data.ChannelTicketJwt,
                };
                await _cacheStore.UpsertEndpointAsync(stored, ct).ConfigureAwait(false);
            }

            var pending = await _outboxStore.GetPendingAsync(data.ChannelId, ct).ConfigureAwait(false);
            session = await EnsureSessionHydratedAsync(stored, pending, ct).ConfigureAwait(false);
        }

        await session.ConnectAsync(data.EndpointUrl, data.ChannelTicketJwt).ConfigureAwait(false);
        var status = await session.GetStatusAsync().ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, status, WasmWorkerJsonContext.Default.ChannelStatusResponse);
    }

    private async Task<string> HandleChannelDisconnectAsync(WorkerCommandEnvelope cmd)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.ChannelIdCommandData);
        if (!_sessions.TryGetValue(data.ChannelId, out var session))
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.ChannelNotFound, $"Channel '{data.ChannelId}' is not registered.");
        }

        await session.DisconnectAsync("disconnected by command").ConfigureAwait(false);
        var status = await session.GetStatusAsync().ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, status, WasmWorkerJsonContext.Default.ChannelStatusResponse);
    }

    private async Task<string> HandleChannelStatusAsync(WorkerCommandEnvelope cmd)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.ChannelIdCommandData);
        if (!_sessions.TryGetValue(data.ChannelId, out var session))
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.ChannelNotFound, $"Channel '{data.ChannelId}' is not registered.");
        }

        var status = await session.GetStatusAsync().ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, status, WasmWorkerJsonContext.Default.ChannelStatusResponse);
    }

    private async Task<string> HandleSendWireFrameAsync(WorkerCommandEnvelope cmd)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.SendWireFrameCommandData);
        if (!_sessions.TryGetValue(data.ChannelId, out var session))
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.ChannelNotFound, $"Channel '{data.ChannelId}' is not registered.");
        }

        byte[] payloadBytes;
        if (!string.IsNullOrEmpty(data.Op))
        {
            using var emptyDoc = data.Data is null ? JsonDocument.Parse("{}") : null;
            var innerData = data.Data ?? emptyDoc!.RootElement.Clone();
            var env = new WireEnvelope { Op = data.Op, Data = innerData };
            payloadBytes = JsonSerializer.SerializeToUtf8Bytes(env, WasmWorkerJsonContext.Default.WireEnvelope);
        }
        else if (!string.IsNullOrEmpty(data.PayloadBase64))
        {
            payloadBytes = Convert.FromBase64String(data.PayloadBase64);
        }
        else
        {
            payloadBytes = Array.Empty<byte>();
        }

        var frameBytes = _codec.Encode(
            data.WireChannel,
            data.FrameType,
            data.Flags,
            data.RequestOrStreamId,
            payloadBytes,
            data.AllowCompression);

        try
        {
            await session.SendRawWireFrameAsync(frameBytes).ConfigureAwait(false);
            return SerializeOkResponse(cmd.Op, cmd.RequestId, null);
        }
        catch (Exception ex) when (ex is not OperationCanceledException)
        {
            EmitWorkerError(data.ChannelId, WasmWorkerErrorCodes.TransportError, ex.Message);
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.TransportError, ex.Message);
        }
    }

    private async Task<string> HandleImSendAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.ImSendCommandData);
        var nowMs = data.NowMs ?? DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();

        // Enforce 4 MiB wire frame cap BEFORE encoding or enqueuing to outbox.
        if (Encoding.UTF8.GetByteCount(data.Payload.Body) > WireFrameCodec.MaxPayloadBytes)
        {
            const string msg = "Message body exceeds maximum 4 MiB (4,194,304 bytes) wire frame limit.";
            EmitWorkerError(data.ChannelId, WasmWorkerErrorCodes.PayloadTooLarge, msg);
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.PayloadTooLarge, msg);
        }

        var serializedPayloadBytes = JsonSerializer.SerializeToUtf8Bytes(data.Payload, WasmWorkerJsonContext.Default.ImSendPayload);
        if (serializedPayloadBytes.Length + 32 > WireFrameCodec.MaxPayloadBytes &&
            WireJsonCodec.SerializeEnvelope(WireOp.ImSend, data.Payload, DenvJsonContext.Default.ImSendPayload).Length > WireFrameCodec.MaxPayloadBytes)
        {
            const string msg = "Serialized im.send envelope exceeds maximum 4 MiB wire frame limit.";
            EmitWorkerError(data.ChannelId, WasmWorkerErrorCodes.PayloadTooLarge, msg);
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.PayloadTooLarge, msg);
        }

        if (_sessions.TryGetValue(data.ChannelId, out var session))
        {
            var entry = await session.SendImAsync(data.Payload, nowMs, data.ForceOffline).ConfigureAwait(false);
            return SerializeOkResponse(cmd.Op, cmd.RequestId, entry, WasmWorkerJsonContext.Default.OutboxEntry);
        }

        // Channel has no active session yet: persist to durable IndexedDB outbox as Uncertain.
        var sm = new OutboxStateMachine();
        var item = sm.Enqueue(data.ChannelId, data.Payload, nowMs);
        var offlineEntry = item.Entry with { State = OutboxState.Uncertain };
        await _outboxStore.EnqueueAsync(offlineEntry, ct).ConfigureAwait(false);

        var payload = new OutboxUpdatedEventPayload
        {
            LocalId = offlineEntry.LocalId,
            ChannelId = offlineEntry.ChannelId,
            ConversationId = offlineEntry.ConversationId,
            ClientMsgId = offlineEntry.ClientMsgId,
            State = "uncertain",
        };
        var elem = JsonSerializer.SerializeToElement(payload, WasmWorkerJsonContext.Default.OutboxUpdatedEventPayload);
        EmitEvent(
            WasmWorkerEventTypes.OutboxQueued,
            offlineEntry.ChannelId,
            elem,
            new WorkerEventMessage
            {
                Type = WasmWorkerEventTypes.OutboxQueued,
                ChannelId = offlineEntry.ChannelId,
                OccurredAt = nowMs,
                Payload = elem,
                LocalId = offlineEntry.LocalId,
                ClientMsgId = offlineEntry.ClientMsgId,
                ConversationId = offlineEntry.ConversationId,
                State = "uncertain",
            });

        return SerializeOkResponse(cmd.Op, cmd.RequestId, offlineEntry, WasmWorkerJsonContext.Default.OutboxEntry);
    }

    private async Task<string> HandleImApplyGapFillAsync(WorkerCommandEnvelope cmd)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.ImApplyGapFillCommandData);
        if (!_sessions.TryGetValue(data.ChannelId, out var session))
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.ChannelNotFound, $"Channel '{data.ChannelId}' is not registered.");
        }

        var result = await session.ApplyGapFillMessagesAsync(data.ConversationId, data.Messages).ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, result, WasmWorkerJsonContext.Default.ImApplyGapFillResponse);
    }

    private async Task<string> HandleOutboxListAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        string? channelId = cmd.ChannelId;
        if (channelId is null && cmd.Data is { ValueKind: JsonValueKind.Object } d &&
            d.TryGetProperty("channel_id", out var prop) && prop.ValueKind == JsonValueKind.String)
        {
            channelId = prop.GetString();
        }

        var list = await _outboxStore.GetPendingAsync(channelId, ct).ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, list, WasmWorkerJsonContext.Default.IReadOnlyListOutboxEntry);
    }

    private async Task<string> HandleOutboxReplayAsync(WorkerCommandEnvelope cmd)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.OutboxReplayCommandData);
        if (!_sessions.TryGetValue(data.ChannelId, out var session))
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.ChannelNotFound, $"Channel '{data.ChannelId}' is not registered.");
        }

        var nowMs = data.NowMs ?? DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
        var result = await session.ReplayOutboxAsync(nowMs).ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, result, WasmWorkerJsonContext.Default.OutboxReplayResponse);
    }

    private async Task<string> HandleCacheUpsertConversationsAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.CacheUpsertConversationsData);
        foreach (var conv in data.Conversations)
        {
            await _cacheStore.UpsertConversationAsync(conv, ct).ConfigureAwait(false);
        }

        return SerializeOkResponse(cmd.Op, cmd.RequestId, null);
    }

    private async Task<string> HandleCacheListConversationsAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.CacheListConversationsData);
        var list = await _cacheStore.ListConversationsAsync(data.ChannelId, ct).ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, list, WasmWorkerJsonContext.Default.IReadOnlyListConversationDto);
    }

    private async Task<string> HandleCacheUpsertMessagesAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.CacheUpsertMessagesData);
        foreach (var msg in data.Messages)
        {
            await _cacheStore.UpsertMessageAsync(msg, ct).ConfigureAwait(false);
        }

        return SerializeOkResponse(cmd.Op, cmd.RequestId, null);
    }

    private async Task<string> HandleCacheListMessagesAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.CacheListMessagesData);
        var list = await _cacheStore.ListMessagesAsync(
            data.ChannelId,
            data.ConversationId,
            data.AfterSeq,
            data.Limit <= 0 ? 100 : data.Limit,
            ct).ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, list, WasmWorkerJsonContext.Default.IReadOnlyListMessageDto);
    }

    private async Task<string> HandleCacheUpsertTodayInboxAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.CacheUpsertTodayInboxData);
        await _cacheStore.UpsertTodayInboxItemAsync(data.Item, ct).ConfigureAwait(false);
        var inbox = await _cacheStore.GetTodayInboxAsync(ct).ConfigureAwait(false);
        var elem = JsonSerializer.SerializeToElement(inbox, WasmWorkerJsonContext.Default.TodayInboxResponse);
        EmitEvent(WasmWorkerEventTypes.TodayInboxUpdated, data.Item.ChannelId, elem, null);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, inbox, WasmWorkerJsonContext.Default.TodayInboxResponse);
    }

    private async Task<string> HandleCacheRemoveTodayInboxAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.CacheRemoveTodayInboxData);
        await _cacheStore.RemoveTodayInboxItemAsync(data.ItemId, ct).ConfigureAwait(false);
        var inbox = await _cacheStore.GetTodayInboxAsync(ct).ConfigureAwait(false);
        var elem = JsonSerializer.SerializeToElement(inbox, WasmWorkerJsonContext.Default.TodayInboxResponse);
        EmitEvent(WasmWorkerEventTypes.TodayInboxUpdated, null, elem, null);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, inbox, WasmWorkerJsonContext.Default.TodayInboxResponse);
    }

    private async Task<string> HandleCacheGetTodayInboxAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var inbox = await _cacheStore.GetTodayInboxAsync(ct).ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, inbox, WasmWorkerJsonContext.Default.TodayInboxResponse);
    }

    private async Task<string> HandleVaultGetAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.VaultKeyValueData);
        var val = await _secretVault.GetSecretAsync(data.Key, ct).ConfigureAwait(false);
        var resp = new VaultGetResponse
        {
            Key = data.Key,
            Value = val,
            Found = val is not null,
        };
        return SerializeOkResponse(cmd.Op, cmd.RequestId, resp, WasmWorkerJsonContext.Default.VaultGetResponse);
    }

    private async Task<string> HandleVaultSetAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.VaultKeyValueData);
        if (data.Value is null)
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.InvalidCommand, "Vault value cannot be null.");
        }

        await _secretVault.SetSecretAsync(data.Key, data.Value, ct).ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, null);
    }

    private async Task<string> HandleVaultDeleteAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.VaultKeyValueData);
        await _secretVault.DeleteSecretAsync(data.Key, ct).ConfigureAwait(false);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, null);
    }

    private string HandlePermEvaluateResource(WorkerCommandEnvelope cmd)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.PermEvaluateResourceData);
        var eval = PermissionEvaluator.EvaluateResource(
            data.Context,
            data.Branch,
            data.ResourceKind,
            data.ResourceId,
            data.Action,
            data.ConversationVisibility,
            data.MilestoneId);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, eval, WasmWorkerJsonContext.Default.PermissionEvalResult);
    }

    private string HandlePermEvaluateAgent(WorkerCommandEnvelope cmd)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.PermEvaluateAgentData);
        var eval = PermissionEvaluator.EvaluateAgentExecution(
            data.Context,
            data.AgentId,
            data.Action,
            data.SecondaryResourceKind,
            data.SecondaryResourceId);
        return SerializeOkResponse(cmd.Op, cmd.RequestId, eval, WasmWorkerJsonContext.Default.PermissionEvalResult);
    }

    private async Task<string> HandleP2pInitReceiveAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.P2pInitReceiveData);
        if (!P2pFileNameSanitizer.TrySanitizeReceiveFileName(data.Offer.FileName, out _, out var sanitizeErr))
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.InvalidFileName, sanitizeErr);
        }

        var state = P2pPartTransferState.FromOffer(data.Offer, data.ChunkSha256Hexes);
        await _p2pPartStore.InitializePartAsync(state, ct).ConfigureAwait(false);

        var progress = new P2pProgressEventPayload
        {
            TransferId = state.TransferId,
            Status = P2pTransferStatusValues.Accepted,
            FileName = state.FileName,
            CompletedChunks = state.Bitmap.CompletedCount,
            ChunkCount = state.ChunkCount,
            SizeBytes = state.SizeBytes,
        };
        var progressElem = JsonSerializer.SerializeToElement(progress, WasmWorkerJsonContext.Default.P2pProgressEventPayload);
        EmitEvent(WasmWorkerEventTypes.P2pProgress, null, progressElem, null);

        var missing = new P2pMissingChunksResponse
        {
            TransferId = state.TransferId,
            FileName = state.FileName,
            ChunkCount = state.ChunkCount,
            CompletedChunks = state.Bitmap.CompletedCount,
            IsComplete = state.IsComplete,
            MissingChunks = state.GetMissingChunks(),
        };
        return SerializeOkResponse(cmd.Op, cmd.RequestId, missing, WasmWorkerJsonContext.Default.P2pMissingChunksResponse);
    }

    private async Task<string> HandleP2pGetMissingChunksAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.P2pTransferIdData);
        var state = await _p2pPartStore.LoadStateAsync(data.TransferId, ct).ConfigureAwait(false);
        if (state is null)
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.P2pTransferNotFound, $"P2P transfer '{data.TransferId}' not found.");
        }

        var missing = new P2pMissingChunksResponse
        {
            TransferId = state.TransferId,
            FileName = state.FileName,
            ChunkCount = state.ChunkCount,
            CompletedChunks = state.Bitmap.CompletedCount,
            IsComplete = state.IsComplete,
            MissingChunks = state.GetMissingChunks(),
        };
        return SerializeOkResponse(cmd.Op, cmd.RequestId, missing, WasmWorkerJsonContext.Default.P2pMissingChunksResponse);
    }

    private async Task<string> HandleP2pFinalizeAsync(WorkerCommandEnvelope cmd, CancellationToken ct)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.P2pTransferIdData);
        var state = await _p2pPartStore.LoadStateAsync(data.TransferId, ct).ConfigureAwait(false);
        if (state is null)
        {
            return SerializeErrorResponse(cmd.Op, cmd.RequestId, WasmWorkerErrorCodes.P2pTransferNotFound, $"P2P transfer '{data.TransferId}' not found.");
        }

        if (!state.IsComplete)
        {
            var errMsg = $"Transfer '{data.TransferId}' is incomplete ({state.Bitmap.CompletedCount}/{state.ChunkCount} chunks).";
            return SerializeOkResponse(
                cmd.Op,
                cmd.RequestId,
                new P2pFinalizeResponse
                {
                    Ok = false,
                    TransferId = state.TransferId,
                    FileName = state.FileName,
                    SizeBytes = state.SizeBytes,
                    Sha256Hex = state.FileSha256Hex,
                    ErrorCode = WasmWorkerErrorCodes.P2pIncompleteTransfer,
                    ErrorMessage = errMsg,
                },
                WasmWorkerJsonContext.Default.P2pFinalizeResponse);
        }

        var savedPath = await _p2pPartStore.FinalizeAsync(state.TransferId, state.FileName, ct).ConfigureAwait(false);

        var progress = new P2pProgressEventPayload
        {
            TransferId = state.TransferId,
            Status = P2pTransferStatusValues.Completed,
            FileName = state.FileName,
            CompletedChunks = state.ChunkCount,
            ChunkCount = state.ChunkCount,
            SizeBytes = state.SizeBytes,
            SavedPath = savedPath,
        };
        var progressElem = JsonSerializer.SerializeToElement(progress, WasmWorkerJsonContext.Default.P2pProgressEventPayload);
        EmitEvent(WasmWorkerEventTypes.P2pProgress, null, progressElem, null);

        var resp = new P2pFinalizeResponse
        {
            Ok = true,
            TransferId = state.TransferId,
            FileName = state.FileName,
            SizeBytes = state.SizeBytes,
            Sha256Hex = state.FileSha256Hex,
            SavedPath = savedPath,
        };
        return SerializeOkResponse(cmd.Op, cmd.RequestId, resp, WasmWorkerJsonContext.Default.P2pFinalizeResponse);
    }

    private string HandleP2pComputeChunkSha256(WorkerCommandEnvelope cmd)
    {
        var data = DeserializeData(cmd, WasmWorkerJsonContext.Default.P2pComputeChunkSha256Data);
        var bytes = Convert.FromBase64String(data.DataBase64);
        var hex = P2pChunker.ComputeChunkSha256Hex(bytes);
        var resp = new P2pComputeChunkSha256Response
        {
            Sha256Hex = hex,
            SizeBytes = bytes.Length,
        };
        return SerializeOkResponse(cmd.Op, cmd.RequestId, resp, WasmWorkerJsonContext.Default.P2pComputeChunkSha256Response);
    }

    private string HandleCoreSpawnRequested(WorkerCommandEnvelope cmd)
    {
        var delegated = new CoreDelegatedPayload
        {
            Type = WasmWorkerEventTypes.CoreDelegated,
            Ok = false,
            ErrorCode = WasmWorkerErrorCodes.WasmWorkerCannotSpawnCore,
            DelegatedTo = "desktop_worker",
            Reason = "Browser WASM Worker cannot spawn local TinadecCore; delegate execution to desktop_worker.",
        };

        var elem = JsonSerializer.SerializeToElement(delegated, WasmWorkerJsonContext.Default.CoreDelegatedPayload);
        EmitEvent(
            WasmWorkerEventTypes.CoreDelegated,
            cmd.ChannelId,
            elem,
            new WorkerEventMessage
            {
                Type = WasmWorkerEventTypes.CoreDelegated,
                ChannelId = cmd.ChannelId,
                OccurredAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                Payload = elem,
                Ok = false,
                ErrorCode = WasmWorkerErrorCodes.WasmWorkerCannotSpawnCore,
                DelegatedTo = "desktop_worker",
                Message = delegated.Reason,
            });

        return SerializeOkResponse(cmd.Op, cmd.RequestId, delegated, WasmWorkerJsonContext.Default.CoreDelegatedPayload);
    }

    private async Task<WasmChannelSession> EnsureSessionHydratedAsync(
        CachedEndpointRecord endpoint,
        IReadOnlyList<OutboxEntry>? seedOutbox,
        CancellationToken ct)
    {
        if (_sessions.TryGetValue(endpoint.ChannelId, out var existing))
        {
            await existing.UpdateIdentityAsync(_deviceId, _clientKind, _deviceRole).ConfigureAwait(false);
            return existing;
        }

        var gapSync = new SeqGapSyncEngine();
        var cursors = await _cacheStore.GetSyncCursorsAsync(endpoint.ChannelId, ct).ConfigureAwait(false);
        foreach (var cursor in cursors)
        {
            gapSync.SeedConversationCursor(cursor.ConversationId, cursor.AfterSeq);
        }

        var execCursor = await _cacheStore.GetExecCursorAsync(endpoint.ChannelId, ct).ConfigureAwait(false);
        gapSync.SetExecCursor(Math.Max(execCursor, endpoint.ExecCursor));

        var outbox = new OutboxStateMachine(seedOutbox);
        var session = new WasmChannelSession(
            endpoint,
            _cacheStore,
            _outboxStore,
            _bridge,
            gapSync,
            outbox,
            _reconnectPolicy,
            _codec,
            _deviceId,
            _clientKind,
            _deviceRole,
            EmitEvent);

        if (_sessions.TryAdd(endpoint.ChannelId, session))
        {
            return session;
        }

        await session.DisposeAsync().ConfigureAwait(false);
        return _sessions[endpoint.ChannelId];
    }

    private static P2pVerifyChunkResult BuildChunkErrorResult(P2pPartTransferState state, int chunkIndex, string message) => new()
    {
        Ok = false,
        TransferId = state.TransferId,
        ChunkIndex = chunkIndex,
        CompletedChunks = state.Bitmap.CompletedCount,
        ChunkCount = state.ChunkCount,
        IsComplete = state.IsComplete,
        ErrorCode = WasmWorkerErrorCodes.P2pChunkInvalid,
        ErrorMessage = message,
    };

    private static T DeserializeData<T>(WorkerCommandEnvelope cmd, System.Text.Json.Serialization.Metadata.JsonTypeInfo<T> typeInfo)
    {
        if (cmd.Data is not { ValueKind: not JsonValueKind.Null and not JsonValueKind.Undefined } data)
        {
            throw new JsonException($"Command '{cmd.Op}' requires a 'data' object.");
        }

        return data.Deserialize(typeInfo)
            ?? throw new JsonException($"Command '{cmd.Op}' data deserialized to null.");
    }

    private void EmitWorkerError(string? channelId, string code, string message)
    {
        var err = new WorkerErrorDto { Code = code, Message = message };
        var elem = JsonSerializer.SerializeToElement(err, WasmWorkerJsonContext.Default.WorkerErrorDto);
        EmitEvent(
            WasmWorkerEventTypes.WorkerError,
            channelId,
            elem,
            new WorkerEventMessage
            {
                Type = WasmWorkerEventTypes.WorkerError,
                ChannelId = channelId,
                OccurredAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                Payload = elem,
                Code = code,
                Message = message,
            });
    }

    private void EmitEvent(string type, string? channelId, JsonElement? payload, WorkerEventMessage? custom)
    {
        var msg = custom ?? new WorkerEventMessage
        {
            Type = type,
            ChannelId = channelId,
            OccurredAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
            Payload = payload,
        };
        var json = JsonSerializer.Serialize(msg, WasmWorkerJsonContext.Default.WorkerEventMessage);
        _bridge.EmitWorkerEvent(json);
    }

    private static string SerializeOkResponse<T>(
        string op,
        string? requestId,
        T data,
        System.Text.Json.Serialization.Metadata.JsonTypeInfo<T> typeInfo)
    {
        var elem = JsonSerializer.SerializeToElement(data, typeInfo);
        var resp = new WorkerCommandResponse
        {
            Ok = true,
            Op = op,
            RequestId = requestId,
            Data = elem,
        };
        return JsonSerializer.Serialize(resp, WasmWorkerJsonContext.Default.WorkerCommandResponse);
    }

    private static string SerializeOkResponse(string op, string? requestId, JsonElement? data)
    {
        var resp = new WorkerCommandResponse
        {
            Ok = true,
            Op = op,
            RequestId = requestId,
            Data = data,
        };
        return JsonSerializer.Serialize(resp, WasmWorkerJsonContext.Default.WorkerCommandResponse);
    }

    private static string SerializeErrorResponse(string op, string? requestId, string code, string message)
    {
        var resp = new WorkerCommandResponse
        {
            Ok = false,
            Op = op,
            RequestId = requestId,
            Error = new WorkerErrorDto
            {
                Code = code,
                Message = message,
                RequestId = requestId,
            },
        };
        return JsonSerializer.Serialize(resp, WasmWorkerJsonContext.Default.WorkerCommandResponse);
    }

    public async ValueTask DisposeAsync()
    {
        foreach (var session in _sessions.Values)
        {
            await session.DisposeAsync().ConfigureAwait(false);
        }

        _sessions.Clear();
        _initGate.Dispose();
    }
}
