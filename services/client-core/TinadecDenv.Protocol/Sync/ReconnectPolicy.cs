using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.Sync;

public sealed class ReconnectPolicy
{
    public static readonly int[] DefaultBackoffStepsMs = [500, 1000, 2000, 4000, 5000];

    private readonly int[] _backoffStepsMs;
    private readonly double _maxJitterRatio;
    private readonly Func<double> _random01;

    public ReconnectPolicy(
        int authTimeoutMs = (int)WireProtocol.AuthTimeoutMs,
        int pingIntervalMs = (int)WireProtocol.PingIntervalMs,
        int pongTimeoutMs = (int)WireProtocol.PongTimeoutMs,
        int[]? backoffStepsMs = null,
        double maxJitterRatio = 0.25,
        Func<double>? random01 = null)
    {
        if (authTimeoutMs <= 0) throw new ArgumentOutOfRangeException(nameof(authTimeoutMs));
        if (pingIntervalMs <= 0) throw new ArgumentOutOfRangeException(nameof(pingIntervalMs));
        if (pongTimeoutMs <= 0) throw new ArgumentOutOfRangeException(nameof(pongTimeoutMs));
        if (maxJitterRatio is < 0 or > 1.0) throw new ArgumentOutOfRangeException(nameof(maxJitterRatio));

        _backoffStepsMs = backoffStepsMs is { Length: > 0 } ? backoffStepsMs : DefaultBackoffStepsMs;
        _maxJitterRatio = maxJitterRatio;
        _random01 = random01 ?? (() => Random.Shared.NextDouble());
        AuthTimeoutMs = authTimeoutMs;
        PingIntervalMs = pingIntervalMs;
        PongTimeoutMs = pongTimeoutMs;
    }

    public int AuthTimeoutMs { get; }
    public int PingIntervalMs { get; }
    public int PongTimeoutMs { get; }
    public IReadOnlyList<int> BackoffStepsMs => _backoffStepsMs;

    public TimeSpan GetReconnectDelay(int attemptIndex)
    {
        if (attemptIndex < 0)
        {
            attemptIndex = 0;
        }

        var stepIdx = Math.Min(attemptIndex, _backoffStepsMs.Length - 1);
        var baseMs = _backoffStepsMs[stepIdx];
        var capMs = _backoffStepsMs[^1];
        if (_maxJitterRatio <= 0)
        {
            return TimeSpan.FromMilliseconds(Math.Min(baseMs, capMs));
        }

        var sample = Math.Clamp(_random01(), 0.0, 1.0);
        var jitterMs = (int)Math.Round(baseMs * _maxJitterRatio * sample, MidpointRounding.AwayFromZero);
        // Cap at max step + max jitter on max step, or allow additive jitter on base delay.
        var totalMs = baseMs + jitterMs;
        return TimeSpan.FromMilliseconds(totalMs);
    }
}
