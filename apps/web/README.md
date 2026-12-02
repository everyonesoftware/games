# Games web image

For a local development build, start the service and then [create the first administrator](#first-administrator):

```sh
mkdir -p library
docker compose --env-file .env.example up --build
```

To build a versioned image locally, run from the repository root with full Git history:

```sh
mkdir -p library
GAMES_IMAGE=$(bash apps/web/build-image.sh)
export GAMES_IMAGE
docker compose --env-file .env.example up -d --no-build --pull never
```

The build tags the current checkout as `ghcr.io/everyonesoftware/games:0.1.N`, where `N` counts commits reachable from `HEAD`. The image carries the source repository, full revision and version as OCI labels, and `/api/v1/version` reports the same version. Local uncommitted edits can be included in a local build; use a clean, full-history checkout for release staging.

Once an image is published privately in GHCR, set `GAMES_IMAGE` to its verified release tag (or digest). Authenticate with a GitHub account that can read the package and a personal access token (classic) with `read:packages`. Enter the token at Docker's password prompt; do not save it in `.env.example` or pass it as an argument.

```sh
export GAMES_IMAGE='ghcr.io/everyonesoftware/games:<published-tag>'
docker login ghcr.io --username YOUR_GITHUB_USERNAME # enter the token when prompted
docker pull "$GAMES_IMAGE"
mkdir -p library
docker compose --env-file .env.example config -q
docker compose --env-file .env.example up -d --no-build --pull never
```

Compose binds to loopback, mounts the original library read-only, and stores accounts in the `games-accounts` volume. Keep the Compose project's default network free of untrusted peers and use Docker Engine 28+ or an independently verified firewall boundary with older versions. Do not remove the accounts volume during an upgrade.

## First administrator

Open the private web app and select **Create administrator account**. The first account becomes the default administrator and can create additional accounts in Settings. Keep access limited to the operator until setup is finished: anyone who can reach an uninitialized instance can claim that account. Then sign in normally; the setup form does not return on restart if the account volume is preserved.

Browser setup is off by default when `GAMES_ALLOWED_HOST` is configured. Set up on loopback before enabling the proxy, or temporarily set `GAMES_ALLOW_REMOTE_SETUP=1` on the Games service **after restricting the private proxy to the operator**. Remove the variable after setup. Never use a public endpoint.

For a custom Docker stack, set `GAMES_AUTH_DIR` and mount a dedicated persistent writable volume there. The server runs as UID/GID `65532:65532`. Check the Games container logs if the setup screen says accounts are unavailable. Never delete existing account data to clear that error; fix the mount or restore from backup instead.

For a standalone process, provision a dedicated persistent writable directory before starting Games (use mode `0700`), set `GAMES_AUTH_DIR` to that directory, and run `go run . -library ../../library` from `apps/web`. Then create the administrator in the web app. See the [account contract](../../docs/accounts.md) for native client compatibility.

## Sign-in behind private HTTPS

If a reverse proxy terminates HTTPS, set `GAMES_ALLOWED_HOST` to its private hostname only, without a scheme or port. This is required even when uploads are disabled, including deployments that already rewrite Host to loopback. For default-port HTTPS, the proxy may preserve the incoming `Host` or rewrite it to a loopback upstream host; in the latter case the browser's `Origin` must be `https://` plus the configured hostname. For a custom HTTPS port, preserve the incoming `Host` including its port. Forwarded headers are not used to authorize the origin.

## Enable bulk upload

Uploads require both a configured import directory and a signed-in account with upload permission. Admins create accounts and grant **Can upload games** in Settings. Use this only on localhost or through a private HTTPS proxy such as Tailscale Serve. Never expose this service to the public internet.

Create a dedicated, initially empty directory on a persistent filesystem. Keep it separate from your original library, and back it up along with the library. On a Linux Docker host, give the container's UID/GID `65532:65532` access. Use a single Games Server process per import directory.

```sh
mkdir -p library
sudo install -d -m 0700 -o 65532 -g 65532 /srv/games/uploads
export GAMES_UPLOAD_DIR=/srv/games/uploads
docker compose --env-file .env.example -f docker-compose.yml -f apps/web/compose.uploads.yml up -d --build
```

With an already-published image that supports `GAMES_UPLOAD_DIR`, use the same overlay and `up -d --no-build --pull never` with `GAMES_IMAGE` set. The overlay uses the host directory as the bind source and sets `GAMES_UPLOAD_DIR=/uploads` inside the container. In a custom stack, set `GAMES_UPLOAD_DIR=/uploads` on the Games service and mount your persistent writable volume at `/uploads`. For the standalone binary, set `GAMES_UPLOAD_DIR` directly to the writable directory.

Existing deployments can keep `GAMES_IMPORT_DIR` and `/imports`. Games uses `GAMES_IMPORT_DIR` only when `GAMES_UPLOAD_DIR` is unset or blank. When changing settings or mount paths, keep the same host directory or named volume so uploaded games stay in the catalog. The original library mount stays read-only. The old `GAMES_UPLOAD_TOKEN` is no longer used.

The browser reviews up to 32 files, 1 GiB per file and 2 GiB per batch. It recognizes `.nes` (original Nintendo), `.sfc`, `.smc`, `.gba`, standalone `.chd` and `.pbp`, regardless of extension case. Generic `.bin` and `.rom` files need a platform assignment; `.bin` files paired with `.cue` sheets, `.cue` imports and archives are not supported. A PlayStation CHD set named `Title (Disc 1).chd`, `Title (Disc 2).chd`, and so on is registered as one game. The server does not verify emulator compatibility or inspect ROM formats. It skips identical content already uploaded for that platform, including retries; the original loose-file catalog is not hashed and is not included in that duplicate check. Give any private reverse proxy enough upload size and time for your batch. If the server is stopped mid-transfer, its incomplete hidden staging directory is not cataloged; the operator can remove leftover `.stage-*` directories while the server is stopped.

## Game metadata

### Search IGDB (recommended)

1. Register a **Confidential** application in the Twitch Developer Console. Copy its Client ID and generate a Client Secret.
2. Sign in to the Games web app as an administrator over your private HTTPS connection. Open **Settings → IGDB**, enter the Client ID and Client Secret, and save. Games checks the connection before saving it; no container restart or environment variables are required.
3. With an account that can upload, open a game and choose **Game details → ⋯ → Identify**. Search, choose a match on the game's platform, and confirm.

Games stores the connection on the persistent accounts volume in an owner-only file. Protect that volume and its backups. Settings never shows the saved secret; enter a new ID and secret together to replace the connection. Existing deployments using `GAMES_IGDB_CLIENT_ID` and `GAMES_IGDB_CLIENT_SECRET` still work until an administrator saves or disconnects a connection in Settings. Disconnecting stops live IGDB searches without deleting previously identified games or reactivating the environment-based connection.

No Twitch sign-in or JSON file is required for players. Opening **Identify** searches IGDB with the game's library title and platform; editing the search sends the new terms instead. Confirming a match looks up the selected IGDB ID. Games does not send ROM files. It saves the selected ID and game details on the accounts volume, so saved details still work offline. This does not change the game file or artwork. IGDB is used for Game Details only; import suggestions still use the optional local catalog below.

### Optional local catalog

Game pages show the library platform by default. To supply descriptions, additional platforms, release dates, or developer names, set `GAMES_METADATA_FILE` to a UTF-8 JSON file readable by Games Server. For Docker, mount the file read-only, for example at `/metadata.json`, and set `GAMES_METADATA_FILE=/metadata.json` inside the container. Restart Games after editing or replacing the file.

Use an array of entries with `title` and `platform` (`nes`, `snes`, `psx`, or `gba`). Everything else is optional. Use distinct, stable `id` values for editions that share a title and platform. IDs use 1–80 ASCII letters, digits, underscores, or hyphens. Existing entries without IDs still work; changing their title or platform changes their derived ID. The file must be at most 1 MiB. This example uses fictional data:

```json
[
  {
    "id": "moon-harbor-snes-jp",
    "title": "Moon Harbor",
    "platform": "snes",
    "description": "Follow the last light along the coast.",
    "platforms": ["SNES", "Game Boy Advance"],
    "releases": [{"label": "SNES · Japan", "date": "1995-09-22"}],
    "developer": "Lowtide Studio"
  }
]
```

An exact title and platform match takes precedence. If it isn't exact, Games can use a single untagged entry after dropping trailing revision or disc tags such as `(Rev 1)` or `(Disc 2)`. Games does not automatically substitute a differently tagged release. Ambiguous or unmatched games can still be imported. The search picker matches title, developer, and release terms within the game's platform. It shows the earliest known release for that platform above other releases. Use `Platform · Region` labels for ports; standard region-only labels such as `Japan` are treated as releases for the entry's assigned platform. **Identify** is independent of the Libretro artwork lookup; game files, library identity, and artwork choices are unchanged.

Accounts with upload permission can choose a local match while reviewing an import, or later from **Game details → ⋯ → Identify** when IGDB isn't configured. An import-time choice is stored alongside the imported files, and a later choice is stored on the persistent accounts volume in `game-matches.json`. Both are shared across readers. Back up both volumes. If a selected local record no longer exists or belongs to a different platform, Games falls back to another valid saved choice or automatic matching. An invalid metadata file doesn't prevent uploading without a match or searching a configured IGDB connection.

## Release staging and smoke checks

On a local Docker host or CI runner, run from the repository root using Bash, Git, Docker, curl with `--retry-all-errors`, gzip, and GNU coreutils:

```sh
sha=$(git rev-parse HEAD)
version=0.1.$(git rev-list --count "$sha")
bash apps/web/stage-image.sh "$version" "$sha" /path/to/empty/output
```

The stage script rejects a pre-existing versioned tag, builds once, saves `image.tar.gz`, removes the built tag, reloads that archive, and runs smoke against the reloaded image. Smoke checks OCI metadata, health, running version, the read-only fixture catalog and embedded assets. It verifies that anonymous reads and writes are rejected, exercises a real account grant and upload, then checks that account permissions and imported records survive container recreation. Only a successful smoke produces the final archive and checksum/size manifest (`web.json`) for the separate publication job. The archive is a CI handoff, not a user download.

To retest an already-loaded image independently:

```sh
bash apps/web/smoke-image.sh "$GAMES_IMAGE" "$version" "$sha"
```

Run `node --test apps/web/tests/docker-image.test.mjs` for the script regression tests. These exercise the command sequence with a Docker stub and a real local HTTP connection reset; they do not replace the real Docker smoke.
