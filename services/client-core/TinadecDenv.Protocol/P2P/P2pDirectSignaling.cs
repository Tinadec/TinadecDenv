using System.Globalization;
using System.Text.Json;
using System.Text.Json.Serialization;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Protocol.Framing;

namespace TinadecDenv.Protocol.P2P;

/// <summary>
/// Structured endpoint descriptor encoded in P2pOfferPayload.SdpOrEndpoint or P2pAnswerPayload.SdpOrEndpoint.
/// Supports both JSON descriptors and plain URI/host:port endpoint strings.
/// </summary>
public sealed record P2pDirectEndpointDescriptor
{
    [JsonPropertyName("host")]
    public required string Host { get; init; }

    [JsonPropertyName("port")]
    public required int Port { get; init; }

    [JsonPropertyName("mtls_cert_fingerprint")]
    public required string MtlsCertFingerprint { get; init; }

    [JsonPropertyName("purpose")]
    public string Purpose { get; init; } = "artifact_transfer";

    [JsonPropertyName("transfer_id")]
    public string? TransferId { get; init; }

    [JsonPropertyName("ticket_expires_at_ms")]
    public long? TicketExpiresAtMs { get; init; }

    [JsonPropertyName("candidates")]
    public IReadOnlyList<P2pDirectEndpointCandidate>? Candidates { get; init; }
}

/// <summary>
/// Zero-reflection helpers for encoding/decoding p2p.offer / p2p.answer / p2p.ice frames
/// and parsing direct endpoint descriptors.
/// </summary>
public static class P2pDirectSignalingCodec
{
    public static byte[] EncodeOfferFrame(WireFrameCodec codec, P2pOfferPayload payload, uint requestId = 0)
        => WireJsonCodec.EncodeJsonEventFrame(
            codec,
            WireChannel.Signal,
            WireOp.P2pOffer,
            payload,
            DenvJsonContext.Default.P2pOfferPayload,
            requestId);

    public static byte[] EncodeAnswerFrame(WireFrameCodec codec, P2pAnswerPayload payload, uint requestId = 0)
        => WireJsonCodec.EncodeJsonEventFrame(
            codec,
            WireChannel.Signal,
            WireOp.P2pAnswer,
            payload,
            DenvJsonContext.Default.P2pAnswerPayload,
            requestId);

    public static byte[] EncodeIceFrame(WireFrameCodec codec, P2pIcePayload payload, uint requestId = 0)
        => WireJsonCodec.EncodeJsonEventFrame(
            codec,
            WireChannel.Signal,
            WireOp.P2pIce,
            payload,
            DenvJsonContext.Default.P2pIcePayload,
            requestId);

    public static string SerializeDescriptor(P2pDirectEndpointDescriptor descriptor)
    {
        ArgumentNullException.ThrowIfNull(descriptor);
        return JsonSerializer.Serialize(descriptor, ProtocolJsonContext.Default.P2pDirectEndpointDescriptor);
    }

    public static bool TryParseEndpointDescriptor(
        string? sdpOrEndpoint,
        out P2pDirectEndpointDescriptor? descriptor)
    {
        descriptor = null;
        if (string.IsNullOrWhiteSpace(sdpOrEndpoint))
        {
            return false;
        }

        var trimmed = sdpOrEndpoint.Trim();
        if (trimmed[0] == '{')
        {
            try
            {
                var parsed = JsonSerializer.Deserialize(trimmed, ProtocolJsonContext.Default.P2pDirectEndpointDescriptor);
                if (parsed is not null &&
                    !string.IsNullOrWhiteSpace(parsed.Host) &&
                    parsed.Port is >= 1 and <= 65535 &&
                    P2pDirectTicketVerifier.TryNormalizeCertFingerprint(parsed.MtlsCertFingerprint, out var fp) &&
                    fp is not null)
                {
                    descriptor = parsed with
                    {
                        Host = parsed.Host.Trim(),
                        MtlsCertFingerprint = fp,
                    };
                    return true;
                }
            }
            catch (JsonException)
            {
                return false;
            }

            return false;
        }

        // Parse URI forms like mtls://192.168.1.10:51234?fp=<sha256> or tcp://host:port
        if (trimmed.Contains("://", StringComparison.Ordinal) &&
            Uri.TryCreate(trimmed, UriKind.Absolute, out var uri) &&
            !string.IsNullOrWhiteSpace(uri.Host) &&
            uri.Port is >= 1 and <= 65535)
        {
            var fp = ExtractQueryParameter(uri.Query, "fp") ?? ExtractQueryParameter(uri.Query, "mtls_fp");
            if (P2pDirectTicketVerifier.TryNormalizeCertFingerprint(fp, out var normFp) && normFp is not null)
            {
                descriptor = new P2pDirectEndpointDescriptor
                {
                    Host = uri.Host,
                    Port = uri.Port,
                    MtlsCertFingerprint = normFp,
                    Purpose = ExtractQueryParameter(uri.Query, "purpose") ?? "artifact_transfer",
                    TransferId = ExtractQueryParameter(uri.Query, "transfer_id"),
                };
                return true;
            }
        }

        return false;
    }

    public static bool TryParseHostPort(string? endpoint, out string host, out int port)
    {
        host = string.Empty;
        port = 0;
        if (string.IsNullOrWhiteSpace(endpoint))
        {
            return false;
        }

        var trimmed = endpoint.Trim();
        if (trimmed.Contains("://", StringComparison.Ordinal))
        {
            if (Uri.TryCreate(trimmed, UriKind.Absolute, out var uri) &&
                !string.IsNullOrWhiteSpace(uri.Host) &&
                uri.Port is >= 1 and <= 65535)
            {
                host = uri.Host;
                port = uri.Port;
                return true;
            }

            return false;
        }

        if (trimmed.StartsWith('['))
        {
            var closeIdx = trimmed.IndexOf(']');
            if (closeIdx <= 1 || closeIdx + 2 > trimmed.Length || trimmed[closeIdx + 1] != ':')
            {
                return false;
            }

            host = trimmed[1..closeIdx];
            return int.TryParse(trimmed[(closeIdx + 2)..], NumberStyles.Integer, CultureInfo.InvariantCulture, out port) &&
                   port is >= 1 and <= 65535;
        }

        var colonIdx = trimmed.LastIndexOf(':');
        if (colonIdx <= 0 || colonIdx == trimmed.Length - 1)
        {
            return false;
        }

        host = trimmed[..colonIdx];
        return int.TryParse(trimmed[(colonIdx + 1)..], NumberStyles.Integer, CultureInfo.InvariantCulture, out port) &&
               port is >= 1 and <= 65535;
    }

    private static string? ExtractQueryParameter(string query, string key)
    {
        if (string.IsNullOrEmpty(query))
        {
            return null;
        }

        var span = query.AsSpan();
        if (span.Length > 0 && span[0] == '?')
        {
            span = span[1..];
        }

        foreach (var part in span.ToString().Split('&', StringSplitOptions.RemoveEmptyEntries))
        {
            var eq = part.IndexOf('=');
            if (eq <= 0)
            {
                continue;
            }

            var name = Uri.UnescapeDataString(part[..eq]);
            if (string.Equals(name, key, StringComparison.OrdinalIgnoreCase))
            {
                return Uri.UnescapeDataString(part[(eq + 1)..]);
            }
        }

        return null;
    }
}
