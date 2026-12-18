using System.Text.Json.Serialization;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.P2P;

/// <summary>
/// Advertised direct data-plane endpoint candidate carried in P2P signaling negotiation.
/// </summary>
public sealed record P2pDirectEndpointCandidate
{
    [JsonPropertyName("transport_hint")]
    public required string TransportHint { get; init; }

    [JsonPropertyName("endpoint")]
    public required string Endpoint { get; init; }

    [JsonPropertyName("mtls_cert_fingerprint")]
    public string? MtlsCertFingerprint { get; init; }

    [JsonPropertyName("estimated_rtt_ms")]
    public int? EstimatedRttMs { get; init; }

    [JsonPropertyName("healthy")]
    public bool Healthy { get; init; } = true;
}

/// <summary>
/// Strict P2P data-plane transport priority resolver enforcing:
/// lan &gt; tailscale &gt; ice &gt; relay.
/// Direct paths always beat cloud relay so build artifacts and high-frequency remote tool
/// payloads bypass official relay bandwidth whenever possible.
/// </summary>
public static class P2pTransportNegotiator
{
    public const int RankLan = 1;
    public const int RankTailscale = 2;
    public const int RankIce = 3;
    public const int RankRelay = 4;
    public const int RankUnknown = int.MaxValue;

    public static string NormalizeTransportHint(string? transportHint)
    {
        if (string.IsNullOrWhiteSpace(transportHint))
        {
            return string.Empty;
        }

        return transportHint.Trim().ToLowerInvariant();
    }

    public static int GetRank(string? transportHint)
    {
        return NormalizeTransportHint(transportHint) switch
        {
            P2pTransportHintValues.Lan => RankLan,
            P2pTransportHintValues.Tailscale => RankTailscale,
            P2pTransportHintValues.Ice => RankIce,
            P2pTransportHintValues.Relay => RankRelay,
            _ => RankUnknown,
        };
    }

    public static bool IsDirectTransport(string? transportHint)
    {
        return NormalizeTransportHint(transportHint) switch
        {
            P2pTransportHintValues.Lan => true,
            P2pTransportHintValues.Tailscale => true,
            P2pTransportHintValues.Ice => true,
            _ => false,
        };
    }

    public static bool ShouldUpgradeTransport(string? currentHint, string? candidateHint)
    {
        var candidateRank = GetRank(candidateHint);
        if (candidateRank == RankUnknown)
        {
            return false;
        }

        return candidateRank < GetRank(currentHint);
    }

    public static string SelectPreferredTransport(IEnumerable<string?> availableHints)
    {
        ArgumentNullException.ThrowIfNull(availableHints);

        var bestHint = P2pTransportHintValues.Relay;
        var bestRank = RankUnknown;

        foreach (var raw in availableHints)
        {
            var normalized = NormalizeTransportHint(raw);
            var rank = GetRank(normalized);
            if (rank < bestRank)
            {
                bestRank = rank;
                bestHint = normalized;
            }
        }

        return bestRank == RankUnknown ? P2pTransportHintValues.Relay : bestHint;
    }

    public static IReadOnlyList<P2pDirectEndpointCandidate> RankCandidates(
        IEnumerable<P2pDirectEndpointCandidate> candidates)
    {
        ArgumentNullException.ThrowIfNull(candidates);

        var valid = new List<P2pDirectEndpointCandidate>();
        foreach (var candidate in candidates)
        {
            if (candidate is null || !candidate.Healthy)
            {
                continue;
            }

            var endpoint = candidate.Endpoint?.Trim();
            if (string.IsNullOrEmpty(endpoint))
            {
                continue;
            }

            var normalizedHint = NormalizeTransportHint(candidate.TransportHint);
            if (!P2pTransportHintValues.IsValid(normalizedHint))
            {
                continue;
            }

            string? normalizedFp = null;
            if (!string.IsNullOrWhiteSpace(candidate.MtlsCertFingerprint))
            {
                if (!P2pDirectTicketVerifier.TryNormalizeCertFingerprint(candidate.MtlsCertFingerprint, out normalizedFp))
                {
                    continue;
                }
            }

            valid.Add(candidate with
            {
                TransportHint = normalizedHint,
                Endpoint = endpoint,
                MtlsCertFingerprint = normalizedFp,
            });
        }

        valid.Sort(static (a, b) =>
        {
            var rankCmp = GetRank(a.TransportHint).CompareTo(GetRank(b.TransportHint));
            if (rankCmp != 0)
            {
                return rankCmp;
            }

            var rttA = a.EstimatedRttMs is > 0 ? a.EstimatedRttMs.Value : 1_000_000;
            var rttB = b.EstimatedRttMs is > 0 ? b.EstimatedRttMs.Value : 1_000_000;
            var rttCmp = rttA.CompareTo(rttB);
            if (rttCmp != 0)
            {
                return rttCmp;
            }

            return StringComparer.Ordinal.Compare(a.Endpoint, b.Endpoint);
        });

        return valid;
    }

    public static P2pDirectEndpointCandidate? SelectPreferredCandidate(
        IEnumerable<P2pDirectEndpointCandidate> candidates)
    {
        var ranked = RankCandidates(candidates);
        return ranked.Count > 0 ? ranked[0] : null;
    }
}
