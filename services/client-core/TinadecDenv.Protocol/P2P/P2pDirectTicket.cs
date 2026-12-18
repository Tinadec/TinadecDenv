using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using System.Text.Json.Serialization;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.P2P;

/// <summary>
/// Wire-compatible claims for a short-lived HMAC-SHA256 P2P signaling ticket
/// (aligned with services/server/internal/netbridge/p2p_broker.go).
/// </summary>
public sealed record P2pTicketClaims
{
    [JsonPropertyName("tid")]
    public required string TicketId { get; init; }

    [JsonPropertyName("sid")]
    public required string SessionId { get; init; }

    [JsonPropertyName("spc")]
    public string SpaceId { get; init; } = string.Empty;

    [JsonPropertyName("src")]
    public required string SourceNodeId { get; init; }

    [JsonPropertyName("dst")]
    public required string TargetNodeId { get; init; }

    [JsonPropertyName("trn")]
    public required string TransportHint { get; init; }

    [JsonPropertyName("purp")]
    public string Purpose { get; init; } = string.Empty;

    [JsonPropertyName("ccfp")]
    public string? ClientCertFingerprint { get; init; }

    [JsonPropertyName("scfp")]
    public string? ServerCertFingerprint { get; init; }

    [JsonPropertyName("iat")]
    public required long IssuedAtMs { get; init; }

    [JsonPropertyName("exp")]
    public required long ExpiresAtMs { get; init; }
}

public sealed record P2pTicketVerifyScope
{
    public string? SessionId { get; init; }
    public string? SpaceId { get; init; }
    public string? SourceNodeId { get; init; }
    public string? TargetNodeId { get; init; }
    public string? ClientCertFingerprint { get; init; }
    public string? ServerCertFingerprint { get; init; }
}

/// <summary>
/// Short-lived ticket issuer/verifier and mTLS SHA-256 certificate fingerprint validator.
/// Zero runtime reflection (uses ProtocolJsonContext source generation).
/// </summary>
public static class P2pDirectTicketVerifier
{
    public static readonly TimeSpan DefaultTicketTtl = TimeSpan.FromSeconds(60);
    public static readonly TimeSpan MaxTicketTtl = TimeSpan.FromMinutes(5);

    public static bool TryNormalizeCertFingerprint(string? rawFingerprint, out string? normalizedHex)
    {
        normalizedHex = null;
        if (string.IsNullOrWhiteSpace(rawFingerprint))
        {
            return false;
        }

        var trimmed = rawFingerprint.Trim();
        if (trimmed.StartsWith("sha256:", StringComparison.OrdinalIgnoreCase))
        {
            trimmed = trimmed["sha256:".Length..];
        }

        Span<char> hex = stackalloc char[64];
        var len = 0;
        for (var i = 0; i < trimmed.Length; i++)
        {
            var ch = trimmed[i];
            if (ch == ':')
            {
                continue;
            }

            if (!Uri.IsHexDigit(ch) || len >= 64)
            {
                return false;
            }

            hex[len++] = char.ToLowerInvariant(ch);
        }

        if (len != 64)
        {
            return false;
        }

        normalizedHex = new string(hex);
        return true;
    }

    public static string NormalizeCertFingerprint(string rawFingerprint)
    {
        if (!TryNormalizeCertFingerprint(rawFingerprint, out var normalized) || normalized is null)
        {
            throw new FormatException($"Invalid SHA-256 certificate fingerprint '{rawFingerprint}'. Expected 64 hex characters.");
        }

        return normalized;
    }

    public static bool VerifyCertFingerprint(string? presentedFingerprint, string? expectedFingerprint)
    {
        if (!TryNormalizeCertFingerprint(presentedFingerprint, out var presentedNorm) ||
            !TryNormalizeCertFingerprint(expectedFingerprint, out var expectedNorm))
        {
            return false;
        }

        var a = Convert.FromHexString(presentedNorm!);
        var b = Convert.FromHexString(expectedNorm!);
        if (a.Length != 32 || b.Length != 32)
        {
            return false;
        }

        return CryptographicOperations.FixedTimeEquals(a, b);
    }

