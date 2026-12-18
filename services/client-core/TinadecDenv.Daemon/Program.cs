using System.Diagnostics;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon;
using TinadecDenv.Daemon.CoreBridge;
using TinadecDenv.Daemon.LocalApi;
using TinadecDenv.Daemon.Network;
using TinadecDenv.Daemon.P2P;
using TinadecDenv.Daemon.Storage;
using TinadecDenv.Daemon.Tray;

if (!DaemonOptions.TryParse(args, out var parsedOptions, out var helpRequested, out var parseError))
{
    Console.Error.WriteLine($"denv-clientd: {parseError}");
    Console.Error.WriteLine("Run 'denv-clientd --help' for usage.");
    return 2;
}

if (helpRequested || parsedOptions is null)
{
    Console.WriteLine(DaemonOptions.UsageText);
    return 0;
}

var options = parsedOptions;
using var shutdownCts = new CancellationTokenSource();

Console.CancelKeyPress += (_, e) =>
{
    e.Cancel = true;
    shutdownCts.Cancel();
};
AppDomain.CurrentDomain.ProcessExit += (_, _) =>
{
    try
    {
        shutdownCts.Cancel();
    }
    catch (ObjectDisposedException)
    {
    }
};

var dbInitializer = new SqliteDbInitializer(options.DataDir);
await dbInitializer.InitializeSchemaAsync(shutdownCts.Token).ConfigureAwait(false);

await using var cacheStore = new SqliteClientCacheStore(dbInitializer);
using var outboxStore = new SqliteOutboxStore(dbInitializer);
var secretVault = new LocalSecretVault(options.DataDir);
var wsHub = new LocalWsHub();

using var sharedHttp = new HttpClient { Timeout = TimeSpan.FromSeconds(30) };
using var proxyHandler = new SocketsHttpHandler
{
    ConnectTimeout = TimeSpan.FromSeconds(3),
};
using var proxyHttp = new HttpClient(proxyHandler)
{
    Timeout = TimeSpan.FromSeconds(4),
};
var discoveryManager = new DiscoveryManifestManager(options);
var coreHttpClient = new CoreHttpClient(sharedHttp);
await using var coreBridge = new CoreBridgeService(
    discoveryManager,
    coreHttpClient,
    wsHub);

await using var channelManager = new ChannelConnectionManager(
    cacheStore,
    outboxStore,
    wsHub,
    options,
    proxyHttp);

var partStore = new FileSystemP2pPartStore(options.DataDir, options.InboxDir);
await using var p2pService = new P2pTransferService(
    cacheStore,
    partStore,
    wsHub,
    options,
    (channelId, signal, ct) => channelManager.SendSignalAsync(channelId, signal, ct),
    (channelId, offer, ct) => channelManager.SendP2pOfferAsync(channelId, offer, ct),
    (channelId, answer, ct) => channelManager.SendP2pAnswerAsync(channelId, answer, ct),
    (channelId, ice, ct) => channelManager.SendP2pIceAsync(channelId, ice, ct));

channelManager.AttachServices(coreBridge, p2pService);

await using var localApi = new LocalApiServer(
    options,
    cacheStore,
    channelManager,
    wsHub,
    p2pService,
    coreBridge,
    discoveryManager,
    proxyHttp);

await localApi.StartAsync(shutdownCts.Token).ConfigureAwait(false);
await channelManager.StartAsync(shutdownCts.Token).ConfigureAwait(false);

await using ITrayHost trayHost = options.TrayMode && OperatingSystem.IsWindows()
    ? new Win32TrayHost()
    : new HeadlessTrayHost();

trayHost.ExitRequested += () => shutdownCts.Cancel();
trayHost.OpenRequested += () =>
{
    try
    {
        if (OperatingSystem.IsWindows() &&
            !ProcessDeepLinkLauncher.IsUrlSchemeRegistered(CoreBridgeConstants.DenvDeepLinkScheme))
        {
            return;
        }

        using var proc = Process.Start(new ProcessStartInfo($"{CoreBridgeConstants.DenvDeepLinkScheme}open")
        {
            UseShellExecute = true,
        });
    }
    catch
    {
    }
};

await trayHost.StartAsync(shutdownCts.Token).ConfigureAwait(false);
trayHost.UpdateStatus($"TinadecDenv (127.0.0.1:{localApi.BoundPort})");

Console.WriteLine($"[denv-clientd] listening on {localApi.BaseUrl} (auth={localApi.AuthFilePath}, mode={(options.TrayMode ? "tray" : "headless")})");
Console.Out.Flush();

try
{
    await Task.Delay(Timeout.InfiniteTimeSpan, shutdownCts.Token).ConfigureAwait(false);
}
catch (OperationCanceledException)
{
}

await localApi.StopAsync(CancellationToken.None).ConfigureAwait(false);
return 0;
