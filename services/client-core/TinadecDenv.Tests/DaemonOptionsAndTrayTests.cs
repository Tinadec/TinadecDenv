using System.Diagnostics;
using TinadecDenv.Contracts.Generated;
using TinadecDenv.Daemon;
using TinadecDenv.Daemon.Tray;

namespace TinadecDenv.Tests;

public sealed class DaemonOptionsAndTrayTests
{
    [Fact]
    public void DaemonOptions_ParseFlagsAndGenerateSecureToken()
    {
        var opts = DaemonOptions.Parse([
            "--tray",
            "--port", "49123",
            "--data-dir", @"C:\temp\denv_data",
            "--inbox-dir", @"C:\temp\denv_inbox",
            "--discovery-dir", @"C:\temp\denv_disc",
            "--core-url", "http://127.0.0.1:48799/",
            "--user-id", "alice",
            "--token", "custom-test-token",
        ]);

        Assert.True(opts.TrayMode);
        Assert.False(opts.Headless);
        Assert.Equal(49123, opts.Port);
        Assert.Equal("alice", opts.UserId);
        Assert.Equal("http://127.0.0.1:48799", opts.CoreUrlOverride);
        Assert.Equal("custom-test-token", opts.BearerToken);
        Assert.Equal(Path.GetFullPath(@"C:\temp\denv_data"), opts.DataDir);
        Assert.Equal(Path.GetFullPath(@"C:\temp\denv_inbox"), opts.InboxDir);
        Assert.Equal(Path.GetFullPath(@"C:\temp\denv_disc"), opts.DiscoveryDir);
    }

    [Fact]
    public void DaemonOptions_DefaultsToHeadlessAndGeneratesRandomToken()
    {
        var o1 = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", Path.Combine(Path.GetTempPath(), "d1")]);
        var o2 = DaemonOptions.Parse(["--headless", "--port", "0", "--data-dir", Path.Combine(Path.GetTempPath(), "d2")]);

        Assert.True(o1.Headless);
        Assert.False(o1.TrayMode);
        Assert.Equal(0, o1.Port);
        Assert.False(string.IsNullOrWhiteSpace(o1.BearerToken));
        Assert.NotEqual(o1.BearerToken, o2.BearerToken);
        Assert.Equal(Path.Combine(o1.DataDir, "p2p-inbox"), o1.InboxDir);

        var defaultPortOpts = DaemonOptions.Parse([]);
        Assert.Equal(LocalApiDefaults.DefaultPort, defaultPortOpts.Port);
    }

    [Fact]
    public void DaemonOptions_RejectsInvalidArguments()
    {
        Assert.Throws<ArgumentException>(() => DaemonOptions.Parse(["--unknown-flag"]));
        Assert.Throws<ArgumentOutOfRangeException>(() => DaemonOptions.Parse(["--port", "70000"]));
        Assert.Throws<ArgumentException>(() => DaemonOptions.Parse(["--port"]));
        Assert.Throws<ArgumentException>(() => DaemonOptions.Parse(["--port", "abc"]));
    }

    [Fact]
    public void DaemonOptions_TryParse_SupportsHelpAndShortHelp()
    {
        foreach (var args in new[] { new[] { "--help" }, new[] { "-h" }, new[] { "--port", "0", "--help" } })
        {
            Assert.True(DaemonOptions.TryParse(args, out var opts, out var helpRequested, out var errorMessage));
            Assert.True(helpRequested);
            Assert.Null(errorMessage);
            Assert.NotNull(opts);
            Assert.True(opts.HelpRequested);
        }

        foreach (var flag in new[]
        {
            "--tray", "--headless", "--port", "--data-dir", "--inbox-dir",
            "--discovery-dir", "--core-url", "--user-id", "--token", "-h", "--help",
        })
        {
            Assert.Contains(flag, DaemonOptions.UsageText, StringComparison.Ordinal);
        }
    }

