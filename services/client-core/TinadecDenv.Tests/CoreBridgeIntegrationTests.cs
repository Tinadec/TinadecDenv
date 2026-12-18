using System.Net;
using System.Text.Json;
using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Hosting.Server;
using Microsoft.AspNetCore.Hosting.Server.Features;
using Microsoft.AspNetCore.Http;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Logging;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon;
using TinadecDenv.Daemon.CoreBridge;
using TinadecDenv.Daemon.Network;

namespace TinadecDenv.Tests;

public sealed class CoreBridgeIntegrationTests
{
    private static string CreateTempDir()
    {
        var dir = Path.Combine(Path.GetTempPath(), $"denv_corebridge_test_{Guid.NewGuid():N}");
        Directory.CreateDirectory(dir);
        return dir;
    }

    private static void TryDeleteDir(string dir)
    {
        try
        {
            if (Directory.Exists(dir))
            {
                Directory.Delete(dir, recursive: true);
            }
        }
        catch
        {
        }
    }

    private sealed class FakeManagedCoreProcess : IManagedCoreProcess
    {
        public int Pid { get; init; } = 99999;
        public bool HasExited { get; set; }
        public bool Killed { get; private set; }

        public void KillEntireTree()
        {
            Killed = true;
            HasExited = true;
        }

        public void Dispose() { }
    }

    private sealed class FakeCoreProcessStarter : ICoreProcessStarter
    {
        public FakeManagedCoreProcess? LastStarted { get; private set; }
        public FakeManagedCoreProcess? LastStartedTerminal { get; private set; }
        public int StartCount { get; private set; }
        public int TerminalStartCount { get; private set; }
        public IReadOnlyList<string>? LastTerminalArgs { get; private set; }
        public string? LastHostControlToken { get; private set; }
        public Action? OnStart { get; init; }
        public Action<TerminalWakeOptions>? OnStartTerminal { get; init; }
        public bool TerminalExitsImmediately { get; set; }

        public IManagedCoreProcess Start(string executablePath, string coreUrl, string? hostControlToken = null)
        {
            StartCount++;
            LastHostControlToken = hostControlToken;
            OnStart?.Invoke();
            LastStarted = new FakeManagedCoreProcess { Pid = 40000 + StartCount };
            return LastStarted;
        }

        public IManagedCoreProcess StartTerminal(string executablePath, TerminalWakeOptions options)
        {
            TerminalStartCount++;
            LastTerminalArgs = options.BuildCliArguments();
            OnStartTerminal?.Invoke(options);
            LastStartedTerminal = new FakeManagedCoreProcess
            {
                Pid = 50000 + TerminalStartCount,
                HasExited = TerminalExitsImmediately,
            };
            return LastStartedTerminal;
        }
    }

    [Fact]
    public async Task CoreBridge_EnsureCoreReady_WakesSilently_ReportsStatus_AndReclaimsWhenNoGuiConnected()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var fakeExePath = Path.Combine(dataDir, "TinadecCore.Api.exe");
            await File.WriteAllTextAsync(fakeExePath, "stub");

            var coreReady = false;
            string? capturedHostToken = null;

            var coreBuilder = WebApplication.CreateSlimBuilder();
            coreBuilder.Logging.ClearProviders();
            coreBuilder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var coreApp = coreBuilder.Build();

            coreApp.MapMethods(ApiRoute.CoreHealth, ["GET"], async ctx =>
            {
                if (!coreReady)
                {
                    ctx.Response.StatusCode = 503;
                    return;
                }

                ctx.Response.ContentType = "application/json";
                await JsonSerializer.SerializeAsync(ctx.Response.Body, new CoreHealthResponse
                {
                    Name = "tinadec-core",
                    Status = "ok",
                    Version = "0.2.0",
                    Time = DateTimeOffset.UtcNow.ToString("O"),
                }, DenvJsonContext.Default.CoreHealthResponse);
            });

            coreApp.MapMethods(ApiRoute.CoreReadiness, ["GET"], async ctx =>
            {
                if (!coreReady)
                {
                    ctx.Response.StatusCode = 503;
                    return;
                }

                capturedHostToken = ctx.Request.Headers["X-Tinadec-Host-Control"].ToString();
                ctx.Response.ContentType = "application/json";
                await JsonSerializer.SerializeAsync(ctx.Response.Body, new CoreReadinessReceipt
                {
                    Status = CoreReadinessStatusValues.Ready,
                    CheckedAt = DateTimeOffset.UtcNow.ToString("O"),
                    Items = [],
                }, DenvJsonContext.Default.CoreReadinessReceipt);
            });

