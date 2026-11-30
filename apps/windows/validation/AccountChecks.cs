using System.Net;
using System.Net.Sockets;
using System.Text;
using System.Text.Json;
using Games.Core;

static class AccountChecks
{
    private const string SessionId = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
    private const string ExpiresAt = "2099-01-01T00:00:00.123456789Z";
    internal const string AccountJson = $$"""{"username":"fixture-user","admin":false,"canUpload":true,"sessionId":"{{SessionId}}","expiresAt":"{{ExpiresAt}}"}""";
    private const string Username = "fixture-user";
    private const string Password = "synthetic-password-only";
    private const string Cookie = "games_session=fixture-opaque";
    private const string CookieHeader = "Set-Cookie: " + Cookie + "; Path=/api/v1; HttpOnly; SameSite=Strict\r\n";

    internal static async Task RunAsync()
    {
        await WireContractAsync();
        await RevalidationAsync();
        await LocalDeadlineAsync();
        await LateResponsesAsync();
        Console.WriteLine("Windows account HTTP, isolation, expiry, revalidation and late-response checks passed.");
    }

    private static async Task RevalidationAsync()
    {
        var endpoint = new Uri("https://fixture.example/");
        foreach (string body in new[]
        {
            AccountJson.Replace(SessionId, "B" + SessionId[1..]),
            AccountJson.Replace(Username, "another-user"),
            AccountJson.Replace(ExpiresAt, "2000-01-01T00:00:00Z"),
            AccountJson.Replace(ExpiresAt, "2099-01-01T00:00:00-05:00"),
            AccountJson.Replace("\"sessionId\"", "\"otherField\""),
            AccountJson.Replace("\"sessionId\":", "\"sessionId\":\"bad\",\"sessionId\":"),
            AccountJson.Insert(1, "\"bad\\uD800\":null,"),
        })
        {
            using var handler = new DelayedFixture();
            using var http = new HttpClient(handler);
            var client = new LibraryClient(http);
            var login = Login(client, endpoint);
            handler.Waiting.SetResult(Ok(AccountJson, true));
            await login;
            handler.Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
            var validation = client.ReadAccountAsync(endpoint);
            handler.Waiting.SetResult(Ok(body));
            await ExpectFailure<InvalidDataException>(() => validation);
            await ExpectStatus(() => client.ReadAsync(endpoint), HttpStatusCode.Unauthorized);
        }

        using var delayed = new DelayedFixture();
        using var transport = new HttpClient(delayed);
        var active = new LibraryClient(transport);
        var signIn = Login(active, endpoint);
        delayed.Waiting.SetResult(Ok(AccountJson, true));
        await signIn;
        delayed.Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
        var staleReply = delayed.Waiting;
        using var firstActivation = new CancellationTokenSource();
        var staleValidation = active.ReadAccountAsync(endpoint, firstActivation.Token);
        firstActivation.Cancel();

        delayed.Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
        var nextValidation = active.ReadAccountAsync(endpoint);
        delayed.Waiting.SetResult(Ok(AccountJson));
        Require(await nextValidation == await signIn, "The current foreground request could not revalidate the original session");
        staleReply.SetResult(new HttpResponseMessage(HttpStatusCode.Unauthorized));
        await ExpectFailure<OperationCanceledException>(() => staleValidation);
        Require(active.SessionTimeRemaining is not null, "A canceled foreground request retired a revalidated workspace");

        delayed.Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
        var unavailable = active.ReadAccountAsync(endpoint);
        delayed.Waiting.SetResult(new HttpResponseMessage(HttpStatusCode.ServiceUnavailable));
        await ExpectStatus(() => unavailable, HttpStatusCode.ServiceUnavailable);
        Require(active.SessionTimeRemaining is null, "A failed foreground request left the retained workspace eligible");
    }

