namespace TinadecDenv.Daemon.Tray;

internal interface ITrayHost : IAsyncDisposable
{
    event Action? OpenRequested;
    event Action? ExitRequested;

    Task StartAsync(CancellationToken cancellationToken = default);
    void UpdateStatus(string statusText);
}

internal sealed class HeadlessTrayHost : ITrayHost
{
    public event Action? OpenRequested
    {
        add { }
        remove { }
    }

    public event Action? ExitRequested
    {
        add { }
        remove { }
    }

    public Task StartAsync(CancellationToken cancellationToken = default) => Task.CompletedTask;

    public void UpdateStatus(string statusText)
    {
    }

    public ValueTask DisposeAsync() => ValueTask.CompletedTask;
}
