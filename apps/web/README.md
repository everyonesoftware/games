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

## Release staging and smoke checks

On a local Docker host or CI runner, run from the repository root using Bash, Git, Docker, curl with `--retry-all-errors`, gzip, and GNU coreutils:

```sh
sha=$(git rev-parse HEAD)
version=0.1.$(git rev-list --count "$sha")
bash apps/web/stage-image.sh "$version" "$sha" /path/to/empty/output
```

The stage script rejects a pre-existing versioned tag, builds once, saves `image.tar.gz`, removes the built tag, reloads that archive, and runs smoke against the reloaded image. Smoke checks OCI metadata, in-container and host-side health, the running version, the read-only fixture catalog, and the embedded web assets. Only a successful smoke produces the final archive and checksum/size manifest (`web.json`) for the separate publication job. The archive is a CI handoff, not a user download.

To retest an already-loaded image independently:

```sh
bash apps/web/smoke-image.sh "$GAMES_IMAGE" "$version" "$sha"
```

Run `node --test apps/web/tests/docker-image.test.mjs` for the script regression tests. These exercise the command sequence with a Docker stub and a real local HTTP connection reset; they do not replace the real Docker smoke.