    private static async Task LocalDeadlineAsync()
    {
        var endpoint = new Uri("https://fixture.example/");
        var clock = new FixtureClock();
        using var handler = new DelayedFixture();
        using var http = new HttpClient(handler);
        var client = new LibraryClient(http, clock);
        string body = AccountJson.Replace(ExpiresAt, "2099-01-01T00:00:01Z");
        var login = Login(client, endpoint);
        handler.Waiting.SetResult(Ok(body, true));
        await login;
        Require(client.SessionTimeRemaining == TimeSpan.FromSeconds(1), "Absolute deadline did not reach the idle workspace guard");

        handler.Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
        var readReply = handler.Waiting;
        var read = client.ReadAsync(endpoint);
        handler.Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
        var validationReply = handler.Waiting;
        var validation = client.ReadAccountAsync(endpoint);
        clock.Now += TimeSpan.FromSeconds(1);
        Require(client.SessionTimeRemaining is null, "Idle workspace was still eligible at the deadline");
        readReply.SetResult(Ok("""{"games":[]}"""));
        validationReply.SetResult(Ok(body));
        await ExpectFailure<OperationCanceledException>(() => read);
        await ExpectFailure<OperationCanceledException>(() => validation);
        int sent = handler.Requests;
        await client.SignOutAsync();
        await ExpectStatus(() => client.ReadAsync(endpoint), HttpStatusCode.Unauthorized);
        Require(handler.Requests == sent, "Expired session sent another request");

        var fresh = new LibraryClient(http, clock);
        handler.Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
        var expiredLogin = Login(fresh, endpoint);
        handler.Waiting.SetResult(Ok(body, true));
        await ExpectFailure<InvalidDataException>(() => expiredLogin);
    }

