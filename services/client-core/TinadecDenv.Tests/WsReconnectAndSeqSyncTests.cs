using System.Threading.Channels;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Protocol.Abstractions;
using TinadecDenv.Protocol.Framing;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Tests;

public sealed class WsReconnectAndSeqSyncTests
{
    [Fact]
    public void CtrlHello_HandshakeAndDowngradeReasonAndGaps_TransitionToConnected()
    {
        var policy = new ReconnectPolicy(maxJitterRatio: 0);
        var sm = new WsReconnectStateMachine(policy: policy);
        sm.GapSync.SeedConversationCursor("cnv_01", 10);
        sm.GapSync.SetExecCursor(55);

        sm.BeginConnect();
        Assert.Equal(WsConnectionState.Connecting, sm.State);

        var helloFrameBytes = sm.OnTransportOpened(1000, new WsHelloOptions
        {
            Token = "jwt_ticket",
            ClientKind = ClientKindValues.DesktopAot,
            DeviceId = "dev_01",
            DeviceRole = DeviceRoleValues.Worker,
        });
        Assert.Equal(WsConnectionState.Authenticating, sm.State);

        var helloFrame = WireFrameCodec.Default.DecodeSingleFrame(helloFrameBytes);
        Assert.Equal(WireChannel.Ctrl, helloFrame.ChannelId);
        Assert.Equal(WireFrameKind.JsonEvent, helloFrame.FrameType);
        Assert.True(helloFrame.ExpectAck);
        Assert.Equal(1u, helloFrame.RequestOrStreamId);

        var helloEnv = WireJsonCodec.DecodeEnvelope(helloFrame);
        Assert.Equal(WireOp.CtrlHello, helloEnv.Op);
        var helloPayload = WireJsonCodec.DecodeEnvelopeData(helloEnv, DenvJsonContext.Default.CtrlHelloPayload);
        Assert.Equal(55L, helloPayload.ExecCursor);
        Assert.Single(helloPayload.Subscriptions);
        Assert.Equal(10L, helloPayload.Subscriptions[0].AfterSeq);

        var helloOk = CreateHelloOk(
            effectiveDeviceRole: DeviceRoleValues.Viewer,
            downgradeReason: "worker_quota_exceeded",
            gaps:
            [
                new ConversationGapDto { ConversationId = "cnv_01", ServerLastSeq = 15, HasGap = true },
                new ConversationGapDto { ConversationId = "cnv_02", ServerLastSeq = 3, HasGap = false },
            ],
            pendingExecEvents: 2);

        var ackBytes = WireJsonCodec.EncodeAckEnvelopeFrame(
            WireFrameCodec.Default,
            WireChannel.Ctrl,
            1,
            WireOp.CtrlHelloOk,
            helloOk,
            DenvJsonContext.Default.CtrlHelloOkPayload);
        var ackFrame = WireFrameCodec.Default.DecodeSingleFrame(ackBytes);
        var res = sm.OnFrameReceived(ackFrame, 1200);

        Assert.Equal(WsConnectionState.Connected, sm.State);
        Assert.True(sm.IsWorkerDowngraded);
        Assert.Equal("worker_quota_exceeded", sm.LastHelloOk?.DowngradeReason);
        Assert.Equal(0, sm.ReconnectAttempt);

        Assert.NotNull(res.HelloGapPlan);
        Assert.True(res.HelloGapPlan.NeedsExecCatchUp);
        Assert.Equal(2, res.HelloGapPlan.PendingExecEvents);
        Assert.Equal(2, res.HelloGapPlan.ConversationGaps.Count);
        Assert.Equal(10L, res.HelloGapPlan.ConversationGaps[0].AfterSeq);
        Assert.Equal(15L, res.HelloGapPlan.ConversationGaps[0].TargetSeq);
    }

