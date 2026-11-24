#!/usr/bin/env bash
# Linux/JDK/Android SDK integration test; never uses production signing credentials.
set +x
set -euo pipefail
export LC_ALL=C
cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
work=$(mktemp -d "${TMPDIR:-/tmp}/games-release-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset GAMES_KEYSTORE_PATH GAMES_KEYSTORE_BASE64 GAMES_KEYSTORE_PASSWORD GAMES_KEY_ALIAS GAMES_KEY_PASSWORD

expect_failure() {
    local message=$1; shift
    if "$@" >"$work/failure.log" 2>&1 || ! grep -Fq -- "$message" "$work/failure.log"; then
        cat "$work/failure.log" >&2
        printf 'Expected failure: %s\n' "$message" >&2
        exit 1
    fi
}

if [[ ${1:-} != --stage-only ]]; then
    expect_failure 'Games release signing is required' bash gradlew :app:assemblePhoneRelease --console=plain --max-workers=2
    expect_failure 'Games release signing is required' bash gradlew :app:assembleTvRelease --console=plain --max-workers=2
    expect_failure 'Set all four GAMES release-signing variables' env GAMES_KEY_ALIAS=test bash gradlew :app:help --console=plain --max-workers=2
    for invalid in 0 01 2100000001; do
        expect_failure 'gamesCommitCount must be' bash gradlew :app:help "-PgamesCommitCount=$invalid" --console=plain --max-workers=2
    done
fi

count=$(git rev-list --count HEAD)
source=$(git rev-parse HEAD)
wrong_source=0000000000000000000000000000000000000000
expect_failure 'Source SHA does not match HEAD' bash stage-release.sh phone "$count" "$wrong_source" "$work/out"
expect_failure 'Commit count does not match HEAD' bash stage-release.sh phone "$((count + 1))" "$source" "$work/out"
expect_failure 'Missing GAMES_KEYSTORE_BASE64' bash stage-release.sh phone "$count" "$source" "$work/out"
[[ ! -e $work/out ]]

export GAMES_KEYSTORE_PASSWORD=disposable-test-only GAMES_KEY_PASSWORD=disposable-test-only GAMES_KEY_ALIAS=games-test
"$JAVA_HOME/bin/keytool" -genkeypair -noprompt -keystore "$work/test.p12" -storetype PKCS12 \
    -storepass:env GAMES_KEYSTORE_PASSWORD -keypass:env GAMES_KEY_PASSWORD -alias "$GAMES_KEY_ALIAS" \
    -keyalg RSA -keysize 2048 -validity 2 -dname 'CN=Games disposable test only'
export GAMES_KEYSTORE_BASE64
GAMES_KEYSTORE_BASE64=$(base64 -w0 "$work/test.p12")
"$JAVA_HOME/bin/keytool" -exportcert -keystore "$work/test.p12" -storepass:env GAMES_KEYSTORE_PASSWORD \
    -alias "$GAMES_KEY_ALIAS" -file "$work/test.der"
read -r fingerprint _ < <(sha256sum "$work/test.der")
build_tools=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}/build-tools/36.0.0
for platform in phone tv; do
    bash stage-release.sh "$platform" "$count" "$source" "$work/out"
    prefix=Games-Android; package=com.everyonesoftware.games
    if [[ $platform == tv ]]; then prefix+=-TV; package+=.tv; fi
    apk="$prefix-0.1.$count.apk"
    (cd "$work/out"; sha256sum -c -- "$apk.sha256")
    cert=$("$build_tools/apksigner" verify --print-certs "$work/out/$apk" | awk '/^Signer #[0-9]+ certificate SHA-256 digest: / {print $NF}')
    [[ $cert == "$fingerprint" ]]
    badging=$("$build_tools/aapt" dump badging "$work/out/$apk")
    grep -Fq "package: name='$package' versionCode='$count' versionName='0.1.$count'" <<< "$badging"
    ! grep -Fq 'application-debuggable' <<< "$badging" || exit 1
    node - "$work/out" "$platform" "0.1.$count" "$source" "$apk" <<'JS'
const assert = require('node:assert/strict');
const {createHash} = require('node:crypto');
const {readFileSync} = require('node:fs');
const [out, platform, version, source, apk] = process.argv.slice(2);
const files = [apk, `${apk}.sha256`].map(name => {
    const bytes = readFileSync(`${out}/${name}`);
    return {name, sha256: createHash('sha256').update(bytes).digest('hex'), size: bytes.length};
});
assert.deepEqual(JSON.parse(readFileSync(`${out}/${platform}.json`, 'utf8')), {platform, version, source, files});
JS
    expect_failure 'Staged file already exists' bash stage-release.sh "$platform" "$count" "$source" "$work/out"
done
printf 'Both disposable-signer release artifacts and metadata verified.\n'
