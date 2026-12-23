# PiPhotos — Project Rules & Conventions

## Repository & Build
- `main.go` is at the repository root (`.`), **not** `./cmd/piphotos`.
- Keep the standard Go build **100% ML-free** (`CGO_ENABLED=0` cross-compilation must keep working cleanly). Optional ML inference (SigLIP 2 tagging, YuNet + SFace faces) lives in standalone static ARM64 worker binaries run behind `/usr/bin/bwrap`.
- Static web assets live in `internal/web/static/` and are embedded directly into the Go binary (vanilla HTML/CSS/JS, no build step).

## UI & Design System
- **Homepage (`/`)**: `#f9f9f8` background, `#090909` ink, `#2A92FE` accent (Pip companion, map routes, selection checkmarks, sticky date bar Trash icon).
- **Settings hub (`/settings`)**: warm-monochrome tokens (`#F8F8F6` background, `#FDFDFC` `28 px`-rounded elevated panel, `#E9E9E7` hairlines, `#0A0A0A` ink/chips/pills/danger buttons). Do **not** use red danger buttons or blue folder icons inside `/settings`.
- **Icons**: use inlined **Lucide (MIT)** SVG `<symbol>` entries (`viewBox="0 0 24 24"`, `fill="none"`, `stroke="currentColor"`, `stroke-width="1.8"`, round caps/joins) so the app works completely offline.
- **Intentionally removed / deferred features**:
  - Do **not** re-add folder-based Albums UI or `/api/albums*` endpoints (the user plans to build custom Albums later).
  - Do **not** re-add the idle 2×2 map photo spotlight overlay (`map-spotlight`).

## Known CSS Pitfall
- `internal/web/static/style.css` line 335 contains global bare element selectors (`nav`, `section`, `section p`) written for the gallery page.
- Any element inside `/settings` that uses `<nav>`, `<section>`, or `<p>` inherits those rules unless explicitly overridden (e.g. `body.gs-body nav.gs-side-nav`, `.gs-panel { display: block; width: 100%; margin: 0 }`, `.gs-panel p { width: auto; max-width: none; line-height: 1.5 }`).

## Drive Power & Idle Spin-Down
- Periodic 5-minute `lib.Scan()` walks pause after 10 minutes of HTTP inactivity outside the overnight window (`SetRescanAllowed` + `InNightWindow`) so external NAS HDDs can spin down.
- `GET /api/drives/power` reads `$PIPHOTOS_STATE/drive-power.json` without waking idle drives and **must stay excluded from `activityMiddleware`** in `main.go` (alongside `/healthz`) so background polling never keeps drives awake.

## Privacy & Git Hygiene
- **NEVER** stage or commit untracked personal photos in `testdata/`.
- **NEVER** expose private photo filenames, paths, GPS coordinates, raw face embedding vectors, or Pi LAN IP/hostname details in logs, tests, or committed files.
- Keep machine-local Pi deployment notes inside the gitignored `.agents/skills/piphotos-pi-deploy/` directory.

## Verification
- Before committing/pushing Go changes, run:
  - `go test -race -count=1 ./...`
  - `go vet ./...`
- When modifying frontend files (`internal/web/static/*`), verify layouts, real-time polling, and zero console/page errors with Playwright before deploying.
- When changing shell scripts in `deploy/`, run `bash -n deploy/<script>.sh`.
