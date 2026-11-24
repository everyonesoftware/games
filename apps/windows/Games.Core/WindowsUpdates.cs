namespace Games.Core;

public interface IWindowsUpdateEngine
{
    Task<string?> CheckAsync();
    Task DownloadAsync(Action<int> progress, CancellationToken token);
    Task RestartAsync(CancellationToken token);
}

public enum UpdatePhase { Unavailable, Idle, Checking, Current, Available, Downloading, Ready, Restarting, Error }
public sealed record UpdateStatus(UpdatePhase Phase, string Message, string? Version = null, int Progress = 0);

// Invoke from the owning UI context; completions and Progress return to that context.
public sealed class WindowsUpdates(IWindowsUpdateEngine? engine) : IDisposable
{
    private const string UnverifiedPackage = "Couldn’t verify the cached update. If downloading again fails, use a trusted Games installer.";
    private readonly CancellationTokenSource lifetime = new();
    private bool started, disposed;
    public UpdateStatus Status { get; private set; } = engine is null
        ? new(UpdatePhase.Unavailable, "No Windows update feed is configured for this build.")
        : new(UpdatePhase.Idle, "Not checked yet.");
    public event Action? Changed;

    public Task StartAsync()
    {
        if (started || disposed) return Task.CompletedTask;
        started = true;
        return CheckAsync();
    }

    public async Task CheckAsync()
    {
        if (disposed || engine is null || Status.Phase is UpdatePhase.Checking or UpdatePhase.Downloading or UpdatePhase.Ready or UpdatePhase.Restarting) return;
        Set(new(UpdatePhase.Checking, "Checking for updates…"));
        UpdateStatus next;
        try
        {
            string? offered = await Task.Run(engine.CheckAsync);
            next = offered is null ? new(UpdatePhase.Current, "No newer Windows version is available.") :
                new(UpdatePhase.Available, "Update available", offered);
        }
        catch (UpdatesNotInstalledException) { next = new(UpdatePhase.Unavailable, "Windows updates require a Games installation managed by Velopack."); }
        catch (Exception) { next = new(UpdatePhase.Error, "Couldn’t check for updates. Try again."); }
        Set(next);
    }

    public async Task DownloadAsync()
    {
        if (disposed || engine is null || Status is not { Phase: UpdatePhase.Available, Version: { } version }) return;
        Set(new(UpdatePhase.Downloading, "Downloading update…", version));
        var progress = new Progress<int>(value =>
        {
            if (Status is { Phase: UpdatePhase.Downloading, Version: var current } && current == version && value > Status.Progress)
                Set(new(UpdatePhase.Downloading, "Downloading update…", version, Math.Clamp(value, 0, 100)));
        });
        UpdateStatus next;
        try
        {
            var token = lifetime.Token;
            await Task.Run(() => engine.DownloadAsync(((IProgress<int>)progress).Report, token));
            next = new(UpdatePhase.Ready, "Ready to install.", version, 100);
        }
        catch (CachedUpdateVerificationException) { next = new(UpdatePhase.Available, UnverifiedPackage, version); }
        catch (Exception) { next = new(UpdatePhase.Available, "Couldn’t download the update. Try again.", version); }
        Set(next);
    }

    public async Task RestartAsync()
    {
        if (disposed || engine is null || Status is not { Phase: UpdatePhase.Ready, Version: { } version }) return;
        Set(new(UpdatePhase.Restarting, "Verifying update and restarting…", version));
        try
        {
            var token = lifetime.Token;
            await Task.Run(() => engine.RestartAsync(token));
        }
        catch (CachedUpdateVerificationException) { Set(new(UpdatePhase.Available, UnverifiedPackage, version)); }
        catch (Exception) { Set(new(UpdatePhase.Ready, "Couldn’t restart and install. Try again.", version)); }
    }

    private void Set(UpdateStatus value)
    {
        if (disposed) return;
        Status = value;
        Changed?.Invoke();
    }

    public void Dispose()
    {
        if (disposed) return;
        disposed = true;
        lifetime.Cancel();
        lifetime.Dispose();
    }
}

internal sealed class UpdatesNotInstalledException : Exception;
internal sealed class CachedUpdateVerificationException(Exception? inner = null)
    : Exception("Cached package did not match the Games update offer.", inner);