    [Fact]
    public void DaemonOptions_TryParse_ReturnsConciseErrorOnInvalidFlags()
    {
        foreach (var args in new[]
        {
            new[] { "--unknown-flag" },
            new[] { "--port" },
            new[] { "--port", "abc" },
            new[] { "--port", "70000" },
            new[] { "--token", "" },
            new[] { "--core-url", "ftp://bad" },
            new[] { "--core-url", "not-a-url" },
            new[] { "--core-url", "" },
        })
        {
            Assert.False(DaemonOptions.TryParse(args, out var opts, out var helpRequested, out var errorMessage));
            Assert.Null(opts);
            Assert.False(helpRequested);
            Assert.False(string.IsNullOrWhiteSpace(errorMessage));
        }

        Assert.True(DaemonOptions.TryParse(["--core-url", "http://127.0.0.1:48731/"], out var httpOpts, out _, out _));
        Assert.Equal("http://127.0.0.1:48731", httpOpts!.CoreUrlOverride);

        Assert.True(DaemonOptions.TryParse(["--core-url", "https://core.example.test:48731/"], out var httpsOpts, out _, out _));
        Assert.Equal("https://core.example.test:48731", httpsOpts!.CoreUrlOverride);
    }

    [Fact]
    public async Task DaemonCli_HelpAndInvalidArgs_ExitCleanlyWithoutUnhandledException()
    {
        var baseDir = AppContext.BaseDirectory;
        var exePath = Path.Combine(baseDir, OperatingSystem.IsWindows() ? "denv-clientd.exe" : "denv-clientd");
        var dllPath = Path.Combine(baseDir, "denv-clientd.dll");

        foreach (var helpFlag in new[] { "--help", "-h" })
        {
            var (exitCode, stdout, stderr) = await RunDaemonCliAsync(exePath, dllPath, [helpFlag]);
            Assert.Equal(0, exitCode);
            Assert.Contains("Usage: denv-clientd", stdout, StringComparison.Ordinal);
            Assert.Contains("--headless", stdout, StringComparison.Ordinal);
            Assert.True(string.IsNullOrWhiteSpace(stderr), $"Unexpected stderr for {helpFlag}: {stderr}");
        }

        foreach (var badArgs in new[] { new[] { "--unknown-flag" }, new[] { "--port", "abc" }, new[] { "--core-url", "ftp://bad" } })
        {
            var (exitCode, _, stderr) = await RunDaemonCliAsync(exePath, dllPath, badArgs);
            Assert.Equal(2, exitCode);
            Assert.DoesNotContain("Unhandled exception.", stderr, StringComparison.Ordinal);
            Assert.Contains("denv-clientd:", stderr, StringComparison.Ordinal);
        }
    }

    private static async Task<(int ExitCode, string Stdout, string Stderr)> RunDaemonCliAsync(
        string exePath,
        string dllPath,
        string[] args)
    {
        ProcessStartInfo psi;
        if (File.Exists(exePath))
        {
            psi = new ProcessStartInfo(exePath)
            {
                UseShellExecute = false,
                RedirectStandardOutput = true,
                RedirectStandardError = true,
                CreateNoWindow = true,
            };
        }
        else
        {
            Assert.True(File.Exists(dllPath), $"Expected denv-clientd.exe or denv-clientd.dll in {Path.GetDirectoryName(dllPath)}.");
            psi = new ProcessStartInfo("dotnet")
            {
                UseShellExecute = false,
                RedirectStandardOutput = true,
                RedirectStandardError = true,
                CreateNoWindow = true,
            };
            psi.ArgumentList.Add("exec");
            psi.ArgumentList.Add(dllPath);
        }

        foreach (var arg in args)
        {
            psi.ArgumentList.Add(arg);
        }

        using var proc = Process.Start(psi);
        Assert.NotNull(proc);
        var stdoutTask = proc.StandardOutput.ReadToEndAsync();
        var stderrTask = proc.StandardError.ReadToEndAsync();
        await proc.WaitForExitAsync().WaitAsync(TimeSpan.FromSeconds(10));
        return (proc.ExitCode, await stdoutTask, await stderrTask);
    }

    [Fact]
    public async Task HeadlessTrayHost_CompletesLifecycleCleanly()
    {
        await using var tray = new HeadlessTrayHost();
        await tray.StartAsync();
        tray.UpdateStatus("Connected");
    }
}
