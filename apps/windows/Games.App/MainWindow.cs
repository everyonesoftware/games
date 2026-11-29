using System.Reflection;
using Games.Core;
using Microsoft.UI;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Markup;
using Microsoft.UI.Xaml.Controls.Primitives;

namespace Games.App;

internal sealed partial class MainWindow : Window
{
    private static readonly HttpClient LibraryHttp = new(new HttpClientHandler { AllowAutoRedirect = false, UseCookies = false });
    private static readonly HttpClient UpdateHttp = new(new HttpClientHandler { AllowAutoRedirect = false, UseCookies = false });
    private readonly LibraryClient library = new(LibraryHttp);
    private readonly Grid root;
    private readonly WindowsUpdates updates;
    private IReadOnlyList<Game> games = [];
    private CancellationTokenSource? request;
    private Uri? server;
    private bool closed;
    private bool hasLibrary;

    internal MainWindow()
    {
        var assembly = typeof(MainWindow).Assembly;
        using var shell = assembly.GetManifestResourceStream("Games.App.Shell.xaml") ?? throw new InvalidOperationException("Missing Games shell.");
        using var reader = new StreamReader(shell);
        root = (Grid)XamlReader.Load(reader.ReadToEnd());
        Title = "Games";
        Content = root;
        ExtendsContentIntoTitleBar = true;
        SetTitleBar(C<Border>("TitleBar"));
        AppWindow.SetIcon(Path.Combine(AppContext.BaseDirectory, "Assets", "Games.ico"));
        AppWindow.Resize(new Windows.Graphics.SizeInt32(1060, 730));
        if (Microsoft.UI.Windowing.AppWindowTitleBar.IsCustomizationSupported() &&
            !new Windows.UI.ViewManagement.AccessibilitySettings().HighContrast)
        {
            var chrome = ColorHelper.FromArgb(255, 34, 37, 46);
            AppWindow.TitleBar.ButtonBackgroundColor = chrome;
            AppWindow.TitleBar.ButtonInactiveBackgroundColor = chrome;
            AppWindow.TitleBar.ButtonForegroundColor = Colors.White;
            AppWindow.TitleBar.ButtonInactiveForegroundColor = Colors.LightGray;
        }
        root.Loaded += (_, _) =>
        {
            UpdateTitleBarInsets();
            root.XamlRoot.Changed += (_, _) => UpdateTitleBarInsets();
        };
        root.SizeChanged += (_, _) => UpdateTitleBarInsets();

        C<ToggleButton>("LibraryNav").Click += (_, _) => ShowSettings(false);
        C<ToggleButton>("SettingsNav").Click += (_, _) => ShowSettings(true);
        C<TextBox>("Search").TextChanged += (_, _) => { if (hasLibrary) RenderGames(); };
        C<Button>("RefreshLibrary").Click += async (_, _) => { if (server is { } active) await LoadLibraryAsync(active); };
        C<Button>("ConnectServer").Click += async (_, _) =>
        {
            if (LibraryClient.ParseServer(C<TextBox>("ServerAddress").Text) is not { } endpoint)
            {
                C<TextBlock>("ServerStatus").Text = "Enter an HTTPS server address without a path or credentials.";
                return;
            }
            ShowSettings(false);
            C<ToggleButton>("LibraryNav").Focus(FocusState.Programmatic);
            await LoadLibraryAsync(endpoint);
        };

        C<TextBlock>("InstalledVersion").Text = $"Current Version: {assembly.GetName().Version?.ToString(3)}";
        string? feed = assembly.GetCustomAttributes<AssemblyMetadataAttribute>().SingleOrDefault(entry => entry.Key == "GamesWindowsFeed")?.Value;
        updates = new WindowsUpdates(VelopackEngine.Create(feed, UpdateHttp));
        updates.Changed += RenderUpdates;
        C<Button>("CheckUpdates").Click += async (_, _) => await updates.CheckAsync();
        C<Button>("DownloadUpdate").Click += async (_, _) => await updates.DownloadAsync();
        C<Button>("RestartUpdate").Click += async (_, _) => await updates.RestartAsync();
        RenderUpdates();
        Closed += (_, _) =>
        {
            closed = true;
            request?.Cancel();
            updates.Changed -= RenderUpdates;
            updates.Dispose();
        };
    }

    internal void Start()
    {
        _ = updates.StartAsync();
        var address = Environment.GetEnvironmentVariable("GAMES_SERVER_URL");
        if (LibraryClient.ParseServer(address) is { } endpoint)
        {
            C<TextBox>("ServerAddress").Text = endpoint.AbsoluteUri;
            _ = LoadLibraryAsync(endpoint);
        }
        else if (!string.IsNullOrWhiteSpace(address))
        {
            C<TextBlock>("LibraryStatus").Text = "The configured server address is invalid. Enter an HTTPS address in Settings.";
        }
    }

    private T C<T>(string name) where T : DependencyObject =>
        root.FindName(name) as T ?? throw new InvalidOperationException($"Missing native control {name}.");

