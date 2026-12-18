using System.Net;
using System.Security.Cryptography;
using System.Security.Cryptography.X509Certificates;
using TinadecDenv.Protocol.P2P;

namespace TinadecDenv.Daemon.P2P;

/// <summary>
/// Ephemeral self-signed ECDSA P-256 mTLS identity for direct P2P data-plane connections.
/// 100% NativeAOT-compatible; peers authenticate each other by pinned SHA-256 certificate
/// fingerprint exchanged over the authenticated Denv control plane.
/// </summary>
internal sealed class P2pMtlsIdentity : IDisposable
{
    public X509Certificate2 Certificate { get; }
    public string FingerprintSha256Hex { get; }

    private P2pMtlsIdentity(X509Certificate2 certificate, string fingerprintSha256Hex)
    {
        Certificate = certificate;
        FingerprintSha256Hex = fingerprintSha256Hex;
    }

    public static P2pMtlsIdentity CreateEphemeral(string nodeId)
    {
        ArgumentException.ThrowIfNullOrWhiteSpace(nodeId);

        using var ecdsa = ECDsa.Create(ECCurve.NamedCurves.nistP256);
        var subject = new X500DistinguishedName($"CN=tinadec-p2p-{SanitizeCommonName(nodeId)}");
        var req = new CertificateRequest(subject, ecdsa, HashAlgorithmName.SHA256);

        req.CertificateExtensions.Add(new X509BasicConstraintsExtension(false, false, 0, false));
        req.CertificateExtensions.Add(new X509KeyUsageExtension(
            X509KeyUsageFlags.DigitalSignature | X509KeyUsageFlags.KeyEncipherment,
            critical: false));
        req.CertificateExtensions.Add(new X509EnhancedKeyUsageExtension(
            new OidCollection
            {
                new("1.3.6.1.5.5.7.3.1"), // Server Authentication
                new("1.3.6.1.5.5.7.3.2"), // Client Authentication
            },
            critical: false));

        var sanBuilder = new SubjectAlternativeNameBuilder();
        sanBuilder.AddDnsName("localhost");
        sanBuilder.AddIpAddress(IPAddress.Loopback);
        sanBuilder.AddIpAddress(IPAddress.IPv6Loopback);
        req.CertificateExtensions.Add(sanBuilder.Build());

        var now = DateTimeOffset.UtcNow;
        using var generated = req.CreateSelfSigned(now.AddMinutes(-5), now.AddDays(7));

        // Round-trip via PKCS#12 so Windows Schannel SslStream can access the private key reliably.
        var pfxBytes = generated.Export(X509ContentType.Pkcs12, string.Empty);
        var flags = OperatingSystem.IsWindows()
            ? X509KeyStorageFlags.UserKeySet | X509KeyStorageFlags.Exportable
            : X509KeyStorageFlags.EphemeralKeySet | X509KeyStorageFlags.Exportable;
        var cert = X509CertificateLoader.LoadPkcs12(pfxBytes, string.Empty, flags);
        var fp = ComputeSha256FingerprintHex(cert);
        return new P2pMtlsIdentity(cert, fp);
    }

    public static string ComputeSha256FingerprintHex(X509Certificate certificate)
    {
        ArgumentNullException.ThrowIfNull(certificate);
        Span<byte> hash = stackalloc byte[32];
        SHA256.HashData(certificate.GetRawCertData(), hash);
        return Convert.ToHexStringLower(hash);
    }

    public static bool VerifyRemoteCertificate(X509Certificate? remoteCertificate, string? expectedFingerprintHex)
    {
        if (remoteCertificate is null || string.IsNullOrWhiteSpace(expectedFingerprintHex))
        {
            return false;
        }

        var actual = ComputeSha256FingerprintHex(remoteCertificate);
        return P2pDirectTicketVerifier.VerifyCertFingerprint(actual, expectedFingerprintHex);
    }

    private static string SanitizeCommonName(string nodeId)
    {
        Span<char> buf = stackalloc char[Math.Min(nodeId.Length, 48)];
        var len = 0;
        foreach (var ch in nodeId)
        {
            if (len >= buf.Length)
            {
                break;
            }

            if (char.IsAsciiLetterOrDigit(ch) || ch is '-' or '_' or '.')
            {
                buf[len++] = ch;
            }
        }

        return len == 0 ? "node" : new string(buf[..len]);
    }

    public void Dispose()
    {
        Certificate.Dispose();
    }
}
