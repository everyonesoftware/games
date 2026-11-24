#!/usr/bin/env bash
# Build the current checkout; stdout is the resulting image tag.
set -euo pipefail

if (( $# != 0 && $# != 2 )); then
  printf 'Usage: %s [version full-source-sha]\n' "$0" >&2
  exit 2
fi

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
if [[ $(git rev-parse --is-shallow-repository) != false ]]; then
  printf 'A full Git history is required to derive the image version.\n' >&2
  exit 1
fi
source_sha=$(git rev-parse --verify HEAD^{commit})
count=$(git rev-list --count "$source_sha")
version=0.1.$count
if (( $# == 2 )) && [[ $1 != "$version" || $2 != "$source_sha" ]]; then
  printf 'Checkout metadata mismatch: expected version %s and full source SHA %s.\n' "$version" "$source_sha" >&2
  exit 1
fi

image=ghcr.io/everyonesoftware/games:$version
docker build --build-arg "GAMES_VERSION=$version" --build-arg "GAMES_SOURCE_SHA=$source_sha" --tag "$image" . >&2
printf '%s\n' "$image"
