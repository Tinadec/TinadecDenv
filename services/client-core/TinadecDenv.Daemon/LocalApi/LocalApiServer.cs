using System.Net;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using Microsoft.AspNetCore.Hosting.Server;
using Microsoft.AspNetCore.Hosting.Server.Features;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon.CoreBridge;
using TinadecDenv.Daemon.Network;
using TinadecDenv.Daemon.P2P;
using TinadecDenv.Daemon.Storage;

namespace TinadecDenv.Daemon.LocalApi;

internal sealed class LocalApiServer : IAsyncDisposable
{
    private readonly WebApplication _app;
    private readonly DaemonOptions _options;
    private readonly DiscoveryManifestManager _discovery;
    private readonly HttpClient _proxyHttpClient;
    private readonly bool _ownsProxyHttpClient;
    private int _boundPort;

    public LocalApiServer(
        DaemonOptions options,
        SqliteClientCacheStore cacheStore,
        ChannelConnectionManager channelManager,
        LocalWsHub wsHub,
        P2pTransferService p2pService,
        CoreBridgeService coreBridge,
        DiscoveryManifestManager discovery,
        HttpClient? proxyHttpClient = null)
    {
        _options = options ?? throw new ArgumentNullException(nameof(options));
        _discovery = discovery ?? throw new ArgumentNullException(nameof(discovery));
        _ownsProxyHttpClient = proxyHttpClient is null;
        _proxyHttpClient = proxyHttpClient ?? new HttpClient(new SocketsHttpHandler
        {
            ConnectTimeout = TimeSpan.FromSeconds(3),
        })
        {
            Timeout = TimeSpan.FromSeconds(4),
        };
        _boundPort = options.Port;

        var builder = WebApplication.CreateSlimBuilder(new WebApplicationOptions
        {
            Args = [],
            ContentRootPath = options.DataDir,
        });

        builder.Logging.ClearProviders();
        builder.WebHost.ConfigureKestrel(kestrel =>
        {
            kestrel.Listen(IPAddress.Loopback, options.Port);
        });

        builder.Services.ConfigureHttpJsonOptions(json =>
        {
            json.SerializerOptions.TypeInfoResolverChain.Insert(0, DenvJsonContext.Default);
            json.SerializerOptions.TypeInfoResolverChain.Insert(1, DaemonJsonContext.Default);
        });

        _app = builder.Build();
        _app.UseWebSockets();

        var expectedTokenBytes = Encoding.UTF8.GetBytes(options.BearerToken);
        _app.Use(async (ctx, next) =>
        {
            if (RequiresAuth(ctx.Request.Path) && !IsAuthorized(ctx, expectedTokenBytes))
            {
                await LocalApiEndpoints.WriteProblemAsync(
                    ctx,
                    HttpStatusCode.Unauthorized,
                    "unauthorized",
                    "Missing or invalid local API bearer token.").ConfigureAwait(false);
                return;
            }

            await next(ctx).ConfigureAwait(false);
        });

        LocalApiEndpoints.Map(
            _app,
            options,
            cacheStore,
            channelManager,
            wsHub,
            p2pService,
            coreBridge,
            _proxyHttpClient,
            () => _boundPort);
    }

    public int BoundPort => _boundPort;
    public string BaseUrl => $"http://127.0.0.1:{_boundPort}";
    public string AuthFilePath => Path.Combine(_options.DataDir, "local-api.json");

    public async Task StartAsync(CancellationToken cancellationToken = default)
    {
        await _app.StartAsync(cancellationToken).ConfigureAwait(false);
        _boundPort = ResolveBoundPort();

        var authInfo = new LocalApiAuthInfo
        {
            Port = _boundPort,
            Token = _options.BearerToken,
            Pid = Environment.ProcessId,
            StartedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
            DataDir = _options.DataDir,
            InboxDir = _options.InboxDir,
        };

        var authJson = JsonSerializer.Serialize(authInfo, DaemonJsonContext.Default.LocalApiAuthInfo);
        UserFilePermissions.WritePrivateTextFile(AuthFilePath, authJson);
        _discovery.WriteDenvManifest(_boundPort);
    }

    public async Task StopAsync(CancellationToken cancellationToken = default)
    {
        await _app.StopAsync(cancellationToken).ConfigureAwait(false);
    }

    private int ResolveBoundPort()
    {
        var server = _app.Services.GetService<IServer>();
        var addresses = server?.Features.Get<IServerAddressesFeature>()?.Addresses;
        if (addresses is not null)
        {
            foreach (var addr in addresses)
            {
                if (Uri.TryCreate(addr, UriKind.Absolute, out var uri) && uri.Port > 0)
                {
                    return uri.Port;
                }
            }
        }

        return _options.Port;
    }

    private static bool RequiresAuth(PathString path)
    {
        return path.StartsWithSegments("/api/v1", StringComparison.OrdinalIgnoreCase) ||
               path.StartsWithSegments("/local/v1", StringComparison.OrdinalIgnoreCase) ||
               path.StartsWithSegments("/local/ws", StringComparison.OrdinalIgnoreCase);
    }

    private static bool IsAuthorized(HttpContext ctx, byte[] expectedTokenBytes)
    {
        var authHeader = ctx.Request.Headers.Authorization.ToString();
        if (authHeader.StartsWith("Bearer ", StringComparison.OrdinalIgnoreCase))
        {
            var candidate = authHeader["Bearer ".Length..].Trim();
            if (FixedEqualsUtf8(candidate, expectedTokenBytes))
            {
                return true;
            }
        }

        if (ctx.Request.Path.StartsWithSegments("/local/ws", StringComparison.OrdinalIgnoreCase))
        {
            if (ctx.Request.Query.TryGetValue("token", out var queryToken) &&
                FixedEqualsUtf8(queryToken.ToString(), expectedTokenBytes))
            {
                return true;
            }

            foreach (var proto in ctx.WebSockets.WebSocketRequestedProtocols)
            {
                if (proto.StartsWith("bearer.", StringComparison.OrdinalIgnoreCase) &&
                    FixedEqualsUtf8(proto["bearer.".Length..], expectedTokenBytes))
                {
                    return true;
                }

                if (proto.StartsWith("Bearer ", StringComparison.OrdinalIgnoreCase) &&
                    FixedEqualsUtf8(proto["Bearer ".Length..].Trim(), expectedTokenBytes))
                {
                    return true;
                }
            }
        }

        return false;
    }

    private static bool FixedEqualsUtf8(string candidate, byte[] expectedBytes)
    {
        if (string.IsNullOrEmpty(candidate))
        {
            return false;
        }

        var candidateBytes = Encoding.UTF8.GetBytes(candidate);
        return candidateBytes.Length == expectedBytes.Length &&
               CryptographicOperations.FixedTimeEquals(candidateBytes, expectedBytes);
    }

    public async ValueTask DisposeAsync()
    {
        await _app.DisposeAsync().ConfigureAwait(false);
        if (_ownsProxyHttpClient)
        {
            _proxyHttpClient.Dispose();
        }
    }
}
