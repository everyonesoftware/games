using System.Net;
using System.Text;
using System.Text.Json;
using System.Xml.Linq;
using Games.Core;

if (args is ["library"] or []) await LibraryContract();
if (args is ["shell"] or []) ShellContract();
if (args is ["icon"] or []) IconContract();
if (args is ["updates"] or []) await UpdateChecks.RunAsync();
if (args is ["velopack"] or []) await VelopackChecks.RunAsync();
if (args is ["velopack"] or ["velopack-cache"] or []) await VelopackChecks.RejectInvalidCachedPackageAsync();
if (args is ["velopack"] or ["velopack-apply"] or []) await VelopackChecks.VerifyAgainBeforeApplyAsync();
Console.WriteLine("Windows slice checks passed.");

static void Require(bool condition, string failure)
{
    if (!condition) throw new Exception(failure);
}

static async Task LibraryContract()
{
    Require(LibraryClient.ParseServer("http://localhost:8080") is null, "Plain HTTP accepted");
    Require(LibraryClient.ParseServer("https://user@library.example/") is null, "URL credentials accepted");
    Require(LibraryClient.ParseServer("https://library.example/path") is null, "Unexpected base path accepted");
    var endpoint = LibraryClient.ParseServer(" https://library.example:8443/ ");
    Require(endpoint is not null, "HTTPS operator endpoint not recognized");
    var server = new Fixture();
    using var http = new HttpClient(server);
    var client = new LibraryClient(http);
    var games = await client.ReadAsync(endpoint!);
    Require(games.SequenceEqual([new Game("s1", "One", "snes"), new Game("p2", "Two", "psx"), new Game("g3", "Three", "gba")]), "Library did not retain the exact records/order");
    Require(server.LastUri?.AbsoluteUri == "https://library.example:8443/api/v1/library", "Library route mismatch");
    server.Response = """{"games":[]}""";
    Require((await client.ReadAsync(endpoint!)).Count == 0, "A real empty collection was not empty");
    string titleAtLimit = string.Concat(Enumerable.Repeat("🎮", 120));
    string idAtLimit = new('i', 128);
    server.Response = Catalog([new Game(idAtLimit, titleAtLimit, "snes")]);
    Require((await client.ReadAsync(endpoint!)).Single() == new Game(idAtLimit, titleAtLimit, "snes"), "Field limits are inclusive UTF-16 lengths");
    foreach (var (game, field) in new (Game, string)[]
    {
        (new(idAtLimit + "i", "Valid", "snes"), "oversized ID"),
        (new("x", titleAtLimit + "x", "snes"), "oversized title"),
        (new("", "Valid", "snes"), "empty ID"),
        (new("  ", "Valid", "snes"), "blank ID"),
        (new("x", "  ", "snes"), "blank title"),
        (new("x\u0085y", "Valid", "snes"), "control in ID"),
        (new("x", "Some\tTitle", "snes"), "control in title"),
    })
    {
        server.Response = Catalog([game]);
        await ExpectFailure<InvalidDataException>(() => client.ReadAsync(endpoint!), field);
    }
    var records = Enumerable.Range(0, 2001).Select(i => new Game($"g{i}", "Game", "gba")).ToArray();
    server.Response = Catalog(records.Take(2000));
    Require((await client.ReadAsync(endpoint!)).Count == 2000, "Rejected the 2,000-record boundary");
    server.Response = Catalog(records);
    await ExpectFailure<InvalidDataException>(() => client.ReadAsync(endpoint!), "oversized record count");
    const int byteLimit = 1024 * 1024;
    server.Response = """{"games":[]}""".PadRight(byteLimit);
    Require((await client.ReadAsync(endpoint!)).Count == 0, "Rejected the 1 MiB boundary");
    server.Response += " ";
    await ExpectFailure<InvalidDataException>(() => client.ReadAsync(endpoint!), "oversized byte count");
    foreach (var body in new[] { "{}", "not json", """{"games":[{"id":"x","title":"Broken","platform":"other"}]}""", """{"games":[{"id":"x","title":"A","platform":"snes"},{"id":"x","title":"B","platform":"psx"}]}""", new string(' ', 4 * 1024 * 1024 + 1) })
    {
        server.Response = body;
        await ExpectFailure<InvalidDataException>(() => client.ReadAsync(endpoint!));
    }
    server.Response = """{"games":[]}""";
    server.Status = HttpStatusCode.ServiceUnavailable;
    await ExpectFailure<HttpRequestException>(() => client.ReadAsync(endpoint!));
    server.Status = HttpStatusCode.Found;
    await ExpectFailure<HttpRequestException>(() => client.ReadAsync(endpoint!));
    server.Status = HttpStatusCode.OK;
    server.Response = """{"version":"0.1.0"}""";
    Require(await client.ReadVersionAsync(endpoint!) == new Version(0, 1, 0), "Server build version was not read");
    Require(server.LastUri?.AbsolutePath == "/api/v1/version", "Server version route mismatch");
}