            coreApp.MapMethods(ApiRoute.CoreAgents, ["GET"], async ctx =>
            {
                ctx.Response.ContentType = "application/json";
                await ctx.Response.WriteAsync("[{\"id\":\"11111111-1111-1111-1111-111111111111\",\"slug\":\"coder\",\"display_name\":\"Coder\",\"layer\":\"execution\",\"role\":\"worker\",\"source_kind\":\"builtin\",\"source_key\":\"coder\",\"managed\":true,\"writable\":false,\"enabled\":true,\"status\":\"active\",\"revision\":1,\"version\":1,\"updated_at\":\"2026-11-27T00:00:00Z\",\"pack_managed\":false,\"pack_disabled\":false}]");
            });

            await coreApp.StartAsync();
            var coreUrl = coreApp.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var officeManifest = new DiscoveryManifestDto
            {
                Schema = CoreBridgeConstants.DiscoverySchema,
                Product = DiscoveryProductValues.TinadecOffice,
                Version = "0.2.0",
                InstallDir = dataDir,
                CoreExecutable = fakeExePath,
                CoreDefaultUrl = coreUrl,
                DeepLinkScheme = CoreBridgeConstants.OfficeDeepLinkScheme,
                UpdatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
            };
            await File.WriteAllTextAsync(
                Path.Combine(discDir, "office.json"),
                JsonSerializer.Serialize(officeManifest, DenvJsonContext.Default.DiscoveryManifestDto));

            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]);
            var wsHub = new LocalWsHub();
            using var http = new HttpClient { Timeout = TimeSpan.FromSeconds(10) };

            var starter = new FakeCoreProcessStarter
            {
                OnStart = () => coreReady = true,
            };

            var bridgeOpts = new CoreBridgeOptions
            {
                ReadinessTimeout = TimeSpan.FromSeconds(5),
                ReadinessPollInterval = TimeSpan.FromMilliseconds(25),
                IdleReclaimDelay = TimeSpan.FromMilliseconds(150),
                CoreExecutableOverride = fakeExePath,
            };

            await using var bridge = new CoreBridgeService(
                new DiscoveryManifestManager(options),
                new CoreHttpClient(http),
                wsHub,
                bridgeOpts,
                starter);

            var resolvedUrl = await bridge.EnsureCoreReadyAsync();
            Assert.Equal(coreUrl, resolvedUrl);
            Assert.Equal(1, starter.StartCount);
            Assert.True(bridge.OwnsCoreProcess);
            Assert.False(string.IsNullOrWhiteSpace(starter.LastHostControlToken));
            Assert.Equal(starter.LastHostControlToken, capturedHostToken);

            // Second call reuses already-ready instance without spawning a duplicate process
            var resolvedAgain = await bridge.EnsureCoreReadyAsync();
            Assert.Equal(coreUrl, resolvedAgain);
            Assert.Equal(1, starter.StartCount);

            var officeStatus = await bridge.GetOfficeStatusAsync();
            Assert.True(officeStatus.Installed);
            Assert.True(officeStatus.CoreRunning);
            Assert.Equal("0.2.0", officeStatus.Version);
            Assert.Equal(CoreReadinessStatusValues.Ready, officeStatus.ReadinessStatus);
            Assert.Equal(1, officeStatus.AgentCount);

            // No GUI connected -> idle reclaim kills owned TinadecCore process
            var reclaimDeadline = DateTime.UtcNow.AddSeconds(3);
            while (DateTime.UtcNow < reclaimDeadline && bridge.OwnsCoreProcess)
            {
                await Task.Delay(30);
            }

            Assert.False(bridge.OwnsCoreProcess);
            Assert.True(starter.LastStarted!.Killed);

            await coreApp.StopAsync();
            await coreApp.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task CoreBridge_EnsureTerminalReady_SupportsHandAndBrainProfiles_DiscoveryAndIdleReclaim()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var fakeTermExe = Path.Combine(dataDir, OperatingSystem.IsWindows() ? "tinadec.exe" : "tinadec");
            await File.WriteAllTextAsync(fakeTermExe, "stub");

            var terminalHealthy = false;
            var termBuilder = WebApplication.CreateSlimBuilder();
            termBuilder.Logging.ClearProviders();
            termBuilder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var termApp = termBuilder.Build();
            termApp.MapMethods("/health", ["GET"], ctx =>
            {
                ctx.Response.StatusCode = terminalHealthy ? 200 : 503;
                return Task.CompletedTask;
            });
            await termApp.StartAsync();
            var termUrl = termApp.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var terminalManifest = new DiscoveryManifestDto
            {
                Schema = CoreBridgeConstants.DiscoverySchema,
                Product = "TinadecTerminal",
                Version = "0.3.0",
                InstallDir = dataDir,
                DaemonExecutable = fakeTermExe,
                DaemonDefaultUrl = termUrl,
                DeepLinkScheme = CoreBridgeConstants.DenvDeepLinkScheme,
                UpdatedAt = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds(),
            };
            await File.WriteAllTextAsync(
                Path.Combine(discDir, "terminal.json"),
                JsonSerializer.Serialize(terminalManifest, DenvJsonContext.Default.DiscoveryManifestDto));

            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]);
            var wsHub = new LocalWsHub();
            using var http = new HttpClient { Timeout = TimeSpan.FromSeconds(5) };

            var starter = new FakeCoreProcessStarter
            {
                OnStartTerminal = _ => terminalHealthy = true,
            };

            await using var bridge = new CoreBridgeService(
                new DiscoveryManifestManager(options),
                new CoreHttpClient(http),
                wsHub,
                new CoreBridgeOptions
                {
                    ReadinessTimeout = TimeSpan.FromSeconds(3),
                    ReadinessPollInterval = TimeSpan.FromMilliseconds(25),
                    TerminalStartupGraceDelay = TimeSpan.FromMilliseconds(10),
                    IdleReclaimDelay = TimeSpan.FromMilliseconds(150),
                },
                starter);

            // 1. Wake TinadecTerminal in --hand profile with join code
            var handStatus = await bridge.EnsureTerminalReadyAsync(
                TerminalProfile.Hand,
                new TerminalWakeOptions { JoinCode = "JOIN-42", ServerUrl = "https://denv.local" });

            Assert.True(handStatus.Installed);
            Assert.True(handStatus.Running);
            Assert.True(handStatus.ManagedByDaemon);
            Assert.Equal("hand", handStatus.Profile);
            Assert.Equal("0.3.0", handStatus.Version);
            Assert.Equal(["join", "JOIN-42", "--hand", "--server", "https://denv.local"], starter.LastTerminalArgs);
            Assert.True(bridge.OwnsTerminalProcess);
            Assert.Equal(TerminalProfile.Hand, bridge.ActiveTerminalProfile);
            var handProc = starter.LastStartedTerminal!;

            // 2. Switching to --brain cleanly replaces --hand child with --brain
            var brainStatus = await bridge.EnsureTerminalReadyAsync(
                TerminalProfile.Brain,
                new TerminalWakeOptions { WorkspacePath = dataDir, Offline = true });

            Assert.True(handProc.Killed);
            Assert.True(brainStatus.Running);
            Assert.True(brainStatus.ManagedByDaemon);
            Assert.Equal("brain", brainStatus.Profile);
            Assert.Equal(["node", "--brain", "--workspace", dataDir, "--offline"], starter.LastTerminalArgs);
            Assert.Equal(2, starter.TerminalStartCount);
            var brainProc = starter.LastStartedTerminal!;

            var queried = await bridge.GetTerminalStatusAsync();
            Assert.True(queried.Running);
            Assert.Equal("brain", queried.Profile);
            Assert.Equal(brainProc.Pid, queried.Pid);

            // 3. Idle reclaim kills daemon-spawned TinadecTerminal when no GUI is attached
            var deadline = DateTime.UtcNow.AddSeconds(3);
            while (DateTime.UtcNow < deadline && bridge.OwnsTerminalProcess)
            {
                await Task.Delay(30);
            }

            Assert.False(bridge.OwnsTerminalProcess);
            Assert.True(brainProc.Killed);

            await termApp.StopAsync();
            await termApp.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task CoreBridge_IdleReclaim_PreservesSpawnedProcessesWhileGuiConnected_AndReclaimsAfterDisconnect()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var fakeTermExe = Path.Combine(dataDir, OperatingSystem.IsWindows() ? "tinadec.exe" : "tinadec");
            await File.WriteAllTextAsync(fakeTermExe, "stub");

            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]);
            var wsHub = new LocalWsHub();
            using var http = new HttpClient { Timeout = TimeSpan.FromSeconds(2) };
            var starter = new FakeCoreProcessStarter();

            var externalGuiConnected = true;
            await using var bridge = new CoreBridgeService(
                new DiscoveryManifestManager(options),
                new CoreHttpClient(http),
                wsHub,
                new CoreBridgeOptions
                {
                    TerminalStartupGraceDelay = TimeSpan.FromMilliseconds(10),
                    IdleReclaimDelay = TimeSpan.FromMilliseconds(100),
                    TerminalExecutableOverride = fakeTermExe,
                },
                starter,
                externalGuiConnectedProbe: _ => Task.FromResult(externalGuiConnected));

            // Connect a local WS GUI subscriber as well
            var (subId, _) = wsHub.Subscribe();

            await bridge.EnsureTerminalReadyAsync(TerminalProfile.Hand);
            Assert.True(bridge.OwnsTerminalProcess);
            var spawned = starter.LastStartedTerminal!;

            // Wait well past IdleReclaimDelay while GUI is connected -> must NOT reclaim
            await Task.Delay(250);
            Assert.True(bridge.OwnsTerminalProcess);
            Assert.False(spawned.Killed);

            // Disconnect external GUI probe, still keeping WS GUI connected -> must NOT reclaim
            externalGuiConnected = false;
            await Task.Delay(200);
            Assert.True(bridge.OwnsTerminalProcess);
            Assert.False(spawned.Killed);

            // Disconnect WS GUI subscriber -> must reclaim once idle window elapses
            wsHub.Unsubscribe(subId);
            var deadline = DateTime.UtcNow.AddSeconds(3);
            while (DateTime.UtcNow < deadline && bridge.OwnsTerminalProcess)
            {
                await Task.Delay(30);
            }

            Assert.False(bridge.OwnsTerminalProcess);
            Assert.True(spawned.Killed);
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task CoreBridge_BootTimeout_CleansUpSpawnedProcess_AndExternalCoreIsNeverReclaimed()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var fakeExePath = Path.Combine(dataDir, "TinadecCore.Api.exe");
            await File.WriteAllTextAsync(fakeExePath, "stub");

            // 1. Boot timeout when Core never becomes healthy -> throws TimeoutException & cleans up child
            var options = DaemonOptions.Parse([
                "--headless", "--port", "0",
                "--data-dir", dataDir,
                "--discovery-dir", discDir,
                "--core-url", "http://127.0.0.1:1",
            ]);
            var wsHub = new LocalWsHub();
            using var http = new HttpClient { Timeout = TimeSpan.FromMilliseconds(200) };

            var starter = new FakeCoreProcessStarter();
            await using var failBridge = new CoreBridgeService(
                new DiscoveryManifestManager(options),
                new CoreHttpClient(http),
                wsHub,
                new CoreBridgeOptions
                {
                    ReadinessTimeout = TimeSpan.FromMilliseconds(150),
                    ReadinessPollInterval = TimeSpan.FromMilliseconds(30),
                    CoreExecutableOverride = fakeExePath,
                },
                starter);

            var timeoutEx = await Assert.ThrowsAsync<TimeoutException>(() => failBridge.EnsureCoreReadyAsync());
            Assert.Contains("worker_boot_failed", timeoutEx.Message, StringComparison.Ordinal);
            Assert.True(starter.LastStarted!.Killed);
            Assert.False(failBridge.OwnsCoreProcess);

            // 2. Externally running Core is reused and NEVER killed on idle reclaim
            var extBuilder = WebApplication.CreateSlimBuilder();
            extBuilder.Logging.ClearProviders();
            extBuilder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var extApp = extBuilder.Build();
            extApp.MapMethods(ApiRoute.CoreHealth, ["GET"], async ctx =>
            {
                ctx.Response.ContentType = "application/json";
                await JsonSerializer.SerializeAsync(ctx.Response.Body, new CoreHealthResponse
                {
                    Name = "tinadec-core",
                    Status = "ok",
                    Version = "0.1.0",
                    Time = DateTimeOffset.UtcNow.ToString("O"),
                }, DenvJsonContext.Default.CoreHealthResponse);
            });
            extApp.MapMethods(ApiRoute.CoreReadiness, ["GET"], async ctx =>
            {
                ctx.Response.ContentType = "application/json";
                await JsonSerializer.SerializeAsync(ctx.Response.Body, new CoreReadinessReceipt
                {
                    Status = CoreReadinessStatusValues.Ready,
                    CheckedAt = DateTimeOffset.UtcNow.ToString("O"),
                    Items = [],
                }, DenvJsonContext.Default.CoreReadinessReceipt);
            });
            await extApp.StartAsync();
            var extUrl = extApp.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var extOptions = options with { CoreUrlOverride = extUrl };
            var extStarter = new FakeCoreProcessStarter();
            await using var extBridge = new CoreBridgeService(
                new DiscoveryManifestManager(extOptions),
                new CoreHttpClient(http),
                wsHub,
                new CoreBridgeOptions { IdleReclaimDelay = TimeSpan.FromMilliseconds(50) },
                extStarter);

            var resolved = await extBridge.EnsureCoreReadyAsync();
            Assert.Equal(extUrl, resolved);
            Assert.Equal(0, extStarter.StartCount);
            Assert.False(extBridge.OwnsCoreProcess);
            await Task.Delay(120);
            Assert.False(extBridge.OwnsCoreProcess);

            await extApp.StopAsync();
            await extApp.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task CoreBridge_OptionalLivePort48731Probe_SkipsGracefullyIfUnreachable()
    {
        using var http = new HttpClient { Timeout = TimeSpan.FromMilliseconds(400) };
        var client = new CoreHttpClient(http);
        var health = await client.TryGetHealthAsync(CoreBridgeConstants.DefaultUrl);
        if (health is null)
        {
            return;
        }

        Assert.Equal("tinadec-core", health.Name);
        Assert.Equal("ok", health.Status);
        var readiness = await client.TryGetReadinessAsync(CoreBridgeConstants.DefaultUrl);
        if (readiness is not null)
        {
            Assert.True(CoreReadinessStatusValues.IsValid(readiness.Status));
        }
    }

    [Fact]
    public async Task CoreBridge_GetOfficeStatus_DegradesCleanly_WhenAgentsReturnsUnexpectedJson()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var builder = WebApplication.CreateSlimBuilder();
            builder.Logging.ClearProviders();
            builder.WebHost.ConfigureKestrel(k => k.Listen(IPAddress.Loopback, 0));
            var coreApp = builder.Build();

            coreApp.MapMethods(ApiRoute.CoreHealth, ["GET"], async ctx =>
            {
                ctx.Response.ContentType = "application/json";
                await JsonSerializer.SerializeAsync(ctx.Response.Body, new CoreHealthResponse
                {
                    Name = "tinadec-core",
                    Status = "ok",
                    Version = "0.1.0",
                    Time = DateTimeOffset.UtcNow.ToString("O"),
                }, DenvJsonContext.Default.CoreHealthResponse);
            });

            coreApp.MapMethods(ApiRoute.CoreReadiness, ["GET"], async ctx =>
            {
                ctx.Response.ContentType = "application/json";
                await JsonSerializer.SerializeAsync(ctx.Response.Body, new CoreReadinessReceipt
                {
                    Status = CoreReadinessStatusValues.Ready,
                    CheckedAt = DateTimeOffset.UtcNow.ToString("O"),
                    Items = [],
                }, DenvJsonContext.Default.CoreReadinessReceipt);
            });

            coreApp.MapMethods(ApiRoute.CoreAgents, ["GET"], async ctx =>
            {
                ctx.Response.StatusCode = 200;
                ctx.Response.ContentType = "application/json";
                await ctx.Response.WriteAsync("[{\"id\":\"a1\"}]");
            });

            await coreApp.StartAsync();
            var coreUrl = coreApp.Services.GetRequiredService<IServer>().Features.Get<IServerAddressesFeature>()!.Addresses.First();

            var options = DaemonOptions.Parse([
                "--headless", "--port", "0",
                "--data-dir", dataDir,
                "--discovery-dir", discDir,
                "--core-url", coreUrl,
            ]);
            var wsHub = new LocalWsHub();
            using var http = new HttpClient { Timeout = TimeSpan.FromSeconds(5) };

            await using var bridge = new CoreBridgeService(
                new DiscoveryManifestManager(options),
                new CoreHttpClient(http),
                wsHub);

            var status = await bridge.GetOfficeStatusAsync();
            Assert.True(status.CoreRunning);
            Assert.Equal(CoreReadinessStatusValues.Ready, status.ReadinessStatus);
            Assert.Null(status.AgentCount);

            await coreApp.StopAsync();
            await coreApp.DisposeAsync();
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task CoreBridge_OpenSessionAndBoard_SupportsSessionIdAndBoardIdDeepLinks()
    {
        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var launchedUrls = new List<string>();
            var launcher = new ProcessDeepLinkLauncher(
                isSchemeRegistered: _ => true,
                startProcess: psi =>
                {
                    launchedUrls.Add(psi.FileName);
                    return true;
                });

            var options = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]);
            await using var bridge = new CoreBridgeService(
                new DiscoveryManifestManager(options),
                new CoreHttpClient(new HttpClient()),
                new LocalWsHub(),
                deepLinkLauncher: launcher);

            var boardOnly = await bridge.OpenBoardAsync("brd_canvas_42");
            Assert.True(boardOnly.Launched);
            Assert.Equal("tinadec-office://open?boardId=brd_canvas_42", boardOnly.DeepLinkUrl);

            var sessionAndBoard = await bridge.OpenSessionAsync(
                new OfficeOpenSessionRequest { SessionId = "ses_1", RunId = "run_2" },
                boardId: "brd_99");
            Assert.True(sessionAndBoard.Launched);
            Assert.Equal("tinadec-office://open?sessionId=ses_1&runId=run_2&boardId=brd_99", sessionAndBoard.DeepLinkUrl);

            Assert.Equal(
                ["tinadec-office://open?boardId=brd_canvas_42", "tinadec-office://open?sessionId=ses_1&runId=run_2&boardId=brd_99"],
                launchedUrls);
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }

    [Fact]
    public async Task ProcessDeepLinkLauncher_UnregisteredScheme_SkipsShellExecute_AndReturnsFalseWithoutExe()
    {
        var startInvoked = false;
        var launcher = new ProcessDeepLinkLauncher(
            isSchemeRegistered: _ => false,
            startProcess: _ =>
            {
                startInvoked = true;
                return true;
            },
            launchTimeout: TimeSpan.FromSeconds(2));

        var sw = System.Diagnostics.Stopwatch.StartNew();
        var resp = await launcher.OpenSessionAsync(
            new OfficeOpenSessionRequest { SessionId = "ses_1", RunId = "run_1" },
            officeExecutablePath: null);
        sw.Stop();

        Assert.False(startInvoked);
        Assert.False(resp.Launched);
        Assert.Equal("tinadec-office://open?sessionId=ses_1&runId=run_1", resp.DeepLinkUrl);
        Assert.True(sw.Elapsed < TimeSpan.FromSeconds(1.5), $"Unregistered scheme fast-path took {sw.Elapsed}.");
    }

    [Fact]
    public async Task ProcessDeepLinkLauncher_UnregisteredScheme_FallsBackToOfficeExecutable()
    {
        var tempDir = CreateTempDir();
        try
        {
            var fakeOfficeExe = Path.Combine(tempDir, "TinadecOffice.exe");
            await File.WriteAllTextAsync(fakeOfficeExe, "stub");

            System.Diagnostics.ProcessStartInfo? capturedPsi = null;
            var launcher = new ProcessDeepLinkLauncher(
                isSchemeRegistered: _ => false,
                startProcess: psi =>
                {
                    capturedPsi = psi;
                    return true;
                });

            var resp = await launcher.OpenSessionAsync(
                new OfficeOpenSessionRequest { SessionId = "ses_1", RunId = "run_1" },
                officeExecutablePath: fakeOfficeExe);

            Assert.True(resp.Launched);
            Assert.NotNull(capturedPsi);
            Assert.False(capturedPsi.UseShellExecute);
            Assert.Equal(fakeOfficeExe, capturedPsi.FileName);
            Assert.Equal(["tinadec-office://open?sessionId=ses_1&runId=run_1"], capturedPsi.ArgumentList);
        }
        finally
        {
            TryDeleteDir(tempDir);
        }
    }

    [Fact]
    public async Task ProcessDeepLinkLauncher_RegisteredScheme_UsesShellExecute_WhenOnWindows()
    {
        System.Diagnostics.ProcessStartInfo? capturedPsi = null;
        var launcher = new ProcessDeepLinkLauncher(
            isSchemeRegistered: _ => true,
            startProcess: psi =>
            {
                capturedPsi = psi;
                return true;
            });

        var resp = await launcher.OpenSessionAsync(
            new OfficeOpenSessionRequest { SessionId = "ses_1;calc.exe", RunId = "run_2" },
            officeExecutablePath: null);

        Assert.True(resp.Launched);
        Assert.NotNull(capturedPsi);
        Assert.True(capturedPsi.UseShellExecute);
        Assert.Equal("tinadec-office://open?sessionId=ses_1%3Bcalc.exe&runId=run_2", capturedPsi.FileName);
        Assert.Equal("tinadec-office://open?sessionId=ses_1%3Bcalc.exe&runId=run_2", resp.DeepLinkUrl);
    }

    [Fact]
    public async Task ProcessDeepLinkLauncher_LaunchTimeout_DoesNotBlockHttpCaller()
    {
        using var gate = new ManualResetEventSlim(false);
        var tempDir = CreateTempDir();
        try
        {
            var fakeOfficeExe = Path.Combine(tempDir, "TinadecOffice.exe");
            await File.WriteAllTextAsync(fakeOfficeExe, "stub");

            var launcher = new ProcessDeepLinkLauncher(
                isSchemeRegistered: _ => false,
                startProcess: _ =>
                {
                    gate.Wait(TimeSpan.FromSeconds(5));
                    return true;
                },
                launchTimeout: TimeSpan.FromMilliseconds(80));

            var sw = System.Diagnostics.Stopwatch.StartNew();
            var resp = await launcher.OpenSessionAsync(
                new OfficeOpenSessionRequest { SessionId = "ses_timeout" },
                officeExecutablePath: fakeOfficeExe);
            sw.Stop();
            gate.Set();

            Assert.False(resp.Launched);
            Assert.Equal("tinadec-office://open?sessionId=ses_timeout", resp.DeepLinkUrl);
            Assert.True(sw.Elapsed < TimeSpan.FromSeconds(1), $"Timed out call took {sw.Elapsed}.");
        }
        finally
        {
            gate.Set();
            TryDeleteDir(tempDir);
        }
    }

    [Fact]
    public void ProcessDeepLinkLauncher_WindowsRegistryProbe_ReturnsFalseForNonexistentScheme()
    {
        Assert.False(ProcessDeepLinkLauncher.IsUrlSchemeRegistered("tinadec-nonexistent-scheme-e2e-probe"));
        Assert.False(ProcessDeepLinkLauncher.IsUrlSchemeRegistered("tinadec-nonexistent-scheme-e2e-probe://open?sessionId=1"));
        Assert.False(ProcessDeepLinkLauncher.IsUrlSchemeRegistered(string.Empty));
        Assert.False(ProcessDeepLinkLauncher.IsUrlSchemeRegistered("bad\\scheme"));
    }

    [Fact]
    public async Task CoreHttpClient_NonHttpOrMalformedUri_ReturnsNullCleanlyWithoutThrowing()
    {
        using var http = new HttpClient { Timeout = TimeSpan.FromSeconds(1) };
        var client = new CoreHttpClient(http);

        foreach (var badUrl in new[] { "ftp://bad", "not-a-uri", string.Empty })
        {
            Assert.Null(await client.TryGetHealthAsync(badUrl));
            Assert.Null(await client.TryGetReadinessAsync(badUrl));
            Assert.False(await client.TryProbeHealthyAsync(badUrl));
        }

        var dataDir = CreateTempDir();
        var discDir = CreateTempDir();
        try
        {
            var baseOpts = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", dataDir, "--discovery-dir", discDir]);
            var badOpts = baseOpts with { CoreUrlOverride = "ftp://bad" };
            var wsHub = new LocalWsHub();
            await using var bridge = new CoreBridgeService(
                new DiscoveryManifestManager(badOpts),
                client,
                wsHub);

            var status = await bridge.GetOfficeStatusAsync();
            Assert.False(status.CoreRunning);
            Assert.Equal("ftp://bad", status.CoreUrl);
        }
        finally
        {
            TryDeleteDir(dataDir);
            TryDeleteDir(discDir);
        }
    }
}
