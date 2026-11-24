#!/usr/bin/env bash
# Build and stage one signed Games release for the caller; never publishes it.
set +x
set -euo pipefail
export LC_ALL=C

fail() { printf '%s\n' "$*" >&2; exit 1; }
[[ $# == 4 && -n ${4:-} ]] || fail "Usage: $0 <phone|tv> <count> <full sha> <output directory>"
platform=$1 count=$2 source=$3 out=$4
case "$platform" in
    phone) flavor=Phone; prefix=Games-Android; package=com.everyonesoftware.games ;;
    tv) flavor=Tv; prefix=Games-Android-TV; package=com.everyonesoftware.games.tv ;;
    *) fail 'Platform must be phone or tv.' ;;
esac
[[ $count =~ ^[1-9][0-9]{0,9}$ && $count -le 2100000000 ]] || fail 'Count must be a canonical integer in 1..2100000000.'
[[ $source =~ ^[0-9a-f]{40}$ ]] || fail 'Source must be a full lowercase Git SHA.'
android_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
check_source() {
    [[ $(git -C "$android_dir" rev-parse --is-shallow-repository) == false ]] || fail 'Release staging requires full Git history.'
    [[ $(git -C "$android_dir" rev-parse HEAD) == "$source" ]] || fail 'Source SHA does not match HEAD.'
    [[ $(git -C "$android_dir" rev-list --count "$source") == "$count" ]] || fail 'Commit count does not match HEAD.'
}
check_source

for name in GAMES_KEYSTORE_BASE64 GAMES_KEYSTORE_PASSWORD GAMES_KEY_ALIAS GAMES_KEY_PASSWORD; do
    [[ -n ${!name:-} ]] || fail "Missing $name."
done
sdk=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}
[[ -n $sdk ]] || fail 'Set ANDROID_HOME or ANDROID_SDK_ROOT.'
tools=$sdk/build-tools/36.0.0
keytool=${JAVA_HOME:+$JAVA_HOME/bin/}keytool
[[ -x $tools/apksigner && -x $tools/aapt ]] || fail 'Install Android SDK Build Tools 36.0.0.'

version=0.1.$count
apk=$prefix-$version.apk
checksum=$apk.sha256
metadata=$platform.json
for name in "$apk" "$checksum" "$metadata"; do
    [[ ! -e $out/$name && ! -L $out/$name ]] || fail "Staged file already exists: $out/$name"
done

# The decoded key is private and remains outside the checkout and staging directory.
umask 077
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/games-signing.XXXXXXXX")
staging=
created=()
cleanup() {
    local result=$? name
    if (( result != 0 )); then
        for name in "${created[@]}"; do rm -f -- "$out/$name"; done
    fi
    [[ -z $staging ]] || rm -rf -- "$staging"
    rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
printf '%s' "$GAMES_KEYSTORE_BASE64" | base64 --decode > "$work/release.keystore"
unset GAMES_KEYSTORE_BASE64
[[ -s $work/release.keystore ]] || fail 'The decoded Games keystore is empty.'
"$keytool" -exportcert -keystore "$work/release.keystore" -storepass:env GAMES_KEYSTORE_PASSWORD \
    -alias "$GAMES_KEY_ALIAS" -file "$work/release.der" >/dev/null
expected=$(sha256sum < "$work/release.der")
expected=${expected%% *}

GAMES_KEYSTORE_PATH="$work/release.keystore" bash "$android_dir/gradlew" -p "$android_dir" \
    ":app:assemble${flavor}Release" "-PgamesCommitCount=$count" \
    --no-daemon --no-configuration-cache --console=plain --max-workers=2
rm -f -- "$work/release.keystore"
unset GAMES_KEYSTORE_PATH GAMES_KEYSTORE_PASSWORD GAMES_KEY_ALIAS GAMES_KEY_PASSWORD
check_source

# Verify the exact bytes that will be staged, not a different copy or an old output.
cp -- "$android_dir/app/build/outputs/apk/$platform/release/app-$platform-release.apk" "$work/$apk"
report=$("$tools/apksigner" verify --print-certs "$work/$apk")
actual=$(awk '/^Signer #[0-9]+ certificate SHA-256 digest: / {print $NF}' <<< "$report")
[[ $actual == "$expected" ]] || fail 'APK signer does not match the configured Games key.'
badging=$("$tools/aapt" dump badging "$work/$apk")
package_line=${badging%%$'\n'*}
[[ $package_line == "package: name='$package' versionCode='$count' versionName='$version'"* ]] || fail 'APK package or version mismatch.'
[[ $badging != *application-debuggable* ]] || fail 'Release APK is debuggable.'

(cd -- "$work"; sha256sum -- "$apk" > "$checksum"; sha256sum --status -c -- "$checksum")
file_entry() {
    local hash size
    hash=$(sha256sum < "$work/$1"); hash=${hash%% *}
    size=$(wc -c < "$work/$1")
    printf '{"name":"%s","sha256":"%s","size":%s}' "$1" "$hash" "$size"
}
printf '{"platform":"%s","version":"%s","source":"%s","files":[%s,%s]}\n' \
    "$platform" "$version" "$source" "$(file_entry "$apk")" "$(file_entry "$checksum")" > "$work/$metadata"
mkdir -p -- "$out"
staging=$(mktemp -d -- "$out/.games-stage.XXXXXXXX")
cp -- "$work/$apk" "$work/$checksum" "$work/$metadata" "$staging/"
# Link without overwriting; metadata is the last file exposed and marks a complete batch.
for name in "$apk" "$checksum" "$metadata"; do
    ln -T -- "$staging/$name" "$out/$name" || fail "Cannot create staged file: $out/$name"
    created+=("$name")
done
printf 'Staged %s %s (%s) in %s\n' "$platform" "$version" "$source" "$out"
