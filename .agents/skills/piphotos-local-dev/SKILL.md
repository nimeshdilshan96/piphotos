---
name: piphotos-local-dev
description: >-
  Build and run PiPhotos locally against testdata/ on 127.0.0.1:8080 and verify
  UI layout, real-time polling, console errors, and icon mockups with Playwright.
---

# PiPhotos Local Dev & Playwright Verification

Use this workflow whenever previewing or verifying frontend/API changes locally before deploying.

## 1. Build & Run Locally

Note: `main.go` lives at the repo root (`.`), not `./cmd/piphotos`.

```sh
mkdir -p /tmp/piphotos-local/state /tmp/piphotos-local/cache
go build -o /tmp/piphotos-local/piphotos .
PIPHOTOS_PROCESSING=true \
PIPHOTOS_STATE=/tmp/piphotos-local/state \
/tmp/piphotos-local/piphotos \
  -photos "$PWD/testdata" \
  -storage-root "$PWD" \
  -cache /tmp/piphotos-local/cache \
  -addr 127.0.0.1:8080
```

- Always kill any previous local `piphotos` daemon before rebuilding/restarting on `127.0.0.1:8080`.
- Remember: untracked personal photos in `testdata/` are for local testing only — never stage or commit them.

## 2. Playwright Verification

Playwright is installed in `/tmp/pw-venv/bin/python`.

Checklist when verifying `/` or `/settings`:
- Check both desktop (`1440×900`) and narrow/mobile widths as needed.
- Collect and assert zero `pageerror` and zero `console` errors.
- On `/settings`, verify `.gs-panel` has `display: block`, `marginTop: 0px`, and `.gs-pane.active` width matches the panel inner width (`clientWidth - paddingLeft - paddingRight`).
- For real-time polling features (`/api/processing/status`, `/api/drives/power`), use `page.route(...)` to mock state transitions across polls and confirm DOM nodes update in place without flicker.
- Save visual option mockups (e.g., icon/layout previews) in the conversation's scratch directory rather than inside the git repo, render a screenshot with Playwright to inspect it, and open the HTML preview in the browser when presenting choices.

## 3. Clean Up Check

Before finishing, ensure no temporary files were written into the repository root or `testdata/`.
