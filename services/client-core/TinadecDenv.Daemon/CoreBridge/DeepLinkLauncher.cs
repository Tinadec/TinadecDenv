using System.ComponentModel;
using System.Diagnostics;
using System.Runtime.Versioning;
using System.Security;
using Microsoft.Win32;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Daemon.CoreBridge;

internal interface IDeepLinkLauncher
{
    Task<OfficeOpenSessionResponse> OpenSessionAsync(
        OfficeOpenSessionRequest request,
        string? officeExecutablePath,
        CancellationToken cancellationToken = default);

    Task<OfficeOpenSessionResponse> OpenSessionAsync(
        OfficeOpenSessionRequest request,
        string? officeExecutablePath,
        string? boardId,
        CancellationToken cancellationToken = default)
        => OpenSessionAsync(request, officeExecutablePath, cancellationToken);
}

internal sealed class ProcessDeepLinkLauncher : IDeepLinkLauncher
{
    private static readonly TimeSpan DefaultLaunchTimeout = TimeSpan.FromSeconds(5);

    private readonly Func<string, bool>? _customSchemeRegistered;
    private readonly Func<ProcessStartInfo, bool> _startProcess;
    private readonly TimeSpan _launchTimeout;

    public ProcessDeepLinkLauncher()
        : this(null, null, null)
    {
    }

    internal ProcessDeepLinkLauncher(
        Func<string, bool>? isSchemeRegistered = null,
        Func<ProcessStartInfo, bool>? startProcess = null,
        TimeSpan? launchTimeout = null)
    {
        _customSchemeRegistered = isSchemeRegistered;
        _startProcess = startProcess ?? StartProcessDetached;
        _launchTimeout = launchTimeout ?? DefaultLaunchTimeout;
    }

    public Task<OfficeOpenSessionResponse> OpenSessionAsync(
        OfficeOpenSessionRequest request,
        string? officeExecutablePath,
        CancellationToken cancellationToken = default)
        => OpenSessionAsync(request, officeExecutablePath, boardId: null, cancellationToken);

    public async Task<OfficeOpenSessionResponse> OpenSessionAsync(
        OfficeOpenSessionRequest request,
        string? officeExecutablePath,
        string? boardId,
        CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(request);
        cancellationToken.ThrowIfCancellationRequested();

        var deepLinkUrl = BuildDeepLinkUrl(request, boardId);
        var canUseShellUri = ShouldAttemptShellUri(deepLinkUrl);
        var hasFallbackExe = !string.IsNullOrWhiteSpace(officeExecutablePath) && File.Exists(officeExecutablePath);
        if (!canUseShellUri && !hasFallbackExe)
        {
            return new OfficeOpenSessionResponse
            {
                Launched = false,
                DeepLinkUrl = deepLinkUrl,
            };
        }

        try
        {
            return await Task.Run(() => LaunchCore(deepLinkUrl, canUseShellUri, hasFallbackExe ? officeExecutablePath : null), CancellationToken.None)
                .WaitAsync(_launchTimeout, cancellationToken)
                .ConfigureAwait(false);
        }
        catch (TimeoutException) when (!cancellationToken.IsCancellationRequested)
        {
            return new OfficeOpenSessionResponse
            {
                Launched = false,
                DeepLinkUrl = deepLinkUrl,
            };
        }
    }

    private bool ShouldAttemptShellUri(string deepLinkUrl)
    {
        if (_customSchemeRegistered is not null)
        {
            return _customSchemeRegistered(deepLinkUrl);
        }

        return !OperatingSystem.IsWindows() || IsUrlSchemeRegistered(deepLinkUrl);
    }

    private OfficeOpenSessionResponse LaunchCore(string deepLinkUrl, bool canUseShellUri, string? officeExecutablePath)
    {
        if (canUseShellUri && TryStartShellUri(deepLinkUrl))
        {
            return new OfficeOpenSessionResponse
            {
                Launched = true,
                DeepLinkUrl = deepLinkUrl,
            };
        }

        if (!string.IsNullOrWhiteSpace(officeExecutablePath) && File.Exists(officeExecutablePath))
        {
            var fallbackPsi = new ProcessStartInfo(officeExecutablePath)
            {
                UseShellExecute = false,
            };
            fallbackPsi.ArgumentList.Add(deepLinkUrl);
            if (TryStartProcess(fallbackPsi))
            {
                return new OfficeOpenSessionResponse
                {
                    Launched = true,
                    DeepLinkUrl = deepLinkUrl,
                };
            }
        }

        return new OfficeOpenSessionResponse
        {
            Launched = false,
            DeepLinkUrl = deepLinkUrl,
        };
    }

