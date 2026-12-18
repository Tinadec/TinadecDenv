using System.Diagnostics;
using System.Text.Json;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon.Network;

namespace TinadecDenv.Daemon.CoreBridge;

internal enum TerminalProfile
{
    Hand,
    Brain,
}

internal sealed record TerminalWakeOptions
{
    public TerminalProfile Profile { get; init; } = TerminalProfile.Hand;
    public string? JoinCode { get; init; }
    public string? ServerUrl { get; init; }
    public string? WorkspacePath { get; init; }
    public string? NodeName { get; init; }
    public bool Offline { get; init; }
    public string? ReadinessProbeUrl { get; init; }

    public string ProfileFlag => Profile == TerminalProfile.Brain ? "--brain" : "--hand";
    public string ProfileName => Profile == TerminalProfile.Brain ? "brain" : "hand";

    public IReadOnlyList<string> BuildCliArguments()
    {
        var args = new List<string>(8);
        if (!string.IsNullOrWhiteSpace(JoinCode))
        {
            args.Add("join");
            args.Add(JoinCode.Trim());
        }
        else
        {
            args.Add("node");
        }

        args.Add(ProfileFlag);

        if (!string.IsNullOrWhiteSpace(ServerUrl))
        {
            args.Add("--server");
            args.Add(ServerUrl.Trim());
        }

        if (!string.IsNullOrWhiteSpace(WorkspacePath))
        {
            args.Add("--workspace");
            args.Add(WorkspacePath.Trim());
        }

        if (!string.IsNullOrWhiteSpace(NodeName))
        {
            args.Add("--name");
            args.Add(NodeName.Trim());
        }

        if (Offline)
        {
            args.Add("--offline");
        }

        return args;
    }
}

internal interface IManagedCoreProcess : IDisposable
{
    int Pid { get; }
    bool HasExited { get; }
    void KillEntireTree();
}

internal interface ICoreProcessStarter
{
    IManagedCoreProcess Start(string executablePath, string coreUrl, string? hostControlToken = null);

    IManagedCoreProcess StartTerminal(string executablePath, TerminalWakeOptions options);
}

internal sealed class DefaultCoreProcessStarter(string? userRoot = null) : ICoreProcessStarter
{
    private sealed class RealManagedProcess(Process process) : IManagedCoreProcess
    {
        public int Pid => process.Id;
        public bool HasExited => process.HasExited;

        public void KillEntireTree()
        {
            try
            {
                if (!process.HasExited)
                {
                    process.Kill(entireProcessTree: true);
                }
            }
            catch (InvalidOperationException)
            {
            }
        }

        public void Dispose() => process.Dispose();
    }

    public IManagedCoreProcess Start(string executablePath, string coreUrl, string? hostControlToken = null)
    {
        var coreDir = Path.GetDirectoryName(executablePath) ?? AppContext.BaseDirectory;
        var psi = new ProcessStartInfo(executablePath)
        {
            WorkingDirectory = coreDir,
            UseShellExecute = false,
            CreateNoWindow = true,
        };
        psi.ArgumentList.Add("--urls");
        psi.ArgumentList.Add(coreUrl);
        psi.Environment["ASPNETCORE_URLS"] = coreUrl;
        psi.Environment["TINADEC_STORAGE_ID"] = "user";
        if (!string.IsNullOrEmpty(hostControlToken))
        {
            psi.Environment["TINADEC_HOST_CONTROL_TOKEN"] = hostControlToken;
        }

        var userProfile = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
        if (!string.IsNullOrWhiteSpace(userProfile))
        {
            psi.Environment["TINADEC_HOME"] = userRoot ?? Path.Combine(userProfile, ".tinadec");
            psi.Environment["TinadecTools__DefaultWorkspaceRoot"] = Path.Combine(userProfile, "TinadecProjects");
        }

        var runtimeDir = Directory.GetParent(coreDir)?.FullName;
        if (!string.IsNullOrEmpty(runtimeDir))
        {
            var toolsExe = Path.Combine(runtimeDir, "tools", OperatingSystem.IsWindows() ? "TinadecTools.exe" : "TinadecTools");
            if (File.Exists(toolsExe))
            {
                psi.Environment["TinadecTools__ExecutablePath"] = toolsExe;
            }
        }

        var process = Process.Start(psi)
            ?? throw new InvalidOperationException($"Failed to start TinadecCore executable '{executablePath}'.");
        return new RealManagedProcess(process);
    }

