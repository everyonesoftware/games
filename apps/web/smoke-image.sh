#!/usr/bin/env bash
# Exercise the packaged server against a disposable read-only library and upload volume.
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
network= container= volume= accounts=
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
  if [[ -n $volume ]]; then docker volume rm "$volume" >/dev/null || status=1; fi
  if [[ -n $accounts ]]; then docker volume rm "$accounts" >/dev/null || status=1; fi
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
volume=$(docker volume create "${temp##*/}-imports")
accounts=$(docker volume create "${temp##*/}-accounts")
admin_password=$(< /proc/sys/kernel/random/uuid)
reader_password=$(< /proc/sys/kernel/random/uuid)
request=(curl --disable --noproxy '*' --silent --show-error --max-time 5)
mutation=(-H 'X-Games-Request: 1')
json=(-H 'Content-Type: application/json')

expect() {
  if [[ $2 != "$3" ]]; then
    printf '%s: expected %s; got %s\n' "$1" "$3" "$2" >&2
    exit 1
  fi
}

start() {
  container=$(docker container run --detach --pull never --cidfile "$temp/cid" --network "$network" \
    --publish '127.0.0.1::8080' --read-only --cap-drop ALL --security-opt no-new-privileges:true \
    --env GAMES_UPLOAD_DIR=/uploads --env GAMES_AUTH_DIR=/accounts \
    --mount "type=bind,source=$temp/library,target=/library,readonly" \
    --mount "type=volume,source=$accounts,target=/accounts" \
    --mount "type=volume,source=$volume,target=/uploads" -- "$image")
  address=$(docker container port "$container" 8080/tcp)
  [[ $address =~ ^127\.0\.0\.1:[0-9]+$ ]] || { printf 'Unexpected port mapping: %s\n' "$address" >&2; exit 1; }
  base=http://$address
  # Docker can establish a TCP connection before the app is ready, then reset it.
  health=$("${request[@]}" --fail --retry 15 --retry-all-errors --retry-delay 1 --retry-max-time 20 "$base/healthz")
  expect /healthz "$health" '{"status":"ok"}'
  docker container exec "$container" /games -healthcheck
}

login() {
  local user=$1 password=$2 response
  local id_pattern='"sessionId"[[:space:]]*:[[:space:]]*"([A-Za-z0-9_-]{43})"'
  response=$(printf '{"username":"%s","password":"%s"}' "$user" "$password" | \
    "${request[@]}" --fail "${mutation[@]}" "${json[@]}" --cookie-jar "$temp/$user.cookies" \
      --data-binary @- "$base/api/v1/auth/login") || return
  [[ $response =~ $id_pattern ]] || { printf 'Missing Games session ID for %s\n' "$user" >&2; return 1; }
  printf '%s' "${BASH_REMATCH[1]}"
}

start
expect 'Anonymous catalog' "$("${request[@]}" -o /dev/null -w '%{http_code}' "$base/api/v1/library")" 401
expect 'Fresh install requires setup' "$("${request[@]}" --fail "$base/api/v1/auth/setup")" '{"required":true}'
created=$(printf '{"username":"admin","password":"%s"}' "$admin_password" | \
  "${request[@]}" --fail "${mutation[@]}" "${json[@]}" --data-binary @- "$base/api/v1/auth/setup")
expect 'First account is administrator' "$created" '{"username":"admin","admin":true,"canUpload":true}'
expect 'Setup closes after creation' "$("${request[@]}" --fail "$base/api/v1/auth/setup")" '{"required":false}'
admin_session=$(login admin "$admin_password")
admin=(--cookie "$temp/admin.cookies" -H "X-Games-Session: $admin_session")
printf '{"username":"reader","password":"%s","canUpload":false}' "$reader_password" | \
  "${request[@]}" --fail "${admin[@]}" "${mutation[@]}" "${json[@]}" \
    --data-binary @- "$base/api/v1/accounts" >/dev/null
reader_session=$(login reader "$reader_password")
reader=(--cookie "$temp/reader.cookies" -H "X-Games-Session: $reader_session")
served_version=$("${request[@]}" --fail "${reader[@]}" "$base/api/v1/version")
expect /api/v1/version "$served_version" "{\"version\":\"$version\"}"
id=$(printf '%s' "$fixture" | sha256sum)
catalog=$("${request[@]}" --fail "${reader[@]}" "$base/api/v1/library")
expect /api/v1/library "$catalog" "{\"games\":[{\"id\":\"${id%% *}\",\"title\":\"Smoke Test\",\"platform\":\"snes\"}]}"
file_status=$("${request[@]}" --output /dev/null --write-out '%{http_code}' "$base/$fixture")
expect "game file HTTP status" "$file_status" 404
index=$("${request[@]}" --fail "$base/")
[[ $index == *'<title>Games</title>'* ]] || { printf 'Missing Games page title.\n' >&2; exit 1; }
for asset in app.js upload.js cover-picker.js game-detail.js identify-picker.js styles.css favicon.svg; do
  body=$("${request[@]}" --fail "$base/$asset")
  [[ -n $body ]] || { printf 'Empty asset: %s\n' "$asset" >&2; exit 1; }
