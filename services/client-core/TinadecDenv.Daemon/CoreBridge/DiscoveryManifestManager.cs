using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon.Storage;

namespace TinadecDenv.Daemon.CoreBridge;

internal sealed record CoreDiscoveryResolution(
    string? DiscoveryFilePath,
    DiscoveryManifestDto? OfficeManifest,
    string? UserRoot,
    string CoreUrl,
    string? CoreExecutablePath,
    string? OfficeExecutablePath,
    bool Installed);

internal sealed record TerminalDiscoveryResolution(
    string? DiscoveryFilePath,
    DiscoveryManifestDto? TerminalManifest,
    string? TerminalExecutablePath,
    string? NodeUrl,
    bool Installed);

internal sealed class DiscoveryManifestManager
{
    private readonly DaemonOptions _options;

    public DiscoveryManifestManager(DaemonOptions options)
    {
        _options = options ?? throw new ArgumentNullException(nameof(options));
    }

    public string OfficeManifestPath => Path.Combine(_options.DiscoveryDir, "office.json");
    public string TerminalManifestPath => Path.Combine(_options.DiscoveryDir, "terminal.json");
    public string DenvManifestPath => Path.Combine(_options.DiscoveryDir, "denv.json");

    public async Task<CoreDiscoveryResolution> ResolveOfficeAsync(
        string? coreExeOverride = null,
        CancellationToken cancellationToken = default)
    {
        DiscoveryManifestDto? manifest = null;
        string? usedDiscoveryPath = null;
        string? userRoot = null;

        if (File.Exists(OfficeManifestPath))
        {
            try
            {
                var json = await File.ReadAllTextAsync(OfficeManifestPath, cancellationToken).ConfigureAwait(false);
                using var document = JsonDocument.Parse(json);
                var parsed = document.RootElement.Deserialize(DenvJsonContext.Default.DiscoveryManifestDto);
                if (parsed is not null &&
                    string.Equals(parsed.Schema, CoreBridgeConstants.DiscoverySchema, StringComparison.Ordinal))
                {
                    manifest = parsed;
                    usedDiscoveryPath = OfficeManifestPath;
                    if (document.RootElement.TryGetProperty("user_root", out var root) && root.ValueKind == JsonValueKind.String &&
                        root.GetString() is { Length: > 0 } path && Path.IsPathFullyQualified(path))
                        userRoot = path;
                }
            }
            catch (Exception ex) when (ex is IOException or JsonException or UnauthorizedAccessException)
            {
            }
        }

        var coreUrl = _options.CoreUrlOverride
            ?? (!string.IsNullOrWhiteSpace(manifest?.CoreDefaultUrl) &&
                Uri.TryCreate(manifest.CoreDefaultUrl, UriKind.Absolute, out var parsedCoreUri) &&
                parsedCoreUri.Scheme is "http" or "https"
                ? manifest.CoreDefaultUrl.TrimEnd('/')
                : CoreBridgeConstants.DefaultUrl);

        var coreExe = ResolveCoreExecutable(coreExeOverride, manifest);
        var officeExe = ResolveOfficeExecutable(manifest);
        var installed = coreExe is not null || officeExe is not null || manifest is not null;

        return new CoreDiscoveryResolution(
            usedDiscoveryPath,
            manifest,
            userRoot,
            coreUrl,
            coreExe,
            officeExe,
            installed);
    }

    public async Task<TerminalDiscoveryResolution> ResolveTerminalAsync(
        string? terminalExeOverride = null,
        CancellationToken cancellationToken = default)
    {
        DiscoveryManifestDto? manifest = null;
        string? usedDiscoveryPath = null;

        if (File.Exists(TerminalManifestPath))
        {
            try
            {
                var json = await File.ReadAllTextAsync(TerminalManifestPath, cancellationToken).ConfigureAwait(false);
                var parsed = JsonSerializer.Deserialize(json, DenvJsonContext.Default.DiscoveryManifestDto);
                if (parsed is not null &&
                    string.Equals(parsed.Schema, CoreBridgeConstants.DiscoverySchema, StringComparison.Ordinal))
                {
                    manifest = parsed;
                    usedDiscoveryPath = TerminalManifestPath;
                }
            }
            catch (Exception ex) when (ex is IOException or JsonException or UnauthorizedAccessException)
            {
            }
        }

        string? nodeUrl = null;
        var rawUrl = manifest?.DaemonDefaultUrl ?? manifest?.CoreDefaultUrl;
        if (!string.IsNullOrWhiteSpace(rawUrl) &&
            Uri.TryCreate(rawUrl, UriKind.Absolute, out var parsedUri) &&
            parsedUri.Scheme is "http" or "https")
        {
            nodeUrl = rawUrl.TrimEnd('/');
        }

        var terminalExe = ResolveTerminalExecutable(terminalExeOverride, manifest);
        var installed = terminalExe is not null || manifest is not null;

        return new TerminalDiscoveryResolution(
            usedDiscoveryPath,
            manifest,
            terminalExe,
            nodeUrl,
            installed);
    }

    public void WriteDenvManifest(int boundPort)
    {
        var exePath = Environment.ProcessPath;
        var installDir = !string.IsNullOrEmpty(exePath)
            ? Path.GetDirectoryName(exePath) ?? AppContext.BaseDirectory
            : AppContext.BaseDirectory;

        var manifest = new DiscoveryManifestDto
        {
            Schema = CoreBridgeConstants.DiscoverySchema,
            Product = DiscoveryProductValues.TinadecDenv,
            Version = "0.1.0",
            InstallDir = installDir,
            DaemonExecutable = exePath,
            DaemonDefaultUrl = $"http://127.0.0.1:{boundPort}",
            DeepLinkScheme = CoreBridgeConstants.DenvDeepLinkScheme,
            UpdatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
        };

        var json = JsonSerializer.Serialize(manifest, DenvJsonContext.Default.DiscoveryManifestDto);
        UserFilePermissions.WritePrivateTextFile(DenvManifestPath, json);
    }