    public static string IssueSignedTicket(P2pTicketClaims claims, ReadOnlySpan<byte> hmacKey)
    {
        ArgumentNullException.ThrowIfNull(claims);
        if (hmacKey.IsEmpty)
        {
            throw new ArgumentException("HMAC key cannot be empty.", nameof(hmacKey));
        }

        if (string.IsNullOrWhiteSpace(claims.SessionId) ||
            string.IsNullOrWhiteSpace(claims.SourceNodeId) ||
            string.IsNullOrWhiteSpace(claims.TargetNodeId))
        {
            throw new ArgumentException("Ticket claims require session_id, source_node_id, and target_node_id.");
        }

        var ttlMs = claims.ExpiresAtMs - claims.IssuedAtMs;
        if (ttlMs <= 0 || ttlMs > (long)MaxTicketTtl.TotalMilliseconds)
        {
            throw new ArgumentOutOfRangeException(
                nameof(claims),
                $"Ticket TTL must be > 0ms and <= {(long)MaxTicketTtl.TotalMilliseconds}ms.");
        }

        var normalizedHint = P2pTransportNegotiator.NormalizeTransportHint(claims.TransportHint);
        if (!P2pTransportHintValues.IsValid(normalizedHint))
        {
            throw new ArgumentException($"Unsupported transport hint '{claims.TransportHint}'.", nameof(claims));
        }

        var normalizedClaims = claims with
        {
            TransportHint = normalizedHint,
            ClientCertFingerprint = string.IsNullOrWhiteSpace(claims.ClientCertFingerprint)
                ? null
                : NormalizeCertFingerprint(claims.ClientCertFingerprint),
            ServerCertFingerprint = string.IsNullOrWhiteSpace(claims.ServerCertFingerprint)
                ? null
                : NormalizeCertFingerprint(claims.ServerCertFingerprint),
        };

        var payloadBytes = JsonSerializer.SerializeToUtf8Bytes(normalizedClaims, ProtocolJsonContext.Default.P2pTicketClaims);
        var encodedPayload = Base64UrlEncode(payloadBytes);
        var signature = ComputeHmacBase64Url(encodedPayload, hmacKey);
        return $"{encodedPayload}.{signature}";
    }

    public static bool TryParseClaims(string? ticket, out P2pTicketClaims? claims, out string error)
    {
        claims = null;
        if (string.IsNullOrWhiteSpace(ticket))
        {
            error = "Ticket is empty.";
            return false;
        }

        var trimmed = ticket.Trim();
        var dotIndex = trimmed.IndexOf('.');
        if (dotIndex <= 0 || dotIndex >= trimmed.Length - 1 || trimmed.IndexOf('.', dotIndex + 1) >= 0)
        {
            error = "Ticket does not have '<payload>.<signature>' format.";
            return false;
        }

        var payloadPart = trimmed[..dotIndex];
        if (!TryBase64UrlDecode(payloadPart, out var rawPayload))
        {
            error = "Ticket payload is not valid base64url.";
            return false;
        }

        try
        {
            claims = JsonSerializer.Deserialize(rawPayload, ProtocolJsonContext.Default.P2pTicketClaims);
        }
        catch (JsonException ex)
        {
            error = $"Invalid ticket claims JSON: {ex.Message}";
            return false;
        }

        if (claims is null)
        {
            error = "Ticket claims deserialized to null.";
            return false;
        }

        error = string.Empty;
        return true;
    }

    public static bool VerifySignedTicket(
        string? ticket,
        ReadOnlySpan<byte> hmacKey,
        P2pTicketVerifyScope scope,
        long nowUnixMs,
        out P2pTicketClaims? claims,
        out string error)
    {
        claims = null;
        ArgumentNullException.ThrowIfNull(scope);
        if (hmacKey.IsEmpty)
        {
            error = "HMAC verification key is empty.";
            return false;
        }

        if (string.IsNullOrWhiteSpace(ticket))
        {
            error = "Ticket is empty.";
            return false;
        }

        var trimmed = ticket.Trim();
        var dotIndex = trimmed.IndexOf('.');
        if (dotIndex <= 0 || dotIndex >= trimmed.Length - 1 || trimmed.IndexOf('.', dotIndex + 1) >= 0)
        {
            error = "Invalid ticket format.";
            return false;
        }

        var payloadPart = trimmed[..dotIndex];
        var sigPart = trimmed[(dotIndex + 1)..];
        var expectedSig = ComputeHmacBase64Url(payloadPart, hmacKey);

        var sigBytes = Encoding.ASCII.GetBytes(sigPart);
        var expectedBytes = Encoding.ASCII.GetBytes(expectedSig);
        if (sigBytes.Length != expectedBytes.Length ||
            !CryptographicOperations.FixedTimeEquals(sigBytes, expectedBytes))
        {
            error = "Invalid ticket signature.";
            return false;
        }

        if (!TryParseClaims(trimmed, out claims, out error) || claims is null)
        {
            return false;
        }

        return ValidateClaimsScopeAndLifetime(claims, scope, nowUnixMs, out error);
    }

