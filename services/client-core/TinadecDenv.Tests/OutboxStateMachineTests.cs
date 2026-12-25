using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Tests;

public sealed class OutboxStateMachineTests
{
    [Fact]
    public void EnqueueDisconnectReplayAndDeduplicatedAck_PreservesImmutableClientMsgId()
    {
        var outbox = new OutboxStateMachine();

        var first = outbox.Enqueue("chn_1", new ImSendPayload
        {
            ClientMsgId = "",
            ConversationId = "cnv_1",
            Kind = MessageKindValues.Text,
            Body = "first",
        }, nowMs: 1000);

        var second = outbox.Enqueue("chn_1", new ImSendPayload
        {
            ClientMsgId = "",
            ConversationId = "cnv_1",
            Kind = MessageKindValues.Text,
            Body = "second",
        }, nowMs: 1005);

        Assert.Equal(2u, first.Entry.LastRequestId);
        Assert.Equal(3u, second.Entry.LastRequestId);
        Assert.Equal(OutboxState.Sending, first.Entry.State);

        var originalFirstClientMsgId = first.Entry.ClientMsgId;
        var originalSecondClientMsgId = second.Entry.ClientMsgId;

        // Disconnect marks Sending -> Uncertain (never Rejected!)
        var uncertain = outbox.OnTransportDisconnected(1500);
        Assert.Equal(2, uncertain.Count);
        Assert.All(uncertain, e => Assert.Equal(OutboxState.Uncertain, e.State));

        // Reconnect replays in CreatedAtMs order with the exact same ClientMsgId and new RequestIds
        var replays = outbox.PrepareReplayOnReconnect(2000);
        Assert.Equal(2, replays.Count);
        Assert.Equal(originalFirstClientMsgId, replays[0].Entry.ClientMsgId);
        Assert.Equal(originalFirstClientMsgId, replays[0].WirePayload.ClientMsgId);
        Assert.Equal(originalSecondClientMsgId, replays[1].Entry.ClientMsgId);
        Assert.Equal(1, replays[0].Entry.RetryCount);
        Assert.True(replays[0].Entry.LastRequestId >= 4u);
        Assert.Null(outbox.OnAckSuccess(first.Entry.LastRequestId, new ImSendAckPayload
        {
            MessageId = "msg_stale_request", ConversationId = "cnv_1", Seq = 1, CreatedAt = 2_001,
        }, 2_001));

        // A response for another conversation must not complete this outbox entry.
        Assert.Null(outbox.OnAckSuccess(replays[0].Entry.LastRequestId, new ImSendAckPayload
        {
            MessageId = "msg_wrong_conversation",
            ConversationId = "cnv_other",
            Seq = 10,
            CreatedAt = 2_050,
        }, nowMs: 2_050));
        Assert.Equal(OutboxState.Sending, outbox.GetByLocalId(replays[0].Entry.LocalId)!.State);

        // Server returns deduplicated ACK
        var sent = outbox.OnAckSuccess(replays[0].Entry.LastRequestId, new ImSendAckPayload
        {
            MessageId = "msg_100",
            ConversationId = "cnv_1",
            Seq = 10,
            CreatedAt = 1200,
            Deduplicated = true,
        }, nowMs: 2100);

        Assert.NotNull(sent);
        Assert.Equal(OutboxState.Sent, sent.State);
        Assert.Equal("msg_100", sent.ServerMessageId);
        Assert.Null(outbox.GetByLocalId(sent.LocalId));
        Assert.Null(outbox.OnAckSuccess(replays[0].Entry.LastRequestId, new ImSendAckPayload
        {
            MessageId = "late", ConversationId = "cnv_1", Seq = 99, CreatedAt = 2200,
        }, nowMs: 2200));
        Assert.Equal(10L, sent.ServerSeq);

        // Second message reconciled via im.event broadcast
        var reconciled = outbox.OnImEventReceived(new ImEventPayload
        {
            EventKind = ImEventKindValues.MessageCreated,
            ChannelId = "chn_1",
            ConversationId = "cnv_1",
            Seq = 11,
            Message = new MessageDto
            {
                Id = "msg_101",
                ChannelId = "chn_1",
                ConversationId = "cnv_1",
                Seq = 11,
                SenderKind = MessageSenderKindValues.User,
                SenderId = "usr_1",
                ClientMsgId = originalSecondClientMsgId,
                Kind = MessageKindValues.Text,
                BodyText = "second",
                PayloadJson = new Dictionary<string, System.Text.Json.JsonElement>(),
                CreatedAt = 1210,
            },
        }, nowMs: 2150);

        Assert.NotNull(reconciled);
        Assert.Equal(OutboxState.Sent, reconciled.State);
        Assert.Empty(outbox.PrepareReplayOnReconnect(2200));
    }

