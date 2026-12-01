# Games

A local-first game library with a self-hosted web server and native clients. Games Server indexes an existing library and can accept browser uploads when enabled. Emulator launch, game downloads to devices, and save sync are not implemented.

## Current downloads

[Latest release](https://github.com/everyonesoftware/games/releases/latest)

## Run the web app

Create `library/` at the repository root and add supported files at its top level, or set `GAMES_LIBRARY_DIR` in a copy of `.env.example`. The scanner recognizes `.nes`, `.sfc`, `.smc`, `.cue`, `.chd`, `.pbp`, and `.gba`, regardless of extension case. It indexes names only and does not validate file contents.

```sh
mkdir -p library
docker compose --env-file .env.example up --build
```

Open `http://127.0.0.1:8080`. On a fresh install, [create the first administrator account](apps/web/README.md#first-administrator) before giving anyone else access. Then sign in. The example binds to loopback and mounts the library read-only. Use Docker Engine 28+ or an independently verified firewall boundary with older versions. Keep the Compose project's default network free of untrusted peers. Do not expose the service publicly. Native clients require an operator-controlled, device-trusted private HTTPS endpoint and compatible releases that support accounts.

For private Tailscale access, keep Games bound to loopback and point Tailscale Serve at that listener. Set `GAMES_ALLOWED_HOST` in your Compose env file (or in the standalone server's environment) to the exact hostname from the Tailscale URL, without its scheme, port, or path. Rebuild and recreate the Compose service with your env file, then open the HTTPS URL from a device authorized by your tailnet policy and sign in to Games. Use Serve, not public Funnel.

If you use a custom Compose stack with a Tailscale sidecar sharing the Games network namespace, set `GAMES_ALLOWED_HOST` under the **Games** service's `environment` and use an image built from a version that supports it. Start Games with `-listen 127.0.0.1:8080 -library /library`, point Serve at `http://127.0.0.1:8080`, and omit host `ports` mappings for Games.

For standalone Go server setup, see [the first administrator instructions](apps/web/README.md#first-administrator).

### Add games in bulk

Sign in with an account that has upload permission, open **Add games**, choose or drop files, review the batch, and select **Upload**. Imported games appear in the shared library. See [enable bulk upload](apps/web/README.md#enable-bulk-upload) for the storage setup and supported files.

### Game pages and artwork

Select a game in the web library to see its cover, a faded gameplay background, and game details. Its library platform is shown even without [optional descriptions, platforms, and release dates](apps/web/README.md#game-metadata). The server looks up matching artwork by platform and title in Libretro's public artwork repositories on GitHub; it does not send game files or account details. If no image matches, the cover retains the platform icon and the background stays plain. Set `GAMES_DISABLE_COVERS=1` to disable the cover and background features.

Open the **⋯** menu in **Game details** to change either image independently. Choose a suggestion, add or remove direct HTTPS image links, or restore **Automatic**. Saved choices belong to your Games account. Custom links load directly in your browser; use images you trust. Adding a link does not select it. Removing the selected link restores Automatic unless you choose another image before saving.

With a [game metadata file](apps/web/README.md#game-metadata) configured, Games fills in details for clear title and platform matches. Review matches while adding games, or choose **Game details → ⋯ → Identify** to search and pick a different release later. Accounts that can upload games can change matches for the shared library. A match never changes the game file, assigned platform, or artwork preferences.

## Validate

```sh
cd apps/web
go test -race ./...
go vet ./...
go build -o /tmp/games-web .
node tests/browser.mjs /tmp/games-web
node tests/cover-picker.mjs /tmp/games-web
node tests/game-detail.mjs /tmp/games-web
```

The browser suite needs Playwright and Chromium. For an existing installation, set `PLAYWRIGHT_MODULE` to its `index.mjs` and `CHROME_BIN` to the Chromium executable. See the [Windows](apps/windows/README.md) and [Android](apps/android/README.md) guides for native checks.

## Updates

All four Settings surfaces show the installed version. Windows implements the Velopack flow with a trusted feed supplied at build time. Android and Android TV implement discovery only. Web image discovery and host-driven replacement are not implemented. No feed, signed native release, or live upgrade is available yet. See [the first-slice contract](docs/first-slice.md) for the production acceptance gates.
