using System.Text.Json;
using System.Threading.Channels;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Daemon.Network;

internal sealed class LocalWsHub
{
    private sealed record Subscriber(Channel<LocalWsEvent> Channel, Action? OnSlowConsumer);
    private readonly object _gate = new();
    private readonly Dictionary<Guid, Subscriber> _subscribers = new();
    private readonly Dictionary<string, LocalWsEvent> _authenticatedChannels = new(StringComparer.Ordinal);

    public int SubscriberCount
    {
        get { lock (_gate) return _subscribers.Count; }
    }

    public (Guid SubscriptionId, ChannelReader<LocalWsEvent> Reader) Subscribe(Action? onSlowConsumer = null)
    {
        var id = Guid.NewGuid();
        var channel = Channel.CreateBounded<LocalWsEvent>(new BoundedChannelOptions(512)
        {
            FullMode = BoundedChannelFullMode.Wait,
            SingleReader = true,
            SingleWriter = false,
        });
        var failed = false;
        lock (_gate)
        {
            // Registration and replay are ordered with real upstream disconnects.
            // Only actual hello_ok envelopes are replayed, never actor-derived auth.
            foreach (var evt in _authenticatedChannels.Values)
            {
                if (channel.Writer.TryWrite(evt)) continue;
                failed = true;
                break;
            }
            if (!failed) _subscribers[id] = new Subscriber(channel, onSlowConsumer);
        }
        if (failed)
        {
            channel.Writer.TryComplete(new IOException("slow_consumer"));
            onSlowConsumer?.Invoke();
        }
        return (id, channel.Reader);
    }

    public void Unsubscribe(Guid subscriptionId)
    {
        lock (_gate)
        {
            if (_subscribers.Remove(subscriptionId, out var subscriber))
                subscriber.Channel.Writer.TryComplete();
        }
    }

    public Task PublishAsync(string eventType, string? channelId, JsonElement payload)
    {
        ArgumentException.ThrowIfNullOrEmpty(eventType);

        var evt = new LocalWsEvent
        {
            EventType = eventType,
            ChannelId = channelId,
            Payload = payload.Clone(),
            OccurredAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
        };

        List<Subscriber>? slowConsumers = null;
        lock (_gate)
        {
            if (!string.IsNullOrEmpty(channelId) &&
                eventType == LocalWsEventTypeValues.ChannelWireEvent &&
                payload.ValueKind == JsonValueKind.Object &&
                payload.TryGetProperty("op", out var op) && op.ValueKind == JsonValueKind.String)
            {
                switch (op.GetString())
                {
                    case WireOp.CtrlHelloOk:
                        _authenticatedChannels[channelId] = evt;
                        break;
                    case "ctrl.error":
                    case "ctrl.disconnected":
                        _authenticatedChannels.Remove(channelId);
                        break;
                }
            }
            foreach (var (id, subscriber) in _subscribers)
            {
                if (subscriber.Channel.Writer.TryWrite(evt)) continue;
                // Fail explicitly rather than silently losing a terminal event.
                (slowConsumers ??= []).Add(subscriber);
                _subscribers.Remove(id);
                subscriber.Channel.Writer.TryComplete(new IOException("slow_consumer"));
            }
        }
        // Never invoke socket/session callbacks while holding the hub gate.
        if (slowConsumers is not null)
            foreach (var subscriber in slowConsumers) subscriber.OnSlowConsumer?.Invoke();

        return Task.CompletedTask;
    }
}