    [Fact]
    public void AuthTimeoutAndHeartbeatPingPongAndBackoff_FollowSpecTimings()
    {
        // Deterministic jitter: 0.5 * 0.25 = +12.5%
        var policy = new ReconnectPolicy(maxJitterRatio: 0.25, random01: () => 0.5);
        var sm = new WsReconnectStateMachine(policy: policy);

        // 1. Auth timeout at 5000ms -> Reconnecting with attempt 0 delay = 500ms + 63ms = 563ms
        sm.BeginConnect();
        _ = sm.OnTransportOpened(10_000, new WsHelloOptions
        {
            Token = "tok",
            ClientKind = ClientKindValues.PwaWasm,
            DeviceId = "dev_1",
            DeviceRole = DeviceRoleValues.Viewer,
        });

        var beforeTimeout = sm.Tick(14_999);
        Assert.Null(beforeTimeout.ReconnectDelay);
        Assert.Equal(WsConnectionState.Authenticating, sm.State);

        var onTimeout = sm.Tick(15_000);
        Assert.Equal(WsConnectionState.Reconnecting, sm.State);
        Assert.Equal(563, (int)onTimeout.ReconnectDelay!.Value.TotalMilliseconds);
        Assert.Equal(1, sm.ReconnectAttempt);

        // 2. Verify exponential backoff progression: 500 -> 1000 -> 2000 -> 4000 -> 5000 -> 5000 (with +12.5% jitter)
        var noJitterPolicy = new ReconnectPolicy(maxJitterRatio: 0);
        Assert.Equal(500, noJitterPolicy.GetReconnectDelay(0).TotalMilliseconds);
        Assert.Equal(1000, noJitterPolicy.GetReconnectDelay(1).TotalMilliseconds);
        Assert.Equal(2000, noJitterPolicy.GetReconnectDelay(2).TotalMilliseconds);
        Assert.Equal(4000, noJitterPolicy.GetReconnectDelay(3).TotalMilliseconds);
        Assert.Equal(5000, noJitterPolicy.GetReconnectDelay(4).TotalMilliseconds);
        Assert.Equal(5000, noJitterPolicy.GetReconnectDelay(10).TotalMilliseconds);

        // 3. Reconnect succeeds -> ReconnectAttempt resets to 0; test 25s PING & 10s PONG timeout
        sm.BeginConnect();
        _ = sm.OnTransportOpened(20_000, new WsHelloOptions
        {
            Token = "tok",
            ClientKind = ClientKindValues.DesktopAot,
            DeviceId = "dev_1",
            DeviceRole = DeviceRoleValues.Viewer,
        });

        var helloOkAck = WireFrameCodec.Default.DecodeSingleFrame(
            WireJsonCodec.EncodeAckFrame(
                WireFrameCodec.Default,
                WireChannel.Ctrl,
                1,
                CreateHelloOk(DeviceRoleValues.Viewer, null, [], 0),
                DenvJsonContext.Default.CtrlHelloOkPayload));
        sm.OnFrameReceived(helloOkAck, 20_100);

        Assert.Equal(WsConnectionState.Connected, sm.State);
        Assert.Equal(0, sm.ReconnectAttempt);

        // At 20_100 + 25_000 = 45_100, PING must be emitted
        var noPingYet = sm.Tick(45_099);
        Assert.Empty(noPingYet.OutboundFrames);

        var pingTick = sm.Tick(45_100);
        Assert.Single(pingTick.OutboundFrames);
        var pingFrame = WireFrameCodec.Default.DecodeSingleFrame(pingTick.OutboundFrames[0]);
        Assert.Equal(WireFrameKind.Ping, pingFrame.FrameType);
        Assert.Equal(45_100L, WireJsonCodec.ReadPingPongTimestamp(pingFrame));

        // Receive PONG at 45_200 -> resets next PING to 70_200
        var pongFrame = WireFrameCodec.Default.DecodeSingleFrame(
            WireJsonCodec.EncodePongFrame(WireFrameCodec.Default, 45_100));
        sm.OnFrameReceived(pongFrame, 45_200);
        Assert.False(sm.AwaitingPong);

        // Next PING at 70_200, then miss PONG for 10_000ms -> timeout at 80_200
        var secondPing = sm.Tick(70_200);
        Assert.Single(secondPing.OutboundFrames);
        Assert.True(sm.AwaitingPong);

        var pongTimeout = sm.Tick(80_200);
        Assert.Equal(WsConnectionState.Reconnecting, sm.State);
        Assert.NotNull(pongTimeout.ReconnectDelay);
    }

