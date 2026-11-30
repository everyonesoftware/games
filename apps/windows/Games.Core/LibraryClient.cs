using System.Net;
using System.Text.Json;

namespace Games.Core;

public sealed record Game(string Id, string Title, string Platform)
{
    public string PlatformName => Platform switch
    {
        "nes" => "NES", "snes" => "Super Nintendo", "psx" => "PlayStation", "gba" => "Game Boy Advance", _ => Platform
    };
}

public sealed partial class LibraryClient
{
    private const int MaxCatalogBytes = 1024 * 1024;
    private const int MaxGames = 2000;

    public static Uri? ParseServer(string? text) =>
        Uri.TryCreate(text?.Trim(), UriKind.Absolute, out var uri) && IsServerOrigin(uri) ? uri : null;

    internal static bool IsHttps(Uri uri) => uri.IsAbsoluteUri && uri.Scheme == Uri.UriSchemeHttps &&
        uri.Host.Length > 0 && uri.UserInfo.Length == 0 && uri.Query.Length == 0 && uri.Fragment.Length == 0;

    private static bool IsServerOrigin(Uri uri) => uri.IsAbsoluteUri && uri.AbsolutePath == "/" &&
        (IsHttps(uri) || (uri.Scheme == Uri.UriSchemeHttp && uri.IsLoopback &&
            (uri.Host.Equals("localhost", StringComparison.OrdinalIgnoreCase) ||
                uri.HostNameType is UriHostNameType.IPv4 or UriHostNameType.IPv6) &&
            uri.UserInfo.Length == 0 && uri.Query.Length == 0 && uri.Fragment.Length == 0));

    public async Task<IReadOnlyList<Game>> ReadAsync(Uri server, CancellationToken cancellationToken = default)
    {
        var session = RequireSession(server);
        using var json = await GetAsync(session, "/api/v1/library?include=nes", MaxCatalogBytes, cancellationToken).ConfigureAwait(false);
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
            if (!ids.Add(id) || platform is not ("nes" or "snes" or "psx" or "gba"))
                throw new InvalidDataException("Duplicate ID or unsupported platform.");
            results.Add(new Game(id, title, platform));
        }
        EnsureCurrentSession(session, cancellationToken);
        return results.AsReadOnly();
    }

    public async Task<Version> ReadVersionAsync(Uri server, CancellationToken cancellationToken = default)
    {
        var session = RequireSession(server);
        using var json = await GetAsync(session, "/api/v1/version", 4096, cancellationToken).ConfigureAwait(false);
        if (Version.TryParse(ReadString(json.RootElement, "version"), out var version) && version.Build >= 0 && version.Revision < 0)
        {
            EnsureCurrentSession(session, cancellationToken);
            return version;
        }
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

    private async Task<JsonDocument> GetAsync(Credentials session, string path, int maxBytes, CancellationToken cancellationToken)
    {
        using var deadline = Deadline(cancellationToken);
        EnsureCurrentSession(session, deadline.Token);
        using var request = CreateRequest(HttpMethod.Get, session.Server, path, session);
        using var response = await http.SendAsync(request, HttpCompletionOption.ResponseHeadersRead, deadline.Token).ConfigureAwait(false);
        deadline.Token.ThrowIfCancellationRequested();
        if (response.StatusCode == HttpStatusCode.Unauthorized) ClearSession();
        EnsureStatus(response, HttpStatusCode.OK);
        var json = await ReadJsonAsync(response, maxBytes, deadline.Token).ConfigureAwait(false);
        try { EnsureCurrentSession(session, deadline.Token); }
        catch { json.Dispose(); throw; }
        return json;
    }

    private static async Task<JsonDocument> ReadJsonAsync(HttpResponseMessage response, int maxBytes, CancellationToken token)
    {
        if (response.Content.Headers.ContentType?.MediaType is not { } mediaType || !mediaType.Equals("application/json", StringComparison.OrdinalIgnoreCase))
            throw new InvalidDataException("Expected server JSON.");
        using var data = await BoundedHttp.ReadAsync(response.Content, maxBytes, token).ConfigureAwait(false);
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
