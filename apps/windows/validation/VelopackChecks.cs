using System.Net;
using System.Security.Cryptography;
using System.Text.Json;
using Games.Core;
using Velopack.Locators;
using Velopack.Logging;

static class VelopackChecks
{
    private const string PackageName = "Games-0.1.1-win-x64-full.nupkg";

    internal static async Task RunAsync()
    {
        var tmp = Directory.CreateTempSubdirectory("games-velopack-test-");
        try
        {
            var feed = new HttpFixture();
            using var http = new HttpClient(feed);
            var locator = new TestVelopackLocator("Games", "0.1.0", tmp.FullName, logger: NullVelopackLogger.Instance);
            if (VelopackEngine.Create("http://localhost/", http, locator) is not null ||
                VelopackEngine.Create("https://updates.example/games/?channel=untrusted", http, locator) is not null)
                throw new Exception("An unsafe update source was accepted");
            var engine = VelopackEngine.Create("https://updates.example/windows/", http, locator)!;
            if (await engine.CheckAsync() != "0.1.1" || !feed.Requests.SequenceEqual(["/windows/releases.win-x64.json"]))
                throw new Exception("Pinned Velopack did not discover the exact Games offer without downloading");
            try { await engine.RestartAsync(default); throw new Exception("Unexpected apply"); }
            catch (InvalidOperationException) { }
            // Fixture bytes are deliberately not an installable package. A mismatched hash must never become Ready.
            feed.PackageBytes = [2, 3, 4];
            using (var updates = new WindowsUpdates(engine))
            {
                await updates.CheckAsync();
                await updates.DownloadAsync();
                if (updates.Status.Phase != UpdatePhase.Available || !updates.Status.Message.Contains("Couldn’t download", StringComparison.Ordinal) ||
                    !feed.Requests.Contains("/windows/Games-0.1.1-win-x64-full.nupkg"))
                    throw new Exception("A corrupt download was not rejected after requesting the intended file");
            }
            feed.Version = "0.0.9";
            if (await engine.CheckAsync() is not null) throw new Exception("Older Games package was offered as an update");
            feed.Version = "0.1.1";
            foreach (string fault in new[] { "wrong-package-id", "traversal", "missing-sha", "duplicate", "redirect" })
            {
                feed.Fault = fault;
                using var updates = new WindowsUpdates(engine);
                await updates.CheckAsync();
                if (updates.Status.Phase != UpdatePhase.Error) throw new Exception($"Invalid feed was accepted: {fault}");
            }
        }
        finally { tmp.Delete(recursive: true); }
    }

    internal static async Task RejectInvalidCachedPackageAsync()
    {
        var tmp = Directory.CreateTempSubdirectory("games-velopack-cache-test-");
        try
        {
            var feed = new HttpFixture();
            using var http = new HttpClient(feed);
            var locator = new TestVelopackLocator("Games", "0.1.0", tmp.FullName);
            var engine = VelopackEngine.Create("https://updates.example/windows/", http, locator)!;
            using var updates = new WindowsUpdates(engine);
            await updates.CheckAsync();
            if (updates.Status.Phase != UpdatePhase.Available) throw new Exception("Fixture must offer the Games update");
            string package = Path.Combine(tmp.FullName, PackageName);
            string feedPath = "/windows/releases.win-x64.json";
            string otherPackage = Path.Combine(tmp.FullName, "Games-0.0.9-win-x64-full.nupkg");
            await File.WriteAllBytesAsync(otherPackage, [7, 8, 9]);
            await File.WriteAllBytesAsync(package, feed.PackageBytes);
            await engine.DownloadAsync(_ => { }, default);
            if (!feed.Requests.SequenceEqual([feedPath]))
                throw new Exception("Already verified cached bytes caused a redundant network request");

            await File.WriteAllBytesAsync(package, [4, 5, 6]);
            using (File.Open(package, FileMode.Open, FileAccess.ReadWrite, FileShare.None))
            {
                await updates.DownloadAsync();
                if (updates.Status.Phase != UpdatePhase.Available || !File.Exists(package) ||
                    !feed.Requests.SequenceEqual([feedPath]))
                    throw new Exception("A cache sharing failure was treated as verified bytes or as an integrity mismatch");
            }
            await updates.DownloadAsync();
            if (updates.Status.Phase != UpdatePhase.Available || File.Exists(package) ||
                !File.Exists(otherPackage) || !feed.Requests.SequenceEqual([feedPath]))
                throw new Exception("Integrity failure did not remove only the corrupt offer and leave Download retryable");

            await updates.DownloadAsync();
            if (updates.Status.Phase != UpdatePhase.Ready ||
                !feed.Requests.SequenceEqual([feedPath, $"/windows/{PackageName}"]) ||
                !(await File.ReadAllBytesAsync(package)).SequenceEqual(feed.PackageBytes))
                throw new Exception("Explicit retry did not fetch and replace the corrupt cached package and become Ready");
        }
        finally { tmp.Delete(recursive: true); }
    }

