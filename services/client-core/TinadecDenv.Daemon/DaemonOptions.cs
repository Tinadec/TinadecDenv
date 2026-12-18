using System.Globalization;
using System.Security.Cryptography;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Daemon;

public sealed record DaemonOptions
{
    public const string UsageText = """
        Usage: denv-clientd [options]

        Options:
          --tray                 Run with native desktop system tray icon (Windows)
          --headless             Run without tray UI (default)
          --port <port>          Local API listen port (0-65535, default: 48740)
          --data-dir <path>      Local SQLite cache and vault directory
          --inbox-dir <path>     P2P file transfer inbox directory
          --discovery-dir <path> TinadecOffice discovery manifest directory
          --core-url <url>       Override TinadecCore HTTP base URL
          --user-id <id>         Local profile identifier (default: default)
          --token <token>        Override local API bearer token
          -h, --help             Show this help message and exit
        """;

    public bool HelpRequested { get; init; }
    public bool TrayMode { get; init; }
    public bool Headless { get; init; } = true;
    public int Port { get; init; } = LocalApiDefaults.DefaultPort;
    public bool P2pBindLoopbackOnly { get; init; }
    public string UserId { get; init; } = "default";
    public required string DataDir { get; init; }
    public required string InboxDir { get; init; }
    public required string DiscoveryDir { get; init; }
    public string? CoreUrlOverride { get; init; }
    public string BearerToken { get; init; } = GenerateSecureToken();
    public string DeviceId { get; init; } = $"dev_{Environment.MachineName.ToLowerInvariant()}";
    public string ClientKind { get; init; } = ClientKindValues.DesktopAot;

    public static string GenerateSecureToken()
    {
        var bytes = RandomNumberGenerator.GetBytes(32);
        return Convert.ToBase64String(bytes).TrimEnd('=').Replace('+', '-').Replace('/', '_');
    }

    public static bool TryParse(
        string[] args,
        out DaemonOptions? options,
        out bool helpRequested,
        out string? errorMessage)
    {
        try
        {
            options = Parse(args);
            helpRequested = options.HelpRequested;
            errorMessage = null;
            return true;
        }
        catch (Exception ex) when (ex is ArgumentException or FormatException or OverflowException)
        {
            options = null;
            helpRequested = false;
            errorMessage = ex.Message;
            return false;
        }
    }

    public static DaemonOptions Parse(string[] args)
    {
        ArgumentNullException.ThrowIfNull(args);

        var helpRequested = false;
        var trayMode = false;
        var headless = true;
        var port = LocalApiDefaults.DefaultPort;
        string? dataDir = null;
        string? inboxDir = null;
        string? discoveryDir = null;
        string? coreUrl = null;
        var userId = "default";
        string? token = null;

        for (var i = 0; i < args.Length; i++)
        {
            var arg = args[i];
            switch (arg)
            {
                case "--help":
                case "-h":
                    helpRequested = true;
                    break;
                case "--tray":
                    trayMode = true;
                    headless = false;
                    break;
                case "--headless":
                    headless = true;
                    trayMode = false;
                    break;
                case "--port":
                {
                    var rawPort = RequireValue(args, ref i, "--port");
                    if (!int.TryParse(rawPort, NumberStyles.Integer, CultureInfo.InvariantCulture, out port))
                    {
                        throw new ArgumentException($"Invalid port value '{rawPort}'.");
                    }
                    if (port < 0 || port > 65535)
                    {
                        throw new ArgumentOutOfRangeException(nameof(args), $"Invalid port {port}.");
                    }
                    break;
                }
                case "--data-dir":
                    dataDir = Path.GetFullPath(RequireValue(args, ref i, "--data-dir"));
                    break;
                case "--inbox-dir":
                    inboxDir = Path.GetFullPath(RequireValue(args, ref i, "--inbox-dir"));
                    break;
                case "--discovery-dir":
                    discoveryDir = Path.GetFullPath(RequireValue(args, ref i, "--discovery-dir"));
                    break;
                case "--core-url":
                {
                    var rawCoreUrl = RequireValue(args, ref i, "--core-url").Trim().TrimEnd('/');
                    if (!Uri.TryCreate(rawCoreUrl, UriKind.Absolute, out var coreUri) ||
                        (!coreUri.Scheme.Equals("http", StringComparison.OrdinalIgnoreCase) &&
                         !coreUri.Scheme.Equals("https", StringComparison.OrdinalIgnoreCase)))
                    {
                        throw new ArgumentException($"Invalid --core-url '{rawCoreUrl}': expected http:// or https:// absolute URI.");
                    }

                    coreUrl = rawCoreUrl;
                    break;
                }
                case "--user-id":
                    userId = SanitizePathSegment(RequireValue(args, ref i, "--user-id"));
                    break;
                case "--token":
                    token = RequireValue(args, ref i, "--token");
                    if (string.IsNullOrWhiteSpace(token))
                    {
                        throw new ArgumentException("--token cannot be empty.");
                    }
                    break;
                default:
                    throw new ArgumentException($"Unknown CLI argument: '{arg}'.");
            }
        }

        if (helpRequested)
        {
            return new DaemonOptions
            {
                HelpRequested = true,
                TrayMode = trayMode,
                Headless = headless,
                Port = port,
                UserId = userId,
                DataDir = dataDir ?? string.Empty,
                InboxDir = inboxDir ?? string.Empty,
                DiscoveryDir = discoveryDir ?? string.Empty,
                CoreUrlOverride = coreUrl,
                BearerToken = token ?? string.Empty,
            };
        }

        var localAppData = Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData);
        if (string.IsNullOrWhiteSpace(localAppData))
        {
            localAppData = Path.Combine(
                Environment.GetFolderPath(Environment.SpecialFolder.UserProfile),
                ".local",
                "share");
        }

