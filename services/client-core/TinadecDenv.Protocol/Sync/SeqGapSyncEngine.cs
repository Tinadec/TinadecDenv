using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.Sync;

public sealed record GapSyncRequest(string ConversationId, long AfterSeq, long TargetSeq);

public sealed record CtrlHelloGapPlan(
    IReadOnlyList<GapSyncRequest> ConversationGaps,
    bool NeedsExecCatchUp,
    long ExecCursor,
    int PendingExecEvents);

public enum ImEventApplyOutcome
{
    Applied = 0,
    Duplicate = 1,
    BufferedWithGap = 2,
    BufferedOverflow = 3,
}

public sealed record ImEventApplyResult(
    ImEventApplyOutcome Outcome,
    IReadOnlyList<ImEventPayload> AppliedEvents,
    GapSyncRequest? GapRequest,
    long CurrentLocalSeq);

/// <summary>
/// Tracks per-conversation monotonic seq cursors and global exec_cursor,
/// suppresses duplicates (seq <= localSeq), buffers out-of-order im.event
/// frames in bounded memory, and emits gap catch-up requests.
/// </summary>
public sealed class SeqGapSyncEngine
{
    public const int DefaultMaxBufferedPerConversation = 1024;

    private readonly Dictionary<string, long> _conversationSeqs = new(StringComparer.Ordinal);
    private readonly Dictionary<string, SortedDictionary<long, ImEventPayload>> _bufferedEvents = new(StringComparer.Ordinal);
    private readonly int _maxBufferedPerConversation;
    private long _execCursor;

    public SeqGapSyncEngine(int maxBufferedPerConversation = DefaultMaxBufferedPerConversation)
    {
        if (maxBufferedPerConversation <= 0)
        {
            throw new ArgumentOutOfRangeException(nameof(maxBufferedPerConversation));
        }

        _maxBufferedPerConversation = maxBufferedPerConversation;
    }

    public long ExecCursor => _execCursor;

    public void SetExecCursor(long execCursor)
    {
        if (execCursor > _execCursor)
        {
            _execCursor = execCursor;
        }
    }

    public void SeedConversationCursor(string conversationId, long afterSeq)
    {
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        if (afterSeq < 0)
        {
            throw new ArgumentOutOfRangeException(nameof(afterSeq));
        }

        if (_conversationSeqs.TryGetValue(conversationId, out var existing))
        {
            if (afterSeq > existing)
            {
                _conversationSeqs[conversationId] = afterSeq;
            }
        }
        else
        {
            _conversationSeqs[conversationId] = afterSeq;
        }
    }

    public long GetLocalSeq(string conversationId)
    {
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        return _conversationSeqs.GetValueOrDefault(conversationId, 0);
    }

    public int GetBufferedCount(string conversationId)
    {
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        return _bufferedEvents.TryGetValue(conversationId, out var buf) ? buf.Count : 0;
    }

    public IReadOnlyList<ConversationSyncCursor> BuildSubscriptions()
    {
        if (_conversationSeqs.Count == 0)
        {
            return Array.Empty<ConversationSyncCursor>();
        }

        var list = new List<ConversationSyncCursor>(_conversationSeqs.Count);
        foreach (var (conversationId, seq) in _conversationSeqs)
        {
            list.Add(new ConversationSyncCursor
            {
                ConversationId = conversationId,
                AfterSeq = seq,
            });
        }

        return list;
    }

    public CtrlHelloGapPlan ProcessHelloOk(CtrlHelloOkPayload helloOk)
    {
        ArgumentNullException.ThrowIfNull(helloOk);

        var gaps = new List<GapSyncRequest>();
        foreach (var gap in helloOk.Gaps)
        {
            var localSeq = _conversationSeqs.GetValueOrDefault(gap.ConversationId, 0);
            if (gap.HasGap || gap.ServerLastSeq > localSeq)
            {
                gaps.Add(new GapSyncRequest(gap.ConversationId, localSeq, gap.ServerLastSeq));
            }
        }

        return new CtrlHelloGapPlan(
            gaps,
            helloOk.PendingExecEvents > 0,
            _execCursor,
            helloOk.PendingExecEvents);
    }

