# Games for Windows · first slice

`Games.App` is an unpackaged x64 WinUI 3 desktop app, not a browser wrapper. It opens without sample records. In Settings, provide an operator-controlled HTTPS Games Server origin, or set `GAMES_SERVER_URL` before launch. The server address is kept in memory for the session. Search filters the loaded catalog, and Refresh reads it again. Settings shows the client version and, when reachable, the server build version. Library and transport failures are not shown as an empty catalog.

The development Go server listens on loopback HTTP. For native integration, use a trusted HTTPS endpoint in front of it that forwards to the loopback backend with a loopback Host header. Do not publish the unauthenticated library, disable certificate validation, or allow public access to the backend. Game launches, pairing, profile editing, imports, and save sync are outside this slice.

## Compile and validate

With .NET SDK 10 and Windows SDK build tooling, on x64 Windows from the repository root:

```powershell
dotnet run --project apps/windows/validation/LogicChecks.csproj -c Release
dotnet publish apps/windows/Games.App/Games.App.csproj -c Release -r win-x64
```

Run `Games.exe` from the complete native publish directory. Confirm the folder includes `resources.pri`, `Microsoft.UI.Xaml.dll`, and the .NET runtime. Exercise startup without a server, then a populated, empty, and unreachable HTTPS catalog; check keyboard navigation, window drag/caption controls, and resize/DPI. Native launch and packaging are separate from compile checks.

On the shared Linux/WSL development host, compile against the real WinUI/WinRT references without Windows manifest/PRI tooling:

```sh
source /opt/data/tools/storage-env.sh
export DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1
dotnet run --project apps/windows/validation/LogicChecks.csproj -c Release
dotnet build apps/windows/Games.App/Games.App.csproj -c Release \
  -p:OutputType=Library -p:WindowsAppSDKSelfContained=false \
  -p:PrepareForRunDependsOn=CopyFilesToOutputDirectory
```

The Linux result is a compile-only `Games.dll`, not a launchable or installable distribution.

## Windows updates

There is no published feed; normal builds report Updates unavailable. Release engineering can set `-p:GamesWindowsFeed=<trusted-https-directory-ending-in-slash>` at build time when an actual Games feed exists. Use a dedicated HTTPS origin/directory that directly serves `releases.win-x64.json` and its `Games-<version>-win-x64-full.nupkg` files without redirects. Package ID is `Games`; channel is `win-x64`. The feed is a trusted distribution input and must be under publisher control. Keep it separate from the library origin and from other apps’ releases. No production installer or publication is configured here.

The app discovers updates once after activation when configured, and Settings shares that check gate for the manual action. Download and restart/install are separate explicit actions using Velopack 1.2.161, with downgrade and automatic startup apply disabled. Verify a real older installed build, newer package, explicit download/apply, and reinstall/uninstall behavior on Windows before distributing. Source-bound release notes can follow once there is published Games history.