    [Fact]
    public async Task AckTimeoutTransitionsToUncertain_AndErrorAckTransitionsToTerminalRejected()
    {
        var outbox = new OutboxStateMachine();
        var item = outbox.Enqueue("chn_1", new ImSendPayload
        {
            ClientMsgId = "cmsg_fixed",
            ConversationId = "cnv_1",
            Kind = MessageKindValues.Text,
            Body = "hello",
        }, nowMs: 1000, ackTimeoutMs: 5000);

        Assert.Empty(outbox.OnAckTimeout(5999));
        var timedOut = outbox.OnAckTimeout(6000);
        Assert.Single(timedOut);
        Assert.Equal(OutboxState.Uncertain, timedOut[0].State);

        var replays = outbox.PrepareReplayOnReconnect(7000);
        Assert.Single(replays);
        Assert.Equal("cmsg_fixed", replays[0].WirePayload.ClientMsgId);

        var rejected = outbox.OnAckError(replays[0].Entry.LastRequestId, new ProblemDetails
        {
            Code = "forbidden",
            Message = "Channel is readonly_expired",
            RequestId = "req_9",
            Status = 403,
        }, nowMs: 7100);

        Assert.NotNull(rejected);
        Assert.Equal(OutboxState.Rejected, rejected.State);
        Assert.Equal("forbidden", rejected.ErrorCode);
        Assert.Empty(outbox.PrepareReplayOnReconnect(8000));
        Assert.Null(outbox.GetByLocalId(rejected.LocalId));
        Assert.Equal(rejected, Assert.Single(await PersistChangesAsync(outbox)));
        Assert.Null(outbox.GetByClientMsgId(rejected.ConversationId, rejected.ClientMsgId));
        Assert.Empty(outbox.OnAckTimeout(20_000));
        Assert.Empty(outbox.OnTransportDisconnected(20_000));
        Assert.Empty(await PersistChangesAsync(outbox));
    }

    [Fact]
    public async Task ImEventThenLateAck_CompletesOnceWithoutRetainingTerminalState()
    {
        var outbox = new OutboxStateMachine();
        var item = outbox.Enqueue("chn_1", new ImSendPayload
        {
            ClientMsgId = "cmsg_confirm_order",
            ConversationId = "cnv_1",
            Kind = MessageKindValues.Text,
            Body = "hello",
        }, 1_000);
        Assert.Single(await PersistChangesAsync(outbox));

        var reconciled = outbox.OnImEventReceived(new ImEventPayload
        {
            EventKind = ImEventKindValues.MessageCreated,
            ChannelId = "chn_1",
            ConversationId = "cnv_1",
            Seq = 7,
            Message = new MessageDto
            {
                Id = "msg_confirm_order", ChannelId = "chn_1", ConversationId = "cnv_1", Seq = 7,
                SenderKind = MessageSenderKindValues.User, SenderId = "usr_1", ClientMsgId = "cmsg_confirm_order",
                Kind = MessageKindValues.Text, BodyText = "hello", PayloadJson = new Dictionary<string, System.Text.Json.JsonElement>(), CreatedAt = 2_000,
            },
        }, 2_000);
        Assert.Equal(OutboxState.Sent, reconciled?.State);
        Assert.Equal(reconciled, Assert.Single(await PersistChangesAsync(outbox)));
        Assert.Null(outbox.OnAckSuccess(item.Entry.LastRequestId, new ImSendAckPayload
        {
            MessageId = "msg_confirm_order", ConversationId = "cnv_1", Seq = 7, CreatedAt = 2_000,
        }, 2_001));
        Assert.Empty(await PersistChangesAsync(outbox));
        Assert.Empty(outbox.PrepareReplayOnReconnect(3_000));
    }

