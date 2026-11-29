using System.Net;
using System.Net.Http.Headers;
using System.Text;
using System.Text.Json;
using System.Text.RegularExpressions;

namespace Games.Core;

public sealed record GamesAccount(string Username, bool Admin, bool CanUpload);

// One client per sign-in attempt. The shared transport never stores cookies; only this client holds its session.
public sealed partial class LibraryClient
{
    private const string CookieName = "games_session";
    private const string ApiPath = "/api/v1";
    private static readonly HttpClient SessionHttp = new(new HttpClientHandler
    {
        AllowAutoRedirect = false,
        UseCookies = false,
        UseProxy = false,
    });
    private readonly HttpClient http;
    private readonly TimeProvider clock;
    private readonly object sessionGate = new();
    private Credentials? credentials;
    private bool started;
    private bool retired;

    public LibraryClient() : this(SessionHttp) { }
    internal LibraryClient(HttpClient http, TimeProvider? clock = null) => (this.http, this.clock) = (http, clock ?? TimeProvider.System);

    public TimeSpan? SessionTimeRemaining
    {
        get
        {
            lock (sessionGate)
            {
                return GetActiveSession(out var remaining) is null ? null : remaining;
            }
        }
    }

    public async Task<GamesAccount> SignInAsync(Uri server, string username, string password, CancellationToken cancellationToken = default)
    {
        if (!IsServerOrigin(server)) throw new ArgumentException("A Games Server origin is required.", nameof(server));
        lock (sessionGate)
        {
            if (started || retired) throw new InvalidOperationException("Use a fresh client to sign in.");
            started = true;
        }
        using var deadline = Deadline(cancellationToken);
        using var request = CreateRequest(HttpMethod.Post, server, ApiPath + "/auth/login");
        request.Content = new StringContent(JsonSerializer.Serialize(new { username, password }), Encoding.UTF8, "application/json");
        using var response = await http.SendAsync(request, HttpCompletionOption.ResponseHeadersRead, deadline.Token).ConfigureAwait(false);
        EnsureStatus(response, HttpStatusCode.OK);
        using var json = await ReadJsonAsync(response, 4096, deadline.Token).ConfigureAwait(false);
        var (account, sessionId, expiresAt) = ParseSession(json.RootElement);
        string cookie = ReadSessionCookie(response, server.Scheme == Uri.UriSchemeHttps);
        lock (sessionGate)
        {
            deadline.Token.ThrowIfCancellationRequested();
            if (retired) throw new OperationCanceledException("The Games sign-in attempt ended.");
            if (expiresAt <= clock.GetUtcNow()) throw new InvalidDataException("Games Server returned an expired session.");
            credentials = new Credentials(server, cookie, sessionId, expiresAt, account.Username);
        }
        return account;
    }

    public async Task<GamesAccount> ReadAccountAsync(Uri server, CancellationToken cancellationToken = default)
    {
        var session = RequireSession(server);
        try
        {
            using var json = await GetAsync(session, ApiPath + "/auth/session", 4096, cancellationToken).ConfigureAwait(false);
            var (account, sessionId, expiresAt) = ParseSession(json.RootElement);
            EnsureCurrentSession(session, cancellationToken);
            // A session's absolute deadline and workspace identity cannot change on revalidation.
            if (sessionId != session.Id || account.Username != session.Username || expiresAt != session.ExpiresAt)
                throw new InvalidDataException("The Games Server session did not match this workspace.");
            return account;
        }
        catch (Exception ex) when (ex is HttpRequestException or IOException or InvalidDataException or OperationCanceledException)
        {
            cancellationToken.ThrowIfCancellationRequested();
            ClearSession();
            throw;
        }
    }

    public async Task SignOutAsync(CancellationToken cancellationToken = default)
    {
        // Detach before any I/O. An unavailable server cannot leave this client signed in.
        if (Retire() is not { } session || session.ExpiresAt <= clock.GetUtcNow()) return;
        using var deadline = Deadline(cancellationToken);
        using var request = CreateRequest(HttpMethod.Post, session.Server, ApiPath + "/auth/logout", session);
        using var response = await http.SendAsync(request, HttpCompletionOption.ResponseHeadersRead, deadline.Token).ConfigureAwait(false);
        EnsureStatus(response, HttpStatusCode.NoContent);
    }

    public void ClearSession() => Retire();

    private Credentials? Retire()
    {
        lock (sessionGate)
        {
            var previous = credentials;
            retired = true;
            credentials = null;
            return previous;
        }
    }

    // Caller holds sessionGate. Once observed expired, a clock change cannot restore the session.
    private Credentials? GetActiveSession(out TimeSpan remaining)
    {
        remaining = default;
        if (credentials is not { } session) return null;
        remaining = session.ExpiresAt - clock.GetUtcNow();
        if (remaining > TimeSpan.Zero) return session;
        credentials = null;
        retired = true;
        return null;
    }

    private Credentials RequireSession(Uri server)
    {
        if (!IsServerOrigin(server)) throw new ArgumentException("A Games Server origin is required.", nameof(server));
        lock (sessionGate)
        {
            if (GetActiveSession(out _) is not { } session || session.Server != server)
                throw new HttpRequestException("Sign in to this Games Server first.", null, HttpStatusCode.Unauthorized);
            return session;
        }
    }