    internal static async Task VerifyAgainBeforeApplyAsync()
    {
        var tmp = Directory.CreateTempSubdirectory("games-velopack-apply-test-");
        try
        {
            var feed = new HttpFixture();
            using var http = new HttpClient(feed);
            string updateExe = Path.Combine(tmp.FullName, "Update.exe");
            await File.WriteAllBytesAsync(updateExe, []); // Existence sentinel; the test locator never executes it.
            var locator = new ApplyLocator(tmp.FullName, updateExe);
            var engine = VelopackEngine.Create("https://updates.example/windows/", http, locator)!;
            using var updates = new WindowsUpdates(engine);
            await updates.CheckAsync();
            string package = Path.Combine(tmp.FullName, PackageName);
            foreach (byte[]? replacement in new byte[]?[] { [4, 5, 6], [1, 2], null })
            {
                await File.WriteAllBytesAsync(package, feed.PackageBytes);
                await updates.DownloadAsync();
                if (updates.Status.Phase != UpdatePhase.Ready) throw new Exception("Fixture must start with a verified package");
                if (replacement is null) File.Delete(package);
                else await File.WriteAllBytesAsync(package, replacement);
                await updates.RestartAsync();
                if (locator.Recorder.Calls != 0 || updates.Status.Phase != UpdatePhase.Available)
                    throw new Exception("A changed or missing cached package reached apply or remained Ready");
            }
            await File.WriteAllBytesAsync(package, feed.PackageBytes);
            await updates.DownloadAsync();
            await updates.RestartAsync();
            if (locator.Recorder is not { Calls: 1, Exited: true, Arguments: { } args } ||
                !args.Zip(args.Skip(1)).Any(pair => pair.First == "--package" && pair.Second == package))
                throw new Exception("Explicit apply did not hand the exact verified package to Velopack");
        }
        finally { tmp.Delete(recursive: true); }
    }

    private sealed class ApplyLocator(string root, string updateExe)
        : TestVelopackLocator("Games", "0.1.0", root, root, root, updateExe)
    {
        public ApplyRecorder Recorder { get; } = new();
        public override IProcessImpl Process => Recorder;
    }

    private sealed class ApplyRecorder : IProcessImpl
    {
        public int Calls;
        public bool Exited;
        public string[]? Arguments;
        public string GetCurrentProcessPath() => throw new NotSupportedException();
        public uint GetCurrentProcessId() => 1;
        public void StartProcess(string exePath, IEnumerable<string> args, string workDir, bool showWindow)
        {
            Calls++;
            Arguments = args.ToArray();
        }
        public void Exit(int exitCode) => Exited = exitCode == 0;
    }

    private sealed class HttpFixture : HttpMessageHandler
    {
        public List<string> Requests { get; } = [];
        public byte[] PackageBytes = [1, 2, 3];
        public string Version = "0.1.1";
        public string? Fault;

        protected override Task<HttpResponseMessage> SendAsync(HttpRequestMessage request, CancellationToken cancellationToken)
        {
            string path = request.RequestUri!.AbsolutePath;
            Requests.Add(path);
            if (request.RequestUri.Host != "updates.example") throw new Exception("Unexpected update host");
            if (path.EndsWith(".nupkg", StringComparison.Ordinal))
                return Task.FromResult(new HttpResponseMessage(HttpStatusCode.OK) { Content = new ByteArrayContent(PackageBytes) });
            if (Fault == "redirect")
                return Task.FromResult(new HttpResponseMessage(HttpStatusCode.Found) { Headers = { Location = new Uri("https://other.example/feed") } });
            var asset = new
            {
                PackageId = Fault == "wrong-package-id" ? "MusicWindows" : "Games", Version, Type = "Full",
                FileName = Fault == "traversal" ? "../evil.nupkg" : $"Games-{Version}-win-x64-full.nupkg",
                Size = 3, SHA256 = Fault == "missing-sha" ? "" : Convert.ToHexString(SHA256.HashData(new byte[] { 1, 2, 3 }))
            };
            return Task.FromResult(new HttpResponseMessage(HttpStatusCode.OK)
            {
                Content = new StringContent(JsonSerializer.Serialize(new { Assets = Fault == "duplicate" ? new[] { asset, asset } : new[] { asset } }))
            });
        }
    }
}
