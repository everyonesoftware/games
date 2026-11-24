# Games

- `mockups/` is the design study, not production. Preserve the originals and never serve them as the app.
- `apps/web/` contains the web app and server; the Docker deployment examples are at the root. `apps/windows/` is native WinUI. `apps/android/` builds separate native phone and TV apps.
- `docs/first-slice.md` defines the initial read API and update acceptance. Keep API changes compatible and test actual clients against the same contract. Do not return local file paths or pretend a failed catalog load is empty.
- Settings checks use platform-specific Games releases, never Music credentials or artifacts. Automatic checks discover only; downloading and applying require separate explicit consent. Never grant the app general-purpose Docker access. Do not expose the initial unauthenticated library on the public internet.
- Use non-Python project tooling. Run platform test/build commands from README and report compilation, installed smoke, publication and upgrade verification separately. Use task-owned emulators and explicit ADB serials.