    [Fact]
    public void CtrlHelloErrorAck_CapturesProblemDetailsAndTransitionsToReconnecting()
    {
        var sm = new WsReconnectStateMachine(policy: new ReconnectPolicy(maxJitterRatio: 0));
        sm.BeginConnect();
        _ = sm.OnTransportOpened(1000, new WsHelloOptions
        {
            Token = "bad",
            ClientKind = ClientKindValues.DesktopAot,
            DeviceId = "dev_1",
            DeviceRole = DeviceRoleValues.Worker,
        });

        var errBytes = WireJsonCodec.EncodeErrorAckFrame(
            WireFrameCodec.Default,
            WireChannel.Ctrl,
            1,
            new ProblemDetails
            {
                Code = "invalid_token",
                Message = "Expired channel ticket",
                RequestId = "req_hello",
                Status = 401,
            });
        var res = sm.OnFrameReceived(WireFrameCodec.Default.DecodeSingleFrame(errBytes), 1050);

        Assert.Equal(WsConnectionState.Reconnecting, sm.State);
        Assert.NotNull(res.AuthError);
        Assert.Equal("invalid_token", res.AuthError.Code);
        Assert.Equal(500, res.ReconnectDelay!.Value.TotalMilliseconds);
    }

    [Fact]
    public void SeqGapSyncEngine_BuffersOutOfOrder_SuppressesDuplicates_AndDrainsContiguous()
    {
        var engine = new SeqGapSyncEngine(maxBufferedPerConversation: 4);
        engine.SeedConversationCursor("cnv_1", 10);

        // Duplicate (seq <= 10)
        var dup = engine.ApplyImEvent(MakeImEvent("cnv_1", 10));
        Assert.Equal(ImEventApplyOutcome.Duplicate, dup.Outcome);
        Assert.Equal(10L, dup.CurrentLocalSeq);

        // Out-of-order seq=12 and seq=13 -> buffered with gap request (after_seq=10..11 / 10..12)
        var gap12 = engine.ApplyImEvent(MakeImEvent("cnv_1", 12));
        Assert.Equal(ImEventApplyOutcome.BufferedWithGap, gap12.Outcome);
        Assert.NotNull(gap12.GapRequest);
        Assert.Equal(10L, gap12.GapRequest.AfterSeq);
        Assert.Equal(11L, gap12.GapRequest.TargetSeq);

        var gap13 = engine.ApplyImEvent(MakeImEvent("cnv_1", 13));
        Assert.Equal(ImEventApplyOutcome.BufferedWithGap, gap13.Outcome);
        Assert.Equal(2, engine.GetBufferedCount("cnv_1"));

        // Contiguous seq=11 arrives -> applies 11, 12, 13 in order!
        var applied = engine.ApplyImEvent(MakeImEvent("cnv_1", 11));
        Assert.Equal(ImEventApplyOutcome.Applied, applied.Outcome);
        Assert.Equal([11L, 12L, 13L], applied.AppliedEvents.Select(e => e.Seq).ToArray());
        Assert.Equal(13L, engine.GetLocalSeq("cnv_1"));
        Assert.Equal(0, engine.GetBufferedCount("cnv_1"));
    }

    [Fact]
    public void SeqGapSyncEngine_BoundedBufferAndGapFillMessages()
    {
        var engine = new SeqGapSyncEngine(maxBufferedPerConversation: 2);
        engine.SeedConversationCursor("cnv_1", 1);

        Assert.Equal(ImEventApplyOutcome.BufferedWithGap, engine.ApplyImEvent(MakeImEvent("cnv_1", 3)).Outcome);
        Assert.Equal(ImEventApplyOutcome.BufferedWithGap, engine.ApplyImEvent(MakeImEvent("cnv_1", 4)).Outcome);
        Assert.Equal(ImEventApplyOutcome.BufferedOverflow, engine.ApplyImEvent(MakeImEvent("cnv_1", 5)).Outcome);

        var drained = engine.ApplyGapFillMessages("cnv_1",
        [
            MakeMessage("cnv_1", 2),
            MakeMessage("cnv_1", 1), // duplicate ignored
        ]);

        Assert.Equal([2L, 3L, 4L], drained.Select(e => e.Seq).ToArray());
        Assert.Equal(4L, engine.GetLocalSeq("cnv_1"));
    }

