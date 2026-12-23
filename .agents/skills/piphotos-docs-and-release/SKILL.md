---
name: piphotos-docs-and-release
description: >-
  Keep PiPhotos specs, README.md, and CHANGELOG.md in sync, run pre-commit
  verification checks safely without staging testdata/, commit/push, and cut
  tagged ARM64/ARMv7 GitHub releases.
---

# PiPhotos Documentation, Verification & Release Checklist

## 1. Documentation to Keep in Sync

When shipping user-visible or operational changes, update the matching docs:
- **Frontend & navigation behavior** → `specs/frontend/01-gallery-and-navigation.md`
- **Pi setup, mounts, timers, backup & spin-down** → `specs/raspberry-pi-setup.md`
- **HTTP API table, env vars & scanning behavior** → `README.md`
- **Release summary** → `CHANGELOG.md` (`Unreleased` row — keep it a valid 2-column Markdown table with no stray `|` characters inside the cell)
- **Planned / deferred ideas** → `NEXT_STEPS.md`

## 2. Pre-Commit Checks

Run all relevant checks before committing:
```sh
go test -race -count=1 ./...
go vet ./...
bash -n deploy/*.sh   # whenever any deploy script changes
```

## 3. Safe Staging & Commit

- Stage files **explicitly by path** — never run `git add -A` or `git add .`, because `testdata/` holds untracked personal photos.
- Inspect `git diff --cached --stat` before committing to confirm:
  - No `testdata/` personal photos are staged.
  - No private paths, GPS coordinates, face vectors, or Pi LAN IP/host details appear in tracked files.
  - `.agents/skills/piphotos-pi-deploy/` remains ignored.
- Commit with a concise conventional prefix (`settings:`, `home:`, `backup:`, `library:`, `docs:`, etc.) and push to `origin main`.

## 4. Cutting a GitHub Release

When rolling up `Unreleased` changes into a release:
1. Move the `Unreleased` notes in `CHANGELOG.md` to a version row (e.g. `v1.2.0`) and add a fresh empty/ready row as needed.
2. Commit and push to `main`.
3. Create and push an annotated tag (`git tag -a v1.2.0 -m "Release v1.2.0" && git push origin v1.2.0`).
4. `.github/workflows/release.yml` automatically runs tests/vet/installer checks and publishes ARM64/ARMv7 binaries, systemd unit, env template, `install.sh`, and `SHA256SUMS`.
