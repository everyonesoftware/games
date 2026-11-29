using System.Net;
using System.Reflection;
using Games.Core;
using Microsoft.UI;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Markup;
using Microsoft.UI.Xaml.Controls.Primitives;

namespace Games.App;

internal sealed partial class MainWindow : Window
{
    private static readonly HttpClient UpdateHttp = new(new HttpClientHandler { AllowAutoRedirect = false, UseCookies = false });
    private const string SessionExpired = "Your Games session expired. Sign in again.";
    private readonly Grid root;
    private readonly WindowsUpdates updates;
    private readonly DispatcherQueueTimer sessionExpiryTimer;
    private IReadOnlyList<Game> games = [];
    private CancellationTokenSource? request;
    private CancellationTokenSource? revalidation;
    private (LibraryClient Client, Uri Server)? session;
    private bool foreground;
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
        sessionExpiryTimer = DispatcherQueue.CreateTimer();
        sessionExpiryTimer.IsRepeating = false;
        sessionExpiryTimer.Tick += (_, _) => ArmSessionExpiry();
        Activated += OnActivated;

        C<ToggleButton>("LibraryNav").Click += (_, _) => ShowSettings(false);
        C<ToggleButton>("SettingsNav").Click += (_, _) => ShowSettings(true);
        C<TextBox>("Search").TextChanged += (_, _) => { if (hasLibrary && CanUseWorkspace()) RenderGames(); };
        C<Button>("RefreshLibrary").Click += async (_, _) => { if (CanUseWorkspace()) await LoadLibraryAsync(); };
        C<Button>("SignIn").Click += async (_, _) => await SignInAsync();
        C<PasswordBox>("Password").KeyDown += async (_, args) =>
        {
            if (args.Key != Windows.System.VirtualKey.Enter) return;
            args.Handled = true;
            await SignInAsync();
        };
        C<Button>("SignOut").Click += async (_, _) => await SignOutAsync();