    private static async Task WireContractAsync()
    {
        var listener = new TcpListener(IPAddress.Loopback, 0);
        var redirectTarget = new TcpListener(IPAddress.Loopback, 0);
        listener.Start();
        redirectTarget.Start();
        using var deadline = new CancellationTokenSource(TimeSpan.FromSeconds(30));
        var token = deadline.Token;
        try
        {
            var origin = Address(listener);
            var foreign = Address(redirectTarget);
            var client = new LibraryClient();
            var signin = Login(client, origin, token);
            await Reply("POST /api/v1/auth/login", "200 OK", AccountJson, CookieHeader + "Set-Cookie: unrelated=never-send; Path=/api/v1\r\n", login: true);
            Require(await signin == new GamesAccount(Username, false, true), "Did not return the exact login account");
            await ExpectStatus(() => client.ReadAsync(foreign, token), HttpStatusCode.Unauthorized);
            Require(!redirectTarget.Pending(), "Sent a request to a different port on the same host");
            await ExpectStatus(() => client.ReadAsync(new Uri($"http://localhost:{origin.Port}/"), token), HttpStatusCode.Unauthorized);
            Require(!listener.Pending(), "Sent a request to a different host name");

            var readAccount = client.ReadAccountAsync(origin, token);
            await Reply("GET /api/v1/auth/session", "200 OK", AccountJson, expectedCookie: Cookie);
            Require(await readAccount == await signin, "Session account shape changed");
            var readLibrary = client.ReadAsync(origin, token);
            await Reply("GET /api/v1/library?include=nes", "200 OK", """{"games":[{"id":"synthetic","title":"Synthetic game","platform":"gba"}]}""",
                "Set-Cookie: games_session=unsolicited; Path=/api/v1\r\n", expectedCookie: Cookie);
            Require((await readLibrary).Single().Id == "synthetic", "Authenticated read did not yield the library");
            var readVersion = client.ReadVersionAsync(origin, token);
            await Reply("GET /api/v1/version", "200 OK", """{"version":"0.2.0"}""", expectedCookie: Cookie);
            Require(await readVersion == new Version(0, 2, 0), "Authenticated read did not yield the server version");

            var redirect = client.ReadAsync(origin, token);
            await Reply("GET /api/v1/library?include=nes", "307 Temporary Redirect", extra: $"Location: {foreign}api/v1/library\r\n", expectedCookie: Cookie);
            await ExpectStatus(() => redirect, HttpStatusCode.TemporaryRedirect);
            Require(!redirectTarget.Pending(), "Protected request followed a redirect");

            var logout = client.SignOutAsync(token);
            await Reply("POST /api/v1/auth/logout", "204 No Content", extra: "Set-Cookie: games_session=; Path=/api/v1; Max-Age=0\r\n", expectedCookie: Cookie);
            await logout;
            await client.SignOutAsync(token);
            await ExpectStatus(() => client.ReadAsync(origin, token), HttpStatusCode.Unauthorized);
            Require(!listener.Pending(), "Signed-out client sent another request");

            foreach (var (status, expected) in new[]
            {
                ("401 Unauthorized", HttpStatusCode.Unauthorized), ("429 Too Many Requests", HttpStatusCode.TooManyRequests),
                ("307 Temporary Redirect", HttpStatusCode.TemporaryRedirect)
            })
            {
                var fresh = new LibraryClient();
                var failed = Login(fresh, origin, token);
                await Reply("POST /api/v1/auth/login", status, """{"error":"synthetic_failure"}""",
                    CookieHeader + $"Location: {foreign}api/v1/auth/login\r\n", login: true);
                await ExpectStatus(() => failed, expected);
                await ExpectStatus(() => fresh.ReadAsync(origin, token), HttpStatusCode.Unauthorized);
                Require(!redirectTarget.Pending() && !listener.Pending(), "Failed login leaked credentials or installed a cookie");
            }
            foreach (var (body, cookieHeader) in new[]
            {
                (AccountJson, ""), (AccountJson, CookieHeader.Replace("Path=/api/v1", "Path=/")),
                (AccountJson, CookieHeader.Replace("HttpOnly", "HttpOnly; Secure")),
                (AccountJson, CookieHeader.Replace("Path=/api/v1", "Path=/api/v1; Domain=127.0.0.1")),
                (AccountJson, CookieHeader + CookieHeader), ("""{"username":"fixture-user","admin":false}""", CookieHeader),
                (AccountJson.Replace(SessionId, SessionId[..42]), CookieHeader),
                (AccountJson.Replace(SessionId, SessionId[..42] + "="), CookieHeader),
                (AccountJson.Replace(ExpiresAt, "2099-01-01"), CookieHeader),
            })
            {
                var fresh = new LibraryClient();
                var failed = Login(fresh, origin, token);
                await Reply("POST /api/v1/auth/login", "200 OK", body, cookieHeader, login: true);
                await ExpectFailure<InvalidDataException>(() => failed);
                await ExpectStatus(() => fresh.ReadAsync(origin, token), HttpStatusCode.Unauthorized);
            }

            foreach (var path in new[] { "/api/v1/version", "/api/v1/library?include=nes", "/api/v1/auth/session" })
            {
                var expiring = new LibraryClient();
                var loggedIn = Login(expiring, origin, token);
                await Reply("POST /api/v1/auth/login", "200 OK", AccountJson, CookieHeader, login: true);
                await loggedIn;
                Task expired = path switch
                {
                    "/api/v1/version" => expiring.ReadVersionAsync(origin, token),
                    "/api/v1/library?include=nes" => expiring.ReadAsync(origin, token),
                    _ => expiring.ReadAccountAsync(origin, token),
                };
                await Reply($"GET {path}", "401 Unauthorized", """{"error":"unauthorized"}""", expectedCookie: Cookie);
                await ExpectStatus(() => expired, HttpStatusCode.Unauthorized);
                await ExpectStatus(() => expiring.ReadAsync(origin, token), HttpStatusCode.Unauthorized);
                Require(!listener.Pending(), "A protected 401 did not clear the local cookie");
            }

            var unavailable = new LibraryClient();
            var loginBeforeFailedLogout = Login(unavailable, origin, token);
            await Reply("POST /api/v1/auth/login", "200 OK", AccountJson, CookieHeader, login: true);
            await loginBeforeFailedLogout;
            var failedLogout = unavailable.SignOutAsync(token);
            await Reply("POST /api/v1/auth/logout", "503 Service Unavailable", expectedCookie: Cookie);
            await ExpectStatus(() => failedLogout, HttpStatusCode.ServiceUnavailable);
            await ExpectStatus(() => unavailable.ReadAsync(origin, token), HttpStatusCode.Unauthorized);

            async Task Reply(string route, string status, string body = "", string extra = "", string? expectedCookie = null, bool login = false)
            {
                using var socket = await listener.AcceptTcpClientAsync(token);
                using var stream = socket.GetStream();
                using var reader = new StreamReader(stream, Encoding.UTF8, leaveOpen: true);
                Require(await reader.ReadLineAsync(token) == $"{route} HTTP/1.1", "HTTP method or account route did not match");
                var headers = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
                while (await reader.ReadLineAsync(token) is { Length: > 0 } line)
                {
                    var field = line.Split(':', 2);
                    headers.Add(field[0], field[1].Trim());
                }
                Require(headers.GetValueOrDefault("Cookie") == expectedCookie && !headers.ContainsKey("Authorization"), "Wrong or unexpected credentials on a request");
                Require(headers.GetValueOrDefault("X-Games-Session") == (expectedCookie is null ? null : SessionId), "Protected request did not bind to the signed-in session");
                Require(headers.GetValueOrDefault("X-Games-Request") == (route.StartsWith("POST ") ? "1" : null), "Unsafe request header mismatch");
                if (login)
                {
                    Require(headers.GetValueOrDefault("Content-Type")?.StartsWith("application/json", StringComparison.Ordinal) == true &&
                        int.TryParse(headers.GetValueOrDefault("Content-Length"), out _), "Login must send a JSON body");
                    var payload = new char[int.Parse(headers["Content-Length"])]; // The synthetic JSON fixture contains only ASCII.
                    Require(await reader.ReadBlockAsync(payload.AsMemory(), token) == payload.Length, "Login JSON was truncated");
                    using var json = JsonDocument.Parse(new string(payload));
                    Require(json.RootElement.EnumerateObject().Count() == 2 && json.RootElement.GetProperty("username").GetString() == Username &&
                        json.RootElement.GetProperty("password").GetString() == Password, "Login JSON fields mismatch");
                }
                string response = $"HTTP/1.1 {status}\r\nConnection: close\r\nContent-Type: application/json\r\nContent-Length: {Encoding.UTF8.GetByteCount(body)}\r\n{extra}\r\n{body}";
                await stream.WriteAsync(Encoding.UTF8.GetBytes(response), token);
            }
        }
        finally
        {
            listener.Stop();
            redirectTarget.Stop();
        }
    }

