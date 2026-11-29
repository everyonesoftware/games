# Games

A local-first game library with a self-hosted web server and native clients. Games Server indexes an existing library and can accept browser uploads when enabled. Emulator launch, game downloads to devices, and save sync are not implemented.

## Current downloads

<!-- games-downloads:start -->
| Platform | Version | Download | Status |
| --- | --- | --- | --- |
| Web / Docker | 0.1.16 | [Deploy](#run-the-web-app) · `ghcr.io/everyonesoftware/games:0.1.16` | Private GHCR package |
| Windows x64 | 0.1.12 | [Installer](https://github.com/everyonesoftware/games/releases/download/v0.1.12/Games-Windows-0.1.12.exe) · [SHA-256](https://github.com/everyonesoftware/games/releases/download/v0.1.12/Games-Windows-0.1.12.exe.sha256) | Unsigned |
| Android | 0.1.12 | [APK](https://github.com/everyonesoftware/games/releases/download/v0.1.12/Games-Android-0.1.12.apk) · [SHA-256](https://github.com/everyonesoftware/games/releases/download/v0.1.12/Games-Android-0.1.12.apk.sha256) | Signed |
| Android TV | 0.1.12 | [APK](https://github.com/everyonesoftware/games/releases/download/v0.1.12/Games-Android-TV-0.1.12.apk) · [SHA-256](https://github.com/everyonesoftware/games/releases/download/v0.1.12/Games-Android-TV-0.1.12.apk.sha256) | Signed |
<!-- games-downloads:end -->

## Run the web app

Create `library/` at the repository root and add supported files at its top level, or set `GAMES_LIBRARY_DIR` in a copy of `.env.example`. The scanner recognizes `.sfc`, `.smc`, `.cue`, `.chd`, `.pbp`, and `.gba`. It indexes names only and does not validate file contents.

```sh
mkdir -p library
docker compose --env-file .env.example up --build
```

Open `http://127.0.0.1:8080`. The example binds to loopback and mounts the library read-only. Use Docker Engine 28+ or an independently verified firewall boundary with older versions. Keep the Compose project's default network free of untrusted peers. This development service does not authenticate readers; do not expose it publicly. Native clients require an operator-controlled, device-trusted private HTTPS endpoint.

For private Tailscale access, keep Games bound to loopback and point Tailscale Serve at that listener. Set `GAMES_ALLOWED_HOST` in your Compose env file (or in the standalone server's environment) to the exact hostname from the Tailscale URL, without its scheme, port, or path. Rebuild and recreate the Compose service with your env file, then open the HTTPS URL from a device authorized by your tailnet policy. The hostname setting does not authenticate readers; use Serve, not public Funnel.

If you use a custom Compose stack with a Tailscale sidecar sharing the Games network namespace, set `GAMES_ALLOWED_HOST` under the **Games** service's `environment` and use an image built from a version that supports it. Start Games with `-listen 127.0.0.1:8080 -library /library`, point Serve at `http://127.0.0.1:8080`, and omit host `ports` mappings for Games.

To run without Docker:

```sh
cd apps/web
go run . -library ../../library
```

### Add games in bulk

On a private Games Server with uploads enabled, open **Add games**, choose or drop files, review the batch, enter the upload key, and select **Upload**. Imported games appear in the shared library. See [enable bulk upload](apps/web/README.md#enable-bulk-upload) for the private, opt-in setup and supported files.

## Validate

```sh
cd apps/web
go test -race ./...
go vet ./...
go build -o /tmp/games-web .
node tests/browser.mjs /tmp/games-web
```

The browser suite needs Playwright and Chromium. For an existing installation, set `PLAYWRIGHT_MODULE` to its `index.mjs` and `CHROME_BIN` to the Chromium executable. See the native build links above for the Windows and Android checks.

## Updates

All four Settings surfaces show the installed version. Windows implements the Velopack flow with a trusted feed supplied at build time. Android and Android TV implement discovery only. Web image discovery and host-driven replacement are not implemented. No feed, signed native release, or live upgrade is available yet. See [the first-slice contract](docs/first-slice.md) for the production acceptance gates.
