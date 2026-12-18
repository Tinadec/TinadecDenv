using System.Net;
using System.Net.Sockets;
using System.Net.WebSockets;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Http;
using Microsoft.AspNetCore.Hosting.Server;
using Microsoft.AspNetCore.Hosting.Server.Features;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Logging;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon;
using TinadecDenv.Daemon.CoreBridge;
using TinadecDenv.Daemon.Network;
using TinadecDenv.Daemon.P2P;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Tests;

public sealed class ChannelConnectionManagerTests
{
    private static string CreateTempDir()
    {
        var dir = Path.Combine(Path.GetTempPath(), $"denv_chan_test_{Guid.NewGuid():N}");
        Directory.CreateDirectory(dir);
        return dir;
    }

    private static void TryDeleteDir(string dir)
    {
        try
        {
            if (Directory.Exists(dir))
            {
                Directory.Delete(dir, recursive: true);
            }
        }
        catch
        {
        }
    }

    private static CtrlHelloOkPayload CreateHelloOk(string channelId) => new()
    {
        User = new UserSummaryDto
        {
            Id = "usr_1",
            Handle = "alice",
            DisplayName = "Alice",
            AvatarUrl = "https://example.test/a.png",
        },
        ChannelId = channelId,
        EffectiveRole = BaseRoleValues.Owner,
        EffectiveDeviceRole = DeviceRoleValues.Worker,
        QuotaState = new EffectivePolicy
        {
            ChannelId = channelId,
            State = LicenseStateValues.Active,
            Source = LicenseSourceValues.FreeDefault,
            PlanTier = PlanTierValues.Free,
            SingletonLock = true,
            MaxMembers = 10,
            MaxWorkerDevices = 3,
            CurrentMembers = 1,
            CurrentWorkers = 1,
            RelayEnabled = false,
            AllowLocalAuth = true,
        },
        ServerTime = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
        Gaps = [],
        PendingExecEvents = 0,
    };

    private static async Task SendHelloOkAsync(WebSocket ws, uint requestId, string channelId, CancellationToken ct)
    {
        var frame = WireJsonCodec.EncodeAckEnvelopeFrame(
            WireFrameCodec.Default,
            WireChannel.Ctrl,
            requestId,
            WireOp.CtrlHelloOk,
            CreateHelloOk(channelId),
            DenvJsonContext.Default.CtrlHelloOkPayload);
        await ws.SendAsync(frame, WebSocketMessageType.Binary, true, ct);
    }

    [Fact]
    public async Task OfflineRawFrame_FailsExplicitly_WhileImIsDurablyQueuedAndIdempotent()
    {
        var dataDir = CreateTempDir();
        try
        {
            var db = new SqliteDbInitializer(dataDir);
            await db.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(db);
            using var outboxStore = new SqliteOutboxStore(db);
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]);
            await using var manager = new ChannelConnectionManager(cacheStore, outboxStore, new LocalWsHub(), options);
            await Assert.ThrowsAsync<InvalidOperationException>(() => manager.SendWireFrameAsync("chn_offline", [1]));
            var payload = new ImSendPayload
            {
                ClientMsgId = "cmsg_offline", ConversationId = "cnv_offline", Kind = MessageKindValues.Text, Body = "queued",
            };
            var queued = await manager.SendImAsync("chn_offline", payload);
            Assert.Equal(OutboxState.Uncertain, queued.State);
            Assert.Equal(queued, await outboxStore.GetByLocalIdAsync(queued.LocalId));
            Assert.Equal(queued, await manager.SendImAsync("chn_offline", payload));
            Assert.Equal(queued, Assert.Single(await outboxStore.GetPendingAsync("chn_offline")));