    private void UpdateTitleBarInsets()
    {
        var scale = root.XamlRoot?.RasterizationScale ?? 1;
        var bar = AppWindow.TitleBar;
        C<Border>("TitleBar").Padding = new Thickness(16 + bar.LeftInset / scale, 0, 12 + bar.RightInset / scale, 0);
    }

    private void ShowSettings(bool settings)
    {
        C<ToggleButton>("LibraryNav").IsChecked = !settings;
        C<ToggleButton>("SettingsNav").IsChecked = settings;
        C<Grid>("LibraryPage").Visibility = Show(!settings);
        C<ScrollViewer>("SettingsPage").Visibility = Show(settings);
    }

    private async Task LoadLibraryAsync(Uri endpoint)
    {
        if (closed) return;
        var previous = request;
        using var owner = new CancellationTokenSource();
        request = owner;
        previous?.Cancel();
        server = endpoint;
        games = [];
        hasLibrary = false;
        C<ListView>("GamesList").ItemsSource = null;
        C<Button>("RefreshLibrary").IsEnabled = false;
        C<ProgressBar>("LibraryProgress").Visibility = Visibility.Visible;
        C<TextBlock>("LibraryStatus").Text = "Loading library…";
        C<TextBlock>("ServerStatus").Text = "Loading library…";
        try
        {
            var result = await library.ReadAsync(endpoint, owner.Token);
            if (!Owns(owner)) return;
            games = result;
            hasLibrary = true;
            RenderGames();
            C<ProgressBar>("LibraryProgress").Visibility = Visibility.Collapsed;
            C<Button>("RefreshLibrary").IsEnabled = true;
            C<TextBlock>("ServerStatus").Text = "Library loaded. Reading server version…";
            try
            {
                var version = await library.ReadVersionAsync(endpoint, owner.Token);
                if (Owns(owner)) C<TextBlock>("ServerStatus").Text = $"Connected · Games Server {version}";
            }
            catch (Exception ex) when (IsReadFailure(ex))
            {
                if (Owns(owner)) C<TextBlock>("ServerStatus").Text = "Library loaded. Server version is unavailable.";
            }
        }
        catch (Exception ex) when (IsReadFailure(ex))
        {
            if (!Owns(owner)) return;
            string error = ex is InvalidDataException ? "Games Server returned an invalid library." : "Couldn’t reach the Games Server library.";
            C<TextBlock>("LibraryStatus").Text = $"{error} Select Refresh to try again.";
            C<TextBlock>("ServerStatus").Text = error;
        }
        finally
        {
            if (Owns(owner))
            {
                request = null;
                C<ProgressBar>("LibraryProgress").Visibility = Visibility.Collapsed;
                C<Button>("RefreshLibrary").IsEnabled = true;
            }
        }
    }

    private bool Owns(CancellationTokenSource owner) => !closed && ReferenceEquals(request, owner);
    private static bool IsReadFailure(Exception error) => error is HttpRequestException or IOException or InvalidDataException or OperationCanceledException;
    private static Visibility Show(bool value) => value ? Visibility.Visible : Visibility.Collapsed;

    private void RenderGames()
    {
        string query = C<TextBox>("Search").Text.Trim();
        var displayed = games.Where(game => query.Length == 0 || game.Title.Contains(query, StringComparison.OrdinalIgnoreCase) ||
            game.PlatformName.Contains(query, StringComparison.OrdinalIgnoreCase))
            .Select(game => $"{game.Title}  ·  {game.PlatformName}").ToArray();
        C<ListView>("GamesList").ItemsSource = displayed;
        C<TextBlock>("LibraryStatus").Text = games.Count == 0 ? "No games in this library." :
            displayed.Length == 0 ? "No games match your search." :
            displayed.Length == games.Count ? $"{games.Count} {(games.Count == 1 ? "game" : "games")}" : $"{displayed.Length} of {games.Count} games";
    }

    private void RenderUpdates()
    {
        var status = updates.Status;
        C<TextBlock>("UpdateStatus").Text = status.Version is { } version
            ? status.Phase == UpdatePhase.Downloading ? $"Games {version} · {status.Message} {status.Progress}%" : $"Games {version} · {status.Message}"
            : status.Message;
        C<Button>("CheckUpdates").IsEnabled = status.Phase is UpdatePhase.Idle or UpdatePhase.Current or UpdatePhase.Available or UpdatePhase.Error;
        C<Button>("DownloadUpdate").Visibility = Show(status.Phase == UpdatePhase.Available);
        C<Button>("RestartUpdate").Visibility = Show(status.Phase == UpdatePhase.Ready);
        var progress = C<ProgressBar>("UpdateProgress");
        progress.Visibility = Show(status.Phase is UpdatePhase.Checking or UpdatePhase.Downloading or UpdatePhase.Restarting);
        progress.IsIndeterminate = status.Phase is UpdatePhase.Checking or UpdatePhase.Restarting;
        progress.Value = status.Progress;
    }
}
