using System.Text.Json;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.Sync;

public sealed record OutboxReplayItem(OutboxEntry Entry, ImSendPayload WirePayload);

/// <summary>
/// Durable Outbox state machine (Sending -> Uncertain -> Sent | Rejected).
/// Ensures ClientMsgId is immutable across retries and never falsely marks
/// timed-out or disconnected messages as failed.
/// </summary>
public sealed class OutboxStateMachine
{
    public const long DefaultAckTimeoutMs = 10_000;

    // Only pending messages are active. Terminal entries live in the dirty set until persisted;
    // durable terminal queries and idempotency across restarts belong to IOutboxStore.
    private readonly Dictionary<string, OutboxEntry> _entriesByLocalId = new(StringComparer.Ordinal);
    private readonly Dictionary<uint, string> _requestIdToLocalId = new();
    private readonly Dictionary<string, OutboxEntry> _changedByLocalId = new(StringComparer.Ordinal);
    private readonly Dictionary<(string ConversationId, string ClientMsgId), string> _clientIds = new();
    private readonly SortedSet<(long Deadline, string LocalId)> _deadlines = new();
    private uint _nextRequestId = 2; // RequestId 1 is reserved for ctrl.hello

    public OutboxStateMachine(IEnumerable<OutboxEntry>? seedEntries = null, uint initialNextRequestId = 2)
    {
        if (initialNextRequestId < 2)
        {
            throw new ArgumentOutOfRangeException(nameof(initialNextRequestId), "RequestId 1 is reserved for ctrl.hello.");
        }

        _nextRequestId = initialNextRequestId;

        if (seedEntries is not null)
        {
            foreach (var entry in seedEntries)
            {
                if (entry.LastRequestId >= _nextRequestId)
                    _nextRequestId = entry.LastRequestId + 1;
                if (entry.State is OutboxState.Sent or OutboxState.Rejected) continue;
                _entriesByLocalId[entry.LocalId] = entry;
                _clientIds[(entry.ConversationId, entry.ClientMsgId)] = entry.LocalId;
                if (entry.State == OutboxState.Sending) _deadlines.Add((entry.AckTimeoutAtMs, entry.LocalId));
                if (entry.State == OutboxState.Sending && entry.LastRequestId >= 2)
                    _requestIdToLocalId[entry.LastRequestId] = entry.LocalId;
            }
        }
    }

    public IReadOnlyCollection<OutboxEntry> Entries => _entriesByLocalId.Values;

    public OutboxEntry? GetByLocalId(string localId) => _entriesByLocalId.GetValueOrDefault(localId);

    public bool HasPendingChanges => _changedByLocalId.Count > 0;

    private void MarkPersisted(OutboxEntry entry)
    {
        if (_changedByLocalId.TryGetValue(entry.LocalId, out var changed) && changed == entry)
        {
            _changedByLocalId.Remove(entry.LocalId);
            if (entry.State is OutboxState.Sent or OutboxState.Rejected)
                _clientIds.Remove((entry.ConversationId, entry.ClientMsgId));
        }
    }

    public async ValueTask PersistChangesAsync(
        Func<OutboxEntry, CancellationToken, ValueTask> persist,
        CancellationToken cancellationToken = default)
    {
        // Dictionary removal preserves enumerator validity on .NET; each dirty entry is visited once.
        foreach (var entry in _changedByLocalId.Values)
        {
            await persist(entry, cancellationToken).ConfigureAwait(false);
            MarkPersisted(entry);
        }
    }

    private void RemoveActive(OutboxEntry entry)
    {
        _entriesByLocalId.Remove(entry.LocalId);
        _deadlines.Remove((entry.AckTimeoutAtMs, entry.LocalId));
    }

    public OutboxEntry? GetByClientMsgId(string conversationId, string clientMsgId)
        => _clientIds.TryGetValue((conversationId, clientMsgId), out var localId)
            ? _entriesByLocalId.GetValueOrDefault(localId) ?? _changedByLocalId.GetValueOrDefault(localId) : null;