    public IManagedCoreProcess StartTerminal(string executablePath, TerminalWakeOptions options)
    {
        ArgumentNullException.ThrowIfNull(options);
        var terminalDir = Path.GetDirectoryName(executablePath) ?? AppContext.BaseDirectory;
        var psi = new ProcessStartInfo(executablePath)
        {
            WorkingDirectory = !string.IsNullOrWhiteSpace(options.WorkspacePath) && Directory.Exists(options.WorkspacePath)
                ? options.WorkspacePath
                : terminalDir,
            UseShellExecute = false,
            CreateNoWindow = true,
        };

        foreach (var arg in options.BuildCliArguments())
        {
            psi.ArgumentList.Add(arg);
        }

        var userProfile = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
        if (!string.IsNullOrWhiteSpace(userProfile))
        {
            psi.Environment["TINADEC_HOME"] = userRoot ?? Path.Combine(userProfile, ".tinadec");
        }

        var process = Process.Start(psi)
            ?? throw new InvalidOperationException($"Failed to start TinadecTerminal executable '{executablePath}'.");
        return new RealManagedProcess(process);
    }
}

internal sealed record CoreBridgeOptions
{
    public TimeSpan ReadinessTimeout { get; init; } = TimeSpan.FromSeconds(15);
    public TimeSpan ReadinessPollInterval { get; init; } = TimeSpan.FromMilliseconds(250);
    public TimeSpan TerminalStartupGraceDelay { get; init; } = TimeSpan.FromMilliseconds(100);
    public TimeSpan IdleReclaimDelay { get; init; } = TimeSpan.FromMinutes(15);
    public string? CoreExecutableOverride { get; init; }
    public string? TerminalExecutableOverride { get; init; }
}

/// <summary>
/// Pure-infrastructure local process bridge for TinadecDenv.Daemon:
/// - On-demand silent wake &amp; readiness probe for local TinadecCore.Api and TinadecTerminal (--hand / --brain)
/// - Discovery manifest resolution (tinadec.discovery/v1) and status reporting
/// - tinadec-office:// deep-link launch (sessionId and boardId)
/// - Idle reclaim of daemon-spawned processes when no external GUI is connected
/// </summary>
internal sealed class CoreBridgeService : IAsyncDisposable
{
    private readonly DiscoveryManifestManager _discovery;
    private readonly CoreHttpClient _coreHttp;
    private readonly LocalWsHub _wsHub;
    private readonly CoreBridgeOptions _bridgeOptions;
    private readonly ICoreProcessStarter? _processStarter;
    private readonly IDeepLinkLauncher _deepLinkLauncher;
    private readonly TimeProvider _timeProvider;
    private readonly Func<CancellationToken, Task<bool>>? _externalGuiConnectedProbe;

    private readonly SemaphoreSlim _wakeLock = new(1, 1);
    private readonly CancellationTokenSource _disposeCts = new();
    private readonly Task _idleReclaimTask;

    private IManagedCoreProcess? _spawnedCoreProcess;
    private bool _ownsCoreProcess;
    private IManagedCoreProcess? _spawnedTerminalProcess;
    private bool _ownsTerminalProcess;
    private TerminalProfile? _activeTerminalProfile;
    private string? _activeTerminalProbeUrl;
    private DateTimeOffset _lastActivityUtc;

    public CoreBridgeService(
        DiscoveryManifestManager discovery,
        CoreHttpClient coreHttp,
        LocalWsHub wsHub,
        CoreBridgeOptions? bridgeOptions = null,
        ICoreProcessStarter? processStarter = null,
        IDeepLinkLauncher? deepLinkLauncher = null,
        TimeProvider? timeProvider = null,
        Func<CancellationToken, Task<bool>>? externalGuiConnectedProbe = null)
    {
        _discovery = discovery ?? throw new ArgumentNullException(nameof(discovery));
        _coreHttp = coreHttp ?? throw new ArgumentNullException(nameof(coreHttp));
        _wsHub = wsHub ?? throw new ArgumentNullException(nameof(wsHub));
        _bridgeOptions = bridgeOptions ?? new CoreBridgeOptions();
        _processStarter = processStarter;
        _deepLinkLauncher = deepLinkLauncher ?? new ProcessDeepLinkLauncher();
        _timeProvider = timeProvider ?? TimeProvider.System;
        _externalGuiConnectedProbe = externalGuiConnectedProbe;
        _lastActivityUtc = _timeProvider.GetUtcNow();

        _idleReclaimTask = Task.Run(() => IdleReclaimLoopAsync(_disposeCts.Token));
    }

