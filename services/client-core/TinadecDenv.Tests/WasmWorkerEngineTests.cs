using System.Buffers.Binary;
using System.Collections.Concurrent;
using System.Net;
using System.Net.WebSockets;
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
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;
using TinadecDenv.Protocol.P2P;
using TinadecDenv.Protocol.Permissions;
using TinadecDenv.Protocol.Sync;
using TinadecDenv.WasmWorker.Core;

namespace TinadecDenv.Tests;

public sealed class WasmWorkerEngineTests
{
    [Fact]
    public void WasmWorkerJsonContext_ZeroReflection_SnakeCaseLower_RoundTrips()
    {
        Assert.False(JsonSerializer.IsReflectionEnabledByDefault);

        var initCfg = new WorkerInitConfig
        {
            UserId = "usr_1",
            DeviceId = "dev_1",
            ClientKind = ClientKindValues.PwaWasm,
            DeviceRole = DeviceRoleValues.Viewer,
            ChannelId = "chn_1",
            EndpointUrl = "https://denv.example",
            Token = "jwt_1",
            AutoConnect = true,
        };
        var initJson = JsonSerializer.Serialize(initCfg, WasmWorkerJsonContext.Default.WorkerInitConfig);
        Assert.Contains("\"user_id\":\"usr_1\"", initJson, StringComparison.Ordinal);
        Assert.Contains("\"client_kind\":\"pwa_wasm\"", initJson, StringComparison.Ordinal);
        Assert.Contains("\"device_role\":\"viewer\"", initJson, StringComparison.Ordinal);
        var roundInit = JsonSerializer.Deserialize(initJson, WasmWorkerJsonContext.Default.WorkerInitConfig);
        Assert.Equal(initCfg, roundInit);

        var permCtx = new PermissionContext
        {
            UserId = "usr_member",
            BaseRole = BaseRoleValues.Member,
            AgentProfiles =
            [
                new AgentProfileDto
                {
                    Id = "agt_1",
                    ChannelId = "chn_1",
                    OwnerUserId = "usr_owner",
                    WorkerDeviceId = "dev_w1",
                    CoreAgentSlug = "coder",
                    Handle = "coder",
                    DisplayName = "Coder",
                    AvatarPetKey = "fox",
                    BioCard = new Dictionary<string, JsonElement>(),
                    DefaultReplyMode = AgentReplyModeValues.MentionOnly,
                    ApprovalTarget = ApprovalTargetValues.Owner,
                    State = AgentStateValues.Active,
                    CreatedAt = 1000,
                    UpdatedAt = 1000,
                },
            ],
        };
        var permJson = JsonSerializer.Serialize(permCtx, WasmWorkerJsonContext.Default.PermissionContext);
        Assert.Contains("\"base_role\":\"member\"", permJson, StringComparison.Ordinal);
        Assert.Contains("\"agent_profiles\":[", permJson, StringComparison.Ordinal);
        var roundPerm = JsonSerializer.Deserialize(permJson, WasmWorkerJsonContext.Default.PermissionContext);
        Assert.NotNull(roundPerm);
        Assert.Equal("usr_member", roundPerm.UserId);
        Assert.Single(roundPerm.AgentProfiles);

        var eval = PermissionEvalResult.AllowWithApproval(ApprovalTargetValues.Owner, "grant_requires_owner_approval:edit_code");
        var evalJson = JsonSerializer.Serialize(eval, WasmWorkerJsonContext.Default.PermissionEvalResult);
        Assert.Contains("\"requires_approval\":true", evalJson, StringComparison.Ordinal);
        Assert.Contains("\"approval_target\":\"owner\"", evalJson, StringComparison.Ordinal);
        var roundEval = JsonSerializer.Deserialize(evalJson, WasmWorkerJsonContext.Default.PermissionEvalResult);
        Assert.Equal(eval, roundEval);

        var delegated = new CoreDelegatedPayload
        {
            Ok = false,
            ErrorCode = WasmWorkerErrorCodes.WasmWorkerCannotSpawnCore,
            DelegatedTo = "desktop_worker",
            Reason = "delegated",
        };
        var delJson = JsonSerializer.Serialize(delegated, WasmWorkerJsonContext.Default.CoreDelegatedPayload);
        Assert.Contains("\"error_code\":\"wasm_worker_cannot_spawn_core\"", delJson, StringComparison.Ordinal);
        Assert.Contains("\"delegated_to\":\"desktop_worker\"", delJson, StringComparison.Ordinal);
    }

    [Fact]
    public async Task FramingCodec_ZstdOver2KB_4MiBBoundary_AndMalformedFrameHandling()
    {
        var bridge = new InMemoryWorkerHostBridge();
        await using var engine = new WasmWorkerEngine(bridge);
        await engine.InitAsync("{\"user_id\":\"usr_1\",\"device_id\":\"dev_1\"}");

        // 1. Small payload (< 2 KiB) -> uncompressed round-trip
        var smallPayload = Encoding.UTF8.GetBytes("{\"op\":\"signal.typing\",\"data\":{}}");
        var smallFrame = engine.EncodeFrame(WireChannel.Signal, WireFrameKind.JsonEvent, WireFlag.None, 42, smallPayload, allowCompression: true);
        Assert.Equal(0, BinaryPrimitives.ReadUInt16BigEndian(smallFrame.AsSpan(4, 2)) & WireFlag.CompressedZstd);
        var decodedSmall = JsonSerializer.Deserialize(engine.DecodeFrame(smallFrame), WasmWorkerJsonContext.Default.DecodedFrameResult);
        Assert.NotNull(decodedSmall);
        Assert.True(decodedSmall.Ok);
        Assert.Equal(WireChannel.Signal, decodedSmall.ChannelId);
        Assert.Equal(42u, decodedSmall.RequestOrStreamId);
        Assert.Equal(smallPayload, Convert.FromBase64String(decodedSmall.PayloadBase64!));

        // 2. Large repetitive payload (> 2 KiB) -> Zstd compressed round-trip
        var largeJson = Encoding.UTF8.GetBytes($"{{\"op\":\"im.send\",\"data\":{{\"body\":\"{new string('Z', 4096)}\"}}}}");
        var compressedFrame = engine.EncodeFrame(WireChannel.Im, WireFrameKind.JsonEvent, WireFlag.ExpectAck, 7, largeJson, allowCompression: true);
        var compressedFlags = BinaryPrimitives.ReadUInt16BigEndian(compressedFrame.AsSpan(4, 2));
        Assert.NotEqual(0, compressedFlags & WireFlag.CompressedZstd);
        Assert.True(compressedFrame.Length < largeJson.Length);
        var decodedLarge = JsonSerializer.Deserialize(engine.DecodeFrame(compressedFrame), WasmWorkerJsonContext.Default.DecodedFrameResult);
        Assert.NotNull(decodedLarge);
        Assert.True(decodedLarge.Ok);
        Assert.Equal(largeJson, Convert.FromBase64String(decodedLarge.PayloadBase64!));
        Assert.Equal(WireOp.ImSend, decodedLarge.Envelope?.Op);

        // 3. Exact 4 MiB boundary (4,194,304 bytes) succeeds; 4,194,305 bytes rejected
        var maxPayload = new byte[WireFrameCodec.MaxPayloadBytes];
        Array.Fill(maxPayload, (byte)'A');
        var maxFrame = engine.EncodeFrame(WireChannel.Stream, WireFrameKind.BinaryChunk, WireFlag.None, 99, maxPayload, allowCompression: false);
        Assert.Equal(WireFrameCodec.HeaderSize + WireFrameCodec.MaxPayloadBytes, maxFrame.Length);
        var decodedMax = JsonSerializer.Deserialize(engine.DecodeFrame(maxFrame), WasmWorkerJsonContext.Default.DecodedFrameResult);
        Assert.NotNull(decodedMax);
        Assert.True(decodedMax.Ok);
        Assert.Equal(WireFrameCodec.MaxPayloadBytes, Convert.FromBase64String(decodedMax.PayloadBase64!).Length);

        var overMax = new byte[WireFrameCodec.MaxPayloadBytes + 1];
        var overEx = Assert.Throws<WireProtocolException>(() =>
            engine.EncodeFrame(WireChannel.Stream, WireFrameKind.BinaryChunk, WireFlag.None, 99, overMax, allowCompression: false));
        Assert.Equal(WireProtocolErrorKind.PayloadTooLarge, overEx.Kind);

        // Oversized im.send rejected cleanly with payload_too_large without crashing
        var oversizedCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ImSend,
            RequestId = "req_big",
            Data = JsonSerializer.SerializeToElement(
                new ImSendCommandData
                {
                    ChannelId = "chn_1",
                    Payload = new ImSendPayload
                    {
                        ClientMsgId = "cmsg_big",
                        ConversationId = "cnv_1",
                        Kind = MessageKindValues.Text,
                        Body = new string('B', WireFrameCodec.MaxPayloadBytes + 1),
                    },
                },
                WasmWorkerJsonContext.Default.ImSendCommandData),
        };
        var oversizedRespJson = await engine.DispatchCommandJsonAsync(
            JsonSerializer.Serialize(oversizedCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));
        var oversizedResp = JsonSerializer.Deserialize(oversizedRespJson, WasmWorkerJsonContext.Default.WorkerCommandResponse);
        Assert.NotNull(oversizedResp);
        Assert.False(oversizedResp.Ok);
        Assert.Equal(WasmWorkerErrorCodes.PayloadTooLarge, oversizedResp.Error?.Code);
        Assert.Contains(bridge.Events, e => e.Type == WasmWorkerEventTypes.WorkerError && e.Code == WasmWorkerErrorCodes.PayloadTooLarge);

        // 4. Malformed frames: bad_magic (0x45), truncated_frame (<16B and incomplete payload), decompression_failed
        var badMagicFrame = (byte[])smallFrame.Clone();
        badMagicFrame[0] = 0x45;
        var badMagicRes = JsonSerializer.Deserialize(engine.DecodeFrame(badMagicFrame), WasmWorkerJsonContext.Default.DecodedFrameResult);
        Assert.NotNull(badMagicRes);
        Assert.False(badMagicRes.Ok);
        Assert.Equal(WasmWorkerErrorCodes.BadMagic, badMagicRes.Error?.Code);

        var truncatedHeader = new byte[] { 0x44, 0x01, 0x01, 0x01, 0x00, 0x00, 0x00, 0x00 };
        var truncatedRes = JsonSerializer.Deserialize(engine.DecodeFrame(truncatedHeader), WasmWorkerJsonContext.Default.DecodedFrameResult);
        Assert.NotNull(truncatedRes);
        Assert.False(truncatedRes.Ok);
        Assert.Equal(WasmWorkerErrorCodes.TruncatedFrame, truncatedRes.Error?.Code);

        var badZstd = engine.EncodeFrame(WireChannel.Im, WireFrameKind.JsonEvent, WireFlag.None, 1, Encoding.UTF8.GetBytes("not-zstd"), allowCompression: false);
        BinaryPrimitives.WriteUInt16BigEndian(badZstd.AsSpan(4, 2), WireFlag.CompressedZstd);
        var badZstdRes = JsonSerializer.Deserialize(engine.DecodeFrame(badZstd), WasmWorkerJsonContext.Default.DecodedFrameResult);
        Assert.NotNull(badZstdRes);
        Assert.False(badZstdRes.Ok);
        Assert.Equal(WasmWorkerErrorCodes.DecompressionFailed, badZstdRes.Error?.Code);

