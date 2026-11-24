using System.Security.Cryptography;
using System.Text;
using Velopack;
using Velopack.Locators;
using Velopack.Logging;
using Velopack.Sources;

namespace Games.Core;

public sealed class VelopackEngine : IWindowsUpdateEngine
{
    public const string PackageId = "Games";
    public const string Channel = "win-x64";
    private readonly Lazy<GamesUpdateManager> manager;
    private UpdateInfo? offer;
    private bool downloaded;

    private VelopackEngine(Uri uri, HttpClient http, IVelopackLocator? locator) =>
        manager = new(() => new GamesUpdateManager(new WindowsFeed(uri, http), locator));

    public static VelopackEngine? Create(string? feed, HttpClient http, IVelopackLocator? locator = null) =>
        Uri.TryCreate(feed, UriKind.Absolute, out var uri) && LibraryClient.IsHttps(uri) && uri.AbsolutePath.EndsWith('/')
            ? new(uri, http, locator) : null;

    public async Task<string?> CheckAsync()
    {
        offer = null;
        downloaded = false;
        var updater = manager.Value;
        if (!updater.IsInstalled || updater.AppId != PackageId) throw new UpdatesNotInstalledException();
        var update = await updater.CheckForUpdatesAsync().ConfigureAwait(false);
        if (update is null) return null;
        if (update.IsDowngrade || update.TargetFullRelease.Version.CompareTo(updater.CurrentVersion) <= 0)
            throw new InvalidDataException("Expected a newer Games update.");
        offer = update;
        return update.TargetFullRelease.Version.ToString();
    }

    public async Task DownloadAsync(Action<int> progress, CancellationToken token)
    {
        var update = offer ?? throw new InvalidOperationException("No update offered.");
        downloaded = false;
        var updater = manager.Value;
        await updater.DownloadUpdatesAsync(update, progress, token).ConfigureAwait(false);
        // Velopack can return without hashing when the final path already exists. Take its lock
        // again to verify and, on a proven mismatch, remove only this offer's package.
        using var cacheLock = await updater.AcquireCacheLockAsync().ConfigureAwait(false);
        using var verified = await OpenVerifiedPackageAsync(update.TargetFullRelease, token, removeCorruptPackage: true).ConfigureAwait(false);
        token.ThrowIfCancellationRequested();
        downloaded = true;
    }

    public async Task RestartAsync(CancellationToken token)
    {
        if (!downloaded || offer is not { } update) throw new InvalidOperationException("No downloaded update.");
        FileStream verified;
        try { verified = await OpenVerifiedPackageAsync(update.TargetFullRelease, token).ConfigureAwait(false); }
        catch (CachedUpdateVerificationException) { downloaded = false; throw; }
        // Keep the read handle open through launch to deny writes and replacements during handoff on Windows.
        using (verified)
        {
            token.ThrowIfCancellationRequested();
            manager.Value.ApplyUpdatesAndRestart(update.TargetFullRelease, []);
        }
    }