    public static bool ValidateClaimsScopeAndLifetime(
        P2pTicketClaims claims,
        P2pTicketVerifyScope scope,
        long nowUnixMs,
        out string error)
    {
        ArgumentNullException.ThrowIfNull(claims);
        ArgumentNullException.ThrowIfNull(scope);

        if (claims.ExpiresAtMs <= nowUnixMs)
        {
            error = "Ticket has expired.";
            return false;
        }

        var ttlMs = claims.ExpiresAtMs - claims.IssuedAtMs;
        if (ttlMs <= 0 || ttlMs > (long)MaxTicketTtl.TotalMilliseconds)
        {
            error = "Ticket lifetime exceeds maximum allowed short-lived TTL.";
            return false;
        }

        if (!string.IsNullOrEmpty(scope.SessionId) &&
            !string.Equals(claims.SessionId, scope.SessionId, StringComparison.Ordinal))
        {
            error = "Ticket session_id mismatch.";
            return false;
        }

        if (!string.IsNullOrEmpty(scope.SpaceId) &&
            !string.Equals(claims.SpaceId, scope.SpaceId, StringComparison.Ordinal))
        {
            error = "Ticket space_id mismatch.";
            return false;
        }

        if (!string.IsNullOrEmpty(scope.SourceNodeId) &&
            !string.Equals(claims.SourceNodeId, scope.SourceNodeId, StringComparison.Ordinal))
        {
            error = "Ticket source_node_id mismatch.";
            return false;
        }

        if (!string.IsNullOrEmpty(scope.TargetNodeId) &&
            !string.Equals(claims.TargetNodeId, scope.TargetNodeId, StringComparison.Ordinal))
        {
            error = "Ticket target_node_id mismatch.";
            return false;
        }

        if (!string.IsNullOrWhiteSpace(claims.ClientCertFingerprint) &&
            !VerifyCertFingerprint(scope.ClientCertFingerprint, claims.ClientCertFingerprint))
        {
            error = "Client mTLS certificate fingerprint does not match ticket.";
            return false;
        }

        if (!string.IsNullOrWhiteSpace(claims.ServerCertFingerprint) &&
            !VerifyCertFingerprint(scope.ServerCertFingerprint, claims.ServerCertFingerprint))
        {
            error = "Server mTLS certificate fingerprint does not match ticket.";
            return false;
        }

        error = string.Empty;
        return true;
    }

    private static string ComputeHmacBase64Url(string encodedPayload, ReadOnlySpan<byte> hmacKey)
    {
        var payloadAscii = Encoding.ASCII.GetBytes(encodedPayload);
        Span<byte> mac = stackalloc byte[32];
        HMACSHA256.HashData(hmacKey, payloadAscii, mac);
        return Base64UrlEncode(mac);
    }

    private static string Base64UrlEncode(ReadOnlySpan<byte> data)
    {
        return Convert.ToBase64String(data)
            .TrimEnd('=')
            .Replace('+', '-')
            .Replace('/', '_');
    }

    private static bool TryBase64UrlDecode(string encoded, out byte[] decoded)
    {
        decoded = Array.Empty<byte>();
        var s = encoded.Replace('-', '+').Replace('_', '/');
        var mod = s.Length % 4;
        if (mod == 2)
        {
            s += "==";
        }
        else if (mod == 3)
        {
            s += "=";
        }
        else if (mod == 1)
        {
            return false;
        }

        try
        {
            decoded = Convert.FromBase64String(s);
            return true;
        }
        catch (FormatException)
        {
            return false;
        }
    }
}
