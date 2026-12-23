# Next Steps & Planned Ideas

Short living backlog for picking up future PiPhotos sessions.

## 1. Home Screen Drive Sleep & Wake Animation
- Add a `data-mood="sleeping"` state to Pip (`#pip`) with closed eyes, gentle breathing motion, and subtle floating `z z Z` glyphs when the primary NAS drive is in `STANDBY`.
- Add a debounced `POST /api/drives/wake` endpoint that performs a single lightweight read on the photos root to spin the drive up (~4–6 s) and transitions state `sleeping → waking → awake`.
- Show a compact `"Waking up your drives…"` status pill while waking; once awake, trigger a brief blink + `happy` mood on Pip and fade the pill out.
- Include full `@media (prefers-reduced-motion: reduce)` support.
- Optionally reflect `Sleeping` / `Awake` badges on the drive cards inside `/settings`.

## 2. Custom Albums
- Design and build user-curated Albums (intentionally decoupled from folder-based paths; folder-based Albums UI and `/api/albums*` endpoints were removed earlier).

## 3. Cut Next Tagged Release (`v1.2.0`)
- Roll up all `Unreleased` entries in `CHANGELOG.md` (Settings hub, real-time job progress bars, `nas_disk2` backup drive status & overnight mirror, idle-aware rescanning, and live homepage drive status labels) into a versioned `v1.2.0` GitHub Release when ready.