        var resolvedDataDir = dataDir ?? Path.Combine(localAppData, "TinadecDenv", "data", userId);
        var resolvedInboxDir = inboxDir ?? ResolveDefaultInboxDir(dataDir, resolvedDataDir);
        var resolvedDiscoveryDir = discoveryDir ?? ResolveDefaultDiscoveryDir(localAppData);

        return new DaemonOptions
        {
            TrayMode = trayMode,
            Headless = headless,
            Port = port,
            UserId = userId,
            DataDir = resolvedDataDir,
            InboxDir = resolvedInboxDir,
            DiscoveryDir = resolvedDiscoveryDir,
            CoreUrlOverride = coreUrl,
            BearerToken = token ?? GenerateSecureToken(),
        };
    }

    private static string ResolveDefaultInboxDir(string? explicitDataDir, string resolvedDataDir)
    {
        if (!string.IsNullOrEmpty(explicitDataDir))
        {
            return Path.Combine(resolvedDataDir, "p2p-inbox");
        }

        var userProfile = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
        if (!string.IsNullOrWhiteSpace(userProfile))
        {
            return Path.Combine(userProfile, "Downloads", "TinadecDenv");
        }

        return Path.Combine(resolvedDataDir, "p2p-inbox");
    }

    private static string ResolveDefaultDiscoveryDir(string localAppData)
    {
        if (OperatingSystem.IsWindows())
        {
            return Path.Combine(localAppData, "Tinadec", "discovery");
        }

        if (OperatingSystem.IsMacOS())
        {
            return Path.Combine(
                Environment.GetFolderPath(Environment.SpecialFolder.UserProfile),
                "Library",
                "Application Support",
                "Tinadec",
                "discovery");
        }

        var xdgConfig = Environment.GetEnvironmentVariable("XDG_CONFIG_HOME");
        var configRoot = !string.IsNullOrWhiteSpace(xdgConfig)
            ? xdgConfig
            : Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), ".config");
        return Path.Combine(configRoot, "tinadec", "discovery");
    }

    private static string RequireValue(string[] args, ref int index, string flag)
    {
        if (index + 1 >= args.Length)
        {
            throw new ArgumentException($"Missing value for CLI flag '{flag}'.");
        }

        return args[++index];
    }

    private static string SanitizePathSegment(string segment)
    {
        if (string.IsNullOrWhiteSpace(segment))
        {
            return "default";
        }

        var invalid = Path.GetInvalidFileNameChars();
        var chars = segment.ToCharArray();
        for (var i = 0; i < chars.Length; i++)
        {
            if (Array.IndexOf(invalid, chars[i]) >= 0 || chars[i] is '/' or '\\')
            {
                chars[i] = '_';
            }
        }

        var result = new string(chars).Trim('.');
        return string.IsNullOrEmpty(result) ? "default" : result;
    }
}