    private void EnsureCurrentSession(Credentials session, CancellationToken token)
    {
        token.ThrowIfCancellationRequested();
        lock (sessionGate)
        {
            if (!ReferenceEquals(session, GetActiveSession(out _)))
                throw new OperationCanceledException("The Games session ended during the request.");
        }
    }

    private static GamesAccount ParseAccount(JsonElement json)
    {
        string username = ReadString(json, "username", 64);
        if (username.Length < 3 || username.Any(ch => ch is not (>= 'a' and <= 'z' or >= '0' and <= '9' or '_' or '-')) ||
            !json.TryGetProperty("admin", out var admin) || admin.ValueKind is not (JsonValueKind.True or JsonValueKind.False) ||
            !json.TryGetProperty("canUpload", out var upload) || upload.ValueKind is not (JsonValueKind.True or JsonValueKind.False))
            throw new InvalidDataException("Invalid Games account.");
        return new GamesAccount(username, admin.GetBoolean(), upload.GetBoolean());
    }

    private static (GamesAccount Account, string Id, DateTimeOffset ExpiresAt) ParseSession(JsonElement json)
    {
        if (json.ValueKind != JsonValueKind.Object) throw new InvalidDataException("Invalid Games session response.");
        var names = new HashSet<string>(StringComparer.Ordinal);
        try
        {
            foreach (var field in json.EnumerateObject())
                if (!names.Add(field.Name)) throw new InvalidDataException("Duplicate field in Games session response.");
        }
        catch (InvalidOperationException) { throw new InvalidDataException("Malformed field name in Games session response."); }
        var account = ParseAccount(json);
        string id = ReadString(json, "sessionId", 43);
        if (id.Length != 43 || id.Any(ch => ch is not (>= 'A' and <= 'Z' or >= 'a' and <= 'z' or >= '0' and <= '9' or '-' or '_')))
            throw new InvalidDataException("Invalid Games session ID.");
        string expiry = ReadString(json, "expiresAt", 40);
        if (!Regex.IsMatch(expiry, @"\A[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|\+00:00)\z") ||
            !json.GetProperty("expiresAt").TryGetDateTimeOffset(out var expiresAt))
            throw new InvalidDataException("Invalid Games session expiry.");
        return (account, id, expiresAt);
    }

    private static string ReadSessionCookie(HttpResponseMessage response, bool requireSecure)
    {
        string? session = null;
        if (response.Headers.TryGetValues("Set-Cookie", out var headers))
        {
            foreach (var header in headers)
            {
                var parts = header.Split(';', StringSplitOptions.TrimEntries);
                if (!parts[0].StartsWith(CookieName + "=", StringComparison.Ordinal)) continue;
                string value = parts[0][(CookieName.Length + 1)..];
                if (session is not null || value.Length is 0 or > 4096 || !value.All(IsCookieOctet))
                    throw new InvalidDataException("Invalid Games session cookie.");
                var attributes = parts.Skip(1).Select(part => part.Split('=', 2, StringSplitOptions.TrimEntries)).ToArray();
                var paths = attributes.Where(item => item[0].Equals("Path", StringComparison.OrdinalIgnoreCase)).ToArray();
                bool secure = attributes.Any(item => item is [var name] && name.Equals("Secure", StringComparison.OrdinalIgnoreCase));
                if (attributes.Any(item => item[0].Equals("Domain", StringComparison.OrdinalIgnoreCase)) ||
                    paths.Length != 1 || paths[0] is not [_, ApiPath] || secure != requireSecure)
                    throw new InvalidDataException("Invalid Games session scope.");
                session = parts[0];
            }
        }
        return session ?? throw new InvalidDataException("Missing Games session cookie.");
    }

    private static bool IsCookieOctet(char ch) => ch is '!' or (>= '#' and <= '+') or (>= '-' and <= ':') or (>= '<' and <= '[') or (>= ']' and <= '~');

    private static CancellationTokenSource Deadline(CancellationToken cancellationToken)
    {
        var deadline = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
        deadline.CancelAfter(TimeSpan.FromSeconds(15));
        return deadline;
    }

    private static HttpRequestMessage CreateRequest(HttpMethod method, Uri server, string path, Credentials? session = null)
    {
        var request = new HttpRequestMessage(method, new Uri(server, path));
        request.Headers.Accept.Add(new MediaTypeWithQualityHeaderValue("application/json"));
        if (method == HttpMethod.Post) request.Headers.Add("X-Games-Request", "1");
        if (session is not null)
        {
            request.Headers.TryAddWithoutValidation("Cookie", session.Cookie);
            request.Headers.Add("X-Games-Session", session.Id);
        }
        return request;
    }

    private static void EnsureStatus(HttpResponseMessage response, HttpStatusCode expected)
    {
        if (response.StatusCode != expected)
            throw new HttpRequestException("Unexpected Games Server status.", null, response.StatusCode);
    }

    private sealed class Credentials(Uri server, string cookie, string id, DateTimeOffset expiresAt, string username)
    {
        internal Uri Server { get; } = server;
        internal string Cookie { get; } = cookie;
        internal string Id { get; } = id;
        internal DateTimeOffset ExpiresAt { get; } = expiresAt;
        internal string Username { get; } = username;
    }
}