    [Theory]
    [InlineData(false)]
    [InlineData(true)]
    public async Task TimeoutOrDisconnect_LateAck_CompletesWithoutReplayOrRepeatedWrites(bool disconnect)
    {
        var outbox = new OutboxStateMachine();
        var payload = new ImSendPayload
        {
            ClientMsgId = "cmsg_late", ConversationId = "cnv_1", Kind = MessageKindValues.Text, Body = "late ack",
        };
        var item = outbox.Enqueue("chn_1", payload, 1_000, ackTimeoutMs: 500);
        Assert.Equal(item.Entry, Assert.Single(await PersistChangesAsync(outbox)));
        Assert.Equal(item.Entry, outbox.Enqueue("chn_1", payload, 1_001).Entry);
        Assert.Empty(outbox.OnAckTimeout(1_499));
        Assert.Empty(await PersistChangesAsync(outbox));

        var uncertain = disconnect ? outbox.OnTransportDisconnected(1_500) : outbox.OnAckTimeout(1_500);
        Assert.Equal(OutboxState.Uncertain, Assert.Single(uncertain).State);
        Assert.Equal(OutboxState.Uncertain, Assert.Single(await PersistChangesAsync(outbox)).State);
        var sent = outbox.OnAckSuccess(item.Entry.LastRequestId, new ImSendAckPayload
        {
            MessageId = "msg_late", ConversationId = "cnv_1", Seq = 1, CreatedAt = 1_600,
        }, 1_600);
        Assert.Equal(OutboxState.Sent, Assert.Single(await PersistChangesAsync(outbox)).State);
        Assert.NotNull(sent);
        Assert.Empty(outbox.Entries);
        Assert.Empty(outbox.PrepareReplayOnReconnect(2_000));
        Assert.Empty(outbox.OnAckTimeout(long.MaxValue));
        Assert.Empty(await PersistChangesAsync(outbox));
    }

    [Fact]
    public async Task FailedPersistence_RetainsChangeForRetry()
    {
        var outbox = new OutboxStateMachine();
        var item = outbox.Enqueue("chn_1", new ImSendPayload
        {
            ClientMsgId = "cmsg_retry", ConversationId = "cnv_1", Kind = MessageKindValues.Text, Body = "durable",
        }, 1_000);
        await Assert.ThrowsAsync<IOException>(() => outbox.PersistChangesAsync(
            (_, _) => ValueTask.FromException(new IOException("disk full"))).AsTask());
        Assert.Equal(item.Entry, Assert.Single(await PersistChangesAsync(outbox)));
        Assert.Empty(await PersistChangesAsync(outbox));
    }

    private static async Task<IReadOnlyList<OutboxEntry>> PersistChangesAsync(OutboxStateMachine outbox)
    {
        var writes = new List<OutboxEntry>();
        await outbox.PersistChangesAsync((entry, _) =>
        {
            writes.Add(entry);
            return ValueTask.CompletedTask;
        });
        return writes;
    }

    [Fact]
    public void SeededSendingEntry_SupportsDirectPreReconnectAckLookupByLastRequestId()
    {
        var seededSending = new OutboxEntry
        {
            LocalId = "out_seeded_1",
            ChannelId = "chn_1",
            ConversationId = "cnv_1",
            Scope = WireMessageScopeValues.Channel,
            ClientMsgId = "cmsg_seeded_1",
            PayloadJson = """{"client_msg_id":"cmsg_seeded_1","conversation_id":"cnv_1","kind":"text","body":"hi"}""",
            State = OutboxState.Sending,
            RetryCount = 0,
            LastRequestId = 7,
            AckTimeoutAtMs = 20_000,
            CreatedAtMs = 1_000,
            UpdatedAtMs = 1_000,
        };

        var seededUncertain = seededSending with
        {
            LocalId = "out_seeded_2",
            ClientMsgId = "cmsg_seeded_2",
            State = OutboxState.Uncertain,
            LastRequestId = 8,
        };

        var outbox = new OutboxStateMachine([seededSending, seededUncertain]);

        var acked = outbox.OnAckSuccess(7, new ImSendAckPayload
        {
            MessageId = "msg_7",
            ConversationId = "cnv_1",
            Seq = 42,
            CreatedAt = 1_500,
        }, nowMs: 1_500);

        Assert.NotNull(acked);
        Assert.Equal(OutboxState.Sent, acked.State);
        Assert.Equal("msg_7", acked.ServerMessageId);
        Assert.Equal(42L, acked.ServerSeq);

        // Uncertain entry is not registered for pre-reconnect RequestId ACK lookup
        Assert.Null(outbox.OnAckSuccess(8, new ImSendAckPayload
        {
            MessageId = "msg_8",
            ConversationId = "cnv_1",
            Seq = 43,
            CreatedAt = 1_600,
        }, nowMs: 1_600));

        // Next enqueued entry advances past seeded LastRequestIds
        var next = outbox.Enqueue("chn_1", new ImSendPayload
        {
            ClientMsgId = "",
            ConversationId = "cnv_1",
            Kind = MessageKindValues.Text,
            Body = "next",
        }, nowMs: 2_000);
        Assert.Equal(9u, next.Entry.LastRequestId);
    }
}
