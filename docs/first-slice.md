# Games: first implementation slice

The existing concept is the design reference. Games Server owns the library; Windows, Android and Android TV are native clients. Games are intended to run on the device, not stream from the server. Real runner integration, save reconciliation, pairing and profile editing are separate milestones. Do not turn the concept’s demonstration actions into claims of working features.

## Library read contract

All app API access requires a Games account. See [Accounts and sign-in](accounts.md) for the authentication, permission, and migration contract. Library and version success payloads remain unchanged.

- `GET /api/v1/library` → `200 application/json`, `{ "games": [{ "id": "…", "title": "…", "platform": "snes" }] }`. Supported initial platform values: `snes`, `psx`, `gba`. IDs are unique nonblank opaque strings (1–128 UTF-16 code units); titles are nonblank (1–240 UTF-16 code units). Neither contains control characters. Responses are bounded to 2,000 records and 1 MiB; an oversized catalog returns 503 rather than silently dropping records. An empty collection is `{"games":[]}`; transport/response errors are not empty results. No storage paths, game binary payloads or device credentials are part of this contract.
- `GET /api/v1/library?include=nes` uses the same schema and limits and also returns original Nintendo games as `platform: "nes"`. Updated clients send this parameter; older clients keep receiving only the original platform values. Both loose `.nes` files and uploads are recognized case-insensitively.
- With covers enabled, that full catalog response includes `X-Games-Covers: 1` and `X-Games-Cover-Preferences: 1`. The web library lazily requests `GET /api/v1/covers/{id}` for games in the most recent full catalog. A match returns `200 image/png`, a missing cover returns 404 and a provider error or a busy cover queue returns 503. `GET /api/v1/covers/{id}/options` returns `{ "options": [{ "id": "suggestion:usa", "label": "USA" }] }` for confirmed regional matches. Request a variant with the same image route and an `option` query value equal to the option ID. The unqualified image route still resolves the automatic cover. None of these outcomes change library records.
- Cover-art requests require a valid session and matching `X-Games-Session` header. `GET /api/v1/cover-preferences` returns `{ "games": { "<id>": { "selected": "automatic", "urls": [], "revision": 1 } } }` for the signed-in account. `GET /api/v1/cover-preferences/{id}` reads the exact game preference (revision 0 when unset). `PUT` on that route uses the same fields with the expected revision and returns the new revision, or `409 cover_conflict` if it changed. Selection is `automatic`, a suggestion ID, or `url:` followed by an exact member of `urls`. Users can save up to eight direct HTTPS links per game. Links load in the browser without a referrer; the server never fetches those URLs. Preferences persist on the account volume. Disable cover headers and routes with `GAMES_DISABLE_COVERS=1`.
- Treat cover preference revisions as compare-and-swap values; revisions for one game need not be consecutive. Cover preference reads also carry `X-Games-Cover-Revision`, the account snapshot revision, so an absent preference can supersede an older save response.
- `GET /api/v1/version` → `200 application/json`, `{ "version": "0.1.0" }` for this slice. This is the running server's build, not an available update.
- The server is a private deployment. Use loopback HTTP or device-trusted private HTTPS and do not expose it to the public internet.

## Optional browser import

- `GET /api/v1/imports` returns `{ "enabled": false, "maxFiles": 32, "maxFileBytes": 1073741824, "maxBytes": 2147483648 }` (with `enabled: true` when storage is configured).
- `POST /api/v1/imports` requires a signed-in account with upload permission. The multipart body starts with a text `manifest` part of at most 64 KiB (`{"games":[{"title":"…","platform":"psx","files":["Disc1.chd","Disc2.chd"]}]}`), followed by `file` parts in manifest order. Confirmed replies contain `{ "added": [<library record>], "skipped": 0 }` with 201 for additions, 200 for an all-duplicate batch. Duplicate identity derives from the assigned platform and ordered file-content hashes, not the browser filename. No local paths or bytes are returned.
- The server streams a bounded batch to a dedicated directory and makes it visible with a rename after syncing all selected files and metadata. If syncing the parent directory after the rename fails, the batch may be visible but the server returns `503 upload_not_confirmed`. An all-duplicate retry must sync that directory successfully before it returns 200. Updated native clients see the same records through `GET /api/v1/library?include=nes`; this does not add native uploads, game downloads or playback.

## Update acceptance

| Target | Identity | Intended production apply path |
| --- | --- | --- |
| Web/server | Games OCI image | Settings discovers an independently published image, then an authorized operator confirms replacement through a restricted host-side deployment service. |
| Windows | Games | Velopack: check, explicitly download, explicitly restart and apply. |
| Android | `com.everyonesoftware.games` | Download verified APK, then hand off to the platform installer with consent. |
| Android TV | `com.everyonesoftware.games.tv` | Same update primitives as phone, but independently selected artifacts and remote-accessible Settings. |

Starting development version is `0.1.0` (Android build code `1`). Published version and source policies must be set before releases are provisioned. Updates must not share the Music app's feeds, keys or app IDs. Checks on launch discover only; coordinate with Settings' manual Check action and never automatically download, apply, restart or reload. A missing feed is unavailable, not up to date. Success, no update, network failure, and attempted downgrade are distinct checks. To accept an updater end-to-end, install the older version, check the newer verified offer, download, use the explicit apply action, and read back the installed version and preserved data.

The browser cannot replace a running container. The web application must not mount the Docker socket. The production host integration must be separately authorized, restrict updates to the known Games service and validated image digest, retain the library mounts/configuration, run a health check, and support rollback. Image build, registry publication, live deployment, discovery and replacement are separate verification gates.

Use Music's approved compact grouped update details on native clients once there is a published, source-bound changelog. Missing history must never invent bullets or block a verified package.