    private static async Task LateResponsesAsync()
    {
        var endpoint = new Uri("https://fixture.example/");
        using var handler = new DelayedFixture();
        using var http = new HttpClient(handler);
        var abandoned = new LibraryClient(http);
        var login = Login(abandoned, endpoint);
        abandoned.ClearSession();
        handler.Waiting.SetResult(Ok(AccountJson, true));
        await ExpectFailure<OperationCanceledException>(() => login);
        await ExpectStatus(() => abandoned.ReadAsync(endpoint), HttpStatusCode.Unauthorized);

        var active = new LibraryClient(http);
        handler.Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
        login = Login(active, endpoint);
        handler.Waiting.SetResult(Ok(AccountJson, true));
        await login;
        handler.Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
        var read = active.ReadAsync(endpoint);
        await active.SignOutAsync();
        handler.Waiting.SetResult(Ok("""{"games":[]}"""));
        await ExpectFailure<OperationCanceledException>(() => read);
    }

    private static Task<GamesAccount> Login(LibraryClient client, Uri origin, CancellationToken token = default) =>
        client.SignInAsync(origin, Username, Password, token);

    private static Uri Address(TcpListener listener) => new($"http://127.0.0.1:{((IPEndPoint)listener.LocalEndpoint).Port}/");

    private static HttpResponseMessage Ok(string body, bool login = false)
    {
        var response = new HttpResponseMessage(HttpStatusCode.OK) { Content = new StringContent(body, Encoding.UTF8, "application/json") };
        if (login) response.Headers.Add("Set-Cookie", Cookie + "; Path=/api/v1; Secure; HttpOnly; SameSite=Strict");
        return response;
    }

    private static async Task ExpectStatus(Func<Task> action, HttpStatusCode status)
    {
        try { await action(); }
        catch (HttpRequestException ex) when (ex.StatusCode == status) { return; }
        throw new Exception($"Expected Games HTTP status {status}");
    }

    private static async Task ExpectFailure<T>(Func<Task> action) where T : Exception
    {
        try { await action(); }
        catch (T) { return; }
        throw new Exception($"Expected {typeof(T).Name}");
    }

    private static void Require(bool condition, string failure)
    {
        if (!condition) throw new Exception(failure);
    }

    private sealed class DelayedFixture : HttpMessageHandler
    {
        internal TaskCompletionSource<HttpResponseMessage> Waiting = new(TaskCreationOptions.RunContinuationsAsynchronously);
        internal int Requests;
        protected override Task<HttpResponseMessage> SendAsync(HttpRequestMessage request, CancellationToken cancellationToken)
        {
            Interlocked.Increment(ref Requests);
            return request.RequestUri?.AbsolutePath == "/api/v1/auth/logout"
                ? Task.FromResult(new HttpResponseMessage(HttpStatusCode.NoContent)) : Waiting.Task;
        }
    }

    private sealed class FixtureClock : TimeProvider
    {
        internal DateTimeOffset Now = new(2099, 1, 1, 0, 0, 0, TimeSpan.Zero);
        public override DateTimeOffset GetUtcNow() => Now;
    }
}