    public ImEventApplyResult ApplyImEvent(ImEventPayload ev)
    {
        ArgumentNullException.ThrowIfNull(ev);
        ArgumentException.ThrowIfNullOrEmpty(ev.ConversationId);

        var localSeq = _conversationSeqs.GetValueOrDefault(ev.ConversationId, 0);
        if (ev.Seq <= localSeq)
        {
            if (ev.EventKind is ImEventKindValues.MessageUpdated or ImEventKindValues.MessageRecalled or ImEventKindValues.ReactionToggled)
                return new ImEventApplyResult(ImEventApplyOutcome.Applied, [ev], null, localSeq);
            return new ImEventApplyResult(
                ImEventApplyOutcome.Duplicate,
                Array.Empty<ImEventPayload>(),
                null,
                localSeq);
        }

        if (ev.Seq == localSeq + 1)
        {
            var applied = new List<ImEventPayload> { ev };
            localSeq = ev.Seq;
            DrainBuffered(ev.ConversationId, ref localSeq, applied);
            _conversationSeqs[ev.ConversationId] = localSeq;

            return new ImEventApplyResult(
                ImEventApplyOutcome.Applied,
                applied,
                null,
                localSeq);
        }

        // Out-of-order future event: seq > localSeq + 1
        if (!_bufferedEvents.TryGetValue(ev.ConversationId, out var buffer))
        {
            buffer = new SortedDictionary<long, ImEventPayload>();
            _bufferedEvents[ev.ConversationId] = buffer;
        }

        var gapRequest = new GapSyncRequest(ev.ConversationId, localSeq, ev.Seq - 1);
        if (buffer.ContainsKey(ev.Seq) && ev.Message is not null && ev.EventKind != ImEventKindValues.MessageCreated)
            buffer[ev.Seq] = ev;
        else if (!buffer.ContainsKey(ev.Seq))
        {
            if (buffer.Count >= _maxBufferedPerConversation)
            {
                return new ImEventApplyResult(
                    ImEventApplyOutcome.BufferedOverflow,
                    Array.Empty<ImEventPayload>(),
                    gapRequest,
                    localSeq);
            }

            buffer[ev.Seq] = ev;
        }

        return new ImEventApplyResult(
            ImEventApplyOutcome.BufferedWithGap,
            Array.Empty<ImEventPayload>(),
            gapRequest,
            localSeq);
    }

    public IReadOnlyList<ImEventPayload> ApplyGapFillMessages(
        string conversationId,
        IEnumerable<MessageDto> messages,
        string? channelId = null)
    {
        ArgumentException.ThrowIfNullOrEmpty(conversationId);
        ArgumentNullException.ThrowIfNull(messages);

        var sorted = new List<MessageDto>();
        foreach (var msg in messages)
        {
            if (string.Equals(msg.ConversationId, conversationId, StringComparison.Ordinal))
            {
                sorted.Add(msg);
            }
        }

        sorted.Sort(static (a, b) => a.Seq.CompareTo(b.Seq));

        var allApplied = new List<ImEventPayload>();
        foreach (var msg in sorted)
        {
            var syntheticEvent = new ImEventPayload
            {
                EventKind = msg.RecalledAt is not null
                    ? ImEventKindValues.MessageRecalled
                    : msg.EditedAt is not null
                        ? ImEventKindValues.MessageUpdated
                        : ImEventKindValues.MessageCreated,
                ChannelId = channelId ?? msg.ChannelId,
                ConversationId = conversationId,
                Seq = msg.Seq,
                Message = msg,
            };

            var res = ApplyImEvent(syntheticEvent);
            if (res.AppliedEvents.Count > 0)
            {
                allApplied.AddRange(res.AppliedEvents);
            }
        }

        return allApplied;
    }

    private void DrainBuffered(string conversationId, ref long localSeq, List<ImEventPayload> applied)
    {
        if (!_bufferedEvents.TryGetValue(conversationId, out var buffer) || buffer.Count == 0)
        {
            return;
        }

        while (buffer.TryGetValue(localSeq + 1, out var next))
        {
            buffer.Remove(localSeq + 1);
            applied.Add(next);
            localSeq++;
        }

        // Prune any stale buffered entries <= localSeq
        if (buffer.Count > 0)
        {
            var staleKeys = new List<long>();
            foreach (var key in buffer.Keys)
            {
                if (key <= localSeq)
                {
                    staleKeys.Add(key);
                }
                else
                {
                    break;
                }
            }

            foreach (var key in staleKeys)
            {
                buffer.Remove(key);
            }
        }

        if (buffer.Count == 0)
        {
            _bufferedEvents.Remove(conversationId);
        }
    }
}
