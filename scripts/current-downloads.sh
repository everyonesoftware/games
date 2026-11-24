#!/usr/bin/env bash
set -euo pipefail
source_sha=${1:?checked out source SHA}
[[ $source_sha =~ ^[0-9a-f]{40}$ ]]
repo=${GH_REPO:?}
work=$(mktemp -d)
trap 'docker logout ghcr.io >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
node scripts/native-release.mjs inventory "$work/native.json"
printf '%s' "${GH_TOKEN:?}" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin >/dev/null
web_source=$(bash scripts/registry.sh baseline)
web_version=
if [[ -n $web_source ]]; then web_version=0.1.$(git rev-list --count "$web_source"); fi

# Do not write atop a newer application commit or overwrite concurrent README edits.
tip=$(gh api "repos/$repo/git/ref/heads/main" --jq .object.sha)
[[ $tip == "$source_sha" ]] || exit 0
gh api --method GET "repos/$repo/contents/README.md" -f ref="$tip" > "$work/readme.json"
jq -er .content "$work/readme.json" | base64 --decode > "$work/original"
node scripts/render-downloads.mjs "$work/original" "$work/native.json" "$repo" "$web_version" > "$work/updated"
if cmp -s "$work/original" "$work/updated"; then exit 0; fi
blob=$(jq -er .sha "$work/readme.json")
[[ $(gh api "repos/$repo/git/ref/heads/main" --jq .object.sha) == "$tip" ]] || exit 0
jq -n --arg sha "$blob" --rawfile readme "$work/updated" '{message:"docs: refresh verified Games downloads",sha:$sha,branch:"main",content:($readme|@base64)}' > "$work/request.json"
gh api --method PUT "repos/$repo/contents/README.md" --input "$work/request.json" > "$work/result.json"
commit=$(jq -er .commit.sha "$work/result.json")
gh api --method GET "repos/$repo/contents/README.md" -f ref="$commit" --jq .content | base64 --decode > "$work/readback"
cmp "$work/updated" "$work/readback"