    public OutboxReplayItem Enqueue(
        string channelId,
        ImSendPayload payload,
        long nowMs,
        long ackTimeoutMs = DefaultAckTimeoutMs,
        TimeProvider? timeProvider = null)
    {
        ArgumentNullException.ThrowIfNull(payload);
        ArgumentException.ThrowIfNullOrEmpty(payload.ConversationId);
        if (ackTimeoutMs <= 0) throw new ArgumentOutOfRangeException(nameof(ackTimeoutMs));

        var immutableClientMsgId = string.IsNullOrEmpty(payload.ClientMsgId)
            ? UuidV7.NewId(timeProvider: timeProvider)
            : payload.ClientMsgId;

        if (GetByClientMsgId(payload.ConversationId, immutableClientMsgId) is { } existing)
        {
            var original = JsonSerializer.Deserialize(existing.PayloadJson, DenvJsonContext.Default.ImSendPayload)!;
            return new OutboxReplayItem(existing, original);
        }

        var normalizedPayload = payload with { ClientMsgId = immutableClientMsgId };
        var payloadJson = JsonSerializer.Serialize(normalizedPayload, DenvJsonContext.Default.ImSendPayload);
        var reqId = _nextRequestId++;
        var localId = UuidV7.NewId("out_", timeProvider);

        var entry = new OutboxEntry
        {
            LocalId = localId,
            ChannelId = channelId ?? string.Empty,
            ConversationId = normalizedPayload.ConversationId,
            Scope = normalizedPayload.Scope ?? WireMessageScopeValues.Channel,
            ClientMsgId = immutableClientMsgId,
            PayloadJson = payloadJson,
            State = OutboxState.Sending,
            RetryCount = 0,
            LastRequestId = reqId,
            AckTimeoutAtMs = nowMs + ackTimeoutMs,
            CreatedAtMs = nowMs,
            UpdatedAtMs = nowMs,
        };

        _entriesByLocalId[localId] = entry;
        _clientIds[(entry.ConversationId, entry.ClientMsgId)] = localId;
        _deadlines.Add((entry.AckTimeoutAtMs, localId));
        _changedByLocalId[localId] = entry;
        _requestIdToLocalId[reqId] = localId;

        return new OutboxReplayItem(entry, normalizedPayload);
    }

    public OutboxEntry? OnAckSuccess(uint requestId, ImSendAckPayload ack, long nowMs)
    {
        ArgumentNullException.ThrowIfNull(ack);
        if (!_requestIdToLocalId.TryGetValue(requestId, out var localId) ||
            !_entriesByLocalId.TryGetValue(localId, out var entry) ||
            !string.Equals(entry.ConversationId, ack.ConversationId, StringComparison.Ordinal))
        {
            return null;
        }

        var updated = entry with
        {
            State = OutboxState.Sent,
            ServerMessageId = ack.MessageId,
            ServerSeq = ack.Seq,
            UpdatedAtMs = nowMs,
            ErrorCode = null,
            ErrorMessage = null,
        };

        RemoveActive(entry);
        _changedByLocalId[localId] = updated;
        _requestIdToLocalId.Remove(requestId);
        return updated;
    }

    public OutboxEntry? OnAckError(uint requestId, ProblemDetails error, long nowMs)
    {
        ArgumentNullException.ThrowIfNull(error);
        if (!_requestIdToLocalId.TryGetValue(requestId, out var localId) ||
            !_entriesByLocalId.TryGetValue(localId, out var entry))
        {
            return null;
        }

        var updated = entry with
        {
            State = OutboxState.Rejected,
            ErrorCode = error.Code,
            ErrorMessage = error.Message,
            UpdatedAtMs = nowMs,
        };

        RemoveActive(entry);
        _changedByLocalId[localId] = updated;
        _requestIdToLocalId.Remove(requestId);
        return updated;
    }

    public IReadOnlyList<OutboxEntry> OnAckTimeout(long nowMs)
        => TransitionSending(nowMs, nowMs);

    public IReadOnlyList<OutboxEntry> OnTransportDisconnected(long nowMs)
        => TransitionSending(long.MaxValue, nowMs);

