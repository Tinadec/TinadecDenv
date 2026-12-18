using System.Net;
using System.Net.Http.Headers;
using System.Net.Sockets;
using System.Net.WebSockets;
using System.Text;
using System.Text.Json;
using Microsoft.AspNetCore.Http.Features;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon.CoreBridge;
using TinadecDenv.Daemon.Network;
using TinadecDenv.Daemon.P2P;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Protocol;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;

namespace TinadecDenv.Daemon.LocalApi;

internal static class LocalApiEndpoints
{
    private static readonly string[] ProxyMethods = ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"];

    public static void Map(
        WebApplication app,
        DaemonOptions options,
        SqliteClientCacheStore cacheStore,
        ChannelConnectionManager channelManager,
        LocalWsHub wsHub,
        P2pTransferService p2pService,
        CoreBridgeService coreBridge,
        HttpClient proxyHttpClient,
        Func<int> getBoundPort)
    {
        MapRoute(app, "/local/v1/health", ["GET"], async ctx =>
        {
            var endpoints = await cacheStore.ListEndpointsAsync(ctx.RequestAborted).ConfigureAwait(false);
            var health = new LocalHealthResponse
            {
                Status = "ok",
                Version = "0.1.0",
                Port = getBoundPort(),
                Pid = Environment.ProcessId,
                UserId = options.UserId,
                ChannelsCount = endpoints.Count,
            };
            await WriteJsonAsync(ctx, HttpStatusCode.OK, health, DaemonJsonContext.Default.LocalHealthResponse).ConfigureAwait(false);
        });

        MapRoute(app, ApiRoute.LocalTodayInbox, ["GET"], async ctx =>
        {
            var inbox = await cacheStore.GetTodayInboxAsync(ctx.RequestAborted).ConfigureAwait(false);
            await WriteJsonAsync(ctx, HttpStatusCode.OK, inbox, DenvJsonContext.Default.TodayInboxResponse).ConfigureAwait(false);
        });

        MapRoute(app, ApiRoute.LocalP2pSendFile, ["POST"], async ctx =>
        {
            var req = await ReadJsonAsync(ctx, DenvJsonContext.Default.P2pSendFileRequest).ConfigureAwait(false);
            if (req is null)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_request", "Invalid P2pSendFileRequest JSON.").ConfigureAwait(false);
                return;
            }

            try
            {
                var resp = await p2pService.SendFileAsync(req, ctx.RequestAborted).ConfigureAwait(false);
                await WriteJsonAsync(ctx, HttpStatusCode.OK, resp, DenvJsonContext.Default.P2pSendFileResponse).ConfigureAwait(false);
            }
            catch (FileNotFoundException ex)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.NotFound, "file_not_found", ex.Message).ConfigureAwait(false);
            }
            catch (Exception ex) when (ex is ArgumentException or NotSupportedException)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_file_name", ex.Message).ConfigureAwait(false);
            }
            catch (UnauthorizedAccessException ex)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.Forbidden, "p2p_unauthorized", ex.Message).ConfigureAwait(false);
            }
            catch (IOException ex)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "file_read_error", ex.Message).ConfigureAwait(false);
            }
        });

        MapRoute(app, ApiRoute.LocalP2pAcceptFile, ["POST"], async ctx =>
        {
            var req = await ReadJsonAsync(ctx, DenvJsonContext.Default.P2pAcceptFileRequest).ConfigureAwait(false);
            if (req is null)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_request", "Invalid P2pAcceptFileRequest JSON.").ConfigureAwait(false);
                return;
            }

            try
            {
                var resp = await p2pService.AcceptFileAsync(req, ctx.RequestAborted).ConfigureAwait(false);
                await WriteJsonAsync(ctx, HttpStatusCode.OK, resp, DenvJsonContext.Default.P2pAcceptFileResponse).ConfigureAwait(false);
            }
            catch (KeyNotFoundException ex)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.NotFound, "transfer_not_found", ex.Message).ConfigureAwait(false);
            }
            catch (Exception ex) when (ex is ArgumentException or NotSupportedException)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_save_dir", ex.Message).ConfigureAwait(false);
            }
            catch (Exception ex) when (ex is InvalidDataException or FormatException)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "integrity_error", ex.Message).ConfigureAwait(false);
            }
            catch (UnauthorizedAccessException ex)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.Forbidden, "p2p_unauthorized", ex.Message).ConfigureAwait(false);
            }
            catch (Exception ex) when (ex is IOException or SocketException)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadGateway, "p2p_transfer_io_error", ex.Message).ConfigureAwait(false);
            }
        });

        MapRoute(app, "/local/v1/channels/{channelId}/endpoint", ["PUT"], async ctx =>
        {
            var routeChannelId = ctx.Request.RouteValues["channelId"]?.ToString();
            await HandleRegisterChannelEndpointAsync(ctx, routeChannelId, cacheStore, channelManager).ConfigureAwait(false);
        });

        MapRoute(app, "/local/v1/channels/register", ["POST"], async ctx =>
        {
            await HandleRegisterChannelEndpointAsync(ctx, null, cacheStore, channelManager).ConfigureAwait(false);
        });

        MapRoute(app, ApiRoute.LocalOfficeStatus, ["GET"], async ctx =>
        {
            var status = await coreBridge.GetOfficeStatusAsync(ctx.RequestAborted).ConfigureAwait(false);
            await WriteJsonAsync(ctx, HttpStatusCode.OK, status, DenvJsonContext.Default.OfficeStatusResponse).ConfigureAwait(false);
        });

        MapRoute(app, ApiRoute.LocalOfficeOpenSession, ["POST"], async ctx =>
        {
            var (ok, req) = await TryReadOptionalJsonAsync(ctx, DaemonJsonContext.Default.DaemonOfficeOpenRequest).ConfigureAwait(false);
            if (!ok || req is null)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_json", "Invalid OfficeOpenSessionRequest JSON.").ConfigureAwait(false);
                return;
            }

            var contractReq = new OfficeOpenSessionRequest
            {
                SessionId = req.SessionId,
                RunId = req.RunId,
            };
            var resp = await coreBridge.OpenSessionAsync(contractReq, req.BoardId, ctx.RequestAborted).ConfigureAwait(false);
            await WriteJsonAsync(ctx, HttpStatusCode.OK, resp, DenvJsonContext.Default.OfficeOpenSessionResponse).ConfigureAwait(false);
        });

        MapRoute(app, "/local/v1/office/wake", ["POST"], async ctx =>
        {
            try
            {
                var coreUrl = await coreBridge.EnsureCoreReadyAsync(ctx.RequestAborted).ConfigureAwait(false);
                var resp = new CoreWakeResponse
                {
                    CoreUrl = coreUrl,
                    ManagedByDaemon = coreBridge.OwnsCoreProcess,
                    Ready = true,
                };
                await WriteJsonAsync(ctx, HttpStatusCode.OK, resp, DaemonJsonContext.Default.CoreWakeResponse).ConfigureAwait(false);
            }
            catch (Exception ex) when (ex is InvalidOperationException or TimeoutException)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.ServiceUnavailable, "worker_boot_failed", ex.Message).ConfigureAwait(false);
            }
        });

        MapRoute(app, "/local/v1/terminal/status", ["GET"], async ctx =>
        {
            var status = await coreBridge.GetTerminalStatusAsync(ctx.RequestAborted).ConfigureAwait(false);
            await WriteJsonAsync(ctx, HttpStatusCode.OK, status, DaemonJsonContext.Default.TerminalStatusResponse).ConfigureAwait(false);
        });

        MapRoute(app, "/local/v1/terminal/wake", ["POST"], async ctx =>
        {
            var (ok, req) = await TryReadOptionalJsonAsync(ctx, DaemonJsonContext.Default.TerminalWakeRequest).ConfigureAwait(false);
            if (!ok || req is null)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_json", "Invalid TerminalWakeRequest JSON.").ConfigureAwait(false);
                return;
            }

            var profile = string.Equals(req.Profile, "brain", StringComparison.OrdinalIgnoreCase)
                ? TerminalProfile.Brain
                : TerminalProfile.Hand;

            try
            {
                var status = await coreBridge.EnsureTerminalReadyAsync(
                    profile,
                    new TerminalWakeOptions
                    {
                        Profile = profile,
                        JoinCode = req.JoinCode,
                        ServerUrl = req.ServerUrl,
                        WorkspacePath = req.WorkspacePath,
                        NodeName = req.NodeName,
                        Offline = req.Offline,
                        ReadinessProbeUrl = req.ReadinessProbeUrl,
                    },
                    ctx.RequestAborted).ConfigureAwait(false);
                await WriteJsonAsync(ctx, HttpStatusCode.OK, status, DaemonJsonContext.Default.TerminalStatusResponse).ConfigureAwait(false);
            }
            catch (Exception ex) when (ex is InvalidOperationException or TimeoutException)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.ServiceUnavailable, "terminal_boot_failed", ex.Message).ConfigureAwait(false);
            }
        });

        MapRoute(app, ApiRoute.LocalWs, ["GET"], async ctx =>
        {
            if (!ctx.WebSockets.IsWebSocketRequest)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "websocket_required", "Expected WebSocket upgrade request.").ConfigureAwait(false);
                return;
            }

            string? subProtocol = null;
            foreach (var proto in ctx.WebSockets.WebSocketRequestedProtocols)
            {
                if (proto.StartsWith("bearer.", StringComparison.OrdinalIgnoreCase))
                {
                    subProtocol = proto;
                    break;
                }
            }

            using var socket = subProtocol is not null
                ? await ctx.WebSockets.AcceptWebSocketAsync(subProtocol).ConfigureAwait(false)
                : await ctx.WebSockets.AcceptWebSocketAsync().ConfigureAwait(false);

            await HandleLocalWsSessionAsync(socket, wsHub, cacheStore, channelManager, coreBridge, ctx.RequestAborted).ConfigureAwait(false);
        });

        MapRoute(app, "/api/v1/channels/{channelId}/{**rest}", ProxyMethods, async ctx =>
        {
            var channelId = ctx.Request.RouteValues["channelId"]?.ToString() ?? string.Empty;
            var rest = ctx.Request.RouteValues["rest"]?.ToString() ?? string.Empty;

            if (string.IsNullOrWhiteSpace(channelId) || HasTraversalSegment(channelId))
            {
                await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_channel", "Missing or invalid channelId.").ConfigureAwait(false);
                return;
            }

            var rawTargetPath = ctx.Features.Get<IHttpRequestFeature>()?.RawTarget;
            if (rawTargetPath is not null)
            {
                var qIdx = rawTargetPath.IndexOf('?');
                if (qIdx >= 0)
                {
                    rawTargetPath = rawTargetPath[..qIdx];
                }
            }

            if (HasTraversalSegment(rest) || (rawTargetPath is not null && HasTraversalSegment(rawTargetPath)))
            {
                await WriteProblemAsync(
                    ctx,
                    HttpStatusCode.BadRequest,
                    "invalid_proxy_path",
                    "Proxy path cannot contain '..' traversal segments.").ConfigureAwait(false);
                return;
            }

            var endpoint = await cacheStore.GetEndpointAsync(channelId, ctx.RequestAborted).ConfigureAwait(false);
            if (endpoint is null)
            {
                await WriteProblemAsync(ctx, HttpStatusCode.NotFound, "channel_not_joined", $"Channel '{channelId}' is not joined.").ConfigureAwait(false);
                return;
            }

            await HandleChannelProxyAsync(ctx, endpoint, rest, cacheStore, channelManager, proxyHttpClient).ConfigureAwait(false);
        });
    }

    private static async Task HandleRegisterChannelEndpointAsync(
        HttpContext ctx,
        string? routeChannelId,
        SqliteClientCacheStore cacheStore,
        ChannelConnectionManager channelManager)
    {
        var req = await ReadJsonAsync(ctx, DaemonJsonContext.Default.RegisterChannelEndpointRequest).ConfigureAwait(false);
        if (req is null)
        {
            await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_request", "Invalid channel endpoint registration JSON.").ConfigureAwait(false);
            return;
        }

        if (!string.IsNullOrWhiteSpace(routeChannelId) &&
            !string.IsNullOrWhiteSpace(req.ChannelId) &&
            !string.Equals(routeChannelId, req.ChannelId, StringComparison.Ordinal))
        {
            await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "channel_id_mismatch", "Route channelId does not match request channel_id.").ConfigureAwait(false);
            return;
        }

        var channelId = !string.IsNullOrWhiteSpace(routeChannelId) ? routeChannelId : req.ChannelId;
        if (string.IsNullOrWhiteSpace(channelId) || HasTraversalSegment(channelId) || channelId.IndexOfAny(['/', '\\']) >= 0)
        {
            await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_channel", "Missing or invalid channel_id.").ConfigureAwait(false);
            return;
        }

        if (string.IsNullOrWhiteSpace(req.EndpointUrl) ||
            !Uri.TryCreate(req.EndpointUrl, UriKind.Absolute, out var parsedUri) ||
            parsedUri.Scheme is not ("http" or "https" or "ws" or "wss"))
        {
            await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_endpoint_url", "endpoint_url must be an absolute http/https/ws/wss URI.").ConfigureAwait(false);
            return;
        }

        var kind = string.IsNullOrWhiteSpace(req.Kind) ? HostModeValues.Selfhost : req.Kind;
        if (!HostModeValues.IsValid(kind))
        {
            await WriteProblemAsync(ctx, HttpStatusCode.BadRequest, "invalid_host_mode", $"Unsupported channel kind '{kind}'.").ConfigureAwait(false);
            return;
        }

        var existing = await cacheStore.GetEndpointAsync(channelId, ctx.RequestAborted).ConfigureAwait(false);
        var record = new CachedEndpointRecord
        {
            ChannelId = channelId,
            Kind = kind,
            EndpointUrl = req.EndpointUrl.TrimEnd('/'),
            ChannelTicketJwt = req.ChannelTicketJwt,
            TicketExpiresAtMs = req.TicketExpiresAtMs,
            LocalChatStyleOverride = req.LocalChatStyleOverride ?? existing?.LocalChatStyleOverride,
            ExecCursor = req.ExecCursor ?? existing?.ExecCursor ?? 0,
        };

        await cacheStore.UpsertEndpointAsync(record, ctx.RequestAborted).ConfigureAwait(false);
        await channelManager.EnsureChannelStartedAsync(record, ctx.RequestAborted).ConfigureAwait(false);
        await WriteJsonAsync(ctx, HttpStatusCode.OK, record, DaemonJsonContext.Default.CachedEndpointRecord).ConfigureAwait(false);
    }

    private static bool HasTraversalSegment(string path)
    {
        if (string.IsNullOrEmpty(path))
        {
            return false;
        }

        if (ContainsDotDot(path))
        {
            return true;
        }

        try
        {
            var decoded = Uri.UnescapeDataString(path);
            if (!string.Equals(decoded, path, StringComparison.Ordinal) && ContainsDotDot(decoded))
            {
                return true;
            }
        }
        catch (UriFormatException)
        {
            return true;
        }

        return false;

        static bool ContainsDotDot(string candidate)
        {
            var segments = candidate.Split(['/', '\\'], StringSplitOptions.RemoveEmptyEntries);
            foreach (var seg in segments)
            {
                if (seg == "..")
                {
                    return true;
                }

                try
                {
                    if (Uri.UnescapeDataString(seg) == "..")
                    {
                        return true;
                    }
                }
                catch (UriFormatException)
                {
                    return true;
                }
            }

            return false;
        }
    }

    private static void MapRoute(IEndpointRouteBuilder endpoints, string pattern, string[] methods, RequestDelegate handler)
        => endpoints.MapMethods(pattern, methods, handler);

    private static async Task HandleChannelProxyAsync(
        HttpContext ctx,
        Protocol.Abstractions.CachedEndpointRecord endpoint,
        string rest,
        SqliteClientCacheStore cacheStore,
        ChannelConnectionManager channelManager,
        HttpClient proxyHttpClient)
    {
        var normalizedRest = rest.TrimStart('/');
        var targetUrl = $"{endpoint.EndpointUrl.TrimEnd('/')}/api/v1/{normalizedRest}{ctx.Request.QueryString}";

        byte[]? requestBodyBytes = null;
        if (ctx.Request.ContentLength is > 0 || !HttpMethods.IsGet(ctx.Request.Method) && !HttpMethods.IsHead(ctx.Request.Method))
        {
            using var ms = new MemoryStream();
            await ctx.Request.Body.CopyToAsync(ms, ctx.RequestAborted).ConfigureAwait(false);
            if (ms.Length > 0)
            {
                requestBodyBytes = ms.ToArray();
            }
        }

        try
        {
            using var upstreamReq = new HttpRequestMessage(new HttpMethod(ctx.Request.Method), targetUrl);
            if (!string.IsNullOrEmpty(endpoint.ChannelTicketJwt))
            {
                upstreamReq.Headers.Authorization = new AuthenticationHeaderValue("Bearer", endpoint.ChannelTicketJwt);
            }

            if (requestBodyBytes is not null)
            {
                upstreamReq.Content = new ByteArrayContent(requestBodyBytes);
                if (!string.IsNullOrEmpty(ctx.Request.ContentType))
                {
                    upstreamReq.Content.Headers.TryAddWithoutValidation("Content-Type", ctx.Request.ContentType);
                }
            }

            using var upstreamResp = await proxyHttpClient.SendAsync(upstreamReq, HttpCompletionOption.ResponseContentRead, ctx.RequestAborted).ConfigureAwait(false);
            var responseBytes = await upstreamResp.Content.ReadAsByteArrayAsync(ctx.RequestAborted).ConfigureAwait(false);

            if (upstreamResp.IsSuccessStatusCode)
            {
                await UpdateCacheFromProxyResponseAsync(
                    ctx.Request.Method,
                    endpoint.ChannelId,
                    normalizedRest,
                    responseBytes,
                    cacheStore,
                    ctx.RequestAborted).ConfigureAwait(false);
            }

            ctx.Response.StatusCode = (int)upstreamResp.StatusCode;
            if (upstreamResp.Content.Headers.ContentType is { } ct)
            {
                ctx.Response.ContentType = ct.ToString();
            }

            if (responseBytes.Length > 0)
            {
                await ctx.Response.Body.WriteAsync(responseBytes, ctx.RequestAborted).ConfigureAwait(false);
            }
        }
        catch (Exception ex) when (ex is HttpRequestException || (ex is TaskCanceledException && !ctx.RequestAborted.IsCancellationRequested))
        {
            await HandleOfflineProxyFallbackAsync(
                ctx,
                endpoint.ChannelId,
                normalizedRest,
                requestBodyBytes,
                cacheStore,
                channelManager).ConfigureAwait(false);
        }
    }

    private static async Task UpdateCacheFromProxyResponseAsync(
        string method,
        string channelId,
        string rest,
        byte[] responseBytes,
        SqliteClientCacheStore cacheStore,
        CancellationToken ct)
    {
        if (!HttpMethods.IsGet(method) || responseBytes.Length == 0)
        {
            return;
        }

        try
        {
            if (string.Equals(rest, "conversations", StringComparison.OrdinalIgnoreCase))
            {
                var list = JsonSerializer.Deserialize(responseBytes, DenvJsonContext.Default.ConversationsListResponse);
                if (list is not null)
                {
                    foreach (var conv in list.Items)
                    {
                        await cacheStore.UpsertConversationAsync(conv, ct).ConfigureAwait(false);
                    }
                }
            }
            else if (TryParseConversationMessagesRoute(rest, out var conversationId))
            {
                var page = JsonSerializer.Deserialize(responseBytes, DenvJsonContext.Default.MessagesPageResponse);
                if (page is not null)
                {
                    var localSeq = await cacheStore.GetConversationSeqAsync(channelId, conversationId, ct).ConfigureAwait(false);
                    foreach (var msg in page.Items.OrderBy(message => message.Seq))
                    {
                        await cacheStore.UpsertMessageAsync(msg, ct).ConfigureAwait(false);
                        if (msg.Seq == localSeq + 1) localSeq = msg.Seq;
                    }

                    if (localSeq > 0)
                    {
                        await cacheStore.SetConversationSeqAsync(channelId, conversationId, localSeq, ct).ConfigureAwait(false);
                    }
                }
            }
        }
        catch (JsonException)
        {
        }
    }

    private static async Task HandleOfflineProxyFallbackAsync(
        HttpContext ctx,
        string channelId,
        string rest,
        byte[]? requestBodyBytes,
        SqliteClientCacheStore cacheStore,
        ChannelConnectionManager channelManager)
    {
        if (HttpMethods.IsGet(ctx.Request.Method))
        {
            if (string.Equals(rest, "conversations", StringComparison.OrdinalIgnoreCase))
            {
                var convs = await cacheStore.ListConversationsAsync(channelId, ctx.RequestAborted).ConfigureAwait(false);
                ctx.Response.Headers["X-Denv-Cache"] = "offline";
                await WriteJsonAsync(
                    ctx,
                    HttpStatusCode.OK,
                    new ConversationsListResponse { Items = convs },
                    DenvJsonContext.Default.ConversationsListResponse).ConfigureAwait(false);
                return;
            }

            if (TryParseConversationMessagesRoute(rest, out var conversationId))
            {
                long afterSeq = 0;
                if (ctx.Request.Query.TryGetValue("after_seq", out var afterSeqVal) &&
                    long.TryParse(afterSeqVal.ToString(), out var parsedAfter))
                {
                    afterSeq = parsedAfter;
                }

                var msgs = await cacheStore.ListMessagesAsync(channelId, conversationId, afterSeq, 100, ctx.RequestAborted).ConfigureAwait(false);
                ctx.Response.Headers["X-Denv-Cache"] = "offline";
                await WriteJsonAsync(
                    ctx,
                    HttpStatusCode.OK,
                    new MessagesPageResponse { Items = msgs, HasMore = false },
                    DenvJsonContext.Default.MessagesPageResponse).ConfigureAwait(false);
                return;
            }
        }
        else if (HttpMethods.IsPost(ctx.Request.Method) &&
                 TryParseConversationMessagesRoute(rest, out var postConvId) &&
                 requestBodyBytes is { Length: > 0 })
        {
            try
            {
                var imSend = JsonSerializer.Deserialize(requestBodyBytes, DenvJsonContext.Default.ImSendPayload);
                if (imSend is not null)
                {
                    var normalized = string.IsNullOrEmpty(imSend.ConversationId)
                        ? imSend with { ConversationId = postConvId }
                        : imSend;
                    var entry = await channelManager.SendImAsync(channelId, normalized, ctx.RequestAborted).ConfigureAwait(false);
                    await WriteJsonAsync(
                        ctx,
                        HttpStatusCode.Accepted,
                        new OfflineQueuedMessageResponse
                        {
                            Queued = true,
                            LocalId = entry.LocalId,
                            ClientMsgId = entry.ClientMsgId,
                            State = entry.State.ToString().ToLowerInvariant(),
                        },
                        DaemonJsonContext.Default.OfflineQueuedMessageResponse).ConfigureAwait(false);
                    return;
                }
            }
            catch (JsonException)
            {
            }
        }

        await WriteProblemAsync(
            ctx,
            HttpStatusCode.ServiceUnavailable,
            "channel_offline",
            $"Channel '{channelId}' upstream endpoint is unreachable.").ConfigureAwait(false);
    }

    private static bool TryParseConversationMessagesRoute(string rest, out string conversationId)
    {
        conversationId = string.Empty;
        var parts = rest.Split('/', StringSplitOptions.RemoveEmptyEntries);
        if (parts.Length == 3 &&
            string.Equals(parts[0], "conversations", StringComparison.OrdinalIgnoreCase) &&
            string.Equals(parts[2], "messages", StringComparison.OrdinalIgnoreCase))
        {
            conversationId = parts[1];
            return true;
        }

        return false;
    }

    private static async Task HandleLocalWsSessionAsync(
        WebSocket socket,
        LocalWsHub wsHub,
        SqliteClientCacheStore cacheStore,
        ChannelConnectionManager channelManager,
        CoreBridgeService coreBridge,
        CancellationToken cancellationToken)
    {
        using var sessionCts = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
        using var sendGate = new SemaphoreSlim(1, 1);
        var slowConsumer = 0;
        var (subId, reader) = wsHub.Subscribe(() =>
        {
            Interlocked.Exchange(ref slowConsumer, 1);
            sessionCts.Cancel();
        });

        async Task SendEventAsync(LocalWsEvent evt)
        {
            await sendGate.WaitAsync(sessionCts.Token).ConfigureAwait(false);
            try
            {
                var bytes = JsonSerializer.SerializeToUtf8Bytes(evt, DenvJsonContext.Default.LocalWsEvent);
                await socket.SendAsync(bytes, WebSocketMessageType.Text, true, sessionCts.Token).ConfigureAwait(false);
            }
            finally
            {
                sendGate.Release();
            }
        }

        var sendLoop = Task.Run(async () =>
        {
            try
            {
                await foreach (var evt in reader.ReadAllAsync(sessionCts.Token).ConfigureAwait(false))
                {
                    if (socket.State != WebSocketState.Open)
                    {
                        break;
                    }

                    await SendEventAsync(evt).ConfigureAwait(false);
                }
            }
            catch (Exception ex) when (ex is OperationCanceledException or WebSocketException or IOException)
            {
            }
            finally
            {
                await sessionCts.CancelAsync().ConfigureAwait(false);
            }
        });

        var receiveBuffer = new byte[16384];
        try
        {
            while (!sessionCts.IsCancellationRequested && socket.State == WebSocketState.Open)
            {
                using var ms = new MemoryStream();
                WebSocketReceiveResult result;
                do
                {
                    result = await socket.ReceiveAsync(receiveBuffer, sessionCts.Token).ConfigureAwait(false);
                    if (result.MessageType == WebSocketMessageType.Close)
                    {
                        await socket.CloseOutputAsync(WebSocketCloseStatus.NormalClosure, "closed", CancellationToken.None).ConfigureAwait(false);
                        return;
                    }

                    if (ms.Length + result.Count > WireFrameCodec.MaxPayloadBytes * 2L)
                    {
                        await socket.CloseOutputAsync(WebSocketCloseStatus.MessageTooBig, "command_too_large", CancellationToken.None).ConfigureAwait(false);
                        return;
                    }
                    ms.Write(receiveBuffer, 0, result.Count);
                } while (!result.EndOfMessage);

                if (result.MessageType == WebSocketMessageType.Text && ms.Length > 0)
                {
                    await ProcessLocalWsCommandAsync(ms.ToArray(), cacheStore, channelManager, coreBridge, SendEventAsync, sessionCts.Token).ConfigureAwait(false);
                }
            }
        }
        catch (Exception ex) when (ex is OperationCanceledException or WebSocketException)
        {
        }
        finally
        {
            wsHub.Unsubscribe(subId);
            await sessionCts.CancelAsync().ConfigureAwait(false);
            await sendLoop.ConfigureAwait(false);
            if (Volatile.Read(ref slowConsumer) != 0 && socket.State is WebSocketState.Open or WebSocketState.CloseReceived)
            {
                try
                {
                    using var closeCts = new CancellationTokenSource(TimeSpan.FromSeconds(2));
                    await socket.CloseOutputAsync(WebSocketCloseStatus.PolicyViolation, "slow_consumer", closeCts.Token).ConfigureAwait(false);
                }
                catch (Exception ex) when (ex is OperationCanceledException or WebSocketException)
                {
                    socket.Abort();
                }
            }
        }
    }

    private static async Task ProcessLocalWsCommandAsync(
        byte[] jsonBytes,
        SqliteClientCacheStore cacheStore,
        ChannelConnectionManager channelManager,
        CoreBridgeService coreBridge,
        Func<LocalWsEvent, Task> sendEventAsync,
        CancellationToken ct)
    {
        LocalWsClientCommand? cmd = null;
        LocalCommandError? error = null;
        try
        {
            cmd = JsonSerializer.Deserialize(jsonBytes, DaemonJsonContext.Default.LocalWsClientCommand);
            if (cmd is null)
            {
                return;
            }

            switch (cmd.Command)
            {
                case "channel.send_wire_frame":
                    if (string.IsNullOrWhiteSpace(cmd.ChannelId) || cmd.Payload is not { } wireElement)
                        throw new ArgumentException("channel_id and payload are required.");
                    var wire = wireElement.Deserialize(DaemonJsonContext.Default.LocalSendWireFrameCommand)
                        ?? throw new ArgumentException("Wire command payload is required.");
                    if (!string.Equals(cmd.ChannelId, wire.ChannelId, StringComparison.Ordinal))
                        throw new ArgumentException("Envelope and payload channel_id must match.");
                    if ((wire.Flags & ~(WireFlag.ExpectAck | WireFlag.Error)) != 0)
                        throw new ArgumentException("Unsupported wire flags; compression is managed by the codec.");
                    byte[] payload;
                    if (!string.IsNullOrEmpty(wire.Op))
                    {
                        if (!string.IsNullOrEmpty(wire.PayloadBase64))
                            throw new ArgumentException("op/data and payload_base64 are mutually exclusive.");
                        using var empty = wire.Data is null ? JsonDocument.Parse("{}") : null;
                        payload = JsonSerializer.SerializeToUtf8Bytes(new WireEnvelope
                        {
                            Op = wire.Op,
                            Data = wire.Data ?? empty!.RootElement,
                        }, DaemonJsonContext.Default.WireEnvelope);
                    }
                    else
                    {
                        if (wire.PayloadBase64?.Length > ((WireFrameCodec.MaxPayloadBytes + 2L) / 3L) * 4L)
                            throw new ArgumentException("Wire payload exceeds the maximum size.");
                        payload = string.IsNullOrEmpty(wire.PayloadBase64) ? [] : Convert.FromBase64String(wire.PayloadBase64);
                    }
                    var frame = WireFrameCodec.Default.Encode(wire.WireChannel, wire.FrameType,
                        wire.Flags, wire.RequestOrStreamId, payload, wire.AllowCompression);
                    await channelManager.SendWireFrameAsync(cmd.ChannelId, frame, ct).ConfigureAwait(false);
                    break;

                case WireOp.ImSend when !string.IsNullOrEmpty(cmd.ChannelId) && cmd.Payload is { } imElem:
                    var imPayload = imElem.Deserialize(DenvJsonContext.Default.ImSendPayload);
                    if (imPayload is null) throw new ArgumentException("IM payload is required.");
                    await channelManager.SendImAsync(cmd.ChannelId, imPayload, ct).ConfigureAwait(false);
                    break;

                case "office.wake":
                    await coreBridge.EnsureCoreReadyAsync(ct).ConfigureAwait(false);
                    break;

                case "terminal.wake":
                    var wakeReq = cmd.Payload is { } wakeElem
                        ? wakeElem.Deserialize(DaemonJsonContext.Default.TerminalWakeRequest)
                        : null;
                    var wakeProfile = string.Equals(wakeReq?.Profile, "brain", StringComparison.OrdinalIgnoreCase)
                        ? TerminalProfile.Brain
                        : TerminalProfile.Hand;
                    await coreBridge.EnsureTerminalReadyAsync(
                        wakeProfile,
                        wakeReq is null
                            ? null
                            : new TerminalWakeOptions
                            {
                                Profile = wakeProfile,
                                JoinCode = wakeReq.JoinCode,
                                ServerUrl = wakeReq.ServerUrl,
                                WorkspacePath = wakeReq.WorkspacePath,
                                NodeName = wakeReq.NodeName,
                                Offline = wakeReq.Offline,
                                ReadinessProbeUrl = wakeReq.ReadinessProbeUrl,
                            },
                        ct).ConfigureAwait(false);
                    break;

                case "channel.connect" when !string.IsNullOrEmpty(cmd.ChannelId):
                    var endpoint = await cacheStore.GetEndpointAsync(cmd.ChannelId, ct).ConfigureAwait(false);
                    if (endpoint is null) throw new InvalidOperationException("Channel is not registered.");
                    await channelManager.EnsureChannelStartedAsync(endpoint, ct).ConfigureAwait(false);
                    break;

                default:
                    throw new ArgumentException("Unknown or incomplete local command.");
            }
        }
        catch (Exception ex) when (ex is JsonException or HttpRequestException or InvalidOperationException or ArgumentException or IOException or FormatException or WireProtocolException or TimeoutException ||
                                   (ex is TaskCanceledException && !ct.IsCancellationRequested))
        {
            error = new LocalCommandError { Code = "command_failed", Message = ex.Message };
        }
        if (!string.IsNullOrEmpty(cmd?.RequestId))
        {
            var result = new LocalCommandResult { RequestId = cmd.RequestId, Ok = error is null, Error = error };
            await sendEventAsync(new LocalWsEvent
            {
                EventType = "command.result",
                ChannelId = cmd.ChannelId,
                OccurredAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                Payload = JsonSerializer.SerializeToElement(result, DaemonJsonContext.Default.LocalCommandResult),
            }).ConfigureAwait(false);
        }
    }

    private static async Task<T?> ReadJsonAsync<T>(HttpContext ctx, System.Text.Json.Serialization.Metadata.JsonTypeInfo<T> typeInfo)
    {
        try
        {
            return await JsonSerializer.DeserializeAsync(ctx.Request.Body, typeInfo, ctx.RequestAborted).ConfigureAwait(false);
        }
        catch (JsonException)
        {
            return default;
        }
    }

    private static async Task<(bool Ok, T? Value)> TryReadOptionalJsonAsync<T>(
        HttpContext ctx,
        System.Text.Json.Serialization.Metadata.JsonTypeInfo<T> typeInfo)
        where T : class, new()
    {
        using var ms = new MemoryStream();
        await ctx.Request.Body.CopyToAsync(ms, ctx.RequestAborted).ConfigureAwait(false);
        if (ms.Length == 0)
        {
            return (true, new T());
        }

        var bytes = ms.ToArray();
        var hasNonWhitespace = false;
        for (var i = 0; i < bytes.Length; i++)
        {
            if (bytes[i] is not (byte)' ' and not (byte)'\t' and not (byte)'\r' and not (byte)'\n')
            {
                hasNonWhitespace = true;
                break;
            }
        }

        if (!hasNonWhitespace)
        {
            return (true, new T());
        }

        try
        {
            var parsed = JsonSerializer.Deserialize(bytes, typeInfo);
            return parsed is null ? (false, null) : (true, parsed);
        }
        catch (JsonException)
        {
            return (false, null);
        }
    }

    internal static async Task WriteJsonAsync<T>(
        HttpContext ctx,
        HttpStatusCode statusCode,
        T value,
        System.Text.Json.Serialization.Metadata.JsonTypeInfo<T> typeInfo)
    {
        ctx.Response.StatusCode = (int)statusCode;
        ctx.Response.ContentType = "application/json; charset=utf-8";
        await JsonSerializer.SerializeAsync(ctx.Response.Body, value, typeInfo, ctx.RequestAborted).ConfigureAwait(false);
    }

    internal static Task WriteProblemAsync(
        HttpContext ctx,
        HttpStatusCode statusCode,
        string code,
        string message)
    {
        var problem = new ProblemDetails
        {
            Code = code,
            Message = message,
            RequestId = UuidV7.NewId(IdPrefix.Request),
            Status = (int)statusCode,
        };
        return WriteJsonAsync(ctx, statusCode, problem, DenvJsonContext.Default.ProblemDetails);
    }
}