            // Existing actor that cannot authenticate must reject transient frames too.
            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_actor_offline", Kind = HostModeValues.Selfhost,
                EndpointUrl = "http://127.0.0.1:1", ChannelTicketJwt = "offline",
            });
            await Assert.ThrowsAsync<InvalidOperationException>(() => manager.SendWireFrameAsync("chn_actor_offline", [1]));
            using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(3));
            var actorQueued = await manager.SendImAsync("chn_actor_offline", payload with { ClientMsgId = "cmsg_actor_offline" }, timeout.Token);
            Assert.Equal(OutboxState.Uncertain, actorQueued.State);
            Assert.Equal(actorQueued, await outboxStore.GetByLocalIdAsync(actorQueued.LocalId));
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    [Theory]
    [InlineData(false)]
    [InlineData(true)]
    public async Task Handshake_PublishesActualHelloOrAuthError_BeforeSubsequentWireEvents(bool reject)
    {
        var dataDir = CreateTempDir();
        try
        {
            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            await using var app = builder.Build();
            app.UseWebSockets();
            app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
                var buffer = new byte[16_384];
                var received = await ws.ReceiveAsync(buffer, ctx.RequestAborted);
                var hello = WireFrameCodec.Default.DecodeSingleFrame(buffer.AsSpan(0, received.Count));
                byte[] handshake = reject
                    ? WireJsonCodec.EncodeErrorAckFrame(WireFrameCodec.Default, WireChannel.Ctrl, hello.RequestOrStreamId,
                        new ProblemDetails { Code = "unauthorized", Message = "expired ticket", RequestId = "req_auth", Status = 401 })
                    : WireJsonCodec.EncodeAckEnvelopeFrame(WireFrameCodec.Default, WireChannel.Ctrl, hello.RequestOrStreamId,
                        WireOp.CtrlHelloOk, CreateHelloOk("chn_handshake"), DenvJsonContext.Default.CtrlHelloOkPayload);
                var subsequent = WireJsonCodec.EncodeJsonEventFrame(WireFrameCodec.Default, WireChannel.Ctrl, "ctrl.test_after_hello",
                    new ProblemDetails { Code = "after", Message = "after", RequestId = "req_after", Status = 200 }, DenvJsonContext.Default.ProblemDetails);
                byte[] coalesced = [.. handshake, .. subsequent];
                await ws.SendAsync(coalesced, WebSocketMessageType.Binary, true, ctx.RequestAborted);
                try { await ws.CloseAsync(WebSocketCloseStatus.NormalClosure, "test complete", ctx.RequestAborted); }
                catch (WebSocketException) { }
            });
            await app.StartAsync();
            var address = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();
            var db = new SqliteDbInitializer(dataDir);
            await db.InitializeSchemaAsync();
            await using var cache = new SqliteClientCacheStore(db);
            using var outbox = new SqliteOutboxStore(db);
            var hub = new LocalWsHub();
            var subscription = hub.Subscribe();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]);
            await using var manager = new ChannelConnectionManager(cache, outbox, hub, options);
            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_handshake", Kind = HostModeValues.Selfhost, EndpointUrl = address, ChannelTicketJwt = "ticket",
            });
            using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(5));
            var first = await subscription.Reader.ReadAsync(timeout.Token);
            Assert.Equal(LocalWsEventTypeValues.ChannelWireEvent, first.EventType);
            Assert.Equal("chn_handshake", first.ChannelId);
            var envelope = first.Payload.Deserialize(DenvJsonContext.Default.WireEnvelope)!;
            Assert.Equal(reject ? WireOp.CtrlError : WireOp.CtrlHelloOk, envelope.Op);
            if (reject)
                Assert.Equal("unauthorized", envelope.Data.GetProperty("code").GetString());
            else
            {
                Assert.Equal("chn_handshake", envelope.Data.GetProperty("channel_id").GetString());
                var second = await subscription.Reader.ReadAsync(timeout.Token);
                Assert.Equal("ctrl.test_after_hello", second.Payload.GetProperty("op").GetString());
                var disconnected = await subscription.Reader.ReadAsync(timeout.Token);
                Assert.Equal("chn_handshake", disconnected.ChannelId);
                Assert.Equal("ctrl.disconnected", disconnected.Payload.GetProperty("op").GetString());
                Assert.Equal("transport_disconnected", disconnected.Payload.GetProperty("data").GetProperty("code").GetString());
            }
            hub.Unsubscribe(subscription.SubscriptionId);
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    [Theory]
    [InlineData("complete")]
    [InlineData("empty")]
    [InlineData("stalled")]
    public async Task GapFill_PagesFromContinuousCursor_InterleavesRealtimeAndStopsBadPages(string mode)
    {
        var dataDir = CreateTempDir();
        var releaseSecond = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        var sendRealtime = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        var secondEntered = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        var realtimeSent = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        var secondReturned = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        var rawReceived = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        var requests = new System.Collections.Concurrent.ConcurrentQueue<long>();
        try
        {
            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            await using var app = builder.Build();
            app.UseWebSockets();
            app.MapGet("/api/v1/conversations/{conversationId}/messages", async ctx =>
            {
                Assert.Equal("200", ctx.Request.Query["limit"].ToString());
                var after = long.Parse(ctx.Request.Query["after_seq"].ToString());
                requests.Enqueue(after);
                if (after == 200)
                {
                    secondEntered.TrySetResult();
                    await releaseSecond.Task.WaitAsync(ctx.RequestAborted);
                }
                var items = mode == "empty" && after == 200 ? Array.Empty<MessageDto>()
                    : mode == "stalled" && after == 200 ? new[] { GapMessage(1) }
                    : Enumerable.Range((int)after + 1, (int)Math.Min(200, 401 - after)).Select(seq => GapMessage(seq)).ToArray();
                var page = new MessagesPageResponse { Items = items, HasMore = after < 400, NextAfterSeq = 999_999 };
                await ctx.Response.WriteAsync(JsonSerializer.Serialize(page, DenvJsonContext.Default.MessagesPageResponse), ctx.RequestAborted);
                if (after == 200) secondReturned.TrySetResult();
            });
            app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                using var socket = await ctx.WebSockets.AcceptWebSocketAsync();
                var buffer = new byte[16_384];
                var received = await socket.ReceiveAsync(buffer, ctx.RequestAborted);
                var hello = WireFrameCodec.Default.DecodeSingleFrame(buffer.AsSpan(0, received.Count));
                var helloOk = CreateHelloOk("chn_pages") with
                {
                    Gaps = [new ConversationGapDto { ConversationId = "cnv_pages", ServerLastSeq = 401, HasGap = true }],
                };
                var helloBytes = WireJsonCodec.EncodeAckEnvelopeFrame(WireFrameCodec.Default, WireChannel.Ctrl, hello.RequestOrStreamId,
                    WireOp.CtrlHelloOk, helloOk, DenvJsonContext.Default.CtrlHelloOkPayload);
                await socket.SendAsync(helloBytes, WebSocketMessageType.Binary, true, ctx.RequestAborted);
                await sendRealtime.Task.WaitAsync(ctx.RequestAborted);
                var live = new ImEventPayload
                {
                    EventKind = ImEventKindValues.MessageCreated, ChannelId = "chn_pages", ConversationId = "cnv_pages", Seq = 402, Message = GapMessage(402),
                };
                var liveBytes = WireJsonCodec.EncodeJsonEventFrame(WireFrameCodec.Default, WireChannel.Im, WireOp.ImEvent, live, DenvJsonContext.Default.ImEventPayload);
                await socket.SendAsync(liveBytes, WebSocketMessageType.Binary, true, ctx.RequestAborted);
                realtimeSent.TrySetResult();
                try
                {
                    while (!ctx.RequestAborted.IsCancellationRequested)
                    {
                        var next = await socket.ReceiveAsync(buffer, ctx.RequestAborted);
                        if (next.MessageType == WebSocketMessageType.Close) break;
                        rawReceived.TrySetResult();
                    }
                }
                catch (WebSocketException) { }
            });
            await app.StartAsync();
            var address = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();
            var db = new SqliteDbInitializer(dataDir);
            await db.InitializeSchemaAsync();
            await using var cache = new SqliteClientCacheStore(db);
            using var outbox = new SqliteOutboxStore(db);
            var hub = new LocalWsHub();
            var subscription = hub.Subscribe();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]);
            await using var manager = new ChannelConnectionManager(cache, outbox, hub, options);
            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_pages", Kind = HostModeValues.Selfhost, EndpointUrl = address, ChannelTicketJwt = "ticket",
            });
            await secondEntered.Task.WaitAsync(TimeSpan.FromSeconds(3));
            Assert.Equal(200, await cache.GetConversationSeqAsync("chn_pages", "cnv_pages"));
            sendRealtime.TrySetResult();
            await realtimeSent.Task.WaitAsync(TimeSpan.FromSeconds(1));
            await manager.SendWireFrameAsync("chn_pages", WireJsonCodec.EncodePingFrame(WireFrameCodec.Default, 1))
                .WaitAsync(TimeSpan.FromSeconds(1));
            await rawReceived.Task.WaitAsync(TimeSpan.FromSeconds(1));
            releaseSecond.TrySetResult();
            await secondReturned.Task.WaitAsync(TimeSpan.FromSeconds(3));
            using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(3));
            var delivered = new List<long>();
            var expected = mode == "complete" ? 402 : 200;
            while (delivered.Count < expected)
            {
                var ev = await subscription.Reader.ReadAsync(timeout.Token);
                if (ev.EventType != LocalWsEventTypeValues.ChannelWireEvent || ev.Payload.GetProperty("op").GetString() != WireOp.ImEvent) continue;
                delivered.Add(ev.Payload.GetProperty("data").GetProperty("seq").GetInt64());
            }
            Assert.Equal(Enumerable.Range(1, expected).Select(seq => (long)seq), delivered);
            // A command queued after the completed HTTP response is a deterministic actor barrier.
            await manager.SendWireFrameAsync("chn_pages", WireJsonCodec.EncodePingFrame(WireFrameCodec.Default, 2));
            Assert.Equal(expected, await cache.GetConversationSeqAsync("chn_pages", "cnv_pages"));
            Assert.Equal(mode == "complete" ? new long[] { 0, 200, 400 } : new long[] { 0, 200 }, requests.ToArray());
            while (subscription.Reader.TryRead(out var queuedEvent))
                Assert.False(queuedEvent.EventType == LocalWsEventTypeValues.ChannelWireEvent && queuedEvent.Payload.GetProperty("op").GetString() == WireOp.ImEvent,
                    "A gap message was delivered more than once.");
            hub.Unsubscribe(subscription.SubscriptionId);
        }
        finally
        {
            releaseSecond.TrySetResult();
            sendRealtime.TrySetResult();
            TryDeleteDir(dataDir);
        }
    }

    private static MessageDto GapMessage(long seq) => new()
    {
        Id = $"msg_pages_{seq}", ChannelId = "chn_pages", ConversationId = "cnv_pages", Seq = seq,
        SenderKind = MessageSenderKindValues.User, SenderId = "usr_pages", ClientMsgId = $"cmsg_pages_{seq}",
        Kind = MessageKindValues.Text, BodyText = $"message {seq}", PayloadJson = new Dictionary<string, JsonElement>(), CreatedAt = seq,
    };

    [Fact]
    public async Task CleanWsDisconnect_AfterHelloOk_WaitsForBackoff_AtLeast300ms()
    {
        var dataDir = CreateTempDir();
        try
        {
            var connectionTimes = new List<DateTimeOffset>();
            var twoConnectionsTcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);

            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var app = builder.Build();
            app.UseWebSockets();
            app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
                lock (connectionTimes)
                {
                    connectionTimes.Add(DateTimeOffset.UtcNow);
                    if (connectionTimes.Count >= 2)
                    {
                        twoConnectionsTcs.TrySetResult();
                    }
                }

                var buf = new byte[16384];
                var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                var hello = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));
                await SendHelloOkAsync(ws, hello.RequestOrStreamId, "chn_clean_1", ctx.RequestAborted);

                // Clean server-initiated close immediately after ctrl.hello_ok.
                await ws.CloseAsync(WebSocketCloseStatus.NormalClosure, "clean close", ctx.RequestAborted);
            });

            await app.StartAsync();
            var addr = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]) with { P2pBindLoopbackOnly = true };

            await using var manager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_clean_1",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr,
                ChannelTicketJwt = "jwt_clean",
            });

            await twoConnectionsTcs.Task.WaitAsync(TimeSpan.FromSeconds(5));

            TimeSpan delta;
            lock (connectionTimes)
            {
                Assert.True(connectionTimes.Count >= 2);
                delta = connectionTimes[1] - connectionTimes[0];
            }

            Assert.True(delta >= TimeSpan.FromMilliseconds(300), $"Expected reconnect backoff >= 300ms, got {delta.TotalMilliseconds:F1}ms.");

            using var stopCts = new CancellationTokenSource(TimeSpan.FromMilliseconds(50));
            await app.StopAsync(stopCts.Token);
            await app.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    [Fact]
    public async Task PongTimeout_IncrementsReconnectAttemptOnce_AndWaitsBackoff()
    {
        var dataDir = CreateTempDir();
        try
        {
            var connectionTimes = new List<DateTimeOffset>();
            var pingReceivedTcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
            var secondConnTcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);

            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var app = builder.Build();
            app.UseWebSockets();
            app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
                lock (connectionTimes)
                {
                    connectionTimes.Add(DateTimeOffset.UtcNow);
                    if (connectionTimes.Count >= 2)
                    {
                        secondConnTcs.TrySetResult();
                    }
                }

                var buf = new byte[16384];
                var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                var hello = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));
                await SendHelloOkAsync(ws, hello.RequestOrStreamId, "chn_pong_1", ctx.RequestAborted);

                // Drain inbound frames (including Ping) without sending Pong!
                while (ws.State == WebSocketState.Open && !ctx.RequestAborted.IsCancellationRequested)
                {
                    var res = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                    if (res.MessageType == WebSocketMessageType.Close) break;
                    var frame = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, res.Count));
                    if (frame.ChannelId == WireChannel.Ctrl && frame.FrameType == WireFrameKind.Ping)
                    {
                        pingReceivedTcs.TrySetResult();
                    }
                }
            });

            await app.StartAsync();
            var addr = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]) with { P2pBindLoopbackOnly = true };

            var policy = new ReconnectPolicy(
                authTimeoutMs: 2000,
                pingIntervalMs: 50,
                pongTimeoutMs: 50,
                backoffStepsMs: [500, 1000],
                maxJitterRatio: 0.0);

            await using var manager = new ChannelConnectionManager(
                cacheStore,
                outboxStore,
                wsHub,
                options,
                reconnectPolicy: policy,
                tickInterval: TimeSpan.FromMilliseconds(25));

            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_pong_1",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr,
                ChannelTicketJwt = "jwt_pong",
            });

            await pingReceivedTcs.Task.WaitAsync(TimeSpan.FromSeconds(5));

            // Poll until Reconnecting state is observed during the 500ms backoff window.
            var deadline = DateTime.UtcNow.AddSeconds(3);
            var observedReconnecting = false;
            var observedAttempt = -1;
            while (DateTime.UtcNow < deadline)
            {
                if (manager.TryGetChannelDiagnostics("chn_pong_1", out var st, out var attempt) &&
                    st == WsConnectionState.Reconnecting)
                {
                    observedReconnecting = true;
                    observedAttempt = attempt;
                    break;
                }
                await Task.Delay(15);
            }

            Assert.True(observedReconnecting);
            Assert.Equal(1, observedAttempt);

            await secondConnTcs.Task.WaitAsync(TimeSpan.FromSeconds(5));

            using var stopCts = new CancellationTokenSource(TimeSpan.FromMilliseconds(50));
            await app.StopAsync(stopCts.Token);
            await app.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    [Fact]
    public async Task AbruptWsServerDrop_CompletesTeardownPromptly_AndUnblocksSendImOfflineFallback()
    {
        // Part 1: Verify ClientWebSocketTransport.CloseAsync completes promptly (< 3s) even when peer never replies with a Close frame.
        using (var tcpListener = new TcpListener(IPAddress.Loopback, 0))
        {
            tcpListener.Start();
            var port = ((IPEndPoint)tcpListener.LocalEndpoint).Port;

            var serverTask = Task.Run(async () =>
            {
                using var serverClient = await tcpListener.AcceptTcpClientAsync();
                using var stream = serverClient.GetStream();
                var reqBuf = new byte[4096];
                var read = await stream.ReadAsync(reqBuf);
                var reqText = Encoding.ASCII.GetString(reqBuf, 0, read);
                var keyLine = reqText.Split("\r\n").First(l => l.StartsWith("Sec-WebSocket-Key:", StringComparison.OrdinalIgnoreCase));
                var key = keyLine["Sec-WebSocket-Key:".Length..].Trim();
                var acceptBytes = SHA1.HashData(Encoding.ASCII.GetBytes(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"));
                var accept = Convert.ToBase64String(acceptBytes);
                var resp = $"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: {accept}\r\n\r\n";
                await stream.WriteAsync(Encoding.ASCII.GetBytes(resp));

                // Hold socket open and ignore incoming Close frames completely.
                var drain = new byte[1024];
                while (await stream.ReadAsync(drain) > 0)
                {
                }
            });

            await using var transport = new ClientWebSocketTransport(closeTimeout: TimeSpan.FromMilliseconds(350));
            await transport.ConnectAsync(new Uri($"ws://127.0.0.1:{port}/ws/v1"));
            var sw = System.Diagnostics.Stopwatch.StartNew();
            await transport.CloseAsync("peer hung");
            sw.Stop();
            Assert.True(sw.Elapsed < TimeSpan.FromSeconds(3), $"CloseAsync took {sw.Elapsed.TotalMilliseconds}ms");
            Assert.Equal(WebSocketTransportState.Closed, transport.State);
            tcpListener.Stop();
            try { await serverTask.WaitAsync(TimeSpan.FromSeconds(2)); } catch { }
        }

        // Part 2: Verify ChannelConnectionManager abrupt drop unblocks SendImAsync into offline outbox fallback promptly.
        var dataDir = CreateTempDir();
        try
        {
            var connectedTcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var app = builder.Build();
            app.UseWebSockets();
            app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
                var buf = new byte[16384];
                var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                var hello = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));
                await SendHelloOkAsync(ws, hello.RequestOrStreamId, "chn_abrupt_1", ctx.RequestAborted);
                connectedTcs.TrySetResult();

                // Stay open until server stops abruptly.
                try
                {
                    while (!ctx.RequestAborted.IsCancellationRequested)
                    {
                        var r = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                        if (r.MessageType == WebSocketMessageType.Close) break;
                    }
                }
                catch
                {
                }
            });

            await app.StartAsync();
            var addr = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]) with { P2pBindLoopbackOnly = true };

            await using var manager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_abrupt_1",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr,
                ChannelTicketJwt = "jwt_abrupt",
            });

            await connectedTcs.Task.WaitAsync(TimeSpan.FromSeconds(5));

            // Abruptly stop upstream server (short shutdown token so Kestrel aborts active WS immediately).
            using (var stopCts = new CancellationTokenSource(TimeSpan.FromMilliseconds(50)))
            {
                await app.StopAsync(stopCts.Token);
            }
            await app.DisposeAsync();

            var sendSw = System.Diagnostics.Stopwatch.StartNew();
            using var sendCts = new CancellationTokenSource(TimeSpan.FromSeconds(6));
            var entry = await manager.SendImAsync("chn_abrupt_1", new ImSendPayload
            {
                ClientMsgId = "cmsg_abrupt_offline",
                ConversationId = "cnv_1",
                Kind = MessageKindValues.Text,
                Body = "offline fallback",
            }, sendCts.Token);
            sendSw.Stop();

            Assert.True(sendSw.Elapsed < TimeSpan.FromSeconds(5), $"SendImAsync took {sendSw.Elapsed.TotalMilliseconds}ms");
            Assert.Equal(OutboxState.Uncertain, entry.State);
            Assert.NotNull(await outboxStore.GetByClientMsgIdAsync("cnv_1", "cmsg_abrupt_offline"));
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    [Fact]
    public async Task MaliciousRtcSignal_FilenameTraversal_IsRejectedWithoutDisconnectingWs()
    {
        var dataDir = CreateTempDir();
        try
        {
            var wsConnectCount = 0;
            var serverObservedDisconnect = false;
            var postMaliciousDelivered = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);

            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var app = builder.Build();
            app.UseWebSockets();
            app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                Interlocked.Increment(ref wsConnectCount);
                using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
                var buf = new byte[16384];
                var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                var hello = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));
                await SendHelloOkAsync(ws, hello.RequestOrStreamId, "chn_p2p_sec", ctx.RequestAborted);

                // Push malicious p2p_file_offer with traversal filename
                var evilSignal = new RtcSignalPayload
                {
                    Kind = RtcSignalKindValues.P2pFileOffer,
                    SessionRef = "xfr_evil_1",
                    ConversationId = "cnv_1",
                    FromUserId = "usr_attacker",
                    Sdp = "{\"transfer_id\":\"xfr_evil_1\",\"host\":\"127.0.0.1\",\"tcp_port\":12345,\"session_token\":\"tok\",\"chunk_sha256_hexes\":[]}",
                    FileOffer = new P2pFileOfferDto
                    {
                        TransferId = "xfr_evil_1",
                        FileName = "..\\..\\evil.cmd",
                        MimeType = "application/octet-stream",
                        SizeBytes = 100,
                        Sha256Hex = new string('a', 64),
                        ChunkSizeBytes = 262144,
                        ChunkCount = 1,
                    },
                };
                var evilFrame = WireJsonCodec.EncodeJsonEventFrame(
                    WireFrameCodec.Default,
                    WireChannel.Signal,
                    WireOp.RtcSignal,
                    evilSignal,
                    DenvJsonContext.Default.RtcSignalPayload);
                await ws.SendAsync(evilFrame, WebSocketMessageType.Binary, true, ctx.RequestAborted);

                await Task.Delay(250, ctx.RequestAborted);

                // Verify the SAME WebSocket connection is still open by sending a normal im.event
                var imEvent = new ImEventPayload
                {
                    EventKind = ImEventKindValues.MessageCreated,
                    ChannelId = "chn_p2p_sec",
                    ConversationId = "cnv_1",
                    Seq = 1,
                    Message = new MessageDto
                    {
                        Id = "msg_after_evil",
                        ChannelId = "chn_p2p_sec",
                        ConversationId = "cnv_1",
                        Seq = 1,
                        SenderKind = MessageSenderKindValues.User,
                        SenderId = "usr_2",
                        ClientMsgId = "cm_after_evil",
                        Kind = MessageKindValues.Text,
                        BodyText = "still connected",
                        PayloadJson = new Dictionary<string, JsonElement>(),
                        CreatedAt = 1_000_000L,
                    },
                };
                var imFrame = WireJsonCodec.EncodeJsonEventFrame(
                    WireFrameCodec.Default,
                    WireChannel.Im,
                    WireOp.ImEvent,
                    imEvent,
                    DenvJsonContext.Default.ImEventPayload);
                await ws.SendAsync(imFrame, WebSocketMessageType.Binary, true, ctx.RequestAborted);
                postMaliciousDelivered.TrySetResult();

                try
                {
                    while (ws.State == WebSocketState.Open && !ctx.RequestAborted.IsCancellationRequested)
                    {
                        var r = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                        if (r.MessageType == WebSocketMessageType.Close)
                        {
                            serverObservedDisconnect = true;
                            break;
                        }
                    }
                }
                catch
                {
                    serverObservedDisconnect = true;
                }
            });

            await app.StartAsync();
            var addr = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]) with { P2pBindLoopbackOnly = true };
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(cacheStore, partStore, wsHub, options);

            var (_, wsReader) = wsHub.Subscribe();
            await using var manager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            await using var coreBridge = new CoreBridgeService(
                new DiscoveryManifestManager(options),
                new CoreHttpClient(new HttpClient()),
                wsHub);
            manager.AttachServices(coreBridge, p2p);

            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_p2p_sec",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr,
                ChannelTicketJwt = "jwt_p2p_sec",
            });

            await postMaliciousDelivered.Task.WaitAsync(TimeSpan.FromSeconds(5));

            // Wait briefly for msg_after_evil to be applied to SQLite cache
            var deadline = DateTime.UtcNow.AddSeconds(3);
            while (DateTime.UtcNow < deadline)
            {
                var msgs = await cacheStore.ListMessagesAsync("chn_p2p_sec", "cnv_1");
                if (msgs.Count > 0)
                {
                    break;
                }
                await Task.Delay(25);
            }

            Assert.Equal(1, Volatile.Read(ref wsConnectCount));
            Assert.False(serverObservedDisconnect);
            Assert.True(manager.TryGetChannelState("chn_p2p_sec", out var state) && state == WsConnectionState.Connected);

            var cachedMsgs = await cacheStore.ListMessagesAsync("chn_p2p_sec", "cnv_1");
            Assert.Single(cachedMsgs);
            Assert.Equal("msg_after_evil", cachedMsgs[0].Id);

            var events = new List<LocalWsEvent>();
            while (wsReader.TryRead(out var ev))
            {
                events.Add(ev);
            }
            Assert.Contains(events, e =>
                e.EventType == LocalWsEventTypeValues.P2pProgress &&
                e.Payload.TryGetProperty("status", out var st) &&
                st.GetString() == P2pTransferStatusValues.Failed);

            using var stopCts = new CancellationTokenSource(TimeSpan.FromMilliseconds(50));
            await app.StopAsync(stopCts.Token);
            await app.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    [Fact]
    public async Task UpdateEndpointCommand_ReconnectsWhenUrlOrTicketChanges()
    {
        var dataDir = CreateTempDir();
        try
        {
            var server1HelloTcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
            var server2TokenTcs = new TaskCompletionSource<string>(TaskCreationOptions.RunContinuationsAsynchronously);

            var app1 = CreateSimpleWsServer("chn_upd_1", (authHeader, _) =>
            {
                server1HelloTcs.TrySetResult();
            });
            var app2 = CreateSimpleWsServer("chn_upd_1", (authHeader, _) =>
            {
                server2TokenTcs.TrySetResult(authHeader);
            });

            await app1.StartAsync();
            await app2.StartAsync();
            var addr1 = app1.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();
            var addr2 = app2.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]) with { P2pBindLoopbackOnly = true };

            await using var manager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_upd_1",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr1,
                ChannelTicketJwt = "jwt_one",
            });

            await server1HelloTcs.Task.WaitAsync(TimeSpan.FromSeconds(5));

            // Update endpoint URL and ticket while connected -> must reconnect to server 2 with jwt_two.
            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_upd_1",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr2,
                ChannelTicketJwt = "jwt_two",
            });

            var seenAuth = await server2TokenTcs.Task.WaitAsync(TimeSpan.FromSeconds(5));
            Assert.Equal("Bearer jwt_two", seenAuth);

            await app1.StopAsync();
            await app1.DisposeAsync();
            await app2.StopAsync();
            await app2.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    private static WebApplication CreateSimpleWsServer(string channelId, Action<string, CtrlHelloPayload> onHello)
    {
        var builder = WebApplication.CreateSlimBuilder();
        builder.Logging.ClearProviders();
        builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
        var app = builder.Build();
        app.UseWebSockets();
        app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
        {
            using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
            var buf = new byte[16384];
            var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
            var hello = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));
            var env = WireJsonCodec.DecodeEnvelope(hello);
            var helloPayload = WireJsonCodec.DecodeEnvelopeData(env, DenvJsonContext.Default.CtrlHelloPayload);
            onHello(ctx.Request.Headers.Authorization.ToString(), helloPayload);
            await SendHelloOkAsync(ws, hello.RequestOrStreamId, channelId, ctx.RequestAborted);

            try
            {
                while (ws.State == WebSocketState.Open && !ctx.RequestAborted.IsCancellationRequested)
                {
                    var r = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                    if (r.MessageType == WebSocketMessageType.Close) break;
                }
            }
            catch
            {
            }
        });
        return app;
    }

    [Fact]
    public async Task Http503_PreConnectBackoff_BoundsRequests_EscalatesAttempt_AndCompletesConcurrentSendImPromptly()
    {
        var dataDir = CreateTempDir();
        try
        {
            var requestCount = 0;
            var firstRequestEnteredTcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
            var releaseFirstRequestTcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);

            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var app = builder.Build();
            app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                var n = Interlocked.Increment(ref requestCount);
                if (n == 1)
                {
                    firstRequestEnteredTcs.TrySetResult();
                    await releaseFirstRequestTcs.Task.WaitAsync(TimeSpan.FromSeconds(5), ctx.RequestAborted);
                }

                ctx.Response.StatusCode = (int)HttpStatusCode.ServiceUnavailable;
            });

            await app.StartAsync();
            var addr = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]) with { P2pBindLoopbackOnly = true };

            // Default ReconnectPolicy: [500, 1000, 2000, 4000, 5000] ms (+ up to 25% jitter).
            await using var manager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);

            var startTime = DateTimeOffset.UtcNow;
            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_503_1",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr,
                ChannelTicketJwt = "jwt_503",
            });

            // Wait until request #1 is actively inside PreConnectAsync, then issue SendImAsync concurrently.
            await firstRequestEnteredTcs.Task.WaitAsync(TimeSpan.FromSeconds(5));
            using var sendCts1 = new CancellationTokenSource(TimeSpan.FromSeconds(2));
            var outbox1 = await manager.SendImAsync("chn_503_1", new ImSendPayload
            {
                ClientMsgId = "cmsg_503_preconnect",
                ConversationId = "cnv_1",
                Kind = MessageKindValues.Text,
                Body = "sent during preconnect",
            }, sendCts1.Token);
            Assert.Equal(OutboxState.Uncertain, outbox1.State);

            // Release request #1 -> 503; triggers preConnectWaitCts cancellation + waitReadTask drain.
            releaseFirstRequestTcs.TrySetResult();

            // Verify ReconnectAttempt escalates 1 -> 2 -> 3 across retries, and requests in first 1000ms <= 3.
            var seenAttempts = new HashSet<int>();
            int? countAt1000Ms = null;
            var deadline = startTime + TimeSpan.FromSeconds(6);
            while (DateTimeOffset.UtcNow < deadline)
            {
                if (countAt1000Ms is null && DateTimeOffset.UtcNow - startTime >= TimeSpan.FromMilliseconds(1000))
                {
                    countAt1000Ms = Volatile.Read(ref requestCount);
                }

                if (manager.TryGetChannelDiagnostics("chn_503_1", out _, out var attempt) && attempt > 0)
                {
                    seenAttempts.Add(attempt);
                    if (seenAttempts.Contains(1) && seenAttempts.Contains(2) && seenAttempts.Contains(3) && countAt1000Ms is not null)
                    {
                        break;
                    }
                }

                await Task.Delay(25);
            }

            countAt1000Ms ??= Volatile.Read(ref requestCount);
            Assert.True(countAt1000Ms <= 3, $"Expected <= 3 requests in first 1000ms under default backoff, got {countAt1000Ms}.");
            Assert.Contains(1, seenAttempts);
            Assert.Contains(2, seenAttempts);
            Assert.Contains(3, seenAttempts);

            // Issue another SendImAsync during backoff/retry to ensure _mailbox.Reader SingleReader remains healthy.
            using var sendCts2 = new CancellationTokenSource(TimeSpan.FromSeconds(2));
            var outbox2 = await manager.SendImAsync("chn_503_1", new ImSendPayload
            {
                ClientMsgId = "cmsg_503_backoff",
                ConversationId = "cnv_1",
                Kind = MessageKindValues.Text,
                Body = "sent during backoff",
            }, sendCts2.Token);
            Assert.Equal(OutboxState.Uncertain, outbox2.State);

            using var stopCts = new CancellationTokenSource(TimeSpan.FromMilliseconds(50));
            await app.StopAsync(stopCts.Token);
            await app.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    [Fact]
    public async Task ChannelConnectionManager_MaliciousRtcSignal_OversizedSizeBytes_DoesNotDisconnectWs()
    {
        var dataDir = CreateTempDir();
        try
        {
            var wsConnectCount = 0;
            var serverObservedDisconnect = false;
            var postMaliciousDelivered = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);

            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var app = builder.Build();
            app.UseWebSockets();
            app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                Interlocked.Increment(ref wsConnectCount);
                using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
                var buf = new byte[16384];
                var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                var hello = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));
                await SendHelloOkAsync(ws, hello.RequestOrStreamId, "chn_p2p_ovf", ctx.RequestAborted);

                var evilSignal = new RtcSignalPayload
                {
                    Kind = RtcSignalKindValues.P2pFileOffer,
                    SessionRef = "xfr_ovf_1",
                    ConversationId = "cnv_1",
                    FromUserId = "usr_attacker",
                    Sdp = "{\"transfer_id\":\"xfr_ovf_1\",\"host\":\"127.0.0.1\",\"tcp_port\":12345,\"session_token\":\"tok\",\"chunk_sha256_hexes\":[]}",
                    FileOffer = new P2pFileOfferDto
                    {
                        TransferId = "xfr_ovf_1",
                        FileName = "huge.bin",
                        MimeType = "application/octet-stream",
                        SizeBytes = long.MaxValue,
                        Sha256Hex = new string('b', 64),
                        ChunkSizeBytes = 1,
                        ChunkCount = 1,
                    },
                };
                var evilFrame = WireJsonCodec.EncodeJsonEventFrame(
                    WireFrameCodec.Default,
                    WireChannel.Signal,
                    WireOp.RtcSignal,
                    evilSignal,
                    DenvJsonContext.Default.RtcSignalPayload);
                await ws.SendAsync(evilFrame, WebSocketMessageType.Binary, true, ctx.RequestAborted);

                await Task.Delay(250, ctx.RequestAborted);

                var imEvent = new ImEventPayload
                {
                    EventKind = ImEventKindValues.MessageCreated,
                    ChannelId = "chn_p2p_ovf",
                    ConversationId = "cnv_1",
                    Seq = 1,
                    Message = new MessageDto
                    {
                        Id = "msg_after_ovf",
                        ChannelId = "chn_p2p_ovf",
                        ConversationId = "cnv_1",
                        Seq = 1,
                        SenderKind = MessageSenderKindValues.User,
                        SenderId = "usr_2",
                        ClientMsgId = "cm_after_ovf",
                        Kind = MessageKindValues.Text,
                        BodyText = "still connected after overflow",
                        PayloadJson = new Dictionary<string, JsonElement>(),
                        CreatedAt = 1_000_000L,
                    },
                };
                var imFrame = WireJsonCodec.EncodeJsonEventFrame(
                    WireFrameCodec.Default,
                    WireChannel.Im,
                    WireOp.ImEvent,
                    imEvent,
                    DenvJsonContext.Default.ImEventPayload);
                await ws.SendAsync(imFrame, WebSocketMessageType.Binary, true, ctx.RequestAborted);
                postMaliciousDelivered.TrySetResult();

                try
                {
                    while (ws.State == WebSocketState.Open && !ctx.RequestAborted.IsCancellationRequested)
                    {
                        var r = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                        if (r.MessageType == WebSocketMessageType.Close)
                        {
                            serverObservedDisconnect = true;
                            break;
                        }
                    }
                }
                catch
                {
                    serverObservedDisconnect = true;
                }
            });

            await app.StartAsync();
            var addr = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]) with { P2pBindLoopbackOnly = true };
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(cacheStore, partStore, wsHub, options);

            var (_, wsReader) = wsHub.Subscribe();
            await using var manager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            await using var coreBridge = new CoreBridgeService(
                new DiscoveryManifestManager(options),
                new CoreHttpClient(new HttpClient()),
                wsHub);
            manager.AttachServices(coreBridge, p2p);

            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_p2p_ovf",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr,
                ChannelTicketJwt = "jwt_p2p_ovf",
            });

            await postMaliciousDelivered.Task.WaitAsync(TimeSpan.FromSeconds(5));

            var deadline = DateTime.UtcNow.AddSeconds(3);
            while (DateTime.UtcNow < deadline)
            {
                var msgs = await cacheStore.ListMessagesAsync("chn_p2p_ovf", "cnv_1");
                if (msgs.Count > 0)
                {
                    break;
                }
                await Task.Delay(25);
            }

            Assert.Equal(1, Volatile.Read(ref wsConnectCount));
            Assert.False(serverObservedDisconnect);
            Assert.True(manager.TryGetChannelState("chn_p2p_ovf", out var state) && state == WsConnectionState.Connected);

            var cachedMsgs = await cacheStore.ListMessagesAsync("chn_p2p_ovf", "cnv_1");
            Assert.Single(cachedMsgs);
            Assert.Equal("msg_after_ovf", cachedMsgs[0].Id);

            var events = new List<LocalWsEvent>();
            while (wsReader.TryRead(out var ev))
            {
                events.Add(ev);
            }
            Assert.Contains(events, e =>
                e.EventType == LocalWsEventTypeValues.P2pProgress &&
                e.Payload.TryGetProperty("status", out var st) &&
                st.GetString() == P2pTransferStatusValues.Failed);

            using var stopCts = new CancellationTokenSource(TimeSpan.FromMilliseconds(50));
            await app.StopAsync(stopCts.Token);
            await app.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }

    [Fact]
    public async Task UpdateEndpointCommand_DuringPreConnect_CyclesImmediatelyWithoutBackoff()
    {
        var dataDir = CreateTempDir();
        try
        {
            var server1EnteredTcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
            var server1ReleaseTcs = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
            var server2TokenTcs = new TaskCompletionSource<string>(TaskCreationOptions.RunContinuationsAsynchronously);

            var b1 = WebApplication.CreateSlimBuilder();
            b1.Logging.ClearProviders();
            b1.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var app1 = b1.Build();
            app1.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                server1EnteredTcs.TrySetResult();
                await server1ReleaseTcs.Task.WaitAsync(TimeSpan.FromSeconds(5), ctx.RequestAborted);
                ctx.Response.StatusCode = 503;
            });

            var app2 = CreateSimpleWsServer("chn_upd_pc", (authHeader, _) =>
            {
                server2TokenTcs.TrySetResult(authHeader);
            });

            await app1.StartAsync();
            await app2.StartAsync();
            var addr1 = app1.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();
            var addr2 = app2.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir]) with { P2pBindLoopbackOnly = true };

            // Huge backoff [10_000] ms so if backoff were mistakenly waited, test would fail the 3s timeout.
            var longBackoffPolicy = new ReconnectPolicy(backoffStepsMs: [10_000], maxJitterRatio: 0.0);
            await using var manager = new ChannelConnectionManager(
                cacheStore,
                outboxStore,
                wsHub,
                options,
                reconnectPolicy: longBackoffPolicy);

            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_upd_pc",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr1,
                ChannelTicketJwt = "jwt_one",
            });

            await server1EnteredTcs.Task.WaitAsync(TimeSpan.FromSeconds(5));

            // Fire UpdateEndpointCommand while PreConnectAsync is actively blocked on server 1.
            var sw = System.Diagnostics.Stopwatch.StartNew();
            await manager.EnsureChannelStartedAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_upd_pc",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = addr2,
                ChannelTicketJwt = "jwt_two",
            });

            var seenAuth = await server2TokenTcs.Task.WaitAsync(TimeSpan.FromSeconds(3));
            sw.Stop();
            Assert.Equal("Bearer jwt_two", seenAuth);
            Assert.True(sw.Elapsed < TimeSpan.FromSeconds(3), $"Endpoint update during PreConnect took {sw.Elapsed.TotalMilliseconds}ms");

            var deadline = DateTime.UtcNow.AddSeconds(2);
            while (DateTime.UtcNow < deadline)
            {
                if (manager.TryGetChannelDiagnostics("chn_upd_pc", out var st, out var attempt) &&
                    st == WsConnectionState.Connected &&
                    attempt == 0)
                {
                    break;
                }
                await Task.Delay(20);
            }

            Assert.True(manager.TryGetChannelDiagnostics("chn_upd_pc", out var finalState, out var finalAttempt));
            Assert.Equal(WsConnectionState.Connected, finalState);
            Assert.Equal(0, finalAttempt);

            server1ReleaseTcs.TrySetResult();
            using var stopCts1 = new CancellationTokenSource(TimeSpan.FromMilliseconds(50));
            await app1.StopAsync(stopCts1.Token);
            await app1.DisposeAsync();
            using var stopCts2 = new CancellationTokenSource(TimeSpan.FromMilliseconds(50));
            await app2.StopAsync(stopCts2.Token);
            await app2.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
        }
    }
}
