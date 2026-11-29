# Games web image

For a local development build, the existing root command still works:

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

Compose binds to loopback and mounts the library read-only in both modes. The library is not authenticated; keep the Compose project's default network free of untrusted peers and use Docker Engine 28+ or an independently verified firewall boundary with older versions.

## Enable bulk upload

Uploads are disabled by default. Use this only on localhost or through a private HTTPS proxy such as Tailscale Serve. The upload key authorizes writes; it does not authenticate library readers. Never expose this service to the public internet.

Set `GAMES_ALLOWED_HOST` to the private hostname only, without a scheme or port. For default-port HTTPS, the proxy may preserve the incoming `Host` or rewrite it to a loopback upstream host; in the latter case the browser's `Origin` must be `https://` plus the configured hostname. For a custom HTTPS port, preserve the incoming `Host` including its port. Forwarded headers are not used to authorize the origin.

Create a dedicated, initially empty directory on a persistent filesystem. Keep it separate from your original library, and back it up along with the library. On a Linux Docker host, give the container's UID/GID `65532:65532` access. Use a single Games Server process per import directory.

```sh
mkdir -p library
sudo install -d -m 0700 -o 65532 -g 65532 /srv/games/imports
export GAMES_UPLOAD_DIR=/srv/games/imports
read -rsp 'Upload key: ' GAMES_UPLOAD_TOKEN; printf '\n'
export GAMES_UPLOAD_TOKEN
docker compose --env-file .env.example -f docker-compose.yml -f apps/web/compose.uploads.yml up -d --build
unset GAMES_UPLOAD_TOKEN
```

Use a unique random key of 24–256 ASCII letters, digits, hyphens or underscores and keep it in your password manager. Provide it again when recreating with the upload overlay; users with permission to inspect Docker container configuration can read it. With an already-published supporting image, use the same overlay and `up -d --no-build --pull never` with `GAMES_IMAGE` set. The original library mount stays read-only. For the standalone binary, set `GAMES_IMPORT_DIR` to the dedicated writable directory and set `GAMES_UPLOAD_TOKEN` in the process environment. Keep the import directory mounted and omit the token to turn off writes while retaining imported catalog entries.

The browser reviews up to 32 files, 1 GiB per file and 2 GiB per batch. It recognizes `.sfc`, `.smc`, `.gba`, standalone `.chd` and `.pbp`. Generic `.bin` and `.rom` files need a platform assignment; `.bin` files paired with `.cue` sheets, `.cue` imports and archives are not supported. A PlayStation CHD set named `Title (Disc 1).chd`, `Title (Disc 2).chd`, and so on is registered as one game. The server does not verify emulator compatibility or inspect ROM formats. It skips identical content already uploaded for that platform, including retries; the original loose-file catalog is not hashed and is not included in that duplicate check. Give any private reverse proxy enough upload size and time for your batch. If the server is stopped mid-transfer, its incomplete hidden staging directory is not cataloged; the operator can remove leftover `.stage-*` directories while the server is stopped.

## Release staging and smoke checks

On a local Docker host or CI runner, run from the repository root using Bash, Git, Docker, curl with `--retry-all-errors`, gzip, and GNU coreutils:

```sh
sha=$(git rev-parse HEAD)
version=0.1.$(git rev-list --count "$sha")
bash apps/web/stage-image.sh "$version" "$sha" /path/to/empty/output
```

The stage script rejects a pre-existing versioned tag, builds once, saves `image.tar.gz`, removes the built tag, reloads that archive, and runs smoke against the reloaded image. Smoke checks OCI metadata, health, running version, the read-only fixture catalog and embedded assets. It also requires a real upload and verifies the resulting catalog record survives container recreation with writes disabled. Only a successful smoke produces the final archive and checksum/size manifest (`web.json`) for the separate publication job. The archive is a CI handoff, not a user download.

To retest an already-loaded image independently:

```sh
bash apps/web/smoke-image.sh "$GAMES_IMAGE" "$version" "$sha"
```

Run `node --test apps/web/tests/docker-image.test.mjs` for the script regression tests. These exercise the command sequence with a Docker stub and a real local HTTP connection reset; they do not replace the real Docker smoke.
