#!/usr/bin/env bash
# Build once, exercise the exact saved archive, and stage it for publication.
set -euo pipefail

if (( $# != 3 )) || [[ ! $1 =~ ^0\.1\.[1-9][0-9]*$ || ! $2 =~ ^[0-9a-f]{40}$ || -z $3 ]]; then
  printf 'Usage: %s version full-source-sha output-dir\n' "$0" >&2
  exit 2
fi
version=$1 source_sha=$2 out=$3
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
image=ghcr.io/everyonesoftware/games:$version
if docker image inspect "$image" >/dev/null 2>&1; then
  printf 'Refusing to replace existing tag %s; use a clean Docker host.\n' "$image" >&2
  exit 1
fi
mkdir -p -- "$out"
for file in image.tar.gz web.json; do
  if [[ -e $out/$file || -L $out/$file ]]; then
    printf 'Refusing to overwrite %s/%s.\n' "$out" "$file" >&2
    exit 1
  fi
done
work=$(mktemp -d -- "$out/.games-stage.XXXXXXXX")
image_id=
cleanup() {
  local status=$? current_id
  if [[ -n $image_id ]] && current_id=$(docker image inspect --format '{{.Id}}' "$image" 2>/dev/null) && [[ $current_id == "$image_id" ]]; then
    docker image rm --no-prune "$image" >/dev/null || status=1
  fi
  rm -rf -- "$work" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

bash "$scripts/build-image.sh" "$version" "$source_sha" >/dev/null
image_id=$(docker image inspect --format '{{.Id}}' "$image")
archive=$work/image.tar.gz
docker image save "$image" | gzip -n >"$archive"
docker image rm --no-prune "$image"
if docker image inspect "$image" >/dev/null 2>&1; then
  printf 'Built tag %s still exists after removal.\n' "$image" >&2
  exit 1
fi
docker image load --input "$archive"
if [[ $(docker image inspect --format '{{.Id}}' "$image") != "$image_id" ]]; then
  printf 'Reloaded image ID does not match the built image.\n' >&2
  exit 1
fi
bash "$scripts/smoke-image.sh" "$image" "$version" "$source_sha"

hash=$(sha256sum <"$archive")
size=$(stat -c %s -- "$archive")
printf '{"platform":"web","version":"%s","source":"%s","files":[{"name":"image.tar.gz","sha256":"%s","size":%s}]}\n' \
  "$version" "$source_sha" "${hash%% *}" "$size" >"$work/web.json"
mv -T -- "$archive" "$out/image.tar.gz"
mv -T -- "$work/web.json" "$out/web.json"
