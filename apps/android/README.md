# Games for Android

First native slice: separate Android phone and Android TV apps share a read-only Games library and server connection. The phone app uses its standard launcher and touch; the TV build has a Leanback launcher and banner, a two-column grid, and D-pad navigation. There are no bundled sample entries, emulator launch, game downloads, logins, or save synchronization.

| Variant | App ID | Debug APK |
| --- | --- | --- |
| Phone | `com.everyonesoftware.games` | `app/build/outputs/apk/phone/debug/app-phone-debug.apk` |
| TV | `com.everyonesoftware.games.tv` | `app/build/outputs/apk/tv/debug/app-tv-debug.apk` |

Debug IDs append `.debug`. Both are `0.1.0` (code `1`). Use JDK 21, SDK platform 36, and the checked-in Gradle wrapper (Android 8.0/API 26+ runtime). From this directory:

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

Enter a bare `https://host[:port]` address with a device-trusted certificate. Put an HTTPS reverse proxy in front of the HTTP-only development server and forward a loopback upstream `Host` header (for example `127.0.0.1:8080`). Keep this unauthenticated service on a private network; the `Host` check is not viewer authentication. The app requests `GET /api/v1/library` with `Accept: application/json`. No credentials, redirects, uploads, or game bytes are supported. The response is at most 1 MiB and 2,000 records:

```json
{"games":[{"id":"abc","title":"Example Game","platform":"snes"}]}
```

Use string IDs (unique, up to 128 characters), nonblank titles (up to 240 characters), and `snes`, `psx`, or `gba`. Server ordering is preserved. `{"games":[]}` is an empty library; transport or invalid responses are errors, not empty libraries. Only the chosen server address is stored locally. The app refreshes that address on a fresh launch and supports explicit refresh/retry and disconnect.

## Updates

No feed or publication is configured by default. Settings displays the current version and reports that checking is unavailable. To enable discovery, configure the flavor-specific Gradle property `gamesPhoneUpdateFeed` or `gamesTvUpdateFeed` with a direct HTTPS manifest URL serving the following shape:

```json
{"schema":1,"packageId":"com.everyonesoftware.games.tv","versionCode":2,"versionName":"0.1.1"}
```

Package identifiers must match the exact built application (including `.debug` for a debug manifest). A configured app checks once in the background at launch and supports a manual recheck, coalescing overlapping checks. It reports only discovery results; this slice does not download or install updates, implement a release publisher, or establish any signed release or update feed.