    public OutboxEntry MarkUncertain(string localId, long nowMs)
    {
        var entry = _entriesByLocalId[localId];
        if (entry.State != OutboxState.Sending) return entry;
        _deadlines.Remove((entry.AckTimeoutAtMs, localId));
        var updated = entry with { State = OutboxState.Uncertain, UpdatedAtMs = nowMs };
        _entriesByLocalId[localId] = updated;
        _changedByLocalId[localId] = updated;
        return updated;
    }

    private IReadOnlyList<OutboxEntry> TransitionSending(long deadline, long nowMs)
    {
        if (_deadlines.Count == 0 || _deadlines.Min.Deadline > deadline)
            return Array.Empty<OutboxEntry>();
        var transitioned = new List<OutboxEntry>();
        while (_deadlines.Count > 0 && _deadlines.Min.Deadline <= deadline)
            transitioned.Add(MarkUncertain(_deadlines.Min.LocalId, nowMs));
        return transitioned;
    }

    public IReadOnlyList<OutboxReplayItem> PrepareReplayOnReconnect(
        long nowMs,
        long ackTimeoutMs = DefaultAckTimeoutMs)
    {
        if (ackTimeoutMs <= 0) throw new ArgumentOutOfRangeException(nameof(ackTimeoutMs));

        var candidates = _entriesByLocalId.Values
            .OrderBy(static e => e.CreatedAtMs)
            .ThenBy(static e => e.LocalId, StringComparer.Ordinal)
            .ToArray();

        var result = new List<OutboxReplayItem>(candidates.Length);
        foreach (var entry in candidates)
        {
            if (entry.LastRequestId >= 2)
            {
                _requestIdToLocalId.Remove(entry.LastRequestId);
            }

            var reqId = _nextRequestId++;
            var updated = entry with
            {
                State = OutboxState.Sending,
                RetryCount = entry.RetryCount + 1,
                LastRequestId = reqId,
                AckTimeoutAtMs = nowMs + ackTimeoutMs,
                UpdatedAtMs = nowMs,
            };

            _deadlines.Remove((entry.AckTimeoutAtMs, entry.LocalId));
            _deadlines.Add((updated.AckTimeoutAtMs, updated.LocalId));
            _entriesByLocalId[entry.LocalId] = updated;
            _changedByLocalId[entry.LocalId] = updated;
            _requestIdToLocalId[reqId] = entry.LocalId;

            var wirePayload = JsonSerializer.Deserialize(updated.PayloadJson, DenvJsonContext.Default.ImSendPayload)
                ?? throw new InvalidOperationException($"Outbox entry '{updated.LocalId}' has invalid ImSendPayload JSON.");

            // Guarantee ClientMsgId immutability on replay.
            if (!string.Equals(wirePayload.ClientMsgId, updated.ClientMsgId, StringComparison.Ordinal))
            {
                wirePayload = wirePayload with { ClientMsgId = updated.ClientMsgId };
            }

            result.Add(new OutboxReplayItem(updated, wirePayload));
        }

        return result;
    }

    public OutboxEntry? OnImEventReceived(ImEventPayload ev, long nowMs)
    {
        ArgumentNullException.ThrowIfNull(ev);
        var message = ev.Message;
        if (message is null || string.IsNullOrEmpty(message.ClientMsgId))
        {
            return null;
        }

        var entry = GetByClientMsgId(ev.ConversationId, message.ClientMsgId);
        if (entry is { State: OutboxState.Sending or OutboxState.Uncertain })
        {
            var localId = entry.LocalId;
            var updated = entry with
            {
                State = OutboxState.Sent,
                ServerMessageId = message.Id,
                ServerSeq = message.Seq,
                UpdatedAtMs = nowMs,
                ErrorCode = null,
                ErrorMessage = null,
            };
            RemoveActive(entry);
            _changedByLocalId[localId] = updated;
            if (entry.LastRequestId >= 2)
            {
                _requestIdToLocalId.Remove(entry.LastRequestId);
            }

            return updated;
        }

        return null;
    }
}