    [Fact]
    public async Task WsReconnectClient_ConnectAuthenticateAndSendReceiveOverMockTransport()
    {
        var transport = new InMemoryMockTransport();
        var helloOkBytes = WireJsonCodec.EncodeAckFrame(
            WireFrameCodec.Default,
            WireChannel.Ctrl,
            1,
            CreateHelloOk(DeviceRoleValues.Worker, null, [], 0),
            DenvJsonContext.Default.CtrlHelloOkPayload);
        transport.EnqueueInbound(helloOkBytes);

        var client = new WsReconnectClient(transport);
        var authRes = await client.ConnectAndAuthenticateAsync(
            new Uri("wss://example.invalid/ws/v1"),
            new WsHelloOptions
            {
                Token = "tok",
                ClientKind = ClientKindValues.DesktopAot,
                DeviceId = "dev_1",
                DeviceRole = DeviceRoleValues.Worker,
            });

        Assert.Equal(WsConnectionState.Connected, client.State);
        Assert.NotNull(authRes.HelloOk);
        Assert.Single(transport.SentFrames);

        var item = await client.SendImAsync("chn_1", new ImSendPayload
        {
            ClientMsgId = "",
            ConversationId = "cnv_1",
            Kind = MessageKindValues.Text,
            Body = "hello world",
        });

        Assert.Equal(OutboxState.Sending, item.Entry.State);
        Assert.False(string.IsNullOrEmpty(item.Entry.ClientMsgId));

        transport.EnqueueInbound(WireJsonCodec.EncodeAckFrame(
            WireFrameCodec.Default,
            WireChannel.Im,
            item.Entry.LastRequestId,
            new ImSendAckPayload
            {
                MessageId = "msg_1",
                ConversationId = "cnv_1",
                Seq = 1,
                CreatedAt = 1234,
            },
            DenvJsonContext.Default.ImSendAckPayload));

        var ackRes = await client.ReceiveNextAsync();
        Assert.NotNull(ackRes?.ReconciledOutboxEntry);
        Assert.Equal(OutboxState.Sent, ackRes.ReconciledOutboxEntry.State);
    }

