using System.Runtime.Versioning;
using System.Security.Cryptography;
using System.Text;
using TinadecDenv.Protocol.Abstractions;

namespace TinadecDenv.Daemon.Storage;

internal sealed class LocalSecretVault : ISecretVault
{
    private static readonly byte[] DpapiEntropy = "TinadecDenv.SecretVault.v1"u8.ToArray();
    private readonly string _vaultDir;

    public LocalSecretVault(string dataDir)
    {
        ArgumentException.ThrowIfNullOrWhiteSpace(dataDir);
        _vaultDir = Path.Combine(dataDir, "secrets");
        UserFilePermissions.EnsurePrivateDirectory(_vaultDir);
    }

    public async ValueTask<string?> GetSecretAsync(string key, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(key);
        var path = GetSecretPath(key);
        if (!File.Exists(path))
        {
            return null;
        }

        var raw = await File.ReadAllBytesAsync(path, cancellationToken).ConfigureAwait(false);
        if (raw.Length == 0)
        {
            return string.Empty;
        }

        var plain = OperatingSystem.IsWindows()
            ? UnprotectWindows(raw)
            : raw;
        return Encoding.UTF8.GetString(plain);
    }

    public ValueTask SetSecretAsync(string key, string value, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(key);
        ArgumentNullException.ThrowIfNull(value);
        cancellationToken.ThrowIfCancellationRequested();

        var path = GetSecretPath(key);
        var plain = Encoding.UTF8.GetBytes(value);
        var payload = OperatingSystem.IsWindows()
            ? ProtectWindows(plain)
            : plain;

        UserFilePermissions.WritePrivateBytesFile(path, payload);
        return ValueTask.CompletedTask;
    }

    public ValueTask DeleteSecretAsync(string key, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(key);
        cancellationToken.ThrowIfCancellationRequested();

        var path = GetSecretPath(key);
        if (File.Exists(path))
        {
            File.Delete(path);
        }

        return ValueTask.CompletedTask;
    }

    private string GetSecretPath(string key)
    {
        var hash = SHA256.HashData(Encoding.UTF8.GetBytes(key));
        return Path.Combine(_vaultDir, $"{Convert.ToHexStringLower(hash)}.sec");
    }

    [SupportedOSPlatform("windows")]
    private static byte[] ProtectWindows(byte[] plainBytes)
        => ProtectedData.Protect(plainBytes, DpapiEntropy, DataProtectionScope.CurrentUser);

    [SupportedOSPlatform("windows")]
    private static byte[] UnprotectWindows(byte[] protectedBytes)
        => ProtectedData.Unprotect(protectedBytes, DpapiEntropy, DataProtectionScope.CurrentUser);
}