        // Header claiming >4 MiB payload_length
        var headerTooLarge = new byte[16];
        headerTooLarge[0] = (byte)WireProtocol.Magic;
        headerTooLarge[1] = (byte)WireProtocol.Version;
        headerTooLarge[2] = WireChannel.Im;
        headerTooLarge[3] = WireFrameKind.JsonEvent;
        BinaryPrimitives.WriteUInt32BigEndian(headerTooLarge.AsSpan(12, 4), (uint)(WireFrameCodec.MaxPayloadBytes + 1));
        var tooLargeRes = JsonSerializer.Deserialize(engine.DecodeFrame(headerTooLarge), WasmWorkerJsonContext.Default.DecodedFrameResult);
        Assert.NotNull(tooLargeRes);
        Assert.False(tooLargeRes.Ok);
        Assert.Equal(WasmWorkerErrorCodes.PayloadTooLarge, tooLargeRes.Error?.Code);
    }

    [Fact]
    public async Task BridgeStores_IndexedDbAndOpfs_RoundTripAllOperations()
    {
        var bridge = new InMemoryWorkerHostBridge();
        await using var engine = new WasmWorkerEngine(bridge);
        await engine.InitAsync("{\"user_id\":\"usr_store\",\"device_id\":\"dev_store\"}");

        // 1. IClientCacheStore
        var endpoint = new CachedEndpointRecord
        {
            ChannelId = "chn_s1",
            Kind = HostModeValues.Selfhost,
            EndpointUrl = "https://selfhost.local",
            ChannelTicketJwt = "jwt_s1",
            ExecCursor = 42,
        };
        await engine.CacheStore.UpsertEndpointAsync(endpoint);
        Assert.Equal(endpoint, await engine.CacheStore.GetEndpointAsync("chn_s1"));
        Assert.Single(await engine.CacheStore.ListEndpointsAsync());

        var conv = new ConversationDto
        {
            Id = "cnv_s1",
            ChannelId = "chn_s1",
            Kind = ConversationKindValues.Group,
            Title = "General",
            Visibility = ConversationVisibilityValues.Members,
            LastSeq = 5,
            ReadSeq = 3,
            MentionUnread = 1,
            Pinned = false,
            Muted = false,
            CreatedAt = 1000,
            UpdatedAt = 2000,
        };
        await engine.CacheStore.UpsertConversationAsync(conv);
        var convs = await engine.CacheStore.ListConversationsAsync("chn_s1");
        Assert.Single(convs);
        Assert.Equal("General", convs[0].Title);

        for (var seq = 1; seq <= 3; seq++)
        {
            await engine.CacheStore.UpsertMessageAsync(new MessageDto
            {
                Id = $"msg_{seq}",
                ChannelId = "chn_s1",
                ConversationId = "cnv_s1",
                Seq = seq,
                SenderKind = MessageSenderKindValues.User,
                SenderId = "usr_store",
                ClientMsgId = $"cm_{seq}",
                Kind = MessageKindValues.Text,
                BodyText = $"msg {seq}",
                PayloadJson = new Dictionary<string, JsonElement>(),
                CreatedAt = 1000 + seq,
            });
        }

        var msgsAfter1 = await engine.CacheStore.ListMessagesAsync("chn_s1", "cnv_s1", afterSeq: 1, limit: 10);
        Assert.Equal(2, msgsAfter1.Count);
        Assert.Equal(2, msgsAfter1[0].Seq);
        Assert.Equal(3, msgsAfter1[1].Seq);

        await engine.CacheStore.SetConversationSeqAsync("chn_s1", "cnv_s1", 3);
        Assert.Equal(3, await engine.CacheStore.GetConversationSeqAsync("chn_s1", "cnv_s1"));
        var cursors = await engine.CacheStore.GetSyncCursorsAsync("chn_s1");
        Assert.Single(cursors);
        Assert.Equal(3, cursors[0].AfterSeq);

        await engine.CacheStore.SetExecCursorAsync("chn_s1", 99);
        Assert.Equal(99, await engine.CacheStore.GetExecCursorAsync("chn_s1"));

        var inboxItem = new TodayInboxItemDto
        {
            Id = "ti_1",
            ChannelId = "chn_s1",
            ChannelName = "Selfhost",
            Kind = TodayInboxItemKindValues.Approval,
            Title = "Approve edit_code",
            PreviewText = "Waiting approval",
            CreatedAt = 5000,
        };
        await engine.CacheStore.UpsertTodayInboxItemAsync(inboxItem);
        var inbox = await engine.CacheStore.GetTodayInboxAsync();
        Assert.Single(inbox.PendingApprovals);
        await engine.CacheStore.RemoveTodayInboxItemAsync("ti_1");
        Assert.Empty((await engine.CacheStore.GetTodayInboxAsync()).PendingApprovals);

        // 2. IOutboxStore
        var outboxEntry = new OutboxEntry
        {
            LocalId = "out_1",
            ChannelId = "chn_s1",
            ConversationId = "cnv_s1",
            Scope = WireMessageScopeValues.Channel,
            ClientMsgId = "cmsg_1",
            PayloadJson = "{}",
            State = OutboxState.Uncertain,
            CreatedAtMs = 1000,
            UpdatedAtMs = 1000,
        };
        await engine.OutboxStore.EnqueueAsync(outboxEntry);
        Assert.NotNull(await engine.OutboxStore.GetByLocalIdAsync("out_1"));
        Assert.NotNull(await engine.OutboxStore.GetByClientMsgIdAsync("cnv_s1", "cmsg_1"));
        Assert.Single(await engine.OutboxStore.GetPendingAsync("chn_s1"));
        await engine.OutboxStore.UpdateAsync(outboxEntry with { State = OutboxState.Sent });
        Assert.Empty(await engine.OutboxStore.GetPendingAsync("chn_s1"));
        await engine.OutboxStore.DeleteAsync("out_1");
        Assert.Null(await engine.OutboxStore.GetByLocalIdAsync("out_1"));

        // 3. ISecretVault
        await engine.SecretVault.SetSecretAsync("ticket:chn_s1", "jwt_secret_value");
        Assert.Equal("jwt_secret_value", await engine.SecretVault.GetSecretAsync("ticket:chn_s1"));
        await engine.SecretVault.DeleteSecretAsync("ticket:chn_s1");
        Assert.Null(await engine.SecretVault.GetSecretAsync("ticket:chn_s1"));

        // 4. IP2PPartStore
        var chunkData = Encoding.UTF8.GetBytes("hello-p2p-part-store");
        var chunkHash = P2pChunker.ComputeChunkSha256Hex(chunkData);
        var state = new P2pPartTransferState(
            "xfr_store_1",
            "report.txt",
            chunkData.Length,
            P2pChunker.ChunkSizeBytes,
            1,
            chunkHash,
            [chunkHash]);
        await engine.P2pPartStore.InitializePartAsync(state);
        await engine.P2pPartStore.WriteChunkAsync("xfr_store_1", 0, chunkData);
        state.Bitmap.MarkChunk(0);
        await engine.P2pPartStore.SaveMetaAsync(state);
        var loaded = await engine.P2pPartStore.LoadStateAsync("xfr_store_1");
        Assert.NotNull(loaded);
        Assert.True(loaded.IsComplete);
        Assert.Equal(chunkData, await engine.P2pPartStore.ReadChunkAsync("xfr_store_1", 0));
        var saved = await engine.P2pPartStore.FinalizeAsync("xfr_store_1", "report.txt");
        Assert.Contains("report.txt", saved, StringComparison.Ordinal);
        await engine.P2pPartStore.DeletePartAsync("xfr_store_1");
        Assert.Null(await engine.P2pPartStore.LoadStateAsync("xfr_store_1"));
    }

    [Fact]
    public async Task KestrelWebSocket_GapFill_Dedup_OfflineOutboxReplay_AndAuthError()
    {
        var receivedHellos = new ConcurrentQueue<CtrlHelloPayload>();
        var receivedImSends = new ConcurrentQueue<ImSendPayload>();
        var connectionCount = 0;
        var currentServerSeq = 2L;
        var allowConnection = true;
        var activeServerWsTcs = new TaskCompletionSource<WebSocket>(TaskCreationOptions.RunContinuationsAsynchronously);

        var gapMessages = new List<MessageDto>
        {
            new()
            {
                Id = "msg_gap_1",
                ChannelId = "chn_k1",
                ConversationId = "cnv_1",
                Seq = 1,
                SenderKind = MessageSenderKindValues.User,
                SenderId = "usr_bob",
                ClientMsgId = "cm_gap_1",
                Kind = MessageKindValues.Text,
                BodyText = "gap one",
                PayloadJson = new Dictionary<string, JsonElement>(),
                CreatedAt = 1001,
            },
            new()
            {
                Id = "msg_gap_2",
                ChannelId = "chn_k1",
                ConversationId = "cnv_1",
                Seq = 2,
                SenderKind = MessageSenderKindValues.User,
                SenderId = "usr_bob",
                ClientMsgId = "cm_gap_2",
                Kind = MessageKindValues.Text,
                BodyText = "gap two",
                PayloadJson = new Dictionary<string, JsonElement>(),
                CreatedAt = 1002,
            },
        };

        var builder = WebApplication.CreateSlimBuilder();
        builder.Logging.ClearProviders();
        builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
        var app = builder.Build();
        app.UseWebSockets();

        app.MapMethods("/api/v1/conversations/{conversationId}/messages", ["GET"], async ctx =>
        {
            var conversationId = ctx.Request.RouteValues["conversationId"]?.ToString() ?? string.Empty;
            long.TryParse(ctx.Request.Query["after_seq"].ToString(), out var afterSeq);
            var items = gapMessages.Where(m => m.ConversationId == conversationId && m.Seq > afterSeq).ToList();
            var page = new MessagesPageResponse
            {
                Items = items,
                HasMore = false,
            };
            ctx.Response.ContentType = "application/json";
            await ctx.Response.WriteAsync(JsonSerializer.Serialize(page, WasmWorkerJsonContext.Default.MessagesPageResponse), ctx.RequestAborted);
        });

        app.MapMethods(ApiRoute.WireWs, ["GET"], async ctx =>
        {
            using var ws = await ctx.WebSockets.AcceptWebSocketAsync();
            var connIdx = Interlocked.Increment(ref connectionCount);
            var buf = new byte[32768];
            var r1 = await ws.ReceiveAsync(buf, ctx.RequestAborted);
            var helloFrame = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, r1.Count));
            var helloEnv = WireJsonCodec.DecodeEnvelope(helloFrame);
            var helloPayload = WireJsonCodec.DecodeEnvelopeData(helloEnv, DenvJsonContext.Default.CtrlHelloPayload);
            receivedHellos.Enqueue(helloPayload);

            if (helloPayload.Token == "expired_token")
            {
                var errFrame = WireJsonCodec.EncodeErrorAckFrame(
                    WireFrameCodec.Default,
                    WireChannel.Ctrl,
                    helloFrame.RequestOrStreamId,
                    new ProblemDetails
                    {
                        Code = "token_expired",
                        Message = "Channel ticket expired",
                        RequestId = "req_auth",
                    });
                await ws.SendAsync(errFrame, WebSocketMessageType.Binary, true, ctx.RequestAborted);
                await ws.CloseAsync(WebSocketCloseStatus.PolicyViolation, "expired", ctx.RequestAborted);
                return;
            }

            var gaps = connIdx == 1
                ? new[] { new ConversationGapDto { ConversationId = "cnv_1", ServerLastSeq = 2, HasGap = true } }
                : Array.Empty<ConversationGapDto>();

            var helloOk = new CtrlHelloOkPayload
            {
                User = new UserSummaryDto
                {
                    Id = "usr_alice",
                    Handle = "alice",
                    DisplayName = "Alice",
                    AvatarUrl = "https://example.test/a.png",
                },
                ChannelId = "chn_k1",
                EffectiveRole = BaseRoleValues.Member,
                EffectiveDeviceRole = DeviceRoleValues.Viewer,
                QuotaState = new EffectivePolicy
                {
                    ChannelId = "chn_k1",
                    State = LicenseStateValues.Active,
                    Source = LicenseSourceValues.FreeDefault,
                    PlanTier = PlanTierValues.Free,
                    SingletonLock = true,
                    MaxMembers = 10,
                    MaxWorkerDevices = 3,
                    CurrentMembers = 2,
                    CurrentWorkers = 1,
                    RelayEnabled = false,
                    AllowLocalAuth = true,
                },
                ServerTime = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                Gaps = gaps,
                PendingExecEvents = 0,
            };

            var helloOkFrame = WireJsonCodec.EncodeAckEnvelopeFrame(
                WireFrameCodec.Default,
                WireChannel.Ctrl,
                helloFrame.RequestOrStreamId,
                WireOp.CtrlHelloOk,
                helloOk,
                DenvJsonContext.Default.CtrlHelloOkPayload);
            await ws.SendAsync(helloOkFrame, WebSocketMessageType.Binary, true, ctx.RequestAborted);

            activeServerWsTcs.TrySetResult(ws);

            try
            {
                while (allowConnection && ws.State == WebSocketState.Open && !ctx.RequestAborted.IsCancellationRequested)
                {
                    var res = await ws.ReceiveAsync(buf, ctx.RequestAborted);
                    if (res.MessageType == WebSocketMessageType.Close) break;
                    var frame = WireFrameCodec.Default.DecodeSingleFrame(buf.AsSpan(0, res.Count));
                    if (frame.ChannelId == WireChannel.Im && frame.FrameType == WireFrameKind.JsonEvent)
                    {
                        var env = WireJsonCodec.DecodeEnvelope(frame);
                        if (env.Op == WireOp.ImSend)
                        {
                            var sendPayload = WireJsonCodec.DecodeEnvelopeData(env, DenvJsonContext.Default.ImSendPayload);
                            receivedImSends.Enqueue(sendPayload);
                            var nextSeq = Interlocked.Increment(ref currentServerSeq);
                            var ack = new ImSendAckPayload
                            {
                                MessageId = $"msg_srv_{nextSeq}",
                                ConversationId = sendPayload.ConversationId,
                                Seq = nextSeq,
                                CreatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                            };
                            var ackFrame = WireJsonCodec.EncodeAckFrame(
                                WireFrameCodec.Default,
                                WireChannel.Im,
                                frame.RequestOrStreamId,
                                ack,
                                DenvJsonContext.Default.ImSendAckPayload);
                            await ws.SendAsync(ackFrame, WebSocketMessageType.Binary, true, ctx.RequestAborted);
                        }
                    }
                }
            }
            catch
            {
            }
        });

        await app.StartAsync();
        var addr = app.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

        var bridge = new InMemoryWorkerHostBridge();
        await using var engine = new WasmWorkerEngine(bridge);
        bridge.AttachEngine(engine);

        await engine.InitAsync("{\"user_id\":\"usr_alice\",\"device_id\":\"dev_pwa_1\",\"client_kind\":\"pwa_wasm\",\"device_role\":\"viewer\"}");

        // 1. Register & connect channel -> ctrl.hello (pwa_wasm / viewer) -> ctrl.hello_ok -> HTTP gap-fill
        var regCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ChannelRegister,
            Data = JsonSerializer.SerializeToElement(
                new RegisterChannelCommandData
                {
                    ChannelId = "chn_k1",
                    EndpointUrl = addr,
                    ChannelTicketJwt = "jwt_wasm_1",
                },
                WasmWorkerJsonContext.Default.RegisterChannelCommandData),
        };
        await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(regCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));

        var connCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ChannelConnect,
            Data = JsonSerializer.SerializeToElement(new ChannelConnectCommandData { ChannelId = "chn_k1" }, WasmWorkerJsonContext.Default.ChannelConnectCommandData),
        };
        await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(connCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));

        await WaitUntilAsync(() => bridge.Events.Any(e => e.Type == WasmWorkerEventTypes.WsHelloOk));
        Assert.True(receivedHellos.TryDequeue(out var hello));
        Assert.Equal(ClientKindValues.PwaWasm, hello.ClientKind);
        Assert.Equal(DeviceRoleValues.Viewer, hello.DeviceRole);
        Assert.Equal("jwt_wasm_1", hello.Token);

        await WaitUntilAsync(async () => (await engine.CacheStore.GetConversationSeqAsync("chn_k1", "cnv_1")) == 2);
        var cachedGapMsgs = await engine.CacheStore.ListMessagesAsync("chn_k1", "cnv_1");
        Assert.Equal(2, cachedGapMsgs.Count);

        // 2. Online im.send -> ACK -> outbox.drained
        var sendOnlineCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ImSend,
            Data = JsonSerializer.SerializeToElement(
                new ImSendCommandData
                {
                    ChannelId = "chn_k1",
                    Payload = new ImSendPayload
                    {
                        ClientMsgId = "cmsg_online_1",
                        ConversationId = "cnv_1",
                        Kind = MessageKindValues.Text,
                        Body = "hello live ws",
                    },
                },
                WasmWorkerJsonContext.Default.ImSendCommandData),
        };
        await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(sendOnlineCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));
        await WaitUntilAsync(() => bridge.Events.Any(e => e.Type == WasmWorkerEventTypes.OutboxDrained && e.ClientMsgId == "cmsg_online_1"));

        // 3. Duplicate seq <= localSeq pushed by server -> ws.duplicate_ignored + malformed frame resilience
        var serverWs = await activeServerWsTcs.Task.WaitAsync(TimeSpan.FromSeconds(15));
        var dupEventFrame = WireJsonCodec.EncodeJsonEventFrame(
            WireFrameCodec.Default,
            WireChannel.Im,
            WireOp.ImEvent,
            new ImEventPayload
            {
                EventKind = ImEventKindValues.MessageCreated,
                ChannelId = "chn_k1",
                ConversationId = "cnv_1",
                Seq = 2,
                Message = gapMessages[1],
            },
            DenvJsonContext.Default.ImEventPayload);
        await serverWs.SendAsync(dupEventFrame, WebSocketMessageType.Binary, true, CancellationToken.None);
        await WaitUntilAsync(() => bridge.Events.Any(e => e.Type == WasmWorkerEventTypes.WsDuplicateIgnored && e.Seq == 2));

        // Inject malformed 0x45 magic over WS -> emits worker.error without disconnecting
        var badMagicWs = new byte[] { 0x45, 0x01, 0x01, 0x01, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 2, 0x7b, 0x7d };
        await serverWs.SendAsync(badMagicWs, WebSocketMessageType.Binary, true, CancellationToken.None);
        await WaitUntilAsync(() => bridge.Events.Any(e => e.Type == WasmWorkerEventTypes.WorkerError && e.Code == WasmWorkerErrorCodes.BadMagic));

        // 4. Disconnect WS, queue offline message as Uncertain, reconnect and verify immutable client_msg_id replay -> outbox.drained
        await bridge.DisconnectChannelAsync("chn_k1", 1006, "network drop");
        await WaitUntilAsync(() => bridge.Events.Any(e => e.Type == WasmWorkerEventTypes.WsDisconnected));

        var offlineCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ImSend,
            Data = JsonSerializer.SerializeToElement(
                new ImSendCommandData
                {
                    ChannelId = "chn_k1",
                    Payload = new ImSendPayload
                    {
                        ClientMsgId = "cmsg_offline_replay_1",
                        ConversationId = "cnv_1",
                        Kind = MessageKindValues.Text,
                        Body = "queued offline",
                    },
                },
                WasmWorkerJsonContext.Default.ImSendCommandData),
        };
        var offlineRespJson = await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(offlineCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));
        var offlineResp = JsonSerializer.Deserialize(offlineRespJson, WasmWorkerJsonContext.Default.WorkerCommandResponse);
        Assert.NotNull(offlineResp);
        Assert.True(offlineResp.Ok);
        var offlineEntry = offlineResp.Data!.Value.Deserialize(WasmWorkerJsonContext.Default.OutboxEntry);
        Assert.Equal(OutboxState.Uncertain, offlineEntry!.State);
        Assert.Contains(bridge.Events, e => e.Type == WasmWorkerEventTypes.OutboxQueued && e.ClientMsgId == "cmsg_offline_replay_1");

        // Reconnect channel -> ctrl.hello_ok triggers replay with identical ClientMsgId
        await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(connCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));
        await WaitUntilAsync(() => bridge.Events.Any(e => e.Type == WasmWorkerEventTypes.OutboxDrained && e.ClientMsgId == "cmsg_offline_replay_1"), timeoutMs: 15000);
        Assert.Contains(receivedImSends, m => m.ClientMsgId == "cmsg_offline_replay_1" && m.Body == "queued offline");

        // 5. Expired token -> ctrl.error -> ws.auth_error
        var expiredReg = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ChannelRegister,
            Data = JsonSerializer.SerializeToElement(
                new RegisterChannelCommandData
                {
                    ChannelId = "chn_k2",
                    EndpointUrl = addr,
                    ChannelTicketJwt = "expired_token",
                },
                WasmWorkerJsonContext.Default.RegisterChannelCommandData),
        };
        await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(expiredReg, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));
        var expiredConn = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ChannelConnect,
            Data = JsonSerializer.SerializeToElement(new ChannelConnectCommandData { ChannelId = "chn_k2" }, WasmWorkerJsonContext.Default.ChannelConnectCommandData),
        };
        await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(expiredConn, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));
        await WaitUntilAsync(() => bridge.Events.Any(e => e.Type == WasmWorkerEventTypes.WsAuthError && e.ChannelId == "chn_k2"));

        allowConnection = false;
        using var stopCts = new CancellationTokenSource(TimeSpan.FromMilliseconds(100));
        await app.StopAsync(stopCts.Token);
        await app.DisposeAsync();
    }

    [Fact]
    public async Task Permissions_P2pChunkVerificationAndFinalize_AndCoreSpawnGuard()
    {
        var bridge = new InMemoryWorkerHostBridge();
        await using var engine = new WasmWorkerEngine(bridge);
        await engine.InitAsync("{\"user_id\":\"usr_p1\",\"device_id\":\"dev_p1\"}");

        // 1. Core spawn guard (both core.spawn_requested and spawn_core)
        foreach (var op in new[] { WasmWorkerOps.CoreSpawnRequested, WasmWorkerOps.SpawnCoreAlias })
        {
            var spawnRespJson = await engine.DispatchCommandJsonAsync(
                JsonSerializer.Serialize(new WorkerCommandEnvelope { Op = op }, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));
            var spawnResp = JsonSerializer.Deserialize(spawnRespJson, WasmWorkerJsonContext.Default.WorkerCommandResponse);
            Assert.NotNull(spawnResp);
            Assert.True(spawnResp.Ok);
            var delegated = spawnResp.Data!.Value.Deserialize(WasmWorkerJsonContext.Default.CoreDelegatedPayload);
            Assert.NotNull(delegated);
            Assert.False(delegated.Ok);
            Assert.Equal(WasmWorkerErrorCodes.WasmWorkerCannotSpawnCore, delegated.ErrorCode);
            Assert.Equal("desktop_worker", delegated.DelegatedTo);
        }
        Assert.Contains(bridge.Events, e => e.Type == WasmWorkerEventTypes.CoreDelegated && e.ErrorCode == WasmWorkerErrorCodes.WasmWorkerCannotSpawnCore);

        // 2. PermissionEvaluator commands (resource + agent)
        var guestCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.PermEvaluateResource,
            Data = JsonSerializer.SerializeToElement(
                new PermEvaluateResourceData
                {
                    Context = new PermissionContext
                    {
                        UserId = "usr_guest",
                        BaseRole = BaseRoleValues.Guest,
                        GuestVisibility = new GuestVisibilityDto
                        {
                            ConversationIds = ["cnv_allowed"],
                            WorkItemIds = [],
                            MilestoneIds = [],
                        },
                    },
                    Branch = RolePermissionBranches.ChatAccess,
                    ResourceKind = PermissionResourceKindValues.Conversation,
                    ResourceId = "cnv_secret",
                    Action = PermissionActions.ViewConversation,
                },
                WasmWorkerJsonContext.Default.PermEvaluateResourceData),
        };
        var guestEval = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(guestCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!
            .Data!.Value.Deserialize(WasmWorkerJsonContext.Default.PermissionEvalResult)!;
        Assert.False(guestEval.Allowed);

        var agentCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.PermEvaluateAgent,
            Data = JsonSerializer.SerializeToElement(
                new PermEvaluateAgentData
                {
                    Context = new PermissionContext
                    {
                        UserId = "usr_member",
                        BaseRole = BaseRoleValues.Member,
                        AgentProfiles =
                        [
                            new AgentProfileDto
                            {
                                Id = "agt_1",
                                ChannelId = "chn_1",
                                OwnerUserId = "usr_owner",
                                WorkerDeviceId = "dev_1",
                                CoreAgentSlug = "coder",
                                Handle = "coder",
                                DisplayName = "Coder",
                                AvatarPetKey = "fox",
                                BioCard = new Dictionary<string, JsonElement>(),
                                DefaultReplyMode = AgentReplyModeValues.MentionOnly,
                                ApprovalTarget = ApprovalTargetValues.Requester,
                                State = AgentStateValues.Active,
                                CreatedAt = 1000,
                                UpdatedAt = 1000,
                            },
                        ],
                        PermissionGrants =
                        [
                            new PermissionGrantDto
                            {
                                SubjectKind = PermissionSubjectKindValues.User,
                                SubjectId = "usr_member",
                                ResourceKind = PermissionResourceKindValues.Agent,
                                ResourceId = "agt_1",
                                Actions = [PermissionActions.EditCode],
                                Constraints = new Dictionary<string, JsonElement>
                                {
                                    ["require_owner_approval_on"] = JsonDocument.Parse("[\"edit_code\"]").RootElement.Clone(),
                                },
                            },
                        ],
                    },
                    AgentId = "agt_1",
                    Action = PermissionActions.EditCode,
                },
                WasmWorkerJsonContext.Default.PermEvaluateAgentData),
        };
        var agentEval = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(agentCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!
            .Data!.Value.Deserialize(WasmWorkerJsonContext.Default.PermissionEvalResult)!;
        Assert.True(agentEval.Allowed);
        Assert.True(agentEval.RequiresApproval);
        Assert.Equal(ApprovalTargetValues.Owner, agentEval.ApprovalTarget);

        // 3. P2P 256 KiB multi-chunk verification + path traversal guard + finalize
        var totalBytes = P2pChunker.ChunkSizeBytes + 1024;
        var fileBytes = new byte[totalBytes];
        Random.Shared.NextBytes(fileBytes);
        await using var ms = new MemoryStream(fileBytes);
        var manifest = await P2pChunker.BuildManifestAsync(ms, "xfr_p2p_1", "archive.tar.gz", "application/gzip");
        Assert.Equal(2, manifest.Offer.ChunkCount);

        // Traversal filename rejected
        var evilInit = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.P2pInitReceive,
            Data = JsonSerializer.SerializeToElement(
                new P2pInitReceiveData
                {
                    Offer = manifest.Offer with { FileName = "..\\..\\evil.cmd" },
                    ChunkSha256Hexes = manifest.ChunkSha256Hexes,
                },
                WasmWorkerJsonContext.Default.P2pInitReceiveData),
        };
        var evilResp = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(evilInit, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!;
        Assert.False(evilResp.Ok);
        Assert.Equal(WasmWorkerErrorCodes.InvalidFileName, evilResp.Error?.Code);

        // Valid init
        var goodInit = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.P2pInitReceive,
            Data = JsonSerializer.SerializeToElement(
                new P2pInitReceiveData
                {
                    Offer = manifest.Offer,
                    ChunkSha256Hexes = manifest.ChunkSha256Hexes,
                },
                WasmWorkerJsonContext.Default.P2pInitReceiveData),
        };
        var goodInitResp = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(goodInit, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!;
        Assert.True(goodInitResp.Ok);

        // Tampered chunk 0 rejected
        var chunk0 = fileBytes.AsSpan(0, P2pChunker.ChunkSizeBytes).ToArray();
        var tamperedChunk0 = (byte[])chunk0.Clone();
        tamperedChunk0[10] ^= 0xFF;
        var badChunkRes = JsonSerializer.Deserialize(
            await engine.VerifyAndWriteP2pChunkAsync("xfr_p2p_1", 0, tamperedChunk0, manifest.ChunkSha256Hexes[0]),
            WasmWorkerJsonContext.Default.P2pVerifyChunkResult)!;
        Assert.False(badChunkRes.Ok);
        Assert.Equal(WasmWorkerErrorCodes.P2pChunkInvalid, badChunkRes.ErrorCode);

        // Valid chunk 0 written
        var goodChunk0Res = JsonSerializer.Deserialize(
            await engine.VerifyAndWriteP2pChunkAsync("xfr_p2p_1", 0, chunk0, manifest.ChunkSha256Hexes[0]),
            WasmWorkerJsonContext.Default.P2pVerifyChunkResult)!;
        Assert.True(goodChunk0Res.Ok);
        Assert.Equal(1, goodChunk0Res.CompletedChunks);
        Assert.False(goodChunk0Res.IsComplete);

        // Missing chunks reports [1]
        var missingCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.P2pGetMissingChunks,
            Data = JsonSerializer.SerializeToElement(new P2pTransferIdData { TransferId = "xfr_p2p_1" }, WasmWorkerJsonContext.Default.P2pTransferIdData),
        };
        var missingResp = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(missingCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!
            .Data!.Value.Deserialize(WasmWorkerJsonContext.Default.P2pMissingChunksResponse)!;
        Assert.Equal([1], missingResp.MissingChunks);

        // Finalize before chunk 1 fails cleanly
        var finCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.P2pFinalize,
            Data = JsonSerializer.SerializeToElement(new P2pTransferIdData { TransferId = "xfr_p2p_1" }, WasmWorkerJsonContext.Default.P2pTransferIdData),
        };
        var incompleteFin = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(finCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!
            .Data!.Value.Deserialize(WasmWorkerJsonContext.Default.P2pFinalizeResponse)!;
        Assert.False(incompleteFin.Ok);
        Assert.Equal(WasmWorkerErrorCodes.P2pIncompleteTransfer, incompleteFin.ErrorCode);

        // Write chunk 1 & finalize
        var chunk1 = fileBytes.AsSpan(P2pChunker.ChunkSizeBytes).ToArray();
        var goodChunk1Res = JsonSerializer.Deserialize(
            await engine.VerifyAndWriteP2pChunkAsync("xfr_p2p_1", 1, chunk1, manifest.ChunkSha256Hexes[1]),
            WasmWorkerJsonContext.Default.P2pVerifyChunkResult)!;
        Assert.True(goodChunk1Res.Ok);
        Assert.True(goodChunk1Res.IsComplete);

        var completeFin = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(finCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!
            .Data!.Value.Deserialize(WasmWorkerJsonContext.Default.P2pFinalizeResponse)!;
        Assert.True(completeFin.Ok);
        Assert.Equal("opfs://denv_p2p_inbox/xfr_p2p_1_archive.tar.gz", completeFin.SavedPath);
    }

    [Fact]
    public async Task InitAsync_WithEmptyEndpointUrl_DoesNotPersistBlankEndpoint_AndPreservesExisting()
    {
        // 1. Fresh engine: empty endpoint_url / ws_url must not persist a blank endpoint.
        var bridge1 = new InMemoryWorkerHostBridge();
        await using var engine1 = new WasmWorkerEngine(bridge1);
        var init1Json = await engine1.InitAsync("{\"user_id\":\"usr_1\",\"device_id\":\"dev_1\",\"channel_id\":\"chn_default\",\"endpoint_url\":\"\",\"ws_url\":\"\",\"token\":\"tok_1\"}");
        var init1 = JsonSerializer.Deserialize(init1Json, WasmWorkerJsonContext.Default.WorkerInitResult);
        Assert.NotNull(init1);
        Assert.True(init1.Ok);
        Assert.Equal(0, init1.RestoredEndpointsCount);
        Assert.Empty(await engine1.CacheStore.ListEndpointsAsync());

        // 2. Existing valid endpoint in store: InitAsync with empty ws_url preserves existing valid endpoint.
        var bridge2 = new InMemoryWorkerHostBridge();
        await using var engine2 = new WasmWorkerEngine(bridge2);
        var validEndpoint = new CachedEndpointRecord
        {
            ChannelId = "chn_default",
            Kind = HostModeValues.Selfhost,
            EndpointUrl = "https://valid.denv.example",
            ChannelTicketJwt = "jwt_valid",
        };
        await engine2.CacheStore.UpsertEndpointAsync(validEndpoint);

        var init2Json = await engine2.InitAsync("{\"user_id\":\"usr_1\",\"device_id\":\"dev_1\",\"channel_id\":\"chn_default\",\"endpoint_url\":\"\",\"ws_url\":\"   \",\"token\":\"tok_ignored\"}");
        var init2 = JsonSerializer.Deserialize(init2Json, WasmWorkerJsonContext.Default.WorkerInitResult);
        Assert.NotNull(init2);
        Assert.True(init2.Ok);
        Assert.Equal(1, init2.RestoredEndpointsCount);
        var preserved = await engine2.CacheStore.GetEndpointAsync("chn_default");
        Assert.NotNull(preserved);
        Assert.Equal("https://valid.denv.example", preserved.EndpointUrl);
        Assert.Equal("jwt_valid", preserved.ChannelTicketJwt);
    }

    [Fact]
    public async Task TickAsync_DrivesHeartbeatPing_PongTimeout_AuthTimeout_AndOutboxAckTimeout()
    {
        var bridge = new InMemoryWorkerHostBridge { FakeSocketMode = true };
        await using var engine = new WasmWorkerEngine(bridge);
        await engine.InitAsync("{\"user_id\":\"usr_tick\",\"device_id\":\"dev_tick\"}");

        await RegisterChannelAsync(engine, "chn_t", "https://tick.local", "jwt_t");

        // 1. 5s ctrl.hello auth timeout
        await ConnectFakeChannelAsync(engine, bridge, "chn_t", openedAtMs: 1_000);
        Assert.Contains(bridge.SentFrames, f =>
        {
            var decoded = WireFrameCodec.Default.DecodeSingleFrame(f.FrameBytes);
            return decoded.ChannelId == WireChannel.Ctrl &&
                   decoded.FrameType == WireFrameKind.JsonEvent &&
                   WireJsonCodec.DecodeEnvelope(decoded).Op == WireOp.CtrlHello;
        });

        var preAuthTimeout = JsonSerializer.Deserialize(await engine.TickAsync(5_999), WasmWorkerJsonContext.Default.TickSummaryResult)!;
        Assert.Empty(preAuthTimeout.ReconnectTriggers);

        var onAuthTimeout = JsonSerializer.Deserialize(await engine.TickAsync(6_000), WasmWorkerJsonContext.Default.TickSummaryResult)!;
        Assert.Single(onAuthTimeout.ReconnectTriggers);
        Assert.Equal("chn_t", onAuthTimeout.ReconnectTriggers[0].ChannelId);
        Assert.Contains("authentication timeout", onAuthTimeout.ReconnectTriggers[0].Reason, StringComparison.OrdinalIgnoreCase);

        // 2. Re-open & complete ctrl.hello_ok -> 25s PING -> 10s PONG timeout
        while (bridge.SentFrames.TryDequeue(out _)) { }
        await ConnectFakeChannelAsync(engine, bridge, "chn_t", openedAtMs: 10_000);
        await engine.OnWebSocketBinaryMessageAsync("chn_t", BuildHelloOkFrame("chn_t"), 10_100);

        while (bridge.SentFrames.TryDequeue(out _)) { }
        var prePing = JsonSerializer.Deserialize(await engine.TickAsync(35_099), WasmWorkerJsonContext.Default.TickSummaryResult)!;
        Assert.Empty(prePing.ReconnectTriggers);
        Assert.Empty(bridge.SentFrames);

        var onPing = JsonSerializer.Deserialize(await engine.TickAsync(35_100), WasmWorkerJsonContext.Default.TickSummaryResult)!;
        Assert.Empty(onPing.ReconnectTriggers);
        Assert.True(bridge.SentFrames.TryDequeue(out var pingSent));
        var pingFrame = WireFrameCodec.Default.DecodeSingleFrame(pingSent.FrameBytes);
        Assert.Equal(WireChannel.Ctrl, pingFrame.ChannelId);
        Assert.Equal(WireFrameKind.Ping, pingFrame.FrameType);

        var prePongTimeout = JsonSerializer.Deserialize(await engine.TickAsync(45_099), WasmWorkerJsonContext.Default.TickSummaryResult)!;
        Assert.Empty(prePongTimeout.ReconnectTriggers);

        var onPongTimeout = JsonSerializer.Deserialize(await engine.TickAsync(45_100), WasmWorkerJsonContext.Default.TickSummaryResult)!;
        Assert.Single(onPongTimeout.ReconnectTriggers);
        Assert.Contains("PONG timeout", onPongTimeout.ReconnectTriggers[0].Reason, StringComparison.OrdinalIgnoreCase);

        // 3. 10s outbox ACK timeout (Sending -> Uncertain)
        await ConnectFakeChannelAsync(engine, bridge, "chn_t", openedAtMs: 49_000);
        await engine.OnWebSocketBinaryMessageAsync("chn_t", BuildHelloOkFrame("chn_t"), 49_000);

        var sendCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ImSend,
            RequestId = "req_ack_timeout",
            Data = JsonSerializer.SerializeToElement(
                new ImSendCommandData
                {
                    ChannelId = "chn_t",
                    NowMs = 50_000,
                    Payload = new ImSendPayload
                    {
                        ClientMsgId = "cmsg_ack_timeout",
                        ConversationId = "cnv_1",
                        Kind = MessageKindValues.Text,
                        Body = "pending ack",
                    },
                },
                WasmWorkerJsonContext.Default.ImSendCommandData),
        };
        var sendResp = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(sendCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!;
        Assert.True(sendResp.Ok);
        var sentEntry = sendResp.Data!.Value.Deserialize(WasmWorkerJsonContext.Default.OutboxEntry)!;
        Assert.Equal(OutboxState.Sending, sentEntry.State);

        var beforeIdleWrites = bridge.OutboxWriteCount;
        await engine.TickAsync(59_500);
        Assert.Equal(beforeIdleWrites, bridge.OutboxWriteCount);

        await engine.TickAsync(59_999);
        var beforeTimeout = await engine.OutboxStore.GetByLocalIdAsync(sentEntry.LocalId);
        Assert.NotNull(beforeTimeout);
        Assert.Equal(OutboxState.Sending, beforeTimeout.State);

        await engine.TickAsync(60_000);
        var afterTimeout = await engine.OutboxStore.GetByLocalIdAsync(sentEntry.LocalId);
        Assert.NotNull(afterTimeout);
        Assert.Equal(OutboxState.Uncertain, afterTimeout.State);

        // A late ACK still reconciles the timed-out entry, and never replays it.
        var writesAfterTimeout = bridge.OutboxWriteCount;
        var ack = WireJsonCodec.EncodeAckFrame(WireFrameCodec.Default, WireChannel.Im, sentEntry.LastRequestId,
            new ImSendAckPayload { MessageId = "msg_tick", ConversationId = "cnv_1", Seq = 1, CreatedAt = 60_100 },
            DenvJsonContext.Default.ImSendAckPayload);
        await engine.OnWebSocketBinaryMessageAsync("chn_t", ack, 60_100);
        Assert.Equal(writesAfterTimeout + 1, bridge.OutboxWriteCount);
        await engine.OnWebSocketBinaryMessageAsync("chn_t", ack, 60_101);
        await engine.TickAsync(60_200);
        Assert.Equal(writesAfterTimeout + 1, bridge.OutboxWriteCount);
        var terminal = await engine.OutboxStore.GetByLocalIdAsync(sentEntry.LocalId);
        Assert.Equal(OutboxState.Sent, terminal!.State);

        await engine.OnWebSocketClosedAsync("chn_t", 1006, "dropped", 60_300);
        await ConnectFakeChannelAsync(engine, bridge, "chn_t", openedAtMs: 61_000);
        while (bridge.SentFrames.TryDequeue(out _)) { }
        await engine.OnWebSocketBinaryMessageAsync("chn_t", BuildHelloOkFrame("chn_t"), 61_100);
        Assert.Empty(bridge.SentFrames);
        Assert.Equal(writesAfterTimeout + 1, bridge.OutboxWriteCount);
        var duplicate = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(sendCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!;
        Assert.True(duplicate.Ok);
        Assert.Equal(terminal, duplicate.Data!.Value.Deserialize(WasmWorkerJsonContext.Default.OutboxEntry));
        Assert.Empty(bridge.SentFrames);
        Assert.Equal(writesAfterTimeout + 1, bridge.OutboxWriteCount);
    }

    [Fact]
    public async Task Outbox_ForceOfflineDoesNotTimeoutOtherMessages_ReplayPersistsBeforeSend_AndRejectedIsNotRewritten()
    {
        var bridge = new InMemoryWorkerHostBridge { FakeSocketMode = true };
        await using var engine = new WasmWorkerEngine(bridge);
        await engine.InitAsync("{\"user_id\":\"usr_replay\",\"device_id\":\"dev_replay\"}");
        await RegisterChannelAsync(engine, "chn_replay", "https://replay.local", "ticket");
        await ConnectFakeChannelAsync(engine, bridge, "chn_replay", 1_000);
        await engine.OnWebSocketBinaryMessageAsync("chn_replay", BuildHelloOkFrame("chn_replay"), 1_100);

        async Task<OutboxEntry> SendAsync(string clientMsgId, bool offline, long nowMs)
        {
            var command = new WorkerCommandEnvelope
            {
                Op = WasmWorkerOps.ImSend,
                Data = JsonSerializer.SerializeToElement(new ImSendCommandData
                {
                    ChannelId = "chn_replay", ForceOffline = offline, NowMs = nowMs,
                    Payload = new ImSendPayload
                    {
                        ClientMsgId = clientMsgId, ConversationId = "cnv_replay", Kind = MessageKindValues.Text, Body = clientMsgId,
                    },
                }, WasmWorkerJsonContext.Default.ImSendCommandData),
            };
            var response = JsonSerializer.Deserialize(
                await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(command, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
                WasmWorkerJsonContext.Default.WorkerCommandResponse)!;
            Assert.True(response.Ok);
            return response.Data!.Value.Deserialize(WasmWorkerJsonContext.Default.OutboxEntry)!;
        }

        var first = await SendAsync("cmsg_first", false, 2_000);
        var second = await SendAsync("cmsg_second", true, 2_001);
        Assert.Equal(OutboxState.Uncertain, second.State);
        Assert.Equal(first, await engine.OutboxStore.GetByLocalIdAsync(first.LocalId));
        Assert.Equal(2, bridge.OutboxWriteCount);
        await engine.TickAsync(2_100);
        Assert.Equal(2, bridge.OutboxWriteCount);
        await engine.OnWebSocketClosedAsync("chn_replay", 1006, "dropped", 3_000);
        Assert.Equal(OutboxState.Uncertain, (await engine.OutboxStore.GetByLocalIdAsync(first.LocalId))!.State);
        Assert.Equal(3, bridge.OutboxWriteCount);

        await ConnectFakeChannelAsync(engine, bridge, "chn_replay", 4_000);
        var replays = new List<OutboxEntry>();
        bridge.BeforeSendAsync = async (_, bytes) =>
        {
            var frame = WireFrameCodec.Default.DecodeSingleFrame(bytes);
            if (frame.ChannelId != WireChannel.Im) return;
            var payload = WireJsonCodec.DecodeEnvelopeData(WireJsonCodec.DecodeEnvelope(frame), DenvJsonContext.Default.ImSendPayload);
            var durable = await engine.OutboxStore.GetByClientMsgIdAsync(payload.ConversationId, payload.ClientMsgId);
            Assert.Equal(frame.RequestOrStreamId, durable!.LastRequestId);
            Assert.Equal(OutboxState.Sending, durable.State);
            replays.Add(durable);
        };
        await engine.OnWebSocketBinaryMessageAsync("chn_replay", BuildHelloOkFrame("chn_replay"), 4_100);
        Assert.Equal(new[] { first.LocalId, second.LocalId }, replays.Select(entry => entry.LocalId));
        Assert.Equal(new[] { first.ClientMsgId, second.ClientMsgId }, replays.Select(entry => entry.ClientMsgId));
        Assert.NotEqual(first.LastRequestId, replays[0].LastRequestId);
        Assert.NotEqual(second.LastRequestId, replays[1].LastRequestId);
        Assert.Equal(5, bridge.OutboxWriteCount);
        var rejected = WireJsonCodec.EncodeErrorAckFrame(WireFrameCodec.Default, WireChannel.Im, replays[0].LastRequestId,
            new ProblemDetails { Code = "forbidden", Message = "readonly", RequestId = "req_rejected", Status = 403 });
        await engine.OnWebSocketBinaryMessageAsync("chn_replay", rejected, 4_200);
        Assert.Equal(OutboxState.Rejected, (await engine.OutboxStore.GetByLocalIdAsync(first.LocalId))!.State);
        Assert.Equal(6, bridge.OutboxWriteCount);
        await engine.OnWebSocketBinaryMessageAsync("chn_replay", rejected, 4_201);
        await engine.TickAsync(4_300);
        Assert.Equal(6, bridge.OutboxWriteCount);
        Assert.Equal(first.LocalId, (await SendAsync("cmsg_first", false, 4_400)).LocalId);
        Assert.Equal(6, bridge.OutboxWriteCount);
        Assert.Equal(2, replays.Count);
    }

    [Fact]
    public async Task ChannelSendWireFrame_ConnectedSucceeds_DisconnectedAndInvalidBase64ReturnStructuredError()
    {
        var bridge = new InMemoryWorkerHostBridge { FakeSocketMode = true };
        await using var engine = new WasmWorkerEngine(bridge);
        await engine.InitAsync("{\"user_id\":\"usr_wf\",\"device_id\":\"dev_wf\"}");

        await RegisterChannelAsync(engine, "chn_wf", "https://wf.local", "jwt_wf");
        await ConnectFakeChannelAsync(engine, bridge, "chn_wf", openedAtMs: 1_000);
        await engine.OnWebSocketBinaryMessageAsync("chn_wf", BuildHelloOkFrame("chn_wf"), 1_050);
        while (bridge.SentFrames.TryDequeue(out _)) { }

        // 1. Connected: exec.approval_decided succeeds and sends valid WireFrame
        var approvalCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ChannelSendWireFrame,
            RequestId = "req_wf_1",
            Data = JsonSerializer.SerializeToElement(
                new SendWireFrameCommandData
                {
                    ChannelId = "chn_wf",
                    WireChannel = WireChannel.Exec,
                    FrameType = WireFrameKind.JsonEvent,
                    Op = WireOp.ExecApprovalDecided,
                    Data = JsonDocument.Parse("{\"approval_id\":\"apr_1\",\"decision\":\"approved\"}").RootElement.Clone(),
                },
                WasmWorkerJsonContext.Default.SendWireFrameCommandData),
        };
        var approvalResp = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(approvalCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!;
        Assert.True(approvalResp.Ok);
        Assert.True(bridge.SentFrames.TryDequeue(out var sentExec));
        var decodedExec = WireFrameCodec.Default.DecodeSingleFrame(sentExec.FrameBytes);
        Assert.Equal(WireChannel.Exec, decodedExec.ChannelId);
        Assert.Equal(WireOp.ExecApprovalDecided, WireJsonCodec.DecodeEnvelope(decodedExec).Op);

        // 2. Invalid base64 -> structured { ok: false } JSON error (never throws)
        var badBase64Cmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ChannelSendWireFrame,
            RequestId = "req_wf_bad_b64",
            Data = JsonSerializer.SerializeToElement(
                new SendWireFrameCommandData
                {
                    ChannelId = "chn_wf",
                    WireChannel = WireChannel.Signal,
                    FrameType = WireFrameKind.BinaryChunk,
                    PayloadBase64 = "!!!not-valid-base64!!!",
                },
                WasmWorkerJsonContext.Default.SendWireFrameCommandData),
        };
        var badBase64Resp = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(badBase64Cmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!;
        Assert.False(badBase64Resp.Ok);
        Assert.Equal(WasmWorkerErrorCodes.InvalidJsonPayload, badBase64Resp.Error?.Code);

        // 3. Disconnected transport -> structured { ok: false, error.code: "transport_error" } (never throws)
        bridge.SetFakeSocketOpen("chn_wf", false);
        await engine.OnWebSocketClosedAsync("chn_wf", 1006, "dropped", 2_000);

        var disconnectedCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ChannelSendWireFrame,
            RequestId = "req_wf_disc",
            Data = JsonSerializer.SerializeToElement(
                new SendWireFrameCommandData
                {
                    ChannelId = "chn_wf",
                    WireChannel = WireChannel.Signal,
                    FrameType = WireFrameKind.JsonEvent,
                    Op = WireOp.RtcSignal,
                    Data = JsonDocument.Parse("{\"kind\":\"offer\"}").RootElement.Clone(),
                },
                WasmWorkerJsonContext.Default.SendWireFrameCommandData),
        };
        var discResp = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(disconnectedCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!;
        Assert.False(discResp.Ok);
        Assert.Equal("req_wf_disc", discResp.RequestId);
        Assert.Equal(WasmWorkerErrorCodes.TransportError, discResp.Error?.Code);
    }

    [Theory]
    [InlineData("complete")]
    [InlineData("empty")]
    [InlineData("stalled")]
    public async Task GapFill_PagesFromContinuousCursor_InterleavesRealtimeAndStopsBadPages(string mode)
    {
        var requested = new ConcurrentQueue<long>();
        var secondPageEntered = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        var releaseSecondPage = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        var bridge = new InMemoryWorkerHostBridge
        {
            FakeSocketMode = true,
            HttpFetchOverride = async (json, ct) =>
            {
                var request = JsonSerializer.Deserialize(json, WasmWorkerJsonContext.Default.HostHttpFetchRequest)!;
                var query = System.Web.HttpUtility.ParseQueryString(new Uri(request.Url).Query);
                Assert.Equal("200", query["limit"]);
                var after = long.Parse(query["after_seq"]!);
                requested.Enqueue(after);
                if (after == 200)
                {
                    secondPageEntered.TrySetResult();
                    await releaseSecondPage.Task.WaitAsync(ct);
                }
                var items = mode == "empty" && after == 200 ? Array.Empty<MessageDto>()
                    : mode == "stalled" && after == 200 ? new[] { GapMessage(1) }
                    : Enumerable.Range((int)after + 1, (int)Math.Min(200, 401 - after)).Select(seq => GapMessage(seq)).ToArray();
                return JsonSerializer.Serialize(new HostHttpFetchResponse
                {
                    Status = 200, Ok = true,
                    BodyText = JsonSerializer.Serialize(new MessagesPageResponse
                    {
                        Items = items, HasMore = after < 400, NextAfterSeq = 999_999,
                    }, WasmWorkerJsonContext.Default.MessagesPageResponse),
                }, WasmWorkerJsonContext.Default.HostHttpFetchResponse);
            },
        };
        await using var engine = new WasmWorkerEngine(bridge);
        await engine.InitAsync("{\"user_id\":\"usr_pages\",\"device_id\":\"dev_pages\"}");
        await RegisterChannelAsync(engine, "chn_pages", "https://pages.local", "ticket");
        await ConnectFakeChannelAsync(engine, bridge, "chn_pages", 1_000);
        await engine.OnWebSocketBinaryMessageAsync("chn_pages", BuildHelloOkFrame("chn_pages",
            [new ConversationGapDto { ConversationId = "cnv_pages", ServerLastSeq = 401, HasGap = true }]), 1_100);
        await secondPageEntered.Task.WaitAsync(TimeSpan.FromSeconds(3));
        Assert.Equal(200, await engine.CacheStore.GetConversationSeqAsync("chn_pages", "cnv_pages"));
        // A blocked HTTP page must not block heartbeat or live wire processing.
        await engine.TickAsync(1_200).WaitAsync(TimeSpan.FromSeconds(1));
        var live = new ImEventPayload
        {
            EventKind = ImEventKindValues.MessageCreated, ChannelId = "chn_pages", ConversationId = "cnv_pages", Seq = 402, Message = GapMessage(402),
        };
        await engine.OnWebSocketBinaryMessageAsync("chn_pages", WireJsonCodec.EncodeJsonEventFrame(WireFrameCodec.Default,
            WireChannel.Im, WireOp.ImEvent, live, DenvJsonContext.Default.ImEventPayload), 1_300).WaitAsync(TimeSpan.FromSeconds(1));
        releaseSecondPage.TrySetResult();
        if (mode == "complete")
            await WaitUntilAsync(async () => await engine.CacheStore.GetConversationSeqAsync("chn_pages", "cnv_pages") == 402, timeoutMs: 3_000);
        else
        {
            // Queue a barrier after the page application; the following status command observes it.
            await WaitUntilAsync(() => bridge.HttpFetchCompletedCount >= 2, timeoutMs: 3_000);
            await engine.TickAsync(1_400);
            Assert.Equal(200, await engine.CacheStore.GetConversationSeqAsync("chn_pages", "cnv_pages"));
        }
        Assert.Equal(mode == "complete" ? new long[] { 0, 200, 400 } : new long[] { 0, 200 }, requested.ToArray());
        var delivered = bridge.Events.Where(ev => ev.Type == WasmWorkerEventTypes.ChannelWireEvent && ev.Payload is not null)
            .Select(ev => ev.Payload!.Value).Where(payload => payload.GetProperty("op").GetString() == WireOp.ImEvent)
            .Select(payload => payload.GetProperty("data").GetProperty("seq").GetInt64()).ToArray();
        Assert.Equal(Enumerable.Range(1, mode == "complete" ? 402 : 200).Select(seq => (long)seq), delivered);
    }

    private static MessageDto GapMessage(long seq) => new()
    {
        Id = $"msg_pages_{seq}", ChannelId = "chn_pages", ConversationId = "cnv_pages", Seq = seq,
        SenderKind = MessageSenderKindValues.User, SenderId = "usr_pages", ClientMsgId = $"cmsg_pages_{seq}",
        Kind = MessageKindValues.Text, BodyText = $"message {seq}", PayloadJson = new Dictionary<string, JsonElement>(), CreatedAt = seq,
    };

    [Fact]
    public async Task GapFill_WhenHttpFetchThrows_ResolvesCleanly_ContinuesRemainingGapsAndReconcilesOutbox()
    {
        var bridge = new InMemoryWorkerHostBridge
        {
            FakeSocketMode = true,
            HttpFetchOverride = (reqJson, _) =>
            {
                var req = JsonSerializer.Deserialize(reqJson, WasmWorkerJsonContext.Default.HostHttpFetchRequest)!;
                if (req.Url.Contains("cnv_fail", StringComparison.Ordinal))
                {
                    throw new HttpRequestException("Simulated JSException: Failed to fetch");
                }

                var page = new MessagesPageResponse
                {
                    Items =
                    [
                        new MessageDto
                        {
                            Id = "msg_ok_1",
                            ChannelId = "chn_gap_err",
                            ConversationId = "cnv_ok",
                            Seq = 1,
                            SenderKind = MessageSenderKindValues.User,
                            SenderId = "usr_bob",
                            ClientMsgId = "cm_ok_1",
                            Kind = MessageKindValues.Text,
                            BodyText = "recovered gap",
                            PayloadJson = new Dictionary<string, JsonElement>(),
                            CreatedAt = 1001,
                        },
                    ],
                    HasMore = false,
                };
                return Task.FromResult(JsonSerializer.Serialize(
                    new HostHttpFetchResponse
                    {
                        Status = 200,
                        Ok = true,
                        BodyText = JsonSerializer.Serialize(page, WasmWorkerJsonContext.Default.MessagesPageResponse),
                    },
                    WasmWorkerJsonContext.Default.HostHttpFetchResponse));
            },
        };

        await using var engine = new WasmWorkerEngine(bridge);
        await engine.InitAsync("{\"user_id\":\"usr_gap\",\"device_id\":\"dev_gap\"}");
        await RegisterChannelAsync(engine, "chn_gap_err", "https://gap.local", "jwt_gap");
        await ConnectFakeChannelAsync(engine, bridge, "chn_gap_err", openedAtMs: 1_000);

        // 1. ctrl.hello_ok with cnv_fail (throws) followed by cnv_ok (succeeds) -> must NOT throw and must still sync cnv_ok
        var helloOkBytes = BuildHelloOkFrame(
            "chn_gap_err",
            [
                new ConversationGapDto { ConversationId = "cnv_fail", ServerLastSeq = 3, HasGap = true },
                new ConversationGapDto { ConversationId = "cnv_ok", ServerLastSeq = 1, HasGap = true },
            ]);
        var helloResJson = await engine.OnWebSocketBinaryMessageAsync("chn_gap_err", helloOkBytes, 1_050);
        var helloRes = JsonSerializer.Deserialize(helloResJson, WasmWorkerJsonContext.Default.WsBinaryResult);
        Assert.NotNull(helloRes);
        Assert.True(helloRes.Ok);
        Assert.Equal("connected", helloRes.State);
        await WaitUntilAsync(async () => await engine.CacheStore.GetConversationSeqAsync("chn_gap_err", "cnv_ok") == 1, timeoutMs: 3_000);
        Assert.Equal(0, await engine.CacheStore.GetConversationSeqAsync("chn_gap_err", "cnv_fail"));
        Assert.Contains(bridge.Events, e => e.Type == WasmWorkerEventTypes.WsHelloOk && e.ChannelId == "chn_gap_err");

        // 2. Send im.send in cnv_fail, then receive an out-of-order im.event (triggers gap fetch -> throws) with matching ClientMsgId
        //    -> outbox reconciliation must still finish cleanly and mark entry Sent!
        var sendCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ImSend,
            RequestId = "req_gap_outbox",
            Data = JsonSerializer.SerializeToElement(
                new ImSendCommandData
                {
                    ChannelId = "chn_gap_err",
                    NowMs = 2_000,
                    Payload = new ImSendPayload
                    {
                        ClientMsgId = "cmsg_reconcile_on_gap_err",
                        ConversationId = "cnv_fail",
                        Kind = MessageKindValues.Text,
                        Body = "hello despite gap err",
                    },
                },
                WasmWorkerJsonContext.Default.ImSendCommandData),
        };
        var sendResp = JsonSerializer.Deserialize(
            await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(sendCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope)),
            WasmWorkerJsonContext.Default.WorkerCommandResponse)!;
        var sentEntry = sendResp.Data!.Value.Deserialize(WasmWorkerJsonContext.Default.OutboxEntry)!;
        Assert.Equal(OutboxState.Sending, sentEntry.State);

        var gapEventFrame = WireJsonCodec.EncodeJsonEventFrame(
            WireFrameCodec.Default,
            WireChannel.Im,
            WireOp.ImEvent,
            new ImEventPayload
            {
                EventKind = ImEventKindValues.MessageCreated,
                ChannelId = "chn_gap_err",
                ConversationId = "cnv_fail",
                Seq = 5,
                Message = new MessageDto
                {
                    Id = "msg_reconciled_5",
                    ChannelId = "chn_gap_err",
                    ConversationId = "cnv_fail",
                    Seq = 5,
                    SenderKind = MessageSenderKindValues.User,
                    SenderId = "usr_gap",
                    ClientMsgId = "cmsg_reconcile_on_gap_err",
                    Kind = MessageKindValues.Text,
                    BodyText = "hello despite gap err",
                    PayloadJson = new Dictionary<string, JsonElement>(),
                    CreatedAt = 2_001,
                },
            },
            DenvJsonContext.Default.ImEventPayload);

        var evResJson = await engine.OnWebSocketBinaryMessageAsync("chn_gap_err", gapEventFrame, 2_050);
        var evRes = JsonSerializer.Deserialize(evResJson, WasmWorkerJsonContext.Default.WsBinaryResult);
        Assert.NotNull(evRes);
        Assert.True(evRes.Ok);
        Assert.Equal("connected", evRes.State);

        var reconciledEntry = await engine.OutboxStore.GetByLocalIdAsync(sentEntry.LocalId);
        Assert.NotNull(reconciledEntry);
        Assert.Equal(OutboxState.Sent, reconciledEntry.State);
        Assert.Contains(bridge.Events, e => e.Type == WasmWorkerEventTypes.OutboxDrained && e.ClientMsgId == "cmsg_reconcile_on_gap_err");
    }

    private static async Task RegisterChannelAsync(WasmWorkerEngine engine, string channelId, string endpointUrl, string ticketJwt)
    {
        var regCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ChannelRegister,
            Data = JsonSerializer.SerializeToElement(
                new RegisterChannelCommandData
                {
                    ChannelId = channelId,
                    EndpointUrl = endpointUrl,
                    ChannelTicketJwt = ticketJwt,
                },
                WasmWorkerJsonContext.Default.RegisterChannelCommandData),
        };
        await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(regCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));
    }

    private static async Task ConnectFakeChannelAsync(WasmWorkerEngine engine, InMemoryWorkerHostBridge bridge, string channelId, double openedAtMs)
    {
        var connCmd = new WorkerCommandEnvelope
        {
            Op = WasmWorkerOps.ChannelConnect,
            Data = JsonSerializer.SerializeToElement(
                new ChannelConnectCommandData { ChannelId = channelId },
                WasmWorkerJsonContext.Default.ChannelConnectCommandData),
        };
        await engine.DispatchCommandJsonAsync(JsonSerializer.Serialize(connCmd, WasmWorkerJsonContext.Default.WorkerCommandEnvelope));
        bridge.SetFakeSocketOpen(channelId, true);
        await engine.OnWebSocketOpenedAsync(channelId, openedAtMs);
    }

    private static byte[] BuildHelloOkFrame(string channelId, ConversationGapDto[]? gaps = null)
    {
        var helloOk = new CtrlHelloOkPayload
        {
            User = new UserSummaryDto
            {
                Id = "usr_test",
                Handle = "tester",
                DisplayName = "Tester",
                AvatarUrl = "https://example.test/t.png",
            },
            ChannelId = channelId,
            EffectiveRole = BaseRoleValues.Member,
            EffectiveDeviceRole = DeviceRoleValues.Viewer,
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
                CurrentWorkers = 0,
                RelayEnabled = false,
                AllowLocalAuth = true,
            },
            ServerTime = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
            Gaps = gaps ?? Array.Empty<ConversationGapDto>(),
            PendingExecEvents = 0,
        };
        return WireJsonCodec.EncodeAckEnvelopeFrame(
            WireFrameCodec.Default,
            WireChannel.Ctrl,
            WsReconnectStateMachine.HelloRequestId,
            WireOp.CtrlHelloOk,
            helloOk,
            DenvJsonContext.Default.CtrlHelloOkPayload);
    }

    private static async Task WaitUntilAsync(Func<bool> predicate, int timeoutMs = 15000)
    {
        var deadline = DateTime.UtcNow.AddMilliseconds(timeoutMs);
        while (DateTime.UtcNow < deadline)
        {
            if (predicate())
            {
                return;
            }
            await Task.Delay(20);
        }
        Assert.Fail($"Condition not met within {timeoutMs}ms.");
    }

    private static async Task WaitUntilAsync(Func<Task<bool>> predicate, int timeoutMs = 15000)
    {
        var deadline = DateTime.UtcNow.AddMilliseconds(timeoutMs);
        while (DateTime.UtcNow < deadline)
        {
            if (await predicate())
            {
                return;
            }
            await Task.Delay(20);
        }
        Assert.Fail($"Condition not met within {timeoutMs}ms.");
    }

    private sealed class InMemoryWorkerHostBridge : IWorkerHostBridge
    {
        private readonly ConcurrentQueue<WorkerEventMessage> _events = new();
        private readonly ConcurrentDictionary<string, CachedEndpointRecord> _endpoints = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, ConversationDto> _conversations = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, MessageDto> _messages = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, long> _syncCursors = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, long> _execCursors = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, OutboxEntry> _outbox = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, TodayInboxItemDto> _todayInbox = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, string> _p2pMeta = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, byte[]> _p2pChunks = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, string> _secrets = new(StringComparer.Ordinal);

        private readonly ConcurrentDictionary<string, ClientWebSocket> _sockets = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, CancellationTokenSource> _socketCts = new(StringComparer.Ordinal);
        private readonly ConcurrentDictionary<string, bool> _fakeSocketOpen = new(StringComparer.Ordinal);
        private readonly HttpClient _httpClient = new();
        private WasmWorkerEngine? _engine;
        public int OutboxWriteCount { get; private set; }
        public int HttpFetchCompletedCount;

        public bool FakeSocketMode { get; init; }
        public Func<string, byte[], Task>? BeforeSendAsync { get; set; }
        public Func<string, CancellationToken, Task<string>>? HttpFetchOverride { get; init; }
        public ConcurrentQueue<(string ChannelId, byte[] FrameBytes)> SentFrames { get; } = new();
        public IReadOnlyCollection<WorkerEventMessage> Events => _events;

        public void SetFakeSocketOpen(string channelId, bool isOpen) => _fakeSocketOpen[channelId] = isOpen;

        public void AttachEngine(WasmWorkerEngine engine) => _engine = engine;

        public void EmitWorkerEvent(string eventJson)
        {
            var ev = JsonSerializer.Deserialize(eventJson, WasmWorkerJsonContext.Default.WorkerEventMessage);
            if (ev is not null)
            {
                _events.Enqueue(ev);
            }
        }

        public async Task WsConnectAsync(string channelId, string wsUrl, CancellationToken cancellationToken = default)
        {
            if (FakeSocketMode)
            {
                return;
            }

            await DisconnectChannelAsync(channelId, 1000, "reconnect", notifySynchronously: false).ConfigureAwait(false);
            var ws = new ClientWebSocket();
            var cts = new CancellationTokenSource();
            _sockets[channelId] = ws;
            _socketCts[channelId] = cts;

            await ws.ConnectAsync(new Uri(wsUrl), cancellationToken).ConfigureAwait(false);

            _ = Task.Run(async () =>
            {
                if (_engine is not null)
                {
                    await _engine.OnWebSocketOpenedAsync(channelId, DateTimeOffset.UtcNow.ToUnixTimeMilliseconds()).ConfigureAwait(false);
                }

                var buf = new byte[65536];
                try
                {
                    while (!cts.IsCancellationRequested && ws.State == WebSocketState.Open)
                    {
                        var res = await ws.ReceiveAsync(buf, cts.Token).ConfigureAwait(false);
                        if (res.MessageType == WebSocketMessageType.Close)
                        {
                            break;
                        }

                        var payload = buf.AsSpan(0, res.Count).ToArray();
                        if (_engine is not null)
                        {
                            await _engine.OnWebSocketBinaryMessageAsync(channelId, payload, DateTimeOffset.UtcNow.ToUnixTimeMilliseconds()).ConfigureAwait(false);
                        }
                    }
                }
                catch
                {
                }
                finally
                {
                    if (_sockets.TryRemove(channelId, out _))
                    {
                        if (_engine is not null)
                        {
                            await _engine.OnWebSocketClosedAsync(channelId, 1000, "closed", DateTimeOffset.UtcNow.ToUnixTimeMilliseconds()).ConfigureAwait(false);
                        }
                    }
                }
            }, cts.Token);
        }

        public async Task DisconnectChannelAsync(string channelId, int closeCode, string reason, bool notifySynchronously = true)
        {
            if (_socketCts.TryRemove(channelId, out var cts))
            {
                await cts.CancelAsync().ConfigureAwait(false);
                cts.Dispose();
            }

            if (_sockets.TryRemove(channelId, out var ws))
            {
                try
                {
                    if (ws.State == WebSocketState.Open)
                    {
                        await ws.CloseAsync(WebSocketCloseStatus.NormalClosure, reason, CancellationToken.None).ConfigureAwait(false);
                    }
                }
                catch
                {
                }
                ws.Dispose();
                if (_engine is not null)
                {
                    if (notifySynchronously)
                    {
                        await _engine.OnWebSocketClosedAsync(channelId, closeCode, reason, DateTimeOffset.UtcNow.ToUnixTimeMilliseconds()).ConfigureAwait(false);
                    }
                    else
                    {
                        _ = Task.Run(() => _engine.OnWebSocketClosedAsync(channelId, closeCode, reason, DateTimeOffset.UtcNow.ToUnixTimeMilliseconds()));
                    }
                }
            }
        }

        public async Task WsSendBinaryAsync(string channelId, byte[] frameBytes, CancellationToken cancellationToken = default)
        {
            if (BeforeSendAsync is not null) await BeforeSendAsync(channelId, frameBytes);
            if (FakeSocketMode)
            {
                if (!_fakeSocketOpen.GetValueOrDefault(channelId))
                {
                    throw new WebSocketException("Not connected");
                }

                SentFrames.Enqueue((channelId, frameBytes.ToArray()));
                return;
            }

            if (!_sockets.TryGetValue(channelId, out var ws) || ws.State != WebSocketState.Open)
            {
                throw new WebSocketException("Not connected");
            }

            SentFrames.Enqueue((channelId, frameBytes.ToArray()));
            await ws.SendAsync(frameBytes, WebSocketMessageType.Binary, true, cancellationToken).ConfigureAwait(false);
        }

        public Task WsCloseAsync(string channelId, int closeCode, string reason, CancellationToken cancellationToken = default)
            => DisconnectChannelAsync(channelId, closeCode, reason, notifySynchronously: false);

        public Task<string> IdbCallAsync(string op, string argsJson, CancellationToken cancellationToken = default)
        {
            switch (op)
            {
                case "endpoints.upsert":
                {
                    var ep = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.CachedEndpointRecord)!;
                    _endpoints[ep.ChannelId] = ep;
                    return Task.FromResult("null");
                }
                case "endpoints.get":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.ChannelIdCommandData)!;
                    return Task.FromResult(_endpoints.TryGetValue(arg.ChannelId, out var ep)
                        ? JsonSerializer.Serialize(ep, WasmWorkerJsonContext.Default.CachedEndpointRecord)
                        : "null");
                }
                case "endpoints.list":
                    return Task.FromResult(JsonSerializer.Serialize<IReadOnlyList<CachedEndpointRecord>>(
                        _endpoints.Values.ToList(),
                        WasmWorkerJsonContext.Default.IReadOnlyListCachedEndpointRecord));

                case "conversations.upsert":
                {
                    var c = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.ConversationDto)!;
                    _conversations[c.Id] = c;
                    return Task.FromResult("null");
                }
                case "conversations.list":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.CacheListConversationsData)!;
                    var list = _conversations.Values.Where(c => c.ChannelId == arg.ChannelId).OrderByDescending(c => c.UpdatedAt).ToList();
                    return Task.FromResult(JsonSerializer.Serialize<IReadOnlyList<ConversationDto>>(list, WasmWorkerJsonContext.Default.IReadOnlyListConversationDto));
                }
                case "messages.upsert":
                {
                    var m = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.MessageDto)!;
                    _messages[m.Id] = m;
                    return Task.FromResult("null");
                }
                case "messages.list":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.CacheListMessagesData)!;
                    var list = _messages.Values
                        .Where(m => m.ChannelId == arg.ChannelId && m.ConversationId == arg.ConversationId && m.Seq > arg.AfterSeq)
                        .OrderBy(m => m.Seq)
                        .Take(arg.Limit > 0 ? arg.Limit : 100)
                        .ToList();
                    return Task.FromResult(JsonSerializer.Serialize<IReadOnlyList<MessageDto>>(list, WasmWorkerJsonContext.Default.IReadOnlyListMessageDto));
                }
                case "sync_cursors.get":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.IdbSeqKeyArgs)!;
                    var seq = _syncCursors.GetValueOrDefault($"{arg.ChannelId}::{arg.ConversationId}", 0);
                    return Task.FromResult(JsonSerializer.Serialize(new IdbSeqValueResponse { Seq = seq }, WasmWorkerJsonContext.Default.IdbSeqValueResponse));
                }
                case "sync_cursors.set":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.IdbSetSeqArgs)!;
                    _syncCursors[$"{arg.ChannelId}::{arg.ConversationId}"] = arg.Seq;
                    return Task.FromResult("null");
                }
                case "sync_cursors.list":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.ChannelIdCommandData)!;
                    var prefix = $"{arg.ChannelId}::";
                    var list = _syncCursors
                        .Where(kv => kv.Key.StartsWith(prefix, StringComparison.Ordinal))
                        .Select(kv => new ConversationSyncCursor
                        {
                            ConversationId = kv.Key[prefix.Length..],
                            AfterSeq = kv.Value,
                        })
                        .ToList();
                    return Task.FromResult(JsonSerializer.Serialize<IReadOnlyList<ConversationSyncCursor>>(list, WasmWorkerJsonContext.Default.IReadOnlyListConversationSyncCursor));
                }
                case "exec_cursors.get":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.ChannelIdCommandData)!;
                    var cur = _execCursors.GetValueOrDefault(arg.ChannelId, 0);
                    return Task.FromResult(JsonSerializer.Serialize(new IdbExecCursorResponse { ExecCursor = cur }, WasmWorkerJsonContext.Default.IdbExecCursorResponse));
                }
                case "exec_cursors.set":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.IdbSetExecCursorArgs)!;
                    _execCursors[arg.ChannelId] = arg.ExecCursor;
                    return Task.FromResult("null");
                }
                case "outbox.enqueue":
                case "outbox.update":
                {
                    OutboxWriteCount++;
                    var entry = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.OutboxEntry)!;
                    _outbox[entry.LocalId] = entry;
                    return Task.FromResult("null");
                }
                case "outbox.get_by_local_id":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.IdbLocalIdArgs)!;
                    return Task.FromResult(_outbox.TryGetValue(arg.LocalId, out var e)
                        ? JsonSerializer.Serialize(e, WasmWorkerJsonContext.Default.OutboxEntry)
                        : "null");
                }
                case "outbox.get_by_client_msg_id":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.IdbClientMsgIdArgs)!;
                    var found = _outbox.Values.FirstOrDefault(e => e.ConversationId == arg.ConversationId && e.ClientMsgId == arg.ClientMsgId);
                    return Task.FromResult(found is not null
                        ? JsonSerializer.Serialize(found, WasmWorkerJsonContext.Default.OutboxEntry)
                        : "null");
                }
                case "outbox.get_pending":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.IdbOptionalChannelArgs)!;
                    var list = _outbox.Values
                        .Where(e => (arg.ChannelId is null || e.ChannelId == arg.ChannelId) && e.State is OutboxState.Sending or OutboxState.Uncertain)
                        .OrderBy(e => e.CreatedAtMs)
                        .ToList();
                    return Task.FromResult(JsonSerializer.Serialize<IReadOnlyList<OutboxEntry>>(list, WasmWorkerJsonContext.Default.IReadOnlyListOutboxEntry));
                }
                case "outbox.delete":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.IdbLocalIdArgs)!;
                    _outbox.TryRemove(arg.LocalId, out _);
                    return Task.FromResult("null");
                }
                case "today_inbox.upsert":
                {
                    var item = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.TodayInboxItemDto)!;
                    _todayInbox[item.Id] = item;
                    return Task.FromResult("null");
                }
                case "today_inbox.remove":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.CacheRemoveTodayInboxData)!;
                    _todayInbox.TryRemove(arg.ItemId, out _);
                    return Task.FromResult("null");
                }
                case "today_inbox.get":
                {
                    var all = _todayInbox.Values.ToList();
                    var resp = new TodayInboxResponse
                    {
                        Mentions = all.Where(i => i.Kind == TodayInboxItemKindValues.Mention).ToList(),
                        PendingApprovals = all.Where(i => i.Kind == TodayInboxItemKindValues.Approval).ToList(),
                        DueTodayTasks = all.Where(i => i.Kind == TodayInboxItemKindValues.WorkItem).ToList(),
                        UpdatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
                    };
                    return Task.FromResult(JsonSerializer.Serialize(resp, WasmWorkerJsonContext.Default.TodayInboxResponse));
                }
                case "p2p_meta.save":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.IdbMetaJsonArgs)!;
                    _p2pMeta[arg.TransferId] = arg.MetaJson;
                    return Task.FromResult("null");
                }
                case "p2p_meta.get":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.P2pTransferIdData)!;
                    _p2pMeta.TryGetValue(arg.TransferId, out var meta);
                    return Task.FromResult(JsonSerializer.Serialize(new IdbMetaJsonResponse { MetaJson = meta }, WasmWorkerJsonContext.Default.IdbMetaJsonResponse));
                }
                case "p2p_meta.delete":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.P2pTransferIdData)!;
                    _p2pMeta.TryRemove(arg.TransferId, out _);
                    return Task.FromResult("null");
                }
                case "secrets.get":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.VaultKeyValueData)!;
                    var found = _secrets.TryGetValue(arg.Key, out var val);
                    return Task.FromResult(JsonSerializer.Serialize(new VaultGetResponse { Key = arg.Key, Value = val, Found = found }, WasmWorkerJsonContext.Default.VaultGetResponse));
                }
                case "secrets.set":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.VaultKeyValueData)!;
                    _secrets[arg.Key] = arg.Value ?? string.Empty;
                    return Task.FromResult("null");
                }
                case "secrets.delete":
                {
                    var arg = JsonSerializer.Deserialize(argsJson, WasmWorkerJsonContext.Default.VaultKeyValueData)!;
                    _secrets.TryRemove(arg.Key, out _);
                    return Task.FromResult("null");
                }
                default:
                    throw new InvalidOperationException($"Unsupported IDB op '{op}'.");
            }
        }

        public Task OpfsWriteChunkAsync(string transferId, int chunkIndex, int chunkSizeBytes, byte[] data, CancellationToken cancellationToken = default)
        {
            _p2pChunks[$"{transferId}::{chunkIndex}"] = data.ToArray();
            return Task.CompletedTask;
        }

        public Task<byte[]?> OpfsReadChunkAsync(string transferId, int chunkIndex, int chunkSizeBytes, int expectedLength, CancellationToken cancellationToken = default)
        {
            return Task.FromResult(_p2pChunks.TryGetValue($"{transferId}::{chunkIndex}", out var bytes) ? bytes : null);
        }

        public Task<string> OpfsFinalizeAsync(string transferId, string sanitizedFileName, CancellationToken cancellationToken = default)
        {
            return Task.FromResult($"opfs://denv_p2p_inbox/{transferId}_{sanitizedFileName}");
        }

        public Task OpfsDeletePartAsync(string transferId, CancellationToken cancellationToken = default)
        {
            var prefix = $"{transferId}::";
            foreach (var key in _p2pChunks.Keys.Where(k => k.StartsWith(prefix, StringComparison.Ordinal)).ToList())
            {
                _p2pChunks.TryRemove(key, out _);
            }
            return Task.CompletedTask;
        }

        public async Task<string> HttpFetchJsonAsync(string requestJson, CancellationToken cancellationToken = default)
        {
            if (HttpFetchOverride is not null)
            {
                var response = await HttpFetchOverride(requestJson, cancellationToken).ConfigureAwait(false);
                Interlocked.Increment(ref HttpFetchCompletedCount);
                return response;
            }

            var req = JsonSerializer.Deserialize(requestJson, WasmWorkerJsonContext.Default.HostHttpFetchRequest)!;
            using var msg = new HttpRequestMessage(new HttpMethod(req.Method), req.Url);
            if (req.Headers is not null)
            {
                foreach (var (k, v) in req.Headers)
                {
                    msg.Headers.TryAddWithoutValidation(k, v);
                }
            }

            if (req.Body is not null)
            {
                msg.Content = new StringContent(req.Body, Encoding.UTF8, "application/json");
            }

            using var resp = await _httpClient.SendAsync(msg, cancellationToken).ConfigureAwait(false);
            var body = await resp.Content.ReadAsStringAsync(cancellationToken).ConfigureAwait(false);
            return JsonSerializer.Serialize(
                new HostHttpFetchResponse
                {
                    Status = (int)resp.StatusCode,
                    Ok = resp.IsSuccessStatusCode,
                    BodyText = body,
                },
                WasmWorkerJsonContext.Default.HostHttpFetchResponse);
        }
    }
}