    [Fact]
    public async Task WsReconnectClient_PersistsBeforeInitialAndReconnectSend_AndDoesNotReplayAckedEntry()
    {
        var dir = Path.Combine(Path.GetTempPath(), $"denv_replay_{Guid.NewGuid():N}");
        Directory.CreateDirectory(dir);
        var db = new SqliteDbInitializer(dir);
        try
        {
            await db.InitializeSchemaAsync();
            using var store = new SqliteOutboxStore(db);
            var transport = new InMemoryMockTransport();
            var stateMachine = new WsReconnectStateMachine();
            var hello = WireJsonCodec.EncodeAckFrame(WireFrameCodec.Default, WireChannel.Ctrl, 1,
                CreateHelloOk(DeviceRoleValues.Worker, null, [], 0), DenvJsonContext.Default.CtrlHelloOkPayload);
            var options = new WsHelloOptions
            {
                Token = "tok", ClientKind = ClientKindValues.DesktopAot, DeviceId = "dev_1", DeviceRole = DeviceRoleValues.Worker,
            };
            var sent = new List<OutboxEntry>();
            transport.BeforeSendAsync = async bytes =>
            {
                var frame = WireFrameCodec.Default.DecodeSingleFrame(bytes.Span);
                if (frame.ChannelId != WireChannel.Im) return;
                var payload = WireJsonCodec.DecodeEnvelopeData(WireJsonCodec.DecodeEnvelope(frame), DenvJsonContext.Default.ImSendPayload);
                var durable = await store.GetByClientMsgIdAsync(payload.ConversationId, payload.ClientMsgId);
                Assert.NotNull(durable);
                Assert.Equal(frame.RequestOrStreamId, durable.LastRequestId);
                Assert.Equal(OutboxState.Sending, durable.State);
                sent.Add(durable);
            };
            var client = new WsReconnectClient(transport, stateMachine: stateMachine, outboxStore: store);
            transport.EnqueueInbound(hello);
            await client.ConnectAndAuthenticateAsync(new Uri("wss://example.invalid/ws/v1"), options);
            var first = await client.SendImAsync("chn_1", new ImSendPayload
            {
                ClientMsgId = "cmsg_first", ConversationId = "cnv_1", Kind = MessageKindValues.Text, Body = "first",
            });
            var second = await client.SendImAsync("chn_1", new ImSendPayload
            {
                ClientMsgId = "cmsg_second", ConversationId = "cnv_1", Kind = MessageKindValues.Text, Body = "second",
            });
            stateMachine.OnTransportDisconnected(DateTimeOffset.UtcNow.ToUnixTimeMilliseconds());
            await stateMachine.Outbox.PersistChangesAsync(store.EnqueueAsync);
            var pending = await store.GetPendingAsync("chn_1");
            Assert.All(pending, entry => Assert.Equal(OutboxState.Uncertain, entry.State));

            // Reconstruct from durable state, as after a daemon restart.
            stateMachine = new WsReconnectStateMachine(outbox: new OutboxStateMachine(pending));
            client = new WsReconnectClient(transport, stateMachine: stateMachine, outboxStore: store);
            transport.EnqueueInbound(hello);
            await client.ConnectAndAuthenticateAsync(new Uri("wss://example.invalid/ws/v1"), options);
            Assert.Equal(4, sent.Count);
            Assert.Equal(pending.Select(entry => entry.LocalId), sent.Skip(2).Select(entry => entry.LocalId));
            Assert.Equal(pending.Select(entry => entry.ClientMsgId), sent.Skip(2).Select(entry => entry.ClientMsgId));
            Assert.NotEqual(pending[0].LastRequestId, sent[2].LastRequestId);
            Assert.NotEqual(pending[1].LastRequestId, sent[3].LastRequestId);
            foreach (var replay in sent.Skip(2).ToArray())
            {
                transport.EnqueueInbound(WireJsonCodec.EncodeAckFrame(WireFrameCodec.Default, WireChannel.Im, replay.LastRequestId,
                    new ImSendAckPayload { MessageId = $"msg_{replay.ClientMsgId}", ConversationId = "cnv_1", Seq = 1, CreatedAt = 2_000 },
                    DenvJsonContext.Default.ImSendAckPayload));
                Assert.Equal(OutboxState.Sent, (await client.ReceiveNextAsync())!.ReconciledOutboxEntry!.State);
            }
            Assert.Empty(await store.GetPendingAsync("chn_1"));
            var duplicate = await client.SendImAsync("chn_1", first.WirePayload);
            Assert.Equal(first.Entry.LocalId, duplicate.Entry.LocalId);
            Assert.Equal(OutboxState.Sent, duplicate.Entry.State);
            stateMachine.OnTransportDisconnected(DateTimeOffset.UtcNow.ToUnixTimeMilliseconds());
            transport.EnqueueInbound(hello);
            await client.ConnectAndAuthenticateAsync(new Uri("wss://example.invalid/ws/v1"), options);
            Assert.Equal(4, sent.Count);

            var inspectDurability = transport.BeforeSendAsync;
            transport.BeforeSendAsync = bytes =>
            {
                if (WireFrameCodec.Default.DecodeSingleFrame(bytes.Span).ChannelId == WireChannel.Im)
                    throw new IOException("transport write failed");
                return Task.CompletedTask;
            };
            await Assert.ThrowsAsync<IOException>(() => client.SendImAsync("chn_1", new ImSendPayload
            {
                ClientMsgId = string.Empty, ConversationId = "cnv_1", Kind = MessageKindValues.Text, Body = "recover write failure",
            }));
            Assert.Equal(WsConnectionState.Reconnecting, client.State);
            var failedSend = Assert.Single(await store.GetPendingAsync("chn_1"));
            Assert.Equal(OutboxState.Uncertain, failedSend.State);
            Assert.False(string.IsNullOrEmpty(failedSend.ClientMsgId));
            transport.BeforeSendAsync = inspectDurability;
            transport.EnqueueInbound(hello);
            await client.ConnectAndAuthenticateAsync(new Uri("wss://example.invalid/ws/v1"), options);
            Assert.Equal(5, sent.Count);
            Assert.Equal(failedSend.LocalId, sent[^1].LocalId);
            Assert.Equal(failedSend.ClientMsgId, sent[^1].ClientMsgId);
            Assert.NotEqual(failedSend.LastRequestId, sent[^1].LastRequestId);
        }
        finally
        {
            SqliteDbInitializer.ClearPoolForConnection(db.ConnectionString);
            Directory.Delete(dir, recursive: true);
        }
    }