        C<TextBlock>("InstalledVersion").Text = $"Current Version: {assembly.GetName().Version?.ToString(3)}";
        string? feed = assembly.GetCustomAttributes<AssemblyMetadataAttribute>().SingleOrDefault(entry => entry.Key == "GamesWindowsFeed")?.Value;
        updates = new WindowsUpdates(VelopackEngine.Create(feed, UpdateHttp));
        updates.Changed += RenderUpdates;
        C<Button>("CheckUpdates").Click += async (_, _) => { if (CanUseWorkspace()) await updates.CheckAsync(); };
        C<Button>("DownloadUpdate").Click += async (_, _) => { if (CanUseWorkspace()) await updates.DownloadAsync(); };
        C<Button>("RestartUpdate").Click += async (_, _) => { if (CanUseWorkspace()) await updates.RestartAsync(); };
        RenderUpdates();
        Closed += (_, _) =>
        {
            closed = true;
            Activated -= OnActivated;
            sessionExpiryTimer.Stop();
            CancelRevalidation();
            session?.Client.ClearSession();
            session = null;
            CancelRequest();
            ClearLibrary();
            C<PasswordBox>("Password").Password = "";
            updates.Changed -= RenderUpdates;
            updates.Dispose();
        };
    }

    internal void Start()
    {
        _ = updates.StartAsync();
        var address = Environment.GetEnvironmentVariable("GAMES_SERVER_URL");
        if (LibraryClient.ParseServer(address) is { } endpoint)
            C<TextBox>("ServerAddress").Text = endpoint.AbsoluteUri;
        else if (!string.IsNullOrWhiteSpace(address))
            C<TextBlock>("SignInStatus").Text = "The configured server URL is invalid.";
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
        if (!CanUseWorkspace()) return;
        C<ToggleButton>("LibraryNav").IsChecked = !settings;
        C<ToggleButton>("SettingsNav").IsChecked = settings;
        C<Grid>("LibraryPage").Visibility = Show(!settings);
        C<ScrollViewer>("SettingsPage").Visibility = Show(settings);
    }

    private bool ArmSessionExpiry()
    {
        sessionExpiryTimer.Stop();
        if (closed || session is not { } active) return false;
        if (active.Client.SessionTimeRemaining is not { } remaining)
        {
            EnterSignedOut(SessionExpired);
            return false;
        }
        // Recheck absolute UTC after clock changes, and schedule the final tick at the actual deadline.
        sessionExpiryTimer.Interval = TimeSpan.FromTicks(Math.Clamp(remaining.Ticks, TimeSpan.TicksPerMillisecond, TimeSpan.TicksPerSecond));
        sessionExpiryTimer.Start();
        return true;
    }

    private bool CanUseWorkspace() => foreground && C<Grid>("SignedInWorkspace").Visibility == Visibility.Visible && ArmSessionExpiry();

    private async void OnActivated(object sender, WindowActivatedEventArgs args)
    {
        bool active = args.WindowActivationState != WindowActivationState.Deactivated;
        if (closed || active == foreground) return;
        foreground = active;
        if (!foreground)
        {
            // Remove all private controls from view before any subsequent foreground paint.
            C<Grid>("SignedInWorkspace").Visibility = Visibility.Collapsed;
            CancelRevalidation();
            C<TextBlock>("SessionStatus").Visibility = Visibility.Collapsed;
            return;
        }
        if (session is { } retained && ArmSessionExpiry()) await RevalidateAsync(retained);
    }

    private async Task RevalidateAsync((LibraryClient Client, Uri Server) active)
    {
        using var owner = new CancellationTokenSource();
        revalidation = owner;
        C<TextBlock>("SessionStatus").Visibility = Visibility.Visible;
        try
        {
            await active.Client.ReadAccountAsync(active.Server, owner.Token);
        }
        catch (Exception ex) when (IsReadFailure(ex))
        {
            if (ReferenceEquals(revalidation, owner))
                EnterSignedOut(IsUnauthorized(ex) ? SessionExpired : "Couldn’t verify your Games session. Sign in again.");
            return;
        }
        // Another deactivation, logout, expiry or close invalidates this response.
        if (!foreground || !ReferenceEquals(revalidation, owner) || !ArmSessionExpiry()) return;
        revalidation = null;
        RevealWorkspace();
    }

    private void CancelRevalidation()
    {
        var previous = revalidation;
        revalidation = null;
        previous?.Cancel();
    }

    private void RevealWorkspace()
    {
        C<TextBlock>("SessionStatus").Visibility = Visibility.Collapsed;
        C<Grid>("SignedInWorkspace").Visibility = Visibility.Visible;
    }

    private async Task SignInAsync()
    {
        if (closed || session is not null || request is not null) return;
        var passwordBox = C<PasswordBox>("Password");
        if (LibraryClient.ParseServer(C<TextBox>("ServerAddress").Text) is not { } endpoint)
        {
            C<TextBlock>("SignInStatus").Text = "Enter a trusted HTTPS server URL without a path or credentials. HTTP is allowed only on loopback.";
            return;
        }
        var username = C<TextBox>("Username").Text.Trim();
        if (username.Length == 0 || passwordBox.Password.Length == 0)
        {
            C<TextBlock>("SignInStatus").Text = "Enter your username and password.";
            return;
        }
        using var owner = new CancellationTokenSource();
        request = owner;
        SetSignInEnabled(false);
        C<TextBlock>("SignInStatus").Text = "Signing in…";
        var client = new LibraryClient();
        GamesAccount account;
        try
        {
            var attempt = client.SignInAsync(endpoint, username, passwordBox.Password, owner.Token);
            passwordBox.Password = "";
            account = await attempt;
            if (!Owns(owner))
            {
                client.ClearSession();
                return;
            }
        }
        catch (Exception ex) when (IsReadFailure(ex))
        {
            client.ClearSession();
            if (Owns(owner)) C<TextBlock>("SignInStatus").Text = ex switch
            {
                HttpRequestException { StatusCode: HttpStatusCode.Unauthorized } => "The username or password is incorrect.",
                HttpRequestException { StatusCode: HttpStatusCode.TooManyRequests } => "Too many sign-in attempts. Try again later.",
                InvalidDataException => "Games Server returned an invalid sign-in response.",
                _ => "Couldn’t sign in. Check the server URL and connection, then try again.",
            };
            return;
        }
        finally
        {
            if (Owns(owner))
            {
                request = null;
                SetSignInEnabled(true);
            }
        }

        session = (client, endpoint);
        C<TextBlock>("AccountName").Text = $"Signed in as {account.Username}";
        C<TextBlock>("SignInStatus").Text = "";
        C<ScrollViewer>("SignInPage").Visibility = Visibility.Collapsed;
        if (!ArmSessionExpiry()) return;
        if (foreground)
        {
            RevealWorkspace();
            C<ToggleButton>("LibraryNav").Focus(FocusState.Programmatic);
        }
        await LoadLibraryAsync();
    }

    private async Task SignOutAsync()
    {
        if (!CanUseWorkspace() || session is not { } active) return;
        EnterSignedOut("Signed out on this device.", clearCredentials: false);
        try { await active.Client.SignOutAsync(); }
        catch (Exception ex) when (IsReadFailure(ex)) { /* Local sign-out is final even if the server is unavailable. */ }
    }

    private void EnterSignedOut(string status, bool clearCredentials = true)
    {
        if (clearCredentials) session?.Client.ClearSession();
        session = null;
        sessionExpiryTimer.Stop();
        C<Grid>("SignedInWorkspace").Visibility = Visibility.Collapsed;
        C<TextBlock>("SessionStatus").Visibility = Visibility.Collapsed;
        CancelRevalidation();
        CancelRequest();
        ClearLibrary();
        C<TextBox>("Search").Text = "";
        C<TextBlock>("AccountName").Text = "";
        C<TextBlock>("ServerStatus").Text = "";
        C<TextBlock>("LibraryStatus").Text = "";
        C<ProgressBar>("LibraryProgress").Visibility = Visibility.Collapsed;
        C<Button>("RefreshLibrary").IsEnabled = false;
        C<ToggleButton>("LibraryNav").IsChecked = true;
        C<ToggleButton>("SettingsNav").IsChecked = false;
        C<Grid>("LibraryPage").Visibility = Visibility.Visible;
        C<ScrollViewer>("SettingsPage").Visibility = Visibility.Collapsed;
        C<TextBox>("Username").Text = "";
        C<PasswordBox>("Password").Password = "";
        C<TextBlock>("SignInStatus").Text = status;
        C<ScrollViewer>("SignInPage").Visibility = Visibility.Visible;
        C<TextBox>("Username").Focus(FocusState.Programmatic);
    }

    private void SetSignInEnabled(bool enabled)
    {
        C<TextBox>("ServerAddress").IsEnabled = enabled;
        C<TextBox>("Username").IsEnabled = enabled;
        C<PasswordBox>("Password").IsEnabled = enabled;
        C<Button>("SignIn").IsEnabled = enabled;
    }

    private void CancelRequest()
    {
        var previous = request;
        request = null;
        previous?.Cancel();
    }

    private void ClearLibrary()
    {
        games = [];
        hasLibrary = false;
        C<ListView>("GamesList").ItemsSource = null;
    }

    private async Task LoadLibraryAsync()
    {
        if (closed || session is not { } active || request is not null) return;
        using var owner = new CancellationTokenSource();
        request = owner;
        ClearLibrary();
        C<Button>("RefreshLibrary").IsEnabled = false;
        C<ProgressBar>("LibraryProgress").Visibility = Visibility.Visible;
        C<TextBlock>("LibraryStatus").Text = "Loading library…";
        C<TextBlock>("ServerStatus").Text = "Loading library…";
        try
        {
            var result = await active.Client.ReadAsync(active.Server, owner.Token);
            if (!Owns(owner) || !ArmSessionExpiry()) return;
            games = result;
            hasLibrary = true;
            RenderGames();
            C<ProgressBar>("LibraryProgress").Visibility = Visibility.Collapsed;
            C<TextBlock>("ServerStatus").Text = "Library loaded. Reading server version…";
            try
            {
                var version = await active.Client.ReadVersionAsync(active.Server, owner.Token);
                if (Owns(owner) && ArmSessionExpiry()) C<TextBlock>("ServerStatus").Text = $"Connected · Games Server {version}";
            }
            catch (Exception ex) when (IsReadFailure(ex) && !IsUnauthorized(ex))
            {
                if (Owns(owner) && ArmSessionExpiry()) C<TextBlock>("ServerStatus").Text = "Library loaded. Server version is unavailable.";
            }
        }
        catch (Exception ex) when (IsReadFailure(ex))
        {
            if (!Owns(owner)) return;
            if (IsUnauthorized(ex))
            {
                EnterSignedOut(SessionExpired);
                return;
            }
            if (!ArmSessionExpiry()) return;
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
    private static bool IsUnauthorized(Exception error) => error is HttpRequestException { StatusCode: HttpStatusCode.Unauthorized };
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
