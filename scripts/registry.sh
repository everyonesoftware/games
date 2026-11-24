#!/usr/bin/env bash
set -euo pipefail
mode=${1:?baseline or publish}
image=ghcr.io/${GITHUB_REPOSITORY:?}
repo=https://github.com/$GITHUB_REPOSITORY
head=$(git rev-parse HEAD)
bootstrap=false
if [[ ${GAMES_GHCR_BOOTSTRAP_SHA:-} == "$head" && ${GITHUB_REF:-} == refs/heads/main && ${GITHUB_EVENT_NAME:-} != pull_request ]]; then
  bootstrap=true
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Inspect the provider manifest, then pull that immutable digest to read trusted OCI metadata.
lookup() {
  local tag=$1 result
  if ! result=$(docker buildx imagetools inspect "$image:$tag" --format '{{json .Manifest}}' 2>"$work/error"); then
    if grep -Eiq 'manifest unknown|: not found$' "$work/error"; then return 3; fi
    if grep -Eiq 'failed to fetch (anonymous|oauth) token:.*403 Forbidden|failed to authorize:.*403 Forbidden' "$work/error"; then
      cat "$work/error" >&2; return 4
    fi
    cat "$work/error" >&2; return 1
  fi
  jq -er '.digest | select(test("^sha256:[0-9a-f]{64}$"))' <<<"$result"
}
can_initialize() {
  [[ $1 == 3 || ( $1 == 4 && $bootstrap == true ) ]]
}
read_image() {
  local digest=$1 source version
  docker pull "$image@$digest" >&2 || return 1
  source=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image@$digest") || return 1
  version=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' "$image@$digest") || return 1
  test "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.source"}}' "$image@$digest")" = "$repo" || return 1
  [[ $source =~ ^[0-9a-f]{40}$ && $version =~ ^0\.1\.[1-9][0-9]*$ ]] || return 1
  [[ $(git rev-list --count "$source") == "${version##*.}" ]] || return 1
  printf '%s %s\n' "$source" "$version"
}
if [[ $mode == baseline ]]; then
  if digest=$(lookup latest); then
    metadata=$(read_image "$digest")
    read -r source version <<<"$metadata"
    test "$(lookup "$version")" = "$digest"
    printf '%s\n' "$source"
  else
    code=$?; can_initialize "$code" || exit "$code"
  fi
  exit
fi
[[ $mode == publish ]]
version=${2:?version}; source=${3:?source}; dir=${4:?artifact dir}
[[ $version =~ ^0\.1\.[1-9][0-9]*$ && $source =~ ^[0-9a-f]{40}$ ]]
[[ $(git rev-parse HEAD) == "$source" && $(git rev-list --count HEAD) == "${version##*.}" ]]
jq -e --arg v "$version" --arg s "$source" '.platform == "web" and .version == $v and .source == $s and (.files | length == 1 and .[0].name == "image.tar.gz" and (.[0].sha256 | test("^[0-9a-f]{64}$")))' "$dir/web.json" >/dev/null
[[ $(stat -c '%s' "$dir/image.tar.gz") == "$(jq -er '.files[0].size' "$dir/web.json")" ]]
[[ $(sha256sum "$dir/image.tar.gz" | cut -d ' ' -f 1) == "$(jq -er '.files[0].sha256' "$dir/web.json")" ]]
if latest=$(lookup latest); then
  previous=$(read_image "$latest")
  read -r previous_source previous_version <<<"$previous"
  test "$(lookup "$previous_version")" = "$latest"
  git merge-base --is-ancestor "$previous_source" "$source"
else
  code=$?; can_initialize "$code" || exit "$code"
fi
if versioned=$(lookup "$version"); then
  # Never overwrite a tag. A previous valid attempt can be promoted as-is.
  [[ $(read_image "$versioned") == "$source $version" ]]
else
  code=$?; can_initialize "$code" || exit "$code"
  docker load --input "$dir/image.tar.gz"
  ref=$image:$version
  [[ $(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.source"}}' "$ref") == "$repo" ]]
  [[ $(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$ref") == "$source" ]]
  [[ $(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' "$ref") == "$version" ]]
  docker push "$ref" | tee "$work/push"
  versioned=$(lookup "$version")
  expected=$(awk '/digest: sha256:/ {for(i=1;i<NF;i++) if($i=="digest:") print $(i+1)}' "$work/push")
  [[ $versioned == "$expected" && $(read_image "$versioned") == "$source $version" ]]
fi
if [[ ${latest:-} != "$versioned" ]]; then
  # The exact single image manifest is copied; don't create an index for the alias.
  docker buildx imagetools create --prefer-index=false --tag "$image:latest" "$image@$versioned"
fi
[[ $(lookup latest) == "$versioned" ]]
jq -n --arg source "$source" --arg version "$version" --arg image "$image" --arg digest "$versioned" '{source:$source,version:$version,image:$image,digest:$digest}' > "$dir/published-web.json"
cat "$dir/published-web.json"