    [Fact]
    public async Task WsReconnectClient_BuffersCoalescedFramesAcrossConnectAndReceive_AndRejectsTrailingPartialBytes()
    {
        var transport = new InMemoryMockTransport();

        var helloOkBytes = WireJsonCodec.EncodeAckFrame(
            WireFrameCodec.Default,
            WireChannel.Ctrl,
            1,
            CreateHelloOk(DeviceRoleValues.Worker, null, [], 0),
            DenvJsonContext.Default.CtrlHelloOkPayload);

        var ev1Bytes = WireJsonCodec.EncodeJsonEventFrame(
            WireFrameCodec.Default,
            WireChannel.Im,
            WireOp.ImEvent,
            MakeImEvent("cnv_1", 1),
            DenvJsonContext.Default.ImEventPayload);

        // Coalesce ctrl.hello_ok + im.event(seq=1) into a single transport read
        transport.EnqueueInbound([.. helloOkBytes, .. ev1Bytes]);

        var ev2Bytes = WireJsonCodec.EncodeJsonEventFrame(
            WireFrameCodec.Default,
            WireChannel.Im,
            WireOp.ImEvent,
            MakeImEvent("cnv_1", 2),
            DenvJsonContext.Default.ImEventPayload);

        var ev3Bytes = WireJsonCodec.EncodeJsonEventFrame(
            WireFrameCodec.Default,
            WireChannel.Im,
            WireOp.ImEvent,
            MakeImEvent("cnv_1", 3),
            DenvJsonContext.Default.ImEventPayload);

        // Coalesce im.event(seq=2) + im.event(seq=3) into a second transport read
        transport.EnqueueInbound([.. ev2Bytes, .. ev3Bytes]);

        var client = new WsReconnectClient(transport);
        var authRes = await client.ConnectAndAuthenticateAsync(
            new Uri("wss://example.invalid/ws/v1"),
            new WsHelloOptions
            {
                Token = "tok",
                ClientKind = ClientKindValues.DesktopAot,
                DeviceId = "dev_1",
                DeviceRole = DeviceRoleValues.Worker,
            });

        Assert.NotNull(authRes.HelloOk);

        // First ReceiveNextAsync returns buffered seq=1 from the auth transport read
        var r1 = await client.ReceiveNextAsync();
        Assert.NotNull(r1?.ImEventResult);
        Assert.Equal(ImEventApplyOutcome.Applied, r1.ImEventResult.Outcome);
        Assert.Equal(1L, r1.ImEventResult.CurrentLocalSeq);

        // Next two ReceiveNextAsync calls deliver coalesced seq=2 and seq=3 without dropping either
        var r2 = await client.ReceiveNextAsync();
        Assert.NotNull(r2?.ImEventResult);
        Assert.Equal(2L, r2.ImEventResult.CurrentLocalSeq);

        var r3 = await client.ReceiveNextAsync();
        Assert.NotNull(r3?.ImEventResult);
        Assert.Equal(3L, r3.ImEventResult.CurrentLocalSeq);

        // Trailing partial bytes are rejected cleanly
        transport.EnqueueInbound([.. ev3Bytes, 0x44, 0x01, 0x01]);
        var ex = await Assert.ThrowsAsync<WireProtocolException>(() => client.ReceiveNextAsync());
        Assert.Equal(WireProtocolErrorKind.TruncatedFrame, ex.Kind);
    }