static string Catalog(IEnumerable<Game> games) =>
    JsonSerializer.Serialize(new { games = games.Select(game => new { id = game.Id, title = game.Title, platform = game.Platform }) });

static async Task ExpectFailure<T>(Func<Task> action, string? input = null) where T : Exception
{
    try { await action(); }
    catch (T) { return; }
    throw new Exception($"Expected {typeof(T).Name} for {input ?? "invalid response"}");
}

static void ShellContract()
{
    string file = Path.Combine(AppContext.BaseDirectory, "Shell.xaml");
    Require(File.Exists(file), "Embedded native shell is missing");
    var root = XDocument.Load(file).Root!;
    XNamespace x = "http://schemas.microsoft.com/winfx/2006/xaml";
    var named = root.DescendantsAndSelf().Where(node => node.Attribute(x + "Name") != null)
        .ToDictionary(node => (string)node.Attribute(x + "Name")!, node => node.Name.LocalName);
    foreach (var (name, type) in new (string, string)[] { ("TitleBar", "Border"), ("GamesList", "ListView"), ("ServerAddress", "TextBox"), ("CheckUpdates", "Button"), ("DownloadUpdate", "Button"), ("RestartUpdate", "Button") })
        Require(named.TryGetValue(name, out string? actual) && actual == type, $"Missing native {type} {name}");
    Require(root.DescendantsAndSelf().All(node => node.Attribute(x + "Class") is null), "Runtime XAML has generated-code dependency");
    string window = File.ReadAllText(Path.Combine(AppContext.BaseDirectory, "MainWindow.cs.txt"));
    var lookups = System.Text.RegularExpressions.Regex.Matches(window, "C<(?<type>\\w+)>\\(\"(?<name>\\w+)\"\\)");
    Require(lookups.Count > 10, "Native control lookups were not inspected");
    foreach (System.Text.RegularExpressions.Match lookup in lookups)
    {
        string name = lookup.Groups["name"].Value;
        Require(named.TryGetValue(name, out string? actual) && actual == lookup.Groups["type"].Value, $"Runtime namescope type mismatch: {name}");
    }
}

static void IconContract()
{
    const string icon = "Assets/Games.ico";
    var project = XDocument.Load(Path.Combine(AppContext.BaseDirectory, "Games.App.csproj.txt"));
    Require((string?)project.Descendants("ApplicationIcon").SingleOrDefault() == icon, "The Games executable is missing its approved ApplicationIcon");
    var items = project.Descendants("Content").Where(item => (string?)item.Attribute("CopyToOutputDirectory") == "PreserveNewest" &&
        (string?)item.Attribute("CopyToPublishDirectory") == "PreserveNewest")
        .SelectMany(item => ((string?)item.Attribute("Include") ?? "").Split(';')).ToArray();
    Require(items.Count(path => path == icon) == 1 && items.Count(path => path == "Assets/Games.png") == 1,
        "Games icon and artwork must ship in build and publish output");
    string window = File.ReadAllText(Path.Combine(AppContext.BaseDirectory, "MainWindow.cs.txt"));
    Require(window.Contains("AppWindow.SetIcon(Path.Combine(AppContext.BaseDirectory, \"Assets\", \"Games.ico\"))", StringComparison.Ordinal),
        "AppWindow must load the deployed icon relative to the application");
    var shell = XDocument.Load(Path.Combine(AppContext.BaseDirectory, "Shell.xaml"));
    XNamespace x = "http://schemas.microsoft.com/winfx/2006/xaml";
    var titleBar = shell.Descendants().Single(node => (string?)node.Attribute(x + "Name") == "TitleBar");
    var image = titleBar.Descendants().SingleOrDefault(node => node.Name.LocalName == "Image");
    Require((string?)image?.Attribute("Source") == "ms-appx:///Assets/Games.png" &&
        (string?)image?.Attribute("AutomationProperties.AccessibilityView") == "Raw" &&
        !titleBar.Descendants().Any(node => node.Name.LocalName == "FontIcon"), "The custom title bar must use the decorative approved Games artwork");
    Console.WriteLine("Games Windows icon wiring passed.");
}

sealed class Fixture : HttpMessageHandler
{
    public Uri? LastUri;
    public HttpStatusCode Status = HttpStatusCode.OK;
    public string Response = """{"games":[{"id":"s1","title":"One","platform":"snes"},{"id":"p2","title":"Two","platform":"psx"},{"id":"g3","title":"Three","platform":"gba"}]}""";
    protected override Task<HttpResponseMessage> SendAsync(HttpRequestMessage request, CancellationToken cancellationToken)
    {
        LastUri = request.RequestUri;
        return Task.FromResult(new HttpResponseMessage(Status) { Content = new StringContent(Response, Encoding.UTF8, "application/json") });
    }
}
