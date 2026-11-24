#!/usr/bin/env bash
# Exercise the packaged server against a disposable read-only library.
set -euo pipefail

if (( $# != 3 )) || [[ ! $2 =~ ^0\.1\.[1-9][0-9]*$ || ! $3 =~ ^[0-9a-f]{40}$ ]]; then
  printf 'Usage: %s image version full-source-sha\n' "$0" >&2
  exit 2
fi
image=$1 version=$2 source_sha=$3
inspect_format='{{index .Config.Labels "org.opencontainers.image.source"}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{index .Config.Labels "org.opencontainers.image.version"}}'
metadata=$(docker image inspect --format "$inspect_format" -- "$image")
if [[ $metadata != "https://github.com/everyonesoftware/games $source_sha $version" ]]; then
  printf 'Unexpected OCI source, revision, or version on %s: %s\n' "$image" "$metadata" >&2
  exit 1
fi

temp=$(mktemp -d "${TMPDIR:-/tmp}/games-smoke.XXXXXXXX")
network= container=
cleanup() {
  local status=$?
  trap - EXIT
  if [[ -z $container && -s $temp/cid ]]; then
    container=$(<"$temp/cid")
  fi
  if [[ -n $container ]]; then
    if (( status != 0 )); then docker container logs "$container" >&2 || true; fi
    docker container rm -f "$container" >/dev/null || status=1
  fi
  if [[ -n $network ]]; then docker network rm "$network" >/dev/null || status=1; fi
  rm -rf -- "$temp" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mkdir "$temp/library"
chmod 755 "$temp/library"
fixture=Smoke_Test.SFC
printf 'Not ROM data\n' >"$temp/library/$fixture"
printf 'Unsupported file\n' >"$temp/library/Ignored.txt"
network=$(docker network create --driver bridge "${temp##*/}")
container=$(docker container run --detach --pull never --cidfile "$temp/cid" --network "$network" \
  --publish '127.0.0.1::8080' --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --mount "type=bind,source=$temp/library,target=/library,readonly" -- "$image")
address=$(docker container port "$container" 8080/tcp)
[[ $address =~ ^127\.0\.0\.1:[0-9]+$ ]] || { printf 'Unexpected port mapping: %s\n' "$address" >&2; exit 1; }
base=http://$address
request=(curl --disable --noproxy '*' --silent --show-error --max-time 5)

expect() {
  if [[ $2 != "$3" ]]; then
    printf '%s: expected %s; got %s\n' "$1" "$3" "$2" >&2
    exit 1
  fi
}

# Docker can establish a TCP connection before the app is ready, then reset it.
health=$("${request[@]}" --fail --retry 15 --retry-all-errors --retry-delay 1 --retry-max-time 20 "$base/healthz")
expect /healthz "$health" '{"status":"ok"}'
docker container exec "$container" /games -healthcheck
served_version=$("${request[@]}" --fail "$base/api/v1/version")
expect /api/v1/version "$served_version" "{\"version\":\"$version\"}"
id=$(printf '%s' "$fixture" | sha256sum)
catalog=$("${request[@]}" --fail "$base/api/v1/library")
expect /api/v1/library "$catalog" "{\"games\":[{\"id\":\"${id%% *}\",\"title\":\"Smoke Test\",\"platform\":\"snes\"}]}"
file_status=$("${request[@]}" --output /dev/null --write-out '%{http_code}' "$base/$fixture")
expect "game file HTTP status" "$file_status" 404
index=$("${request[@]}" --fail "$base/")
[[ $index == *'<title>Games</title>'* ]] || { printf 'Missing Games page title.\n' >&2; exit 1; }
for asset in app.js styles.css favicon.svg; do
  body=$("${request[@]}" --fail "$base/$asset")
  [[ -n $body ]] || { printf 'Empty asset: %s\n' "$asset" >&2; exit 1; }
done
printf 'Games image smoke passed: %s\n' "$image"