done
printf 'Synthetic upload smoke bytes\n' >"$temp/upload.NES"
manifest='{"games":[{"title":"Upload Smoke","platform":"nes","files":["upload.NES"]}]}'
upload=("${mutation[@]}" --form-string "manifest=$manifest" --form "file=@$temp/upload.NES")
unauthorized=$("${request[@]}" --output /dev/null --write-out '%{http_code}' "${upload[@]}" "$base/api/v1/imports")
expect 'Unauthorized upload' "$unauthorized" 401
upload_status() {
  "${request[@]}" --output /dev/null --write-out '%{http_code}' "${reader[@]}" "${upload[@]}" "$base/api/v1/imports"
}
grant() {
  "${request[@]}" --fail "${admin[@]}" "${mutation[@]}" "${json[@]}" \
    --request PATCH --data "{\"canUpload\":$1}" "$base/api/v1/accounts/reader" >/dev/null
}
expect 'Read-only account upload' "$(upload_status)" 403
grant true
receipt=$("${request[@]}" --fail "${reader[@]}" "${upload[@]}" "$base/api/v1/imports")
[[ $receipt == *'"title":"Upload Smoke","platform":"nes"'* && $receipt == *'"skipped":0}' ]] || { printf 'Missing upload receipt\n' >&2; exit 1; }
uploaded=$("${request[@]}" --fail "${reader[@]}" "$base/api/v1/library?include=nes")
[[ $uploaded == *'"title":"Upload Smoke","platform":"nes"'* && $uploaded == *'"title":"Smoke Test","platform":"snes"'* ]] || { printf 'Missing uploaded or original library record\n' >&2; exit 1; }
cover_path="/api/v1/cover-preferences/${id%% *}"
cover_change='{"selected":"url:https://example.test/cover.png","urls":["https://example.test/cover.png"],"revision":0}'
cover_saved=$("${request[@]}" --fail "${reader[@]}" "${mutation[@]}" "${json[@]}" \
  --request PUT --data "$cover_change" "$base$cover_path")
[[ $cover_saved == *'"selected":"url:https://example.test/cover.png"'* && $cover_saved == *'"revision":1'* ]] || { printf 'Missing saved cover preference\n' >&2; exit 1; }
expect 'Personal cover readback' "$("${request[@]}" --fail "${reader[@]}" "$base$cover_path")" "$cover_saved"
admin_cover=$("${request[@]}" --fail "${admin[@]}" "$base$cover_path")
[[ $admin_cover == *'"selected":"automatic"'* && $admin_cover != *'example.test'* ]] || { printf 'Cover preference leaked to another account\n' >&2; exit 1; }
details_path="/api/v1/game-details/${id%% *}"
expect 'Anonymous game details' "$("${request[@]}" --output /dev/null --write-out '%{http_code}' "$base$details_path")" 401
expect 'Game with no metadata' "$("${request[@]}" --fail "${reader[@]}" "$base$details_path")" '{}'
background_path="/api/v1/background-preferences/${id%% *}"
background_change='{"selected":"url:https://example.test/background.png","urls":["https://example.test/background.png"],"revision":0}'
background_saved=$("${request[@]}" --fail "${reader[@]}" "${mutation[@]}" "${json[@]}" \
  --request PUT --data "$background_change" "$base$background_path")
[[ $background_saved == *'"selected":"url:https://example.test/background.png"'* && $background_saved == *'"revision":1'* ]] || { printf 'Missing saved background preference\n' >&2; exit 1; }
expect 'Changing background does not change the cover' "$("${request[@]}" --fail "${reader[@]}" "$base$cover_path")" "$cover_saved"
expect 'Legacy catalog after NES upload' "$("${request[@]}" --fail "${reader[@]}" "$base/api/v1/library")" "$catalog"
grant false
docker container rm -f "$container" >/dev/null
container=
rm -f -- "$temp/cid"
start
expect 'Setup stays closed after container recreation' "$("${request[@]}" --fail "$base/api/v1/auth/setup")" '{"required":false}'
admin_session=$(login admin "$admin_password")
reader_session=$(login reader "$reader_password")
reader=(--cookie "$temp/reader.cookies" -H "X-Games-Session: $reader_session")
expect 'Catalog after container recreation' "$("${request[@]}" --fail "${reader[@]}" "$base/api/v1/library?include=nes")" "$uploaded"
expect 'Personal cover survives container recreation' "$("${request[@]}" --fail "${reader[@]}" "$base$cover_path")" "$cover_saved"
expect 'Personal background survives container recreation' "$("${request[@]}" --fail "${reader[@]}" "$base$background_path")" "$background_saved"
expect 'Upload after revoking permission and recreating' "$(upload_status)" 403
printf 'Games image smoke passed: %s\n' "$image"
