using Games.Core;

static class UpdateChecks
{
    internal static async Task RunAsync()
    {
        using var unavailable = new WindowsUpdates(null);
        await unavailable.StartAsync();
        if (unavailable.Status.Phase != UpdatePhase.Unavailable) throw new Exception("A missing feed reported a result");
        var engine = new Engine();
        using var updates = new WindowsUpdates(engine);
        var start = updates.StartAsync();
        if (updates.Status.Phase != UpdatePhase.Checking) throw new Exception("Startup did not reserve the check gate before the worker");
        await engine.Entered.Task.WaitAsync(TimeSpan.FromSeconds(5));
        await updates.CheckAsync();
        await updates.StartAsync();
        await updates.RestartAsync();
        engine.Offer.SetResult("0.1.1");
        await start;
        await updates.StartAsync();
        if (engine.Checks != 1 || engine.Downloads != 0 || engine.Restarts != 0 || updates.Status.Phase != UpdatePhase.Available)
            throw new Exception("Discovery raced or implicitly downloaded/applied the offer");
        await updates.RestartAsync();
        if (engine.Restarts != 0) throw new Exception("Applied before a completed download");
        await updates.DownloadAsync();
        if (updates.Status.Phase != UpdatePhase.Ready || engine.Downloads != 1 || engine.Restarts != 0)
            throw new Exception("Download did not stop at Ready");
        await updates.CheckAsync();
        if (engine.Checks != 1 || updates.Status.Phase != UpdatePhase.Ready) throw new Exception("Discovery discarded a ready offer");
        var restart = updates.RestartAsync();
        if (updates.Status.Phase != UpdatePhase.Restarting) throw new Exception("Restart did not reserve the operation gate");
        await engine.RestartEntered.Task.WaitAsync(TimeSpan.FromSeconds(5));
        await updates.CheckAsync();
        await updates.DownloadAsync();
        await updates.RestartAsync();
        engine.AllowRestart.SetResult();
        await restart;
        if (engine.Checks != 1 || engine.Downloads != 1 || engine.Restarts != 1)
            throw new Exception("Another update operation raced with explicit restart");

        var failure = new Engine();
        failure.Offer.SetException(new HttpRequestException());
        using var retry = new WindowsUpdates(failure);
        await retry.StartAsync();
        if (retry.Status.Phase != UpdatePhase.Error) throw new Exception("Network failure was not distinct from Current");
        failure.Offer = new(TaskCreationOptions.RunContinuationsAsynchronously);
        failure.Offer.SetResult(null);
        await retry.CheckAsync();
        if (failure.Checks != 2 || retry.Status.Phase != UpdatePhase.Current) throw new Exception("Manual retry did not reach Current");
    }

    private sealed class Engine : IWindowsUpdateEngine
    {
        public TaskCompletionSource Entered { get; } = new(TaskCreationOptions.RunContinuationsAsynchronously);
        public TaskCompletionSource RestartEntered { get; } = new(TaskCreationOptions.RunContinuationsAsynchronously);
        public TaskCompletionSource AllowRestart { get; } = new(TaskCreationOptions.RunContinuationsAsynchronously);
        public TaskCompletionSource<string?> Offer = new(TaskCreationOptions.RunContinuationsAsynchronously);
        public int Checks, Downloads, Restarts;
        public Task<string?> CheckAsync() { Checks++; Entered.TrySetResult(); return Offer.Task; }
        public Task DownloadAsync(Action<int> progress, CancellationToken token) { Downloads++; progress(100); return Task.CompletedTask; }
        public Task RestartAsync(CancellationToken token) { Restarts++; RestartEntered.TrySetResult(); return AllowRestart.Task.WaitAsync(token); }
    }
}
