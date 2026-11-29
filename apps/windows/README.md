# Games for Windows · first slice

`Games.App` is an unpackaged x64 WinUI 3 desktop app, not a browser wrapper. On the sign-in screen, enter an operator-controlled Games Server origin, username, and password. `GAMES_SERVER_URL` can prefill the origin but does not sign in. The app keeps the session only in memory and does not save passwords. Sign out in Settings to revoke the session and clear the catalog. A protected `401` or the session’s absolute expiry clears the workspace even without user interaction. When the window returns to the foreground, it verifies the same session before showing the library or Settings again. If verification fails, it clears the workspace and asks you to sign in again. Search filters the loaded catalog, and Refresh reads it again. Settings shows the client version and, when reachable, the server build version. Library and transport failures are not shown as an empty catalog.

Use HTTP only with a loopback development server; use device-trusted private HTTPS otherwise. Configure the server and bootstrap a test account as described in `../../docs/accounts.md`. Do not disable certificate validation or allow public access to the backend. Game launches, pairing, profile editing, imports, and save sync are outside this slice.

## Compile and validate

With .NET SDK 10 and Windows SDK build tooling, on x64 Windows from the repository root:

```powershell
dotnet run --project apps/windows/validation/LogicChecks.csproj -c Release
dotnet publish apps/windows/Games.App/Games.App.csproj -c Release -r win-x64
```

Run `Games.exe` from the complete native publish directory. Confirm the folder includes `resources.pri`, `Microsoft.UI.Xaml.dll`, and the .NET runtime. With synthetic accounts, check that startup and rejected sign-in never reveal the library or Settings; then sign in, exercise a populated, empty, and unreachable catalog, sign out, and verify that a protected `401` returns to the same cleared form. Check keyboard navigation, window drag/caption controls, and resize/DPI. Native launch and packaging are separate from compile checks.

For the installed session check, leave a populated library idle with a short-lived fixture session. At the deadline the sign-in form must replace it without an input event. Separately switch to another window from Library and Settings, hold the `/api/v1/auth/session` reply, then return to Games. Only the checking message should be visible until a matching response restores the previous view. Repeat with a `401`, a mismatched response, and a disconnected server; sign-in should return with the old workspace cleared. Release delayed library and session replies after a local expiry and verify neither restores the old workspace.

On the shared Linux/WSL development host, compile against the real WinUI/WinRT references without Windows manifest/PRI tooling:

```sh
source /opt/data/tools/storage-env.sh
export DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1
dotnet run --project apps/windows/validation/LogicChecks.csproj -c Release
dotnet build apps/windows/Games.App/Games.App.csproj -c Release \
  -p:OutputType=Library -p:WindowsAppSDKSelfContained=false \
  -p:PrepareForRunDependsOn=CopyFilesToOutputDirectory
```

The `account` argument to `LogicChecks` selects the synthetic account HTTP and stale-response checks. The Linux result is a compile-only `Games.dll`, not a launchable or installable distribution.

## Windows artwork

`artwork/Games.svg` is the approved Gamepad artwork. To regenerate the Windows assets with Node, Playwright and Chromium, render to a scratch directory and copy only `Games.ico` and `Games.png` into `Games.App/Assets/`:

```sh
node apps/windows/artwork/render.mjs /absolute/path/to/playwright /absolute/path/to/chromium \
  apps/windows/artwork/Games.svg /absolute/path/to/scratch/output
```

The ICO supplies the executable and window icons; Velopack also uses it for the Setup icon. The PNG supplies the custom title bar and installer splash. The pinned pack check requires the installer artwork at the package root and validates it and the application payload against the publish output. On Windows, also inspect the installed shortcut and running taskbar icon; a Linux compile or pack probe does not verify Explorer's rendering.

## Stage and smoke-test an unsigned installer

From the repository root on native x64 Windows with PowerShell 7.2+, .NET 10 and the Windows SDK, use the version and source selected by CI (for a local checkout, `0.1.<commit count>` and the full HEAD SHA):

```powershell
$Source = git rev-parse HEAD
$Version = "0.1.$(git rev-list --count HEAD)"
$Stage = Join-Path $PWD.Path 'dist/windows-release'
pwsh -NoProfile -File apps/windows/stage-release.ps1 -Version $Version -Source $Source -OutputDirectory $Stage
pwsh -NoProfile -File apps/windows/test-installer.ps1 -InstallerPath (Join-Path $Stage "Games-Windows-$Version.exe") -EvidenceDirectory dist/windows-smoke
```

The stage directory must be absolute and empty or absent. Staging publishes the self-contained WinUI application with native PRI, checks its `version+source` metadata, and packs with Velopack **1.2.161**. It checks feed digests, that Setup embeds the same full package, and that the package contains the complete publish tree. The raw packager names are `Games-win-x64-Setup.exe` and `Games-<version>-win-x64-full.nupkg`. Only Setup is renamed. Staged assets are `Games-Windows-<version>.exe`, its `.sha256` sidecar, `releases.win-x64.json`, and the unmodified `.nupkg`; `windows.json` records platform, version, source, and each asset’s name, SHA-256 and size. These files are unsigned; Windows may warn. Staging does not publish anything.

Run the smoke only in an unlocked, disposable hosted Windows account with no Games installation. It installs into an isolated temporary directory, launches `current/Games.exe` without a library server, requires a responsive visible window and saves `window.png`, closes the window, and verifies removal after `Update.exe --uninstall --silent`. Set a five-minute CI step timeout and retain the evidence directory even on failure. This does not test a live library or in-app upgrade.

For a naming/integrity-only probe, set `GAMES_TEST_X64_PE` to a disposable x64 Windows PE fixture and run `pwsh -File apps/windows/validation/PackagingChecks.ps1 -VpkPath <path-to-vpk-1.2.161>`. The probe can run under Linux; it does not replace the hosted smoke.

## Windows updates

There is no published feed; normal builds report Updates unavailable. When an actual Games feed exists, pass `-Feed <trusted-https-directory-ending-in-slash>` to staging (or `-p:GamesWindowsFeed=...` to a direct `dotnet publish`). A private GitHub release is not an anonymous update feed; do not embed credentials. Use a dedicated HTTPS origin/directory that directly serves `releases.win-x64.json` and its `Games-<version>-win-x64-full.nupkg` files without redirects. Package ID is `Games`; channel is `win-x64`. The feed is a trusted distribution input and must be under publisher control. Keep it separate from the library origin and from other apps’ releases. No production installer or publication is configured here.

The app discovers updates once after activation when configured, and Settings shares that check gate for the manual action. Download and restart/install are separate explicit actions using Velopack 1.2.161, with downgrade and automatic startup apply disabled. Verify a real older installed build, newer package, explicit download/apply, and reinstall/uninstall behavior on Windows before distributing. Source-bound release notes can follow once there is published Games history.
