# Games for Android

Separate Android phone and Android TV apps sign in to the same Games server and share its read-only library. The phone app uses its standard launcher and touch; the TV build has a Leanback launcher and banner, a two-column grid, and D-pad navigation. There are no bundled sample entries, emulator launch, game downloads, or save synchronization.

| Variant | App ID | Debug APK |
| --- | --- | --- |
| Phone | `com.everyonesoftware.games` | `app/build/outputs/apk/phone/debug/app-phone-debug.apk` |
| TV | `com.everyonesoftware.games.tv` | `app/build/outputs/apk/tv/debug/app-tv-debug.apk` |

Debug IDs append `.debug`. Both flavors use `0.1.N` and Android version code `N`, where `N` is `git rev-list --count HEAD` in a full-history checkout. CI can supply the same count with `-PgamesCommitCount=N`. A shallow checkout without an explicit count is rejected; a source export or unborn tree without a count can build debug APKs as `0.1.0` (code `1`). Use JDK 21, SDK platform 36, and the checked-in Gradle wrapper (Android 8.0/API 26+ runtime). From this directory:

```sh
./gradlew :app:testPhoneDebugUnitTest :app:testTvDebugUnitTest \
  :app:assemblePhoneDebug :app:assembleTvDebug \
  :app:assemblePhoneDebugAndroidTest :app:assembleTvDebugAndroidTest \
  :app:lintPhoneDebug :app:lintTvDebug --console=plain --max-workers=2
```

Install the app and corresponding instrumentation APK on a task-owned phone or TV emulator. Replace `<serial>` and use `com.everyonesoftware.games.tv.debug` for the TV variant:

```sh
adb -s <serial> shell am instrument -w -r \
  com.everyonesoftware.games.debug.test/androidx.test.runner.AndroidJUnitRunner
```

Use fresh app data for the disconnected-state test. Require the JUnit `OK` result, not only the command exit status.

## Server contract

Enter a bare `https://host[:port]` address with a device-trusted certificate and your Games account username and password. Follow the private HTTPS deployment instructions in [Games accounts and sign-in](../../docs/accounts.md). Android does not accept cleartext server URLs. The app sends JSON to `POST /api/v1/auth/login` with `X-Games-Request: 1`, then sends both the server's `games_session` cookie and `X-Games-Session` binding for protected requests and sign-out. The session is bound to the exact server origin and is never sent to an update feed. The client does not follow redirects. No uploads or game bytes are supported. The catalog response is at most 1 MiB and 2,000 records:

```json
{"games":[{"id":"abc","title":"Example Game","platform":"snes"}]}
```

The app requests `GET /api/v1/library?include=nes` and accepts `nes`, `snes`, `psx`, and `gba` records. Use string IDs (unique, up to 128 characters) and nonblank titles (up to 240 characters). Server ordering is preserved. `{"games":[]}` is an empty library; transport or invalid responses are errors, not empty libraries. The app stores the session encrypted with Android Keystore, not the password. Closing the app does not sign you out. On launch and foreground return, private screens stay hidden until `GET /api/v1/auth/session` confirms the same session and account. A temporary connection failure allows retry without reentering credentials; expiry or revocation requires signing in again. **Settings → Sign out** hides the library immediately and attempts both local removal and server revocation. Successful local removal signs you out even if the server is unreachable. If neither can be confirmed, the app keeps the library hidden and offers **Retry sign-out**; reopening the app before confirmation may restore a still-valid session.

## Signed release packaging

Use a full-history, clean checkout at the intended source SHA for publishable artifacts, JDK 21 and Android SDK Build Tools 36.0.0. Supply the Games-specific `GAMES_KEYSTORE_BASE64`, `GAMES_KEYSTORE_PASSWORD`, `GAMES_KEY_ALIAS`, and `GAMES_KEY_PASSWORD` as environment secrets for the staging command. Do not reuse Music's key, print the secrets, or keep them in the repository. From this directory:

```sh
source_sha=$(git rev-parse HEAD)
count=$(git rev-list --count "$source_sha")
bash stage-release.sh phone "$count" "$source_sha" /path/to/new/stage
bash stage-release.sh tv "$count" "$source_sha" /path/to/new/stage
```

The script stages `Games-Android-0.1.N.apk` and `Games-Android-TV-0.1.N.apk`, each with a same-name `.sha256` sidecar, plus `phone.json` and `tv.json`. Each JSON file records its platform, version, source SHA, and both artifacts' filenames, SHA-256 digests and byte sizes. This is staging metadata, not an update feed. The script checks the source and count against HEAD, verifies the APK signer against the configured key and checks the package/version before staging. It does not overwrite staged files or publish them. Local verification from a dirty tree is possible; it does not prove that the APK was built solely from the recorded commit.

For direct Gradle release assembly, supply `GAMES_KEYSTORE_PATH` instead of the base64 variable, plus the other three secrets. Neither release variant assembles without release signing. Run `bash release-validation.sh` on Linux with the Android toolchain and Node.js to exercise both variants with a disposable key. That key and those APKs are not suitable for distribution.

## Updates

No feed or publication is configured by default. After sign-in, Settings displays the current version and reports that checking is unavailable. To enable discovery, configure the flavor-specific Gradle property `gamesPhoneUpdateFeed` or `gamesTvUpdateFeed` with a direct HTTPS manifest URL serving the following shape:

```json
{"schema":1,"packageId":"com.everyonesoftware.games.tv","versionCode":2,"versionName":"0.1.2"}
```

Package identifiers must match the exact built application (including `.debug` for a debug manifest). A configured app checks once in the background at launch and supports a manual recheck, coalescing overlapping checks. It reports only discovery results; packaging does not publish a release, provision a feed, or add in-app download or installation.
