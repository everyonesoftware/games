# Games web image

For a local development build, [bootstrap the first administrator](#first-administrator) before using the normal start command:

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

On a fresh install, create a dedicated password file outside the checkout, containing one strong password of at least 12 bytes. Give the server identity (UID/GID `65532:65532` in Docker) read access and keep other users from reading the file. Use your password manager to generate and retain the password. Set `GAMES_BOOTSTRAP_PASSWORD_PATH` to the absolute path on the Docker host, then run from the repository root:

```sh
mkdir -p library
docker compose --env-file .env.example -f docker-compose.yml -f apps/web/compose.bootstrap.yml up -d --build
```

Sign in as `admin` (or the `GAMES_ADMIN_USERNAME` you supplied). After confirming the login, rerun the normal Compose start without the bootstrap overlay to remove the file mount. If deploying a supporting image you already pulled, use `GAMES_IMAGE` and `--no-build --pull never` instead of `--build`. Preserve any upload overlay across recreations. Back up the accounts volume; bootstrap settings never reset an existing admin password.

For a standalone process, set `GAMES_AUTH_DIR` to a dedicated persistent writable directory, `GAMES_ADMIN_USERNAME` to the initial admin name, and `GAMES_ADMIN_PASSWORD_FILE` to the readable password file for the first start. Run `go run . -library ../../library` from `apps/web`. After confirming sign-in, omit the bootstrap variables on subsequent starts. See the [account contract](../../docs/accounts.md) for native client compatibility.

## Sign-in behind private HTTPS

If a reverse proxy terminates HTTPS, set `GAMES_ALLOWED_HOST` to its private hostname only, without a scheme or port. This is required even when uploads are disabled, including deployments that already rewrite Host to loopback. For default-port HTTPS, the proxy may preserve the incoming `Host` or rewrite it to a loopback upstream host; in the latter case the browser's `Origin` must be `https://` plus the configured hostname. For a custom HTTPS port, preserve the incoming `Host` including its port. Forwarded headers are not used to authorize the origin.

## Enable bulk upload

Uploads require both a configured import directory and a signed-in account with upload permission. Admins create accounts and grant **Can upload games** in Settings. Use this only on localhost or through a private HTTPS proxy such as Tailscale Serve. Never expose this service to the public internet.

Create a dedicated, initially empty directory on a persistent filesystem. Keep it separate from your original library, and back it up along with the library. On a Linux Docker host, give the container's UID/GID `65532:65532` access. Use a single Games Server process per import directory.

```sh
mkdir -p library
sudo install -d -m 0700 -o 65532 -g 65532 /srv/games/imports
export GAMES_UPLOAD_DIR=/srv/games/imports
docker compose --env-file .env.example -f docker-compose.yml -f apps/web/compose.uploads.yml up -d --build
```

With an already-published supporting image, use the same overlay and `up -d --no-build --pull never` with `GAMES_IMAGE` set. The original library mount stays read-only. For the standalone binary, set `GAMES_IMPORT_DIR` to the dedicated writable directory. Keep the import directory mounted so imported titles stay in the catalog. The old `GAMES_UPLOAD_TOKEN` is no longer used.

The browser reviews up to 32 files, 1 GiB per file and 2 GiB per batch. It recognizes `.sfc`, `.smc`, `.gba`, standalone `.chd` and `.pbp`. Generic `.bin` and `.rom` files need a platform assignment; `.bin` files paired with `.cue` sheets, `.cue` imports and archives are not supported. A PlayStation CHD set named `Title (Disc 1).chd`, `Title (Disc 2).chd`, and so on is registered as one game. The server does not verify emulator compatibility or inspect ROM formats. It skips identical content already uploaded for that platform, including retries; the original loose-file catalog is not hashed and is not included in that duplicate check. Give any private reverse proxy enough upload size and time for your batch. If the server is stopped mid-transfer, its incomplete hidden staging directory is not cataloged; the operator can remove leftover `.stage-*` directories while the server is stopped.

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
