# Games: first implementation slice

The existing concept is the design reference. Games Server owns the library; Windows, Android and Android TV are native clients. Games are intended to run on the device, not stream from the server. Real runner integration, save reconciliation, pairing and profile editing are separate milestones. Do not turn the concept’s demonstration actions into claims of working features.

## Library read contract

- `GET /api/v1/library` → `200 application/json`, `{ "games": [{ "id": "…", "title": "…", "platform": "snes" }] }`. Supported initial platform values: `snes`, `psx`, `gba`. IDs are unique nonblank opaque strings (1–128 UTF-16 code units); titles are nonblank (1–240 UTF-16 code units). Neither contains control characters. Responses are bounded to 2,000 records and 1 MiB; an oversized catalog returns 503 rather than silently dropping records. An empty collection is `{"games":[]}`; transport/response errors are not empty results. No storage paths, game binary payloads or device credentials are part of this contract.
- `GET /api/v1/version` → `200 application/json`, `{ "version": "0.1.0" }` for this slice. This is the running server's build, not an available update.
- The initial server is a local/development deployment. Do not expose the private library to the internet until viewer authentication and production deployment are configured.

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
