using System.Net;
using System.Net.Http.Headers;
using System.Text.Json;

namespace Games.Core;

public sealed record Game(string Id, string Title, string Platform)
{
    public string PlatformName => Platform switch
    {
        "snes" => "Super Nintendo", "psx" => "PlayStation", "gba" => "Game Boy Advance", _ => Platform
    };
}

public sealed class LibraryClient(HttpClient http)
{
    private const int MaxCatalogBytes = 1024 * 1024;
    private const int MaxGames = 2000;

    public static Uri? ParseServer(string? text) =>
        Uri.TryCreate(text?.Trim(), UriKind.Absolute, out var uri) && IsHttps(uri) && uri.AbsolutePath == "/" ? uri : null;

    internal static bool IsHttps(Uri uri) => uri.IsAbsoluteUri && uri.Scheme == Uri.UriSchemeHttps &&
        uri.Host.Length > 0 && uri.UserInfo.Length == 0 && uri.Query.Length == 0 && uri.Fragment.Length == 0;

    public async Task<IReadOnlyList<Game>> ReadAsync(Uri server, CancellationToken cancellationToken = default)
    {
        using var json = await GetAsync(server, "/api/v1/library", MaxCatalogBytes, cancellationToken).ConfigureAwait(false);
        if (json.RootElement.ValueKind != JsonValueKind.Object ||
            !json.RootElement.TryGetProperty("games", out var games) || games.ValueKind != JsonValueKind.Array)
            throw new InvalidDataException("Expected a games array.");
        int count = games.GetArrayLength();
        if (count > MaxGames) throw new InvalidDataException("Catalog exceeded the record limit.");
        var results = new List<Game>(count);
        var ids = new HashSet<string>(StringComparer.Ordinal);
        foreach (var entry in games.EnumerateArray())
        {
            cancellationToken.ThrowIfCancellationRequested();
            string id = ReadString(entry, "id", maxLength: 128);
            string title = ReadString(entry, "title", maxLength: 240);
            string platform = ReadString(entry, "platform");
            if (!ids.Add(id) || platform is not ("snes" or "psx" or "gba"))
                throw new InvalidDataException("Duplicate ID or unsupported platform.");
            results.Add(new Game(id, title, platform));
        }
        return results.AsReadOnly();
    }

    public async Task<Version> ReadVersionAsync(Uri server, CancellationToken cancellationToken = default)
    {
        using var json = await GetAsync(server, "/api/v1/version", 4096, cancellationToken).ConfigureAwait(false);
        if (Version.TryParse(ReadString(json.RootElement, "version"), out var version) && version.Build >= 0 && version.Revision < 0)
            return version;
        throw new InvalidDataException("Invalid Games Server version.");
    }

    private static string ReadString(JsonElement entry, string key, int maxLength = int.MaxValue)
    {
        try
        {
            if (entry.ValueKind == JsonValueKind.Object && entry.TryGetProperty(key, out var value) &&
                value.ValueKind == JsonValueKind.String && value.GetString() is { Length: > 0 } text &&
                text.Length <= maxLength && !text.Any(char.IsControl) && !string.IsNullOrWhiteSpace(text))
                return text;
        }
        catch (InvalidOperationException) { throw new InvalidDataException("Malformed server text."); }
        throw new InvalidDataException("Missing or invalid server text.");
    }

    private async Task<JsonDocument> GetAsync(Uri server, string path, int maxBytes, CancellationToken cancellationToken)
    {
        if (!IsHttps(server) || server.AbsolutePath != "/") throw new ArgumentException("An HTTPS server origin is required.", nameof(server));
        using var deadline = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
        deadline.CancelAfter(TimeSpan.FromSeconds(15));
        using var request = new HttpRequestMessage(HttpMethod.Get, new Uri(server, path));
        request.Headers.Accept.Add(new MediaTypeWithQualityHeaderValue("application/json"));
        using var response = await http.SendAsync(request, HttpCompletionOption.ResponseHeadersRead, deadline.Token).ConfigureAwait(false);
        if (response.StatusCode != HttpStatusCode.OK)
            throw new HttpRequestException("Games Server did not return OK.", null, response.StatusCode);
        if (response.Content.Headers.ContentType?.MediaType is not { } mediaType || !mediaType.Equals("application/json", StringComparison.OrdinalIgnoreCase))
            throw new InvalidDataException("Expected server JSON.");
        using var data = await BoundedHttp.ReadAsync(response.Content, maxBytes, deadline.Token).ConfigureAwait(false);
        try { return JsonDocument.Parse(data); }
        catch (JsonException) { throw new InvalidDataException("Malformed server JSON."); }
    }
}

internal static class BoundedHttp
{
    internal static async Task<MemoryStream> ReadAsync(HttpContent content, int limit, CancellationToken token)
    {
        using var input = await content.ReadAsStreamAsync(token).ConfigureAwait(false);
        var result = new MemoryStream();
        try
        {
            await CopyAsync(input, result, limit, null, token).ConfigureAwait(false);
            result.Position = 0;
            return result;
        }
        catch { result.Dispose(); throw; }
    }

    internal static async Task<long> CopyAsync(Stream input, Stream output, long limit, Action<long>? progress, CancellationToken token)
    {
        var buffer = new byte[65536];
        long total = 0;
        int read;
        while ((read = await input.ReadAsync(buffer, token).ConfigureAwait(false)) > 0)
        {
            total += read;
            if (total > limit) throw new InvalidDataException("Response exceeded the byte limit.");
            await output.WriteAsync(buffer.AsMemory(0, read), token).ConfigureAwait(false);
            progress?.Invoke(total);
        }
        return total;
    }
}
