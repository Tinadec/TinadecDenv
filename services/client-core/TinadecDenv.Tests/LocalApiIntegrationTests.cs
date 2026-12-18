using System.Net;
using System.Net.Http.Headers;
using System.Net.Sockets;
using System.Net.WebSockets;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Hosting.Server;
using Microsoft.AspNetCore.Hosting.Server.Features;
using Microsoft.AspNetCore.Http;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Logging;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon;
using TinadecDenv.Daemon.CoreBridge;
using TinadecDenv.Daemon.LocalApi;
using TinadecDenv.Daemon.Network;
using TinadecDenv.Daemon.P2P;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;

namespace TinadecDenv.Tests;

public sealed class LocalApiIntegrationTests
{
    private static string CreateTempDir()
    {
        var dir = Path.Combine(Path.GetTempPath(), $"denv_localapi_test_{Guid.NewGuid():N}");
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

    private sealed class StubDeepLinkLauncher : IDeepLinkLauncher
    {
        public Task<OfficeOpenSessionResponse> OpenSessionAsync(
            OfficeOpenSessionRequest request,
            string? officeExecutablePath,
            CancellationToken cancellationToken = default)
            => OpenSessionAsync(request, officeExecutablePath, boardId: null, cancellationToken);

        public Task<OfficeOpenSessionResponse> OpenSessionAsync(
            OfficeOpenSessionRequest request,
            string? officeExecutablePath,
            string? boardId,
            CancellationToken cancellationToken = default)
            => Task.FromResult(new OfficeOpenSessionResponse
            {
                Launched = true,
                DeepLinkUrl = ProcessDeepLinkLauncher.BuildDeepLinkUrl(request, boardId),
            });
    }

    [Fact]
    public async Task LocalWsHub_DisconnectsSlowConsumer_AndAllowsFreshSnapshotSubscription()
    {
        var hub = new LocalWsHub();
        var disconnected = false;
        var (_, reader) = hub.Subscribe(() => disconnected = true);
        using var payload = JsonDocument.Parse("{\"state\":\"sent\"}");
        for (var i = 0; i < 513; i++)
            await hub.PublishAsync("outbox.updated", "channel", payload.RootElement);
        Assert.True(disconnected);
        Assert.Equal(0, hub.SubscriberCount);
        while (reader.TryRead(out _)) { }
        var failure = await Assert.ThrowsAsync<IOException>(async () => await reader.Completion);
        Assert.Equal("slow_consumer", failure.Message);

        var (freshId, freshReader) = hub.Subscribe();
        await hub.PublishAsync("outbox.updated", "channel", payload.RootElement);
        Assert.Equal("sent", (await freshReader.ReadAsync()).Payload.GetProperty("state").GetString());
        hub.Unsubscribe(freshId);
    }

    [Fact]
    public async Task LocalWsHub_ReplaysOnlyLatestRealHello_AndInvalidatesOnDisconnect()
    {
        var hub = new LocalWsHub();
        using var first = JsonDocument.Parse("{\"op\":\"ctrl.hello_ok\",\"data\":{\"server_time\":1}}");
        using var latest = JsonDocument.Parse("{\"op\":\"ctrl.hello_ok\",\"data\":{\"server_time\":2}}");
        using var disconnect = JsonDocument.Parse("{\"op\":\"ctrl.disconnected\",\"data\":{}}");
        await hub.PublishAsync(LocalWsEventTypeValues.ChannelWireEvent, "channel", first.RootElement);
        await hub.PublishAsync(LocalWsEventTypeValues.ChannelWireEvent, "channel", latest.RootElement);
        var (id, reader) = hub.Subscribe();
        Assert.True(reader.TryRead(out var replay));
        Assert.Equal(2, replay.Payload.GetProperty("data").GetProperty("server_time").GetInt32());
        Assert.False(reader.TryRead(out _));
        hub.Unsubscribe(id);
        await hub.PublishAsync(LocalWsEventTypeValues.ChannelWireEvent, "channel", disconnect.RootElement);
        var (freshId, freshReader) = hub.Subscribe();
        Assert.False(freshReader.TryRead(out _));
        hub.Unsubscribe(freshId);
        await hub.PublishAsync(LocalWsEventTypeValues.ChannelWireEvent, "channel", latest.RootElement);
        using var authError = JsonDocument.Parse("{\"op\":\"ctrl.error\",\"data\":{\"code\":\"auth_failed\"}}");
        await hub.PublishAsync(LocalWsEventTypeValues.ChannelWireEvent, "channel", authError.RootElement);
        var (errorId, errorReader) = hub.Subscribe();
        Assert.False(errorReader.TryRead(out _));
        hub.Unsubscribe(errorId);
    }

    [Fact]
    public async Task LocalApi_EnforcesBearerAuth_ProxiesWithOfflineFallback_AndStreamsLocalWs()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            // 1. Start an upstream mock channel HTTP + Wire WS server
            var seenAuthHeaders = new List<string>();
            var wsReceivedMessages = new List<ImSendPayload>();
            var rawSignal = new TaskCompletionSource<WireEnvelope>(TaskCreationOptions.RunContinuationsAsynchronously);
            var upstreamConv = new ConversationDto
            {
                Id = "cnv_upstream_1",
                ChannelId = "chn_test_1",
                Kind = ConversationKindValues.Group,
                Title = "Engineering",
                Visibility = ConversationVisibilityValues.Members,
                LastSeq = 2,
                ReadSeq = 2,
                MentionUnread = 0,
                Pinned = false,
                Muted = false,
                CreatedAt = 1_000_000L,
                UpdatedAt = 1_000_100L,
            };
            var upstreamMsg1 = new MessageDto
            {
                Id = "msg_1",
                ChannelId = "chn_test_1",
                ConversationId = "cnv_upstream_1",
                Seq = 1,
                SenderKind = MessageSenderKindValues.User,
                SenderId = "usr_1",
                ClientMsgId = "cm_1",
                Kind = MessageKindValues.Text,
                BodyText = "msg one",
                PayloadJson = new Dictionary<string, JsonElement>(),
                CreatedAt = 1_000_050L,
            };
            var upstreamMsg2 = new MessageDto
            {
                Id = "msg_2",
                ChannelId = "chn_test_1",
                ConversationId = "cnv_upstream_1",
                Seq = 2,
                SenderKind = MessageSenderKindValues.User,
                SenderId = "usr_2",
                ClientMsgId = "cm_2",
                Kind = MessageKindValues.Text,
                BodyText = "msg two",
                PayloadJson = new Dictionary<string, JsonElement>(),
                CreatedAt = 1_000_100L,
            };

            var mockBuilder = WebApplication.CreateSlimBuilder();
            mockBuilder.Logging.ClearProviders();
            mockBuilder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var mockApp = mockBuilder.Build();
            mockApp.UseWebSockets();

            mockApp.MapMethods("/api/v1/conversations", ["GET"], async ctx =>
            {
                seenAuthHeaders.Add(ctx.Request.Headers.Authorization.ToString());
                ctx.Response.ContentType = "application/json";
                await JsonSerializer.SerializeAsync(
                    ctx.Response.Body,
                    new ConversationsListResponse { Items = [upstreamConv] },
                    DenvJsonContext.Default.ConversationsListResponse,
                    ctx.RequestAborted);
            });

            mockApp.MapMethods("/api/v1/conversations/{cid}/messages", ["GET"], async ctx =>
            {
                seenAuthHeaders.Add(ctx.Request.Headers.Authorization.ToString());
                var afterSeq = long.TryParse(ctx.Request.Query["after_seq"].ToString(), out var parsed) ? parsed : 0;
                var items = new[] { upstreamMsg1, upstreamMsg2 }.Where(m => m.Seq > afterSeq).ToArray();
                ctx.Response.ContentType = "application/json";
                await JsonSerializer.SerializeAsync(
                    ctx.Response.Body,
                    new MessagesPageResponse { Items = items, HasMore = false },
                    DenvJsonContext.Default.MessagesPageResponse,
                    ctx.RequestAborted);
            });

            mockApp.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
                var buf = new byte[65536];
                var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                var helloFrame = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));
                var helloOk = new CtrlHelloOkPayload
                {
                    User = new UserSummaryDto
                    {
                        Id = "usr_1",
                        Handle = "alice",
                        DisplayName = "Alice",
                        AvatarUrl = "https://example.test/a.png",
                    },
                    ChannelId = "chn_test_1",
                    EffectiveRole = BaseRoleValues.Owner,
                    EffectiveDeviceRole = DeviceRoleValues.Worker,
                    QuotaState = new EffectivePolicy
                    {
                        ChannelId = "chn_test_1",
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
                    Gaps =
                    [
                        new ConversationGapDto
                        {
                            ConversationId = "cnv_upstream_1",
                            ServerLastSeq = 2,
                            HasGap = true,
                        },
                    ],
                    PendingExecEvents = 0,
                };
                var helloAck = WireJsonCodec.EncodeAckEnvelopeFrame(
                    WireFrameCodec.Default,
                    WireChannel.Ctrl,
                    helloFrame.RequestOrStreamId,
                    WireOp.CtrlHelloOk,
                    helloOk,
                    DenvJsonContext.Default.CtrlHelloOkPayload);
                await ws.SendAsync(helloAck, WebSocketMessageType.Binary, true, ctx.RequestAborted);

                while (ws.State == WebSocketState.Open && !ctx.RequestAborted.IsCancellationRequested)
                {
                    var res = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                    if (res.MessageType == WebSocketMessageType.Close) break;
                    var frame = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, res.Count));
                    if (frame.ChannelId == WireChannel.Signal && frame.FrameType == WireFrameKind.JsonEvent)
                        rawSignal.TrySetResult(WireJsonCodec.DecodeEnvelope(frame));
                    if (frame.ChannelId == WireChannel.Im && frame.FrameType == WireFrameKind.JsonEvent)
                    {
                        var env = WireJsonCodec.DecodeEnvelope(frame);
                        if (env.Op == WireOp.ImSend)
                        {
                            var send = WireJsonCodec.DecodeEnvelopeData(env, DenvJsonContext.Default.ImSendPayload);
                            wsReceivedMessages.Add(send);
                            var ack = WireJsonCodec.EncodeAckFrame(
                                WireFrameCodec.Default,
                                WireChannel.Im,
                                frame.RequestOrStreamId,
                                new ImSendAckPayload
                                {
                                    MessageId = "msg_ack_3",
                                    ConversationId = send.ConversationId,
                                    Seq = 3,
                                    CreatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                                },
                                DenvJsonContext.Default.ImSendAckPayload);
                            await ws.SendAsync(ack, WebSocketMessageType.Binary, true, ctx.RequestAborted);
                        }
                    }
                }
            });

            await mockApp.StartAsync();
            var mockServerAddr = mockApp.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            // 2. Start Daemon components + LocalApiServer on port 0
            var options = DaemonOptions.Parse([
                "--headless",
                "--port", "0",
                "--data-dir", dataDir,
                "--discovery-dir", discDir,
            ]) with { P2pBindLoopbackOnly = true };

            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            using var http = new HttpClient { Timeout = TimeSpan.FromSeconds(10) };

            await cacheStore.UpsertEndpointAsync(new CachedEndpointRecord
            {
                ChannelId = "chn_test_1",
                Kind = HostModeValues.Selfhost,
                EndpointUrl = mockServerAddr,
                ChannelTicketJwt = "channel-ticket-xyz",
            });
            await cacheStore.UpsertTodayInboxItemAsync(new TodayInboxItemDto
            {
                Id = "tdy_1",
                ChannelId = "chn_test_1",
                ChannelName = "Test",
                Kind = TodayInboxItemKindValues.Mention,
                Title = "@me mention",
                PreviewText = "Please review PR",
                CreatedAt = 1_000_000L,
            });

            var discovery = new DiscoveryManifestManager(options);
            var coreHttp = new CoreHttpClient(http);
            await using var coreBridge = new CoreBridgeService(
                discovery,
                coreHttp,
                wsHub,
                deepLinkLauncher: new StubDeepLinkLauncher());
            await using var channelManager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options, http);
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(cacheStore, partStore, wsHub, options);
            channelManager.AttachServices(coreBridge, p2p);

            await using var localApi = new LocalApiServer(
                options,
                cacheStore,
                channelManager,
                wsHub,
                p2p,
                coreBridge,
                discovery,
                http);

            await localApi.StartAsync();
            await channelManager.StartAsync();

            // Verify local-api.json and denv.json written with bound port
            Assert.True(localApi.BoundPort > 0);
            Assert.True(File.Exists(localApi.AuthFilePath));
            Assert.True(File.Exists(discovery.DenvManifestPath));

            using var unauthClient = new HttpClient { BaseAddress = new Uri(localApi.BaseUrl) };
            using var authClient = new HttpClient { BaseAddress = new Uri(localApi.BaseUrl) };
            authClient.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer", options.BearerToken);

            // Verify 401 on missing/wrong Bearer token
            Assert.Equal(HttpStatusCode.Unauthorized, (await unauthClient.GetAsync("/local/v1/health")).StatusCode);
            Assert.Equal(HttpStatusCode.Unauthorized, (await unauthClient.GetAsync(ApiRoute.LocalTodayInbox)).StatusCode);
            Assert.Equal(HttpStatusCode.Unauthorized, (await unauthClient.GetAsync("/api/v1/channels/chn_test_1/conversations")).StatusCode);

            using (var badWs = new ClientWebSocket())
            {
                await Assert.ThrowsAnyAsync<Exception>(() =>
                    badWs.ConnectAsync(new Uri($"ws://127.0.0.1:{localApi.BoundPort}{ApiRoute.LocalWs}"), CancellationToken.None));
            }

            // Authorized health + today-inbox + office endpoints
            var healthResp = await authClient.GetAsync("/local/v1/health");
            Assert.Equal(HttpStatusCode.OK, healthResp.StatusCode);

            var inboxJson = await authClient.GetStringAsync(ApiRoute.LocalTodayInbox);
            var inbox = JsonSerializer.Deserialize(inboxJson, DenvJsonContext.Default.TodayInboxResponse);
            Assert.NotNull(inbox);
            Assert.Single(inbox.Mentions);

            var officeOpenResp = await authClient.PostAsync(
                ApiRoute.LocalOfficeOpenSession,
                new StringContent("{\"session_id\":\"ses_9\",\"run_id\":\"run_9\"}", Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.OK, officeOpenResp.StatusCode);
            var openParsed = JsonSerializer.Deserialize(await officeOpenResp.Content.ReadAsStringAsync(), DenvJsonContext.Default.OfficeOpenSessionResponse);
            Assert.NotNull(openParsed);
            Assert.True(openParsed.Launched);
            Assert.Equal("tinadec-office://open?sessionId=ses_9&runId=run_9", openParsed.DeepLinkUrl);

            var officeOpenBoardResp = await authClient.PostAsync(
                ApiRoute.LocalOfficeOpenSession,
                new StringContent("{\"session_id\":\"ses_9\",\"run_id\":\"run_9\",\"board_id\":\"brd_77\"}", Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.OK, officeOpenBoardResp.StatusCode);
            var openBoardParsed = JsonSerializer.Deserialize(await officeOpenBoardResp.Content.ReadAsStringAsync(), DenvJsonContext.Default.OfficeOpenSessionResponse);
            Assert.NotNull(openBoardParsed);
            Assert.True(openBoardParsed.Launched);
            Assert.Equal("tinadec-office://open?sessionId=ses_9&runId=run_9&boardId=brd_77", openBoardParsed.DeepLinkUrl);

            var termStatusResp = await authClient.GetAsync("/local/v1/terminal/status");
            Assert.Equal(HttpStatusCode.OK, termStatusResp.StatusCode);

            // Proxy GET conversations & verify upstream received ChannelTicketJwt + SQLite cached it
            var convProxyResp = await authClient.GetAsync("/api/v1/channels/chn_test_1/conversations");
            Assert.Equal(HttpStatusCode.OK, convProxyResp.StatusCode);
            Assert.Contains("Bearer channel-ticket-xyz", seenAuthHeaders);
            Assert.Single(await cacheStore.ListConversationsAsync("chn_test_1"));

            // Connect /local/ws with ?token= and send im.send command via ChannelConnectionManager
            using var localWs = new ClientWebSocket();
            await localWs.ConnectAsync(
                new Uri($"ws://127.0.0.1:{localApi.BoundPort}{ApiRoute.LocalWs}?token={Uri.EscapeDataString(options.BearerToken)}"),
                CancellationToken.None);

            // Wait briefly for channel actor WS handshake + gap catch-up to settle
            var deadline = DateTime.UtcNow.AddSeconds(5);
            while (DateTime.UtcNow < deadline)
            {
                if (channelManager.TryGetChannelState("chn_test_1", out var chState) &&
                    chState == Protocol.Sync.WsConnectionState.Connected &&
                    (await cacheStore.GetConversationSeqAsync("chn_test_1", "cnv_upstream_1")) >= 2)
                {
                    break;
                }
                await Task.Delay(50);
            }

            Assert.Equal(2, await cacheStore.GetConversationSeqAsync("chn_test_1", "cnv_upstream_1"));

            // Send IM via /local/ws command
            var cmdObj = new LocalWsClientCommand
            {
                Command = WireOp.ImSend,
                ChannelId = "chn_test_1",
                Payload = JsonSerializer.SerializeToElement(new ImSendPayload
                {
                    ClientMsgId = "cmsg_ws_3",
                    ConversationId = "cnv_upstream_1",
                    Kind = MessageKindValues.Text,
                    Body = "hello via local ws",
                }, DenvJsonContext.Default.ImSendPayload),
            };
            var cmdBytes = JsonSerializer.SerializeToUtf8Bytes(cmdObj, DaemonJsonContext.Default.LocalWsClientCommand);
            await localWs.SendAsync(cmdBytes, WebSocketMessageType.Text, true, CancellationToken.None);

            // Read outbox.updated events from /local/ws until Sent is observed
            var gotSentEvent = false;
            var wsReadBuf = new byte[16384];
            using var wsReadCts = new CancellationTokenSource(TimeSpan.FromSeconds(5));
            while (!wsReadCts.IsCancellationRequested && !gotSentEvent)
            {
                var recv = await localWs.ReceiveAsync(wsReadBuf, wsReadCts.Token);
                var wsEvt = JsonSerializer.Deserialize(wsReadBuf.AsSpan(0, recv.Count), DenvJsonContext.Default.LocalWsEvent);
                if (wsEvt is not null &&
                    wsEvt.EventType == LocalWsEventTypeValues.OutboxUpdated &&
                    wsEvt.Payload.TryGetProperty("state", out var stProp) &&
                    stProp.GetString() == "sent")
                {
                    gotSentEvent = true;
                }
            }
            Assert.True(gotSentEvent);
            Assert.Contains(wsReceivedMessages, m => m.ClientMsgId == "cmsg_ws_3");

            async Task<LocalCommandResult> SendRawCommandAsync(string requestId, LocalSendWireFrameCommand wire)
            {
                var command = new LocalWsClientCommand
                {
                    Command = "channel.send_wire_frame",
                    ChannelId = "chn_test_1",
                    RequestId = requestId,
                    Payload = JsonSerializer.SerializeToElement(wire, DaemonJsonContext.Default.LocalSendWireFrameCommand),
                };
                await localWs.SendAsync(JsonSerializer.SerializeToUtf8Bytes(command, DaemonJsonContext.Default.LocalWsClientCommand),
                    WebSocketMessageType.Text, true, CancellationToken.None);
                using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(5));
                while (true)
                {
                    var receive = await localWs.ReceiveAsync(wsReadBuf, timeout.Token);
                    var evt = JsonSerializer.Deserialize(wsReadBuf.AsSpan(0, receive.Count), DenvJsonContext.Default.LocalWsEvent);
                    if (evt?.EventType != "command.result") continue;
                    var result = evt.Payload.Deserialize(DaemonJsonContext.Default.LocalCommandResult);
                    if (result?.RequestId == requestId) return result;
                }
            }

            using var signalData = JsonDocument.Parse("{\"conversation_id\":\"cnv_upstream_1\",\"is_typing\":true}");
            var wireSignal = new LocalSendWireFrameCommand
            {
                ChannelId = "chn_test_1", WireChannel = WireChannel.Signal, FrameType = WireFrameKind.JsonEvent,
                RequestOrStreamId = 42, Op = "typing.update", Data = signalData.RootElement,
            };
            Assert.True((await SendRawCommandAsync("raw_ok", wireSignal)).Ok);
            var receivedSignal = await rawSignal.Task.WaitAsync(TimeSpan.FromSeconds(5));
            Assert.Equal("typing.update", receivedSignal.Op);
            Assert.True(receivedSignal.Data.GetProperty("is_typing").GetBoolean());
            Assert.False((await SendRawCommandAsync("raw_wrong_channel", wireSignal with { ChannelId = "chn_forged" })).Ok);
            Assert.False((await SendRawCommandAsync("raw_bad_header", wireSignal with { WireChannel = 255 })).Ok);
            Assert.False((await SendRawCommandAsync("raw_bad_kind", wireSignal with { FrameType = 255 })).Ok);
            Assert.False((await SendRawCommandAsync("raw_bad_flags", wireSignal with { Flags = ushort.MaxValue })).Ok);
            Assert.False((await SendRawCommandAsync("raw_bad_payload", wireSignal with { Op = null, Data = null, PayloadBase64 = "not base64" })).Ok);
            // Reject above the wire payload cap before trying to decode base64.
            var oversizedBase64 = new string('A', ((WireFrameCodec.MaxPayloadBytes + 2) / 3) * 4 + 4);
            Assert.False((await SendRawCommandAsync("raw_oversized_payload", wireSignal with
            {
                Op = null, Data = null, PayloadBase64 = oversizedBase64,
            })).Ok);

            // Stop upstream mock server and verify offline cache fallback + offline outbox queueing
            await mockApp.StopAsync();
            await mockApp.DisposeAsync();

            var offlineConvs = await authClient.GetAsync("/api/v1/channels/chn_test_1/conversations");
            Assert.Equal(HttpStatusCode.OK, offlineConvs.StatusCode);
            Assert.Equal("offline", offlineConvs.Headers.GetValues("X-Denv-Cache").Single());

            var offlineMsgs = await authClient.GetAsync("/api/v1/channels/chn_test_1/conversations/cnv_upstream_1/messages?after_seq=1");
            Assert.Equal(HttpStatusCode.OK, offlineMsgs.StatusCode);
            var offlinePage = JsonSerializer.Deserialize(await offlineMsgs.Content.ReadAsStringAsync(), DenvJsonContext.Default.MessagesPageResponse);
            Assert.NotNull(offlinePage);
            Assert.Single(offlinePage.Items);

            var offlinePost = await authClient.PostAsync(
                "/api/v1/channels/chn_test_1/conversations/cnv_upstream_1/messages",
                new StringContent("{\"client_msg_id\":\"cmsg_offline_4\",\"conversation_id\":\"cnv_upstream_1\",\"kind\":\"text\",\"body\":\"queued offline\"}", Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.Accepted, offlinePost.StatusCode);
            Assert.NotNull(await outboxStore.GetByClientMsgIdAsync("cnv_upstream_1", "cmsg_offline_4"));

            await localWs.CloseAsync(WebSocketCloseStatus.NormalClosure, "done", CancellationToken.None);
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task LocalApi_RegisterChannelEndpoint_PersistsAndStartsActor_AndProxyRejectsTraversal()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var upstreamHitCount = 0;
            var mockBuilder = WebApplication.CreateSlimBuilder();
            mockBuilder.Logging.ClearProviders();
            mockBuilder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var mockApp = mockBuilder.Build();
            mockApp.UseWebSockets();

            mockApp.MapMethods("/api/v1/conversations", ["GET"], async ctx =>
            {
                Interlocked.Increment(ref upstreamHitCount);
                ctx.Response.ContentType = "application/json";
                await JsonSerializer.SerializeAsync(
                    ctx.Response.Body,
                    new ConversationsListResponse { Items = [] },
                    DenvJsonContext.Default.ConversationsListResponse,
                    ctx.RequestAborted);
            });

            mockApp.MapMethods("/api/v1/{**any}", ["GET", "POST"], async ctx =>
            {
                Interlocked.Increment(ref upstreamHitCount);
                ctx.Response.StatusCode = 200;
            });

            mockApp.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
            {
                using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
                var buf = new byte[16384];
                var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                var hello = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));
                var helloOk = new CtrlHelloOkPayload
                {
                    User = new UserSummaryDto
                    {
                        Id = "usr_1",
                        Handle = "alice",
                        DisplayName = "Alice",
                        AvatarUrl = "https://example.test/a.png",
                    },
                    ChannelId = "chn_dyn_1",
                    EffectiveRole = BaseRoleValues.Owner,
                    EffectiveDeviceRole = DeviceRoleValues.Worker,
                    QuotaState = new EffectivePolicy
                    {
                        ChannelId = "chn_dyn_1",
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
                var ack = WireJsonCodec.EncodeAckEnvelopeFrame(
                    WireFrameCodec.Default,
                    WireChannel.Ctrl,
                    hello.RequestOrStreamId,
                    WireOp.CtrlHelloOk,
                    helloOk,
                    DenvJsonContext.Default.CtrlHelloOkPayload);
                await ws.SendAsync(ack, WebSocketMessageType.Binary, true, ctx.RequestAborted);

                while (ws.State == WebSocketState.Open && !ctx.RequestAborted.IsCancellationRequested)
                {
                    var r = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                    if (r.MessageType == WebSocketMessageType.Close) break;
                }
            });

            await mockApp.StartAsync();
            var mockAddr = mockApp.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]) with { P2pBindLoopbackOnly = true };
            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var discovery = new DiscoveryManifestManager(options);
            await using var coreBridge = new CoreBridgeService(discovery, new CoreHttpClient(new HttpClient()), wsHub, deepLinkLauncher: new StubDeepLinkLauncher());
            await using var channelManager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(cacheStore, partStore, wsHub, options);
            channelManager.AttachServices(coreBridge, p2p);

            await using var localApi = new LocalApiServer(options, cacheStore, channelManager, wsHub, p2p, coreBridge, discovery);
            await localApi.StartAsync();
            await channelManager.StartAsync();

            using var authClient = new HttpClient { BaseAddress = new Uri(localApi.BaseUrl) };
            authClient.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer", options.BearerToken);

            // Initially 0 channels.
            var health0 = JsonSerializer.Deserialize(await authClient.GetStringAsync("/local/v1/health"), DaemonJsonContext.Default.LocalHealthResponse);
            Assert.NotNull(health0);
            Assert.Equal(0, health0.ChannelsCount);

            // 1. Dynamically register chn_dyn_1 via PUT /local/v1/channels/{channelId}/endpoint
            var regBody = JsonSerializer.Serialize(new RegisterChannelEndpointRequest
            {
                EndpointUrl = mockAddr,
                Kind = HostModeValues.Selfhost,
                ChannelTicketJwt = "jwt_dyn_1",
            }, DaemonJsonContext.Default.RegisterChannelEndpointRequest);
            var putResp = await authClient.PutAsync(
                "/local/v1/channels/chn_dyn_1/endpoint",
                new StringContent(regBody, Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.OK, putResp.StatusCode);

            var persisted = await cacheStore.GetEndpointAsync("chn_dyn_1");
            Assert.NotNull(persisted);
            Assert.Equal("jwt_dyn_1", persisted.ChannelTicketJwt);

            // Wait for ChannelActor to connect.
            var deadline = DateTime.UtcNow.AddSeconds(5);
            while (DateTime.UtcNow < deadline)
            {
                if (channelManager.TryGetChannelState("chn_dyn_1", out var st) && st == Protocol.Sync.WsConnectionState.Connected)
                {
                    break;
                }
                await Task.Delay(30);
            }
            Assert.True(channelManager.TryGetChannelState("chn_dyn_1", out var connState) && connState == Protocol.Sync.WsConnectionState.Connected);

            // 2. Register chn_dyn_2 via POST /local/v1/channels/register
            var postRegBody = JsonSerializer.Serialize(new RegisterChannelEndpointRequest
            {
                ChannelId = "chn_dyn_2",
                EndpointUrl = mockAddr,
                Kind = HostModeValues.OfficialCloud,
                ChannelTicketJwt = "jwt_dyn_2",
            }, DaemonJsonContext.Default.RegisterChannelEndpointRequest);
            var postResp = await authClient.PostAsync(
                "/local/v1/channels/register",
                new StringContent(postRegBody, Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.OK, postResp.StatusCode);

            var health2 = JsonSerializer.Deserialize(await authClient.GetStringAsync("/local/v1/health"), DaemonJsonContext.Default.LocalHealthResponse);
            Assert.Equal(2, health2!.ChannelsCount);

            // Proxy works on dynamically registered channel.
            var convResp = await authClient.GetAsync("/api/v1/channels/chn_dyn_1/conversations");
            Assert.Equal(HttpStatusCode.OK, convResp.StatusCode);
            var hitsBeforeTraversal = Volatile.Read(ref upstreamHitCount);

            // 3. Reject ".." and "%2e%2e" traversal segments with 400 Bad Request ProblemDetails without forwarding upstream.
            foreach (var rawPath in new[]
            {
                "/api/v1/channels/chn_dyn_1/%2e%2e/secret",
                "/api/v1/channels/chn_dyn_1/conversations/../../secret",
                "/api/v1/channels/chn_dyn_1/conversations/..%2f..%2fsecret",
            })
            {
                var statusLine = await SendRawHttpGetAsync(localApi.BoundPort, rawPath, options.BearerToken);
                Assert.Contains("400", statusLine);
            }

            Assert.Equal(hitsBeforeTraversal, Volatile.Read(ref upstreamHitCount));

            await mockApp.StopAsync();
            await mockApp.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task LocalApi_P2pAcceptFile_MapsIoAndUnauthorizedErrorsToProblemDetails()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]) with { P2pBindLoopbackOnly = true };
            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var discovery = new DiscoveryManifestManager(options);
            await using var coreBridge = new CoreBridgeService(discovery, new CoreHttpClient(new HttpClient()), wsHub, deepLinkLauncher: new StubDeepLinkLauncher());
            await using var channelManager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(cacheStore, partStore, wsHub, options);
            channelManager.AttachServices(coreBridge, p2p);

            await using var localApi = new LocalApiServer(options, cacheStore, channelManager, wsHub, p2p, coreBridge, discovery);
            await localApi.StartAsync();

            using var authClient = new HttpClient { BaseAddress = new Uri(localApi.BaseUrl) };
            authClient.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer", options.BearerToken);

            // 1. SocketException / IOException when peer TCP port is unreachable -> 502 BadGateway ProblemDetails
            int unusedPort;
            using (var tempListener = new TcpListener(IPAddress.Loopback, 0))
            {
                tempListener.Start();
                unusedPort = ((IPEndPoint)tempListener.LocalEndpoint).Port;
                tempListener.Stop();
            }

            var chunkHash = Convert.ToHexStringLower(SHA256.HashData(Encoding.UTF8.GetBytes("hello")));
            var ioOffer = new RtcSignalPayload
            {
                Kind = RtcSignalKindValues.P2pFileOffer,
                SessionRef = "xfr_io_err",
                Sdp = JsonSerializer.Serialize(new P2pSignalMetadata
                {
                    TransferId = "xfr_io_err",
                    Host = "127.0.0.1",
                    TcpPort = unusedPort,
                    SessionToken = "tok",
                    ChunkSha256Hexes = [chunkHash],
                }, DaemonJsonContext.Default.P2pSignalMetadata),
                FileOffer = new P2pFileOfferDto
                {
                    TransferId = "xfr_io_err",
                    FileName = "io.txt",
                    MimeType = "text/plain",
                    SizeBytes = 5,
                    Sha256Hex = chunkHash,
                    ChunkSizeBytes = 262144,
                    ChunkCount = 1,
                },
            };
            await p2p.HandleIncomingSignalAsync("chn_1", ioOffer);

            var ioResp = await authClient.PostAsync(
                ApiRoute.LocalP2pAcceptFile,
                new StringContent("{\"transfer_id\":\"xfr_io_err\",\"accept\":true}", Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.BadGateway, ioResp.StatusCode);
            var ioProb = JsonSerializer.Deserialize(await ioResp.Content.ReadAsStringAsync(), DenvJsonContext.Default.ProblemDetails);
            Assert.NotNull(ioProb);
            Assert.Equal("p2p_transfer_io_error", ioProb.Code);

            // 2. UnauthorizedAccessException when sender rejects session_token -> 403 Forbidden ProblemDetails
            var srcFile = Path.Combine(dataDir, "src_auth.txt");
            await File.WriteAllTextAsync(srcFile, "hello");
            var sendResp = await p2p.SendFileAsync(new P2pSendFileRequest
            {
                ChannelId = "chn_1",
                TargetUserId = "usr_2",
                ConversationId = "cnv_1",
                Scope = WireMessageScopeValues.Dm,
                FilePath = srcFile,
            });

            // Deliver offer pointing to active p2p ListenPort but with WRONG session_token.
            var badTokenOffer = new RtcSignalPayload
            {
                Kind = RtcSignalKindValues.P2pFileOffer,
                SessionRef = sendResp.TransferId,
                Sdp = JsonSerializer.Serialize(new P2pSignalMetadata
                {
                    TransferId = sendResp.TransferId,
                    Host = "127.0.0.1",
                    TcpPort = p2p.ListenPort,
                    SessionToken = "wrong-session-token",
                    ChunkSha256Hexes = [sendResp.Sha256Hex],
                }, DaemonJsonContext.Default.P2pSignalMetadata),
                FileOffer = new P2pFileOfferDto
                {
                    TransferId = sendResp.TransferId,
                    FileName = "auth.txt",
                    MimeType = "text/plain",
                    SizeBytes = sendResp.SizeBytes,
                    Sha256Hex = sendResp.Sha256Hex,
                    ChunkSizeBytes = LocalApiDefaults.P2pChunkSizeBytes,
                    ChunkCount = sendResp.ChunkCount,
                },
            };
            await p2p.HandleIncomingSignalAsync("chn_1", badTokenOffer);

            var unauthResp = await authClient.PostAsync(
                ApiRoute.LocalP2pAcceptFile,
                new StringContent($"{{\"transfer_id\":\"{sendResp.TransferId}\",\"accept\":true}}", Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.Forbidden, unauthResp.StatusCode);
            var unauthProb = JsonSerializer.Deserialize(await unauthResp.Content.ReadAsStringAsync(), DenvJsonContext.Default.ProblemDetails);
            Assert.NotNull(unauthProb);
            Assert.Equal("p2p_unauthorized", unauthProb.Code);
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    private static async Task<string> SendRawHttpGetAsync(int port, string rawPath, string bearerToken)
    {
        using var client = new TcpClient();
        await client.ConnectAsync(IPAddress.Loopback, port);
        await using var stream = client.GetStream();
        var req = $"GET {rawPath} HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nAuthorization: Bearer {bearerToken}\r\nConnection: close\r\n\r\n";
        await stream.WriteAsync(Encoding.ASCII.GetBytes(req));
        using var reader = new StreamReader(stream, Encoding.ASCII);
        return (await reader.ReadLineAsync()) ?? string.Empty;
    }

    [Fact]
    public async Task LocalApi_LocalWs_SurvivesCoreWakeFailureAndUnknownCommands()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var options = DaemonOptions.Parse([
                "--headless", "--port", "0",
                "--data-dir", dataDir,
                "--discovery-dir", discDir,
                "--core-url", "http://127.0.0.1:1",
            ]) with { P2pBindLoopbackOnly = true };
            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            using var http = new HttpClient { Timeout = TimeSpan.FromMilliseconds(200) };

            var discovery = new DiscoveryManifestManager(options);
            await using var coreBridge = new CoreBridgeService(
                discovery,
                new CoreHttpClient(http),
                wsHub,
                new CoreBridgeOptions
                {
                    ReadinessTimeout = TimeSpan.FromMilliseconds(100),
                    CoreExecutableOverride = Path.Combine(discDir, "missing-core.exe"),
                },
                deepLinkLauncher: new StubDeepLinkLauncher());
            await using var channelManager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options, http);
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(cacheStore, partStore, wsHub, options);
            channelManager.AttachServices(coreBridge, p2p);

            await using var localApi = new LocalApiServer(options, cacheStore, channelManager, wsHub, p2p, coreBridge, discovery, http);
            await localApi.StartAsync();

            using var localWs = new ClientWebSocket();
            await localWs.ConnectAsync(
                new Uri($"ws://127.0.0.1:{localApi.BoundPort}{ApiRoute.LocalWs}?token={Uri.EscapeDataString(options.BearerToken)}"),
                CancellationToken.None);

            // 1. Send office.wake when TinadecCore is missing -> must return command.result ok=false and NOT crash /local/ws
            var wakeCmd = new LocalWsClientCommand
            {
                RequestId = "req_wake_fail",
                Command = "office.wake",
                ChannelId = "chn_err_1",
            };
            await localWs.SendAsync(
                JsonSerializer.SerializeToUtf8Bytes(wakeCmd, DaemonJsonContext.Default.LocalWsClientCommand),
                WebSocketMessageType.Text,
                true,
                CancellationToken.None);

            var buf = new byte[16384];
            using var readCts = new CancellationTokenSource(TimeSpan.FromSeconds(5));
            var gotWakeFailure = false;
            while (!readCts.IsCancellationRequested && !gotWakeFailure)
            {
                var recv = await localWs.ReceiveAsync(buf, readCts.Token);
                var evt = JsonSerializer.Deserialize(buf.AsSpan(0, recv.Count), DenvJsonContext.Default.LocalWsEvent);
                if (evt?.EventType == "command.result")
                {
                    var res = evt.Payload.Deserialize(DaemonJsonContext.Default.LocalCommandResult);
                    if (res?.RequestId == "req_wake_fail")
                    {
                        Assert.False(res.Ok);
                        gotWakeFailure = true;
                    }
                }
            }
            Assert.True(gotWakeFailure);
            Assert.Equal(WebSocketState.Open, localWs.State);

            // 2. Verify the same /local/ws session still processes subsequent commands (im.send offline -> outbox.updated)
            var imCmd = new LocalWsClientCommand
            {
                Command = WireOp.ImSend,
                ChannelId = "chn_err_1",
                Payload = JsonSerializer.SerializeToElement(new ImSendPayload
                {
                    ClientMsgId = "cmsg_after_core_err",
                    ConversationId = "cnv_1",
                    Kind = MessageKindValues.Text,
                    Body = "ws still alive",
                }, DenvJsonContext.Default.ImSendPayload),
            };
            await localWs.SendAsync(
                JsonSerializer.SerializeToUtf8Bytes(imCmd, DaemonJsonContext.Default.LocalWsClientCommand),
                WebSocketMessageType.Text,
                true,
                CancellationToken.None);

            var gotOutboxEvent = false;
            while (!readCts.IsCancellationRequested && !gotOutboxEvent)
            {
                var recv = await localWs.ReceiveAsync(buf, readCts.Token);
                Assert.Equal(WebSocketMessageType.Text, recv.MessageType);
                var evt = JsonSerializer.Deserialize(buf.AsSpan(0, recv.Count), DenvJsonContext.Default.LocalWsEvent);
                if (evt is not null &&
                    evt.EventType == LocalWsEventTypeValues.OutboxUpdated &&
                    evt.Payload.TryGetProperty("client_msg_id", out var cmProp) &&
                    cmProp.GetString() == "cmsg_after_core_err")
                {
                    gotOutboxEvent = true;
                }
            }

            Assert.True(gotOutboxEvent);
            Assert.Equal(WebSocketState.Open, localWs.State);

            await localWs.CloseAsync(WebSocketCloseStatus.NormalClosure, "done", CancellationToken.None);
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task LocalApi_P2pSendFile_MapsIoErrorToProblemDetails()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]) with { P2pBindLoopbackOnly = true };
            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var discovery = new DiscoveryManifestManager(options);
            await using var coreBridge = new CoreBridgeService(discovery, new CoreHttpClient(new HttpClient()), wsHub, deepLinkLauncher: new StubDeepLinkLauncher());
            await using var channelManager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(cacheStore, partStore, wsHub, options);
            channelManager.AttachServices(coreBridge, p2p);

            await using var localApi = new LocalApiServer(options, cacheStore, channelManager, wsHub, p2p, coreBridge, discovery);
            await localApi.StartAsync();

            using var authClient = new HttpClient { BaseAddress = new Uri(localApi.BaseUrl) };
            authClient.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer", options.BearerToken);

            // Lock a source file exclusively -> SendFileAsync throws IOException -> mapped to 400 ProblemDetails (not 500)
            var lockedPath = Path.Combine(dataDir, "locked.bin");
            await using (var lockStream = new FileStream(lockedPath, FileMode.Create, FileAccess.ReadWrite, FileShare.None))
            {
                await lockStream.WriteAsync("secret"u8.ToArray());
                await lockStream.FlushAsync();

                var reqJson = JsonSerializer.Serialize(new P2pSendFileRequest
                {
                    ChannelId = "chn_1",
                    TargetUserId = "usr_2",
                    ConversationId = "cnv_1",
                    Scope = WireMessageScopeValues.Dm,
                    FilePath = lockedPath,
                }, DenvJsonContext.Default.P2pSendFileRequest);

                var resp = await authClient.PostAsync(
                    ApiRoute.LocalP2pSendFile,
                    new StringContent(reqJson, Encoding.UTF8, "application/json"));
                Assert.Equal(HttpStatusCode.BadRequest, resp.StatusCode);
                var prob = JsonSerializer.Deserialize(await resp.Content.ReadAsStringAsync(), DenvJsonContext.Default.ProblemDetails);
                Assert.NotNull(prob);
                Assert.Equal("file_read_error", prob.Code);
            }
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task LocalApi_OpenSession_WithRealDeepLinkLauncher_UnregisteredAndNoExe_ReturnsFastLaunchedFalse()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]) with { P2pBindLoopbackOnly = true };
            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var discovery = new DiscoveryManifestManager(options);
            var startInvoked = false;
            var realLauncher = new ProcessDeepLinkLauncher(
                isSchemeRegistered: _ => false,
                startProcess: _ =>
                {
                    startInvoked = true;
                    return true;
                },
                launchTimeout: TimeSpan.FromSeconds(2));

            await using var coreBridge = new CoreBridgeService(
                discovery,
                new CoreHttpClient(new HttpClient()),
                wsHub,
                new CoreBridgeOptions { CoreExecutableOverride = Path.Combine(discDir, "missing-core.exe") },
                deepLinkLauncher: realLauncher);
            await using var channelManager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(cacheStore, partStore, wsHub, options);
            channelManager.AttachServices(coreBridge, p2p);

            await using var localApi = new LocalApiServer(options, cacheStore, channelManager, wsHub, p2p, coreBridge, discovery);
            await localApi.StartAsync();

            using var authClient = new HttpClient { BaseAddress = new Uri(localApi.BaseUrl) };
            authClient.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer", options.BearerToken);

            var sw = System.Diagnostics.Stopwatch.StartNew();
            var reqJson = JsonSerializer.Serialize(new OfficeOpenSessionRequest
            {
                SessionId = "ses_1",
                RunId = "run_1",
            }, DenvJsonContext.Default.OfficeOpenSessionRequest);

            var resp = await authClient.PostAsync(
                ApiRoute.LocalOfficeOpenSession,
                new StringContent(reqJson, Encoding.UTF8, "application/json"));
            sw.Stop();

            Assert.Equal(HttpStatusCode.OK, resp.StatusCode);
            Assert.True(sw.Elapsed < TimeSpan.FromSeconds(2), $"Expected fast response, took {sw.Elapsed}.");

            var body = JsonSerializer.Deserialize(await resp.Content.ReadAsStringAsync(), DenvJsonContext.Default.OfficeOpenSessionResponse);
            Assert.NotNull(body);
            Assert.Equal("tinadec-office://open?sessionId=ses_1&runId=run_1", body.DeepLinkUrl);
            if (!File.Exists(@"C:\Program Files\TinadecOffice\TinadecOffice.exe"))
            {
                Assert.False(body.Launched);
                Assert.False(startInvoked);
            }
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task LocalApi_OpenSession_RejectsMalformedJsonWith400_AndAllowsEmptyOrObjectBody()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]) with { P2pBindLoopbackOnly = true };
            var dbInit = new SqliteDbInitializer(dataDir);
            await dbInit.InitializeSchemaAsync();
            await using var cacheStore = new SqliteClientCacheStore(dbInit);
            using var outboxStore = new SqliteOutboxStore(dbInit);
            var wsHub = new LocalWsHub();
            var discovery = new DiscoveryManifestManager(options);

            var launchCount = 0;
            var launcher = new ProcessDeepLinkLauncher(
                isSchemeRegistered: _ => true,
                startProcess: _ =>
                {
                    Interlocked.Increment(ref launchCount);
                    return true;
                });

            await using var coreBridge = new CoreBridgeService(
                discovery,
                new CoreHttpClient(new HttpClient()),
                wsHub,
                deepLinkLauncher: launcher);
            await using var channelManager = new ChannelConnectionManager(cacheStore, outboxStore, wsHub, options);
            var partStore = new FileSystemP2pPartStore(dataDir, options.InboxDir);
            await using var p2p = new P2pTransferService(cacheStore, partStore, wsHub, options);
            channelManager.AttachServices(coreBridge, p2p);

            await using var localApi = new LocalApiServer(options, cacheStore, channelManager, wsHub, p2p, coreBridge, discovery);
            await localApi.StartAsync();

            using var authClient = new HttpClient { BaseAddress = new Uri(localApi.BaseUrl) };
            authClient.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer", options.BearerToken);

            // 1. Malformed JSON "{bad" -> 400 Bad Request ProblemDetails, launcher NOT invoked
            var badResp = await authClient.PostAsync(
                ApiRoute.LocalOfficeOpenSession,
                new StringContent("{bad", Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.BadRequest, badResp.StatusCode);
            var badProb = JsonSerializer.Deserialize(await badResp.Content.ReadAsStringAsync(), DenvJsonContext.Default.ProblemDetails);
            Assert.NotNull(badProb);
            Assert.Equal("invalid_json", badProb.Code);
            Assert.Equal(0, Volatile.Read(ref launchCount));

            // 2. JSON literal "null" -> 400 Bad Request ProblemDetails, launcher NOT invoked
            var nullResp = await authClient.PostAsync(
                ApiRoute.LocalOfficeOpenSession,
                new StringContent("null", Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.BadRequest, nullResp.StatusCode);
            Assert.Equal(0, Volatile.Read(ref launchCount));

            // 3. Empty JSON object "{}" -> 200 OK
            var emptyObjResp = await authClient.PostAsync(
                ApiRoute.LocalOfficeOpenSession,
                new StringContent("{}", Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.OK, emptyObjResp.StatusCode);
            Assert.Equal(1, Volatile.Read(ref launchCount));

            // 4. Empty body "" -> 200 OK
            var emptyBodyResp = await authClient.PostAsync(
                ApiRoute.LocalOfficeOpenSession,
                new StringContent(string.Empty, Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.OK, emptyBodyResp.StatusCode);
            Assert.Equal(2, Volatile.Read(ref launchCount));
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }
}