    private static string? ResolveCoreExecutable(string? overridePath, DiscoveryManifestDto? manifest)
    {
        if (!string.IsNullOrWhiteSpace(overridePath) && File.Exists(overridePath))
        {
            return overridePath;
        }

        if (!string.IsNullOrWhiteSpace(manifest?.CoreExecutable) && File.Exists(manifest.CoreExecutable))
        {
            return manifest.CoreExecutable;
        }

        if (!string.IsNullOrWhiteSpace(manifest?.InstallDir))
        {
            var fromInstall = Path.Combine(manifest.InstallDir, "resources", "runtime", "core", "TinadecCore.Api.exe");
            if (File.Exists(fromInstall))
            {
                return fromInstall;
            }
        }

        foreach (var candidate in GetKnownCoreCandidates())
        {
            if (File.Exists(candidate))
            {
                return candidate;
            }
        }

        return null;
    }

    private static string? ResolveOfficeExecutable(DiscoveryManifestDto? manifest)
    {
        if (!string.IsNullOrWhiteSpace(manifest?.InstallDir))
        {
            var exeName = OperatingSystem.IsWindows() ? "TinadecOffice.exe" : "TinadecOffice";
            var candidate = Path.Combine(manifest.InstallDir, exeName);
            if (File.Exists(candidate))
            {
                return candidate;
            }
        }

        foreach (var candidate in GetKnownOfficeExeCandidates())
        {
            if (File.Exists(candidate))
            {
                return candidate;
            }
        }

        return null;
    }

    private static IEnumerable<string> GetKnownCoreCandidates()
    {
        if (OperatingSystem.IsWindows())
        {
            yield return @"C:\Program Files\TinadecOffice\resources\runtime\core\TinadecCore.Api.exe";
            var localAppData = Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData);
            if (!string.IsNullOrWhiteSpace(localAppData))
            {
                yield return Path.Combine(localAppData, "Programs", "TinadecOffice", "resources", "runtime", "core", "TinadecCore.Api.exe");
            }
        }
        else if (OperatingSystem.IsMacOS())
        {
            yield return "/Applications/TinadecOffice.app/Contents/Resources/runtime/core/TinadecCore.Api";
        }
        else
        {
            yield return "/opt/TinadecOffice/resources/runtime/core/TinadecCore.Api";
        }
    }

    private static IEnumerable<string> GetKnownOfficeExeCandidates()
    {
        if (OperatingSystem.IsWindows())
        {
            yield return @"C:\Program Files\TinadecOffice\TinadecOffice.exe";
            var localAppData = Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData);
            if (!string.IsNullOrWhiteSpace(localAppData))
            {
                yield return Path.Combine(localAppData, "Programs", "TinadecOffice", "TinadecOffice.exe");
            }
        }
        else if (OperatingSystem.IsMacOS())
        {
            yield return "/Applications/TinadecOffice.app/Contents/MacOS/TinadecOffice";
        }
        else
        {
            yield return "/opt/TinadecOffice/TinadecOffice";
        }
    }

    private static string? ResolveTerminalExecutable(string? overridePath, DiscoveryManifestDto? manifest)
    {
        if (!string.IsNullOrWhiteSpace(overridePath) && File.Exists(overridePath))
        {
            return overridePath;
        }

        if (!string.IsNullOrWhiteSpace(manifest?.DaemonExecutable) && File.Exists(manifest.DaemonExecutable))
        {
            return manifest.DaemonExecutable;
        }

        if (!string.IsNullOrWhiteSpace(manifest?.CoreExecutable) && File.Exists(manifest.CoreExecutable))
        {
            return manifest.CoreExecutable;
        }

        if (!string.IsNullOrWhiteSpace(manifest?.InstallDir))
        {
            var exeName = OperatingSystem.IsWindows() ? "tinadec.exe" : "tinadec";
            var candidate = Path.Combine(manifest.InstallDir, exeName);
            if (File.Exists(candidate))
            {
                return candidate;
            }
        }

        foreach (var candidate in GetKnownTerminalCandidates())
        {
            if (File.Exists(candidate))
            {
                return candidate;
            }
        }

        return null;
    }

    private static IEnumerable<string> GetKnownTerminalCandidates()
    {
        if (OperatingSystem.IsWindows())
        {
            yield return @"C:\Program Files\TinadecTerminal\tinadec.exe";
            var localAppData = Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData);
            if (!string.IsNullOrWhiteSpace(localAppData))
            {
                yield return Path.Combine(localAppData, "Programs", "TinadecTerminal", "tinadec.exe");
                yield return Path.Combine(localAppData, "Tinadec", "bin", "tinadec.exe");
            }
        }
        else if (OperatingSystem.IsMacOS())
        {
            yield return "/usr/local/bin/tinadec";
            yield return "/opt/homebrew/bin/tinadec";
            var home = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
            if (!string.IsNullOrWhiteSpace(home))
            {
                yield return Path.Combine(home, ".local", "bin", "tinadec");
            }
        }
        else
        {
            yield return "/usr/local/bin/tinadec";
            yield return "/usr/bin/tinadec";
            var home = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
            if (!string.IsNullOrWhiteSpace(home))
            {
                yield return Path.Combine(home, ".local", "bin", "tinadec");
            }
        }
    }
}