    private async Task<FileStream> OpenVerifiedPackageAsync(VelopackAsset asset, CancellationToken token, bool removeCorruptPackage = false)
    {
        FileStream? stream = null;
        try
        {
            token.ThrowIfCancellationRequested();
            string path = manager.Value.GetPackagePath(asset);
            stream = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.Read,
                65536, FileOptions.Asynchronous | FileOptions.SequentialScan);
            if (stream.Length != asset.Size || !CryptographicOperations.FixedTimeEquals(
                    await SHA256.HashDataAsync(stream, token).ConfigureAwait(false), Convert.FromHexString(asset.SHA256!)))
            {
                if (removeCorruptPackage)
                {
                    // Windows denies deletion while the read handle is open. Keep Velopack's
                    // lock through both closing the handle and deleting the mismatched file.
                    stream.Dispose();
                    stream = null;
                    token.ThrowIfCancellationRequested();
                    File.Delete(path);
                }
                throw new CachedUpdateVerificationException();
            }
            var verified = stream;
            stream = null; // The caller owns the verified handle.
            return verified;
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException)
        {
            throw new CachedUpdateVerificationException(error);
        }
        finally { stream?.Dispose(); }
    }

    private sealed class GamesUpdateManager(IUpdateSource source, IVelopackLocator? locator)
        : UpdateManager(source, new UpdateOptions
        {
            ExplicitChannel = VelopackEngine.Channel, AllowVersionDowngrade = false, MaximumDeltasBeforeFallback = -1
        }, locator)
    {
        // Match Velopack's internal cache path for the exact filename validated by WindowsFeed.
        internal string GetPackagePath(VelopackAsset asset) => Path.Combine(Locator.PackagesDir!, asset.FileName);
        internal Task<IDisposable> AcquireCacheLockAsync() => AcquireUpdateLock();
    }

    private sealed class WindowsFeed(Uri directory, HttpClient http) : IUpdateSource
    {
        public async Task<VelopackAssetFeed> GetReleaseFeed(IVelopackLogger logger, string? appId, string channel,
            Guid? stagingId = null, VelopackAsset? latestLocalRelease = null)
        {
            if (appId != PackageId || channel != Channel) throw new InvalidDataException("Wrong update identity.");
            using var deadline = new CancellationTokenSource(TimeSpan.FromSeconds(20));
            using var response = await GetAsync($"releases.{Channel}.json", deadline.Token).ConfigureAwait(false);
            using var bytes = await BoundedHttp.ReadAsync(response.Content, 1024 * 1024, deadline.Token).ConfigureAwait(false);
            using var reader = new StreamReader(bytes, new UTF8Encoding(false, true));
            var feed = VelopackAssetFeed.FromJson(await reader.ReadToEndAsync(deadline.Token).ConfigureAwait(false));
            if (feed?.Assets is not { Length: > 0 } assets) throw new InvalidDataException("Missing Windows packages.");
            var full = assets.Where(x => x?.Type == VelopackAssetType.Full).ToArray();
            if (full.Length == 0 || full.Any(asset => !IsValid(asset)) ||
                full.Select(x => x.FileName).Distinct(StringComparer.OrdinalIgnoreCase).Count() != full.Length)
                throw new InvalidDataException("Invalid Games Windows feed.");
            return new VelopackAssetFeed { Assets = full };
        }

        public async Task DownloadReleaseEntry(IVelopackLogger logger, VelopackAsset releaseEntry, string localFile,
            Action<int> progress, CancellationToken cancelToken)
        {
            if (!IsValid(releaseEntry)) throw new InvalidDataException("Invalid Games Windows package.");
            using var deadline = CancellationTokenSource.CreateLinkedTokenSource(cancelToken);
            deadline.CancelAfter(TimeSpan.FromMinutes(15));
            using var response = await GetAsync(releaseEntry.FileName, deadline.Token).ConfigureAwait(false);
            if (response.Content.Headers.ContentLength is long length && length != releaseEntry.Size)
                throw new InvalidDataException("Download size did not match the feed.");
            using var input = await response.Content.ReadAsStreamAsync(deadline.Token).ConfigureAwait(false);
            await using var output = new FileStream(localFile, FileMode.Create, FileAccess.Write, FileShare.None, 65536, useAsync: true);
            long size = await BoundedHttp.CopyAsync(input, output, releaseEntry.Size,
                count => progress((int)(100 * count / releaseEntry.Size)), deadline.Token).ConfigureAwait(false);
            if (size != releaseEntry.Size) throw new InvalidDataException("Incomplete Windows package.");
        }

        private async Task<HttpResponseMessage> GetAsync(string name, CancellationToken token)
        {
            var response = await http.GetAsync(new Uri(directory, name), HttpCompletionOption.ResponseHeadersRead, token).ConfigureAwait(false);
            if (response.StatusCode == System.Net.HttpStatusCode.OK) return response;
            response.Dispose();
            throw new HttpRequestException("Windows update asset is unavailable.");
        }

        private static bool IsValid(VelopackAsset asset) =>
            asset.PackageId == PackageId && asset.Type == VelopackAssetType.Full && asset.Version is { } version &&
            Version.TryParse(version.ToString(), out var numeric) && numeric.Build >= 0 && numeric.Revision < 0 &&
            asset.FileName == $"{PackageId}-{version}-{Channel}-full.nupkg" &&
            asset.Size is > 0 and <= 4L * 1024 * 1024 * 1024 &&
            asset.SHA256 is { Length: 64 } digest && digest.All(Uri.IsHexDigit);
    }
}