    public bool OwnsCoreProcess => _ownsCoreProcess;
    public bool OwnsTerminalProcess => _ownsTerminalProcess;
    public TerminalProfile? ActiveTerminalProfile => _activeTerminalProfile;

    public void TouchActivity()
    {
        _lastActivityUtc = _timeProvider.GetUtcNow();
    }

    public async Task<OfficeStatusResponse> GetOfficeStatusAsync(CancellationToken cancellationToken = default)
    {
        var resolution = await _discovery.ResolveOfficeAsync(_bridgeOptions.CoreExecutableOverride, cancellationToken).ConfigureAwait(false);
        var health = await _coreHttp.TryGetHealthAsync(resolution.CoreUrl, cancellationToken).ConfigureAwait(false);
        var coreRunning = health is not null &&
                          string.Equals(health.Name, "tinadec-core", StringComparison.OrdinalIgnoreCase) &&
                          string.Equals(health.Status, "ok", StringComparison.OrdinalIgnoreCase);

        string? readinessStatus = null;
        int? agentCount = null;
        if (coreRunning)
        {
            var readiness = await _coreHttp.TryGetReadinessAsync(resolution.CoreUrl, cancellationToken).ConfigureAwait(false);
            readinessStatus = readiness?.Status;
            try
            {
                var agents = await _coreHttp.GetAgentsAsync(resolution.CoreUrl, cancellationToken).ConfigureAwait(false);
                agentCount = agents.Count;
            }
            catch (Exception ex) when (ex is HttpRequestException or TaskCanceledException or JsonException or NotSupportedException or UriFormatException or InvalidOperationException)
            {
            }
        }

        return new OfficeStatusResponse
        {
            Installed = resolution.Installed,
            CoreRunning = coreRunning,
            CoreUrl = resolution.CoreUrl,
            DiscoveryPath = resolution.DiscoveryFilePath,
            ExecutablePath = resolution.CoreExecutablePath ?? resolution.OfficeExecutablePath,
            Version = health?.Version ?? resolution.OfficeManifest?.Version,
            ReadinessStatus = readinessStatus,
            AgentCount = agentCount,
        };
    }

    public async Task<TerminalStatusResponse> GetTerminalStatusAsync(CancellationToken cancellationToken = default)
    {
        var resolution = await _discovery.ResolveTerminalAsync(_bridgeOptions.TerminalExecutableOverride, cancellationToken).ConfigureAwait(false);
        var managedRunning = _ownsTerminalProcess && _spawnedTerminalProcess is { HasExited: false };
        var probeUrl = _activeTerminalProbeUrl ?? resolution.NodeUrl;
        var probeHealthy = !string.IsNullOrWhiteSpace(probeUrl) &&
                           await _coreHttp.TryProbeHealthyAsync(probeUrl, "/health", cancellationToken).ConfigureAwait(false);

        return new TerminalStatusResponse
        {
            Installed = resolution.Installed,
            Running = managedRunning || probeHealthy,
            ManagedByDaemon = managedRunning,
            Profile = managedRunning
                ? (_activeTerminalProfile == TerminalProfile.Brain ? "brain" : "hand")
                : null,
            DiscoveryPath = resolution.DiscoveryFilePath,
            ExecutablePath = resolution.TerminalExecutablePath,
            NodeUrl = probeUrl,
            Version = resolution.TerminalManifest?.Version,
            Pid = managedRunning ? _spawnedTerminalProcess?.Pid : null,
        };
    }

    public Task<OfficeOpenSessionResponse> OpenSessionAsync(
        OfficeOpenSessionRequest request,
        CancellationToken cancellationToken = default)
        => OpenSessionAsync(request, boardId: null, cancellationToken);

    public async Task<OfficeOpenSessionResponse> OpenSessionAsync(
        OfficeOpenSessionRequest request,
        string? boardId,
        CancellationToken cancellationToken = default)
    {
        ArgumentNullException.ThrowIfNull(request);
        TouchActivity();
        var resolution = await _discovery.ResolveOfficeAsync(_bridgeOptions.CoreExecutableOverride, cancellationToken).ConfigureAwait(false);
        return await _deepLinkLauncher
            .OpenSessionAsync(request, resolution.OfficeExecutablePath, boardId, cancellationToken)
            .ConfigureAwait(false);
    }