    private bool TryStartShellUri(string uri)
    {
        var psi = new ProcessStartInfo(uri)
        {
            UseShellExecute = true,
        };
        return TryStartProcess(psi);
    }

    private bool TryStartProcess(ProcessStartInfo psi)
    {
        try
        {
            return _startProcess(psi);
        }
        catch (Exception ex) when (ex is Win32Exception or InvalidOperationException or PlatformNotSupportedException)
        {
            return false;
        }
    }

    private static bool StartProcessDetached(ProcessStartInfo psi)
    {
        using var proc = Process.Start(psi);
        return psi.UseShellExecute || proc is not null;
    }

    internal static bool IsUrlSchemeRegistered(string urlOrScheme)
    {
        if (string.IsNullOrWhiteSpace(urlOrScheme))
        {
            return false;
        }

        string? scheme;
        if (Uri.TryCreate(urlOrScheme, UriKind.Absolute, out var uri))
        {
            scheme = uri.Scheme;
        }
        else
        {
            var trimmed = urlOrScheme.Trim();
            var colonIndex = trimmed.IndexOf(':');
            scheme = colonIndex >= 0 ? trimmed[..colonIndex] : trimmed;
        }

        if (string.IsNullOrWhiteSpace(scheme) || !IsValidUriScheme(scheme))
        {
            return false;
        }

        if (!OperatingSystem.IsWindows())
        {
            return false;
        }

        return IsWindowsUrlSchemeRegistered(scheme);
    }

    private static bool IsValidUriScheme(string scheme)
    {
        if (scheme.Length == 0 || !IsAsciiLetter(scheme[0]))
        {
            return false;
        }

        for (var i = 1; i < scheme.Length; i++)
        {
            var ch = scheme[i];
            if (!IsAsciiLetter(ch) && !char.IsAsciiDigit(ch) && ch is not ('+' or '-' or '.'))
            {
                return false;
            }
        }

        return true;
    }

    private static bool IsAsciiLetter(char ch)
        => ch is (>= 'a' and <= 'z') or (>= 'A' and <= 'Z');

    [SupportedOSPlatform("windows")]
    private static bool IsWindowsUrlSchemeRegistered(string scheme)
    {
        try
        {
            using var hkcuKey = Registry.CurrentUser.OpenSubKey($@"Software\Classes\{scheme}", writable: false);
            if (HasValidUrlProtocolHandler(hkcuKey))
            {
                return true;
            }

            using var hkcrKey = Registry.ClassesRoot.OpenSubKey(scheme, writable: false);
            return HasValidUrlProtocolHandler(hkcrKey);
        }
        catch (Exception ex) when (ex is SecurityException or UnauthorizedAccessException or IOException)
        {
            return false;
        }
    }

    [SupportedOSPlatform("windows")]
    private static bool HasValidUrlProtocolHandler(RegistryKey? key)
    {
        if (key is null || key.GetValue("URL Protocol") is null)
        {
            return false;
        }

        using var commandKey = key.OpenSubKey(@"shell\open\command", writable: false);
        return commandKey?.GetValue(null) is string cmd && !string.IsNullOrWhiteSpace(cmd);
    }

    public static string BuildDeepLinkUrl(OfficeOpenSessionRequest request, string? boardId = null)
    {
        ArgumentNullException.ThrowIfNull(request);
        return BuildDeepLinkUrl(request.SessionId, request.RunId, boardId);
    }

    public static string BuildDeepLinkUrl(string? sessionId, string? runId, string? boardId)
    {
        var queryParts = new List<string>(3);
        if (!string.IsNullOrWhiteSpace(sessionId))
        {
            queryParts.Add($"sessionId={Uri.EscapeDataString(sessionId)}");
        }

        if (!string.IsNullOrWhiteSpace(runId))
        {
            queryParts.Add($"runId={Uri.EscapeDataString(runId)}");
        }

        if (!string.IsNullOrWhiteSpace(boardId))
        {
            queryParts.Add($"boardId={Uri.EscapeDataString(boardId)}");
        }

        var query = queryParts.Count > 0 ? "?" + string.Join("&", queryParts) : string.Empty;
        return $"{CoreBridgeConstants.OfficeDeepLinkScheme}open{query}";
    }
}