    private static CtrlHelloOkPayload CreateHelloOk(
        string effectiveDeviceRole,
        string? downgradeReason,
        IReadOnlyList<ConversationGapDto> gaps,
        int pendingExecEvents)
    {
        return new CtrlHelloOkPayload
        {
            User = new UserSummaryDto
            {
                Id = "usr_01",
                Handle = "alice",
                DisplayName = "Alice",
                AvatarUrl = "",
            },
            ChannelId = "chn_01",
            EffectiveRole = BaseRoleValues.Member,
            EffectiveDeviceRole = effectiveDeviceRole,
            DowngradeReason = downgradeReason,
            QuotaState = new EffectivePolicy
            {
                ChannelId = "chn_01",
                State = LicenseStateValues.Active,
                Source = LicenseSourceValues.FreeDefault,
                PlanTier = PlanTierValues.Free,
                SingletonLock = true,
                MaxMembers = 10,
                MaxWorkerDevices = 3,
                CurrentMembers = 2,
                CurrentWorkers = 3,
                RelayEnabled = false,
                AllowLocalAuth = false,
            },
            ServerTime = 1_795_762_800_000L,
            Gaps = gaps,
            PendingExecEvents = pendingExecEvents,
        };
    }

    private static ImEventPayload MakeImEvent(string conversationId, long seq)
    {
        return new ImEventPayload
        {
            EventKind = ImEventKindValues.MessageCreated,
            ChannelId = "chn_1",
            ConversationId = conversationId,
            Seq = seq,
            Message = MakeMessage(conversationId, seq),
        };
    }

    private static MessageDto MakeMessage(string conversationId, long seq)
    {
        return new MessageDto
        {
            Id = $"msg_{seq}",
            ChannelId = "chn_1",
            ConversationId = conversationId,
            Seq = seq,
            SenderKind = MessageSenderKindValues.User,
            SenderId = "usr_1",
            ClientMsgId = $"cmsg_{seq}",
            Kind = MessageKindValues.Text,
            BodyText = $"body {seq}",
            PayloadJson = new Dictionary<string, System.Text.Json.JsonElement>(),
            CreatedAt = 1000 + seq,
        };
    }

    private sealed class InMemoryMockTransport : IWebSocketTransport
    {
        private readonly Channel<ReadOnlyMemory<byte>> _inbound = Channel.CreateUnbounded<ReadOnlyMemory<byte>>();
        public List<byte[]> SentFrames { get; } = [];
        public Func<ReadOnlyMemory<byte>, Task>? BeforeSendAsync { get; set; }
        public WebSocketTransportState State { get; private set; } = WebSocketTransportState.Closed;

        public void EnqueueInbound(byte[] frame) => _inbound.Writer.TryWrite(frame);

        public ValueTask ConnectAsync(Uri endpoint, CancellationToken cancellationToken = default)
        {
            State = WebSocketTransportState.Open;
            return ValueTask.CompletedTask;
        }

        public async ValueTask SendBinaryAsync(ReadOnlyMemory<byte> frameBytes, CancellationToken cancellationToken = default)
        {
            if (BeforeSendAsync is not null) await BeforeSendAsync(frameBytes);
            SentFrames.Add(frameBytes.ToArray());
        }

        public async ValueTask<ReadOnlyMemory<byte>?> ReceiveBinaryAsync(CancellationToken cancellationToken = default)
        {
            if (await _inbound.Reader.WaitToReadAsync(cancellationToken))
            {
                if (_inbound.Reader.TryRead(out var item))
                {
                    return item;
                }
            }

            return null;
        }

        public ValueTask CloseAsync(string? reason = null, CancellationToken cancellationToken = default)
        {
            State = WebSocketTransportState.Closed;
            _inbound.Writer.TryComplete();
            return ValueTask.CompletedTask;
        }

        public ValueTask DisposeAsync() => CloseAsync();
    }
}