    public Task<OfficeOpenSessionResponse> OpenBoardAsync(
        string boardId,
        string? sessionId = null,
        CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrWhiteSpace(boardId);
        return OpenSessionAsync(
            new OfficeOpenSessionRequest { SessionId = sessionId },
            boardId,
            cancellationToken);
    }

    public async Task<string> EnsureCoreReadyAsync(CancellationToken cancellationToken = default)
    {
        await _wakeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            var resolution = await _discovery.ResolveOfficeAsync(_bridgeOptions.CoreExecutableOverride, cancellationToken).ConfigureAwait(false);
            var coreUrl = resolution.CoreUrl;

            // Check if TinadecCore is already running (external Office-owned or our spawned instance).
            if (await _coreHttp.TryGetHealthAsync(coreUrl, cancellationToken).ConfigureAwait(false) is { Name: "tinadec-core", Status: "ok" })
            {
                if (!await IsCoreReadyAsync(coreUrl, cancellationToken).ConfigureAwait(false))
                {
                    throw new InvalidOperationException("worker_boot_failed: running TinadecCore is not ready.");
                }

                TouchActivity();
                return coreUrl;
            }

            if (string.IsNullOrWhiteSpace(resolution.CoreExecutablePath) ||
                (!File.Exists(resolution.CoreExecutablePath) && _bridgeOptions.CoreExecutableOverride is null))
            {
                throw new InvalidOperationException("worker_boot_failed: TinadecCore.Api executable not found.");
            }

            var hostToken = DaemonOptions.GenerateSecureToken();
            _coreHttp.SetHostControlToken(hostToken);
            CleanupSpawnedCoreProcess();
            _spawnedCoreProcess = (_processStarter ?? new DefaultCoreProcessStarter(resolution.UserRoot))
                .Start(resolution.CoreExecutablePath, coreUrl, hostToken);
            _ownsCoreProcess = true;

            using var timeoutCts = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
            timeoutCts.CancelAfter(_bridgeOptions.ReadinessTimeout);

            try
            {
                while (!timeoutCts.IsCancellationRequested)
                {
                    if (_spawnedCoreProcess.HasExited)
                    {
                        throw new InvalidOperationException("worker_boot_failed: TinadecCore process exited before becoming ready.");
                    }

                    if (await IsCoreReadyAsync(coreUrl, timeoutCts.Token).ConfigureAwait(false))
                    {
                        TouchActivity();
                        return coreUrl;
                    }

                    await Task.Delay(_bridgeOptions.ReadinessPollInterval, _timeProvider, timeoutCts.Token).ConfigureAwait(false);
                }
            }
            catch (OperationCanceledException) when (!cancellationToken.IsCancellationRequested)
            {
            }

            CleanupSpawnedCoreProcess();
            throw new TimeoutException($"worker_boot_failed: TinadecCore did not become ready within {_bridgeOptions.ReadinessTimeout.TotalSeconds:F1}s.");
        }
        finally
        {
            _wakeLock.Release();
        }
    }

    public async Task<TerminalStatusResponse> EnsureTerminalReadyAsync(
        TerminalProfile profile = TerminalProfile.Hand,
        TerminalWakeOptions? wakeOptions = null,
        CancellationToken cancellationToken = default)
    {
        var effectiveOptions = (wakeOptions ?? new TerminalWakeOptions()) with { Profile = profile };

        await _wakeLock.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            var resolution = await _discovery.ResolveTerminalAsync(_bridgeOptions.TerminalExecutableOverride, cancellationToken).ConfigureAwait(false);
            var probeUrl = effectiveOptions.ReadinessProbeUrl ?? resolution.NodeUrl;

            // Reuse an already-running daemon-spawned terminal matching the requested profile.
            if (_ownsTerminalProcess &&
                _spawnedTerminalProcess is { HasExited: false } existingProc &&
                _activeTerminalProfile == profile)
            {
                if (string.IsNullOrWhiteSpace(probeUrl) ||
                    await _coreHttp.TryProbeHealthyAsync(probeUrl, "/health", cancellationToken).ConfigureAwait(false))
                {
                    TouchActivity();
                    return new TerminalStatusResponse
                    {
                        Installed = resolution.Installed || true,
                        Running = true,
                        ManagedByDaemon = true,
                        Profile = effectiveOptions.ProfileName,
                        DiscoveryPath = resolution.DiscoveryFilePath,
                        ExecutablePath = resolution.TerminalExecutablePath,
                        NodeUrl = probeUrl,
                        Version = resolution.TerminalManifest?.Version,
                        Pid = existingProc.Pid,
                    };
                }
            }

            // If an external TinadecTerminal node is already responding on its discovery URL, reuse it without spawning.
            if (!_ownsTerminalProcess &&
                !string.IsNullOrWhiteSpace(probeUrl) &&
                await _coreHttp.TryProbeHealthyAsync(probeUrl, "/health", cancellationToken).ConfigureAwait(false))
            {
                TouchActivity();
                return new TerminalStatusResponse
                {
                    Installed = resolution.Installed || true,
                    Running = true,
                    ManagedByDaemon = false,
                    Profile = effectiveOptions.ProfileName,
                    DiscoveryPath = resolution.DiscoveryFilePath,
                    ExecutablePath = resolution.TerminalExecutablePath,
                    NodeUrl = probeUrl,
                    Version = resolution.TerminalManifest?.Version,
                };
            }

            if (string.IsNullOrWhiteSpace(resolution.TerminalExecutablePath) ||
                (!File.Exists(resolution.TerminalExecutablePath) && _bridgeOptions.TerminalExecutableOverride is null))
            {
                throw new InvalidOperationException("terminal_boot_failed: TinadecTerminal executable not found.");
            }

            // Switching profile (e.g. --hand -> --brain) replaces the daemon-owned terminal child cleanly.
            CleanupSpawnedTerminalProcess();
            _spawnedTerminalProcess = (_processStarter ?? new DefaultCoreProcessStarter())
                .StartTerminal(resolution.TerminalExecutablePath, effectiveOptions);
            _ownsTerminalProcess = true;
            _activeTerminalProfile = profile;
            _activeTerminalProbeUrl = probeUrl;

            if (!string.IsNullOrWhiteSpace(probeUrl))
            {
                using var timeoutCts = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
                timeoutCts.CancelAfter(_bridgeOptions.ReadinessTimeout);

                try
                {
                    while (!timeoutCts.IsCancellationRequested)
                    {
                        if (_spawnedTerminalProcess.HasExited)
                        {
                            CleanupSpawnedTerminalProcess();
                            throw new InvalidOperationException($"terminal_boot_failed: TinadecTerminal ({effectiveOptions.ProfileFlag}) exited before becoming ready.");
                        }

                        if (await _coreHttp.TryProbeHealthyAsync(probeUrl, "/health", timeoutCts.Token).ConfigureAwait(false))
                        {
                            TouchActivity();
                            return new TerminalStatusResponse
                            {
                                Installed = true,
                                Running = true,
                                ManagedByDaemon = true,
                                Profile = effectiveOptions.ProfileName,
                                DiscoveryPath = resolution.DiscoveryFilePath,
                                ExecutablePath = resolution.TerminalExecutablePath,
                                NodeUrl = probeUrl,
                                Version = resolution.TerminalManifest?.Version,
                                Pid = _spawnedTerminalProcess.Pid,
                            };
                        }

                        await Task.Delay(_bridgeOptions.ReadinessPollInterval, _timeProvider, timeoutCts.Token).ConfigureAwait(false);
                    }
                }
                catch (OperationCanceledException) when (!cancellationToken.IsCancellationRequested)
                {
                }

                CleanupSpawnedTerminalProcess();
                throw new TimeoutException($"terminal_boot_failed: TinadecTerminal ({effectiveOptions.ProfileFlag}) did not become ready within {_bridgeOptions.ReadinessTimeout.TotalSeconds:F1}s.");
            }

            // Headless stdio/WS-only TinadecTerminal without HTTP probe: verify process stays alive past startup grace window.
            if (_bridgeOptions.TerminalStartupGraceDelay > TimeSpan.Zero)
            {
                await Task.Delay(_bridgeOptions.TerminalStartupGraceDelay, _timeProvider, cancellationToken).ConfigureAwait(false);
            }

            if (_spawnedTerminalProcess.HasExited)
            {
                CleanupSpawnedTerminalProcess();
                throw new InvalidOperationException($"terminal_boot_failed: TinadecTerminal ({effectiveOptions.ProfileFlag}) exited immediately after launch.");
            }

            TouchActivity();
            return new TerminalStatusResponse
            {
                Installed = true,
                Running = true,
                ManagedByDaemon = true,
                Profile = effectiveOptions.ProfileName,
                DiscoveryPath = resolution.DiscoveryFilePath,
                ExecutablePath = resolution.TerminalExecutablePath,
                NodeUrl = probeUrl,
                Version = resolution.TerminalManifest?.Version,
                Pid = _spawnedTerminalProcess.Pid,
            };
        }
        finally
        {
            _wakeLock.Release();
        }
    }

    private async Task<bool> IsCoreReadyAsync(string coreUrl, CancellationToken ct)
    {
        var readiness = await _coreHttp.TryGetReadinessAsync(coreUrl, ct).ConfigureAwait(false);
        return readiness?.Status is CoreReadinessStatusValues.Ready or CoreReadinessStatusValues.Degraded;
    }

    private async Task<bool> IsExternalGuiConnectedAsync(CancellationToken ct)
    {
        if (_wsHub.SubscriberCount > 0)
        {
            return true;
        }

        if (_externalGuiConnectedProbe is not null)
        {
            try
            {
                return await _externalGuiConnectedProbe(ct).ConfigureAwait(false);
            }
            catch (Exception ex) when (ex is not OperationCanceledException)
            {
                return false;
            }
        }

        return false;
    }

    private async Task IdleReclaimLoopAsync(CancellationToken ct)
    {
        var pollInterval = _bridgeOptions.IdleReclaimDelay < TimeSpan.FromSeconds(5)
            ? TimeSpan.FromMilliseconds(50)
            : TimeSpan.FromSeconds(15);

        using var timer = new PeriodicTimer(pollInterval, _timeProvider);
        try
        {
            while (await timer.WaitForNextTickAsync(ct).ConfigureAwait(false))
            {
                await CheckAndReclaimIdleProcessesAsync(ct).ConfigureAwait(false);
            }
        }
        catch (OperationCanceledException)
        {
        }
    }

    internal Task CheckAndReclaimIdleCoreAsync(CancellationToken ct = default)
        => CheckAndReclaimIdleProcessesAsync(ct);

    internal async Task CheckAndReclaimIdleProcessesAsync(CancellationToken ct = default)
    {
        if (!_ownsCoreProcess && !_ownsTerminalProcess)
        {
            return;
        }

        if (await IsExternalGuiConnectedAsync(ct).ConfigureAwait(false))
        {
            TouchActivity();
            return;
        }

        var elapsed = _timeProvider.GetUtcNow() - _lastActivityUtc;
        if (elapsed < _bridgeOptions.IdleReclaimDelay)
        {
            return;
        }

        await _wakeLock.WaitAsync(ct).ConfigureAwait(false);
        try
        {
            if (await IsExternalGuiConnectedAsync(ct).ConfigureAwait(false))
            {
                TouchActivity();
                return;
            }

            if ((_ownsCoreProcess || _ownsTerminalProcess) &&
                (_timeProvider.GetUtcNow() - _lastActivityUtc) >= _bridgeOptions.IdleReclaimDelay)
            {
                CleanupSpawnedCoreProcess();
                CleanupSpawnedTerminalProcess();
            }
        }
        finally
        {
            _wakeLock.Release();
        }
    }

    private void CleanupSpawnedCoreProcess()
    {
        if (_spawnedCoreProcess is not null)
        {
            _spawnedCoreProcess.KillEntireTree();
            _spawnedCoreProcess.Dispose();
            _spawnedCoreProcess = null;
        }

        _ownsCoreProcess = false;
    }

    private void CleanupSpawnedTerminalProcess()
    {
        if (_spawnedTerminalProcess is not null)
        {
            _spawnedTerminalProcess.KillEntireTree();
            _spawnedTerminalProcess.Dispose();
            _spawnedTerminalProcess = null;
        }

        _ownsTerminalProcess = false;
        _activeTerminalProfile = null;
        _activeTerminalProbeUrl = null;
    }

    public async ValueTask DisposeAsync()
    {
        await _disposeCts.CancelAsync().ConfigureAwait(false);
        try
        {
            await _idleReclaimTask.ConfigureAwait(false);
        }
        catch (OperationCanceledException)
        {
        }

        CleanupSpawnedCoreProcess();
        CleanupSpawnedTerminalProcess();
        _wakeLock.Dispose();
        _disposeCts.Dispose();
    }
}
