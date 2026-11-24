# Games

A local-first game library with a self-hosted web server and native clients. The first development build indexes a real, read-only library. It does not launch emulators, transfer game files, or sync saves yet.

## Current downloads

<!-- games-downloads:start -->
| Platform | Version | Download | Status |
| --- | --- | --- | --- |
| Web / Docker | — | [Build locally](#run-the-web-app) | Not published |
| Windows x64 | — | [Build locally](apps/windows/README.md) | Not published |
| Android | — | [Build locally](apps/android/README.md) | Not published |
| Android TV | — | [Build locally](apps/android/README.md) | Not published |
<!-- games-downloads:end -->

## Run the web app

Create `library/` at the repository root and add supported files at its top level, or set `GAMES_LIBRARY_DIR` in a copy of `.env.example`. The scanner recognizes `.sfc`, `.smc`, `.cue`, `.chd`, `.pbp`, and `.gba`. It indexes names only and does not validate file contents.

```sh
mkdir -p library
docker compose --env-file .env.example up --build
```

Open `http://127.0.0.1:8080`. The example binds to loopback and mounts the library read-only. Use Docker Engine 28+ or an independently verified firewall boundary with older versions. Keep the dedicated Docker network free of untrusted peers. This development service does not authenticate readers; do not expose it publicly. Native clients require an operator-controlled, device-trusted private HTTPS endpoint.

To run without Docker:

```sh
cd apps/web
go run . -library ../../library
```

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
