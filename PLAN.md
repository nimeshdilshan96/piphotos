# PiPhotos — Lightweight Photo Server for Raspberry Pi

> Historical v1 design. See the [current guides](README.md#guides) for shipped behavior, including optional SQLite processing and the location map.

## Goal

Build a small, self-contained photo server that runs on a Raspberry Pi with 1 GB RAM. It lets anyone on the home network open a web page, browse all photos stored in a folder on the Pi as a thumbnail grid, open a photo full-size, and upload new photos from a phone or laptop browser.

This is a deliberate alternative to Immich, which needs 4–6 GB RAM. Simplicity and low memory use matter more than features.

## Hard constraints

- Target: Raspberry Pi, 1 GB RAM, ARM CPU (confirm model: Pi 3 / Pi 4 1GB → 32‑bit `armv7`; 64‑bit OS → `arm64`). Ask the user if unknown.
- Idle memory under 50 MB. Peak during thumbnail generation under 200 MB.
- Single static binary, no external database, no Docker, no Redis, no ML.
- Go, standard library first. Only add a dependency when the stdlib can't do it.
- Must survive a reboot (systemd service) and a power cut (no corruptible state beyond the thumbnail cache, which can be regenerated).

## Tech stack

- **Language:** Go 1.22+
- **HTTP:** `net/http` with the stdlib `ServeMux` (Go 1.22 method+path patterns)
- **Images:** `image/jpeg`, `image/png` from stdlib; `golang.org/x/image/draw` for resizing; `golang.org/x/image/webp` for WebP; `github.com/rwcarlsen/goexif/exif` for EXIF orientation and date taken in JPEGs.
- **HEIC (iPhone photos):** `github.com/gen2brain/h265/heic` — a pure-Go HEVC/HEIC decoder with no CGO and no dependencies, NEON-accelerated on arm64, `-tags noasm` for 32-bit ARM. It registers with `image.RegisterFormat`, handles the container's rotation/mirror properties, and exposes `heic.DecodeExif` for date taken. Fallback if it fails on a given file: `github.com/gen2brain/heic` (libheif compiled to WASM, run via wazero, also CGO-free; set build tag `nodynamic` for a single static binary). Pick one as primary and wire the other behind an interface; don't ship both code paths unless the first proves unreliable on real iPhone files. Do not shell out to `heif-convert` or ImageMagick — keep the single-binary promise.
- **Frontend:** one `index.html` with vanilla JS and CSS, embedded into the binary with `embed`. No framework, no build step.
- **Config:** command-line flags with env-var fallbacks.

## Repository layout

```
piphotos/
├── main.go              # flags, wiring, http server
├── internal/
│   ├── library/         # scan folder, index of photos, watch for changes
│   ├── thumbs/          # thumbnail generation + cache
│   ├── api/             # HTTP handlers
│   └── web/             # embedded index.html, app.js, style.css
├── deploy/
│   └── piphotos.service # systemd unit
├── Makefile             # build, cross-compile, deploy
├── README.md
└── PLAN.md              # this file
```

## Configuration

| Flag | Env | Default | Meaning |
|---|---|---|---|
| `-photos` | `PIPHOTOS_DIR` | `./photos` | Folder containing originals. Subfolders are albums. |
| `-cache` | `PIPHOTOS_CACHE` | `./cache` | Thumbnail cache folder. Safe to delete. |
| `-addr` | `PIPHOTOS_ADDR` | `:8080` | Listen address. |
| `-max-upload-mb` | `PIPHOTOS_MAX_UPLOAD_MB` | `50` | Per-file upload limit. |
| `-workers` | `PIPHOTOS_WORKERS` | `1` | Concurrent thumbnail jobs. Keep at 1 on a 1 GB Pi. |

## Features — v1

### Library
- On startup, walk `-photos` recursively. Accept `.jpg .jpeg .png .gif .webp .heic .heif`. Unknown types are ignored. iPhone Live Photos arrive as a `.heic` plus a `.mov` with the same stem; ignore the `.mov` in v1.
- Detect format by content sniffing (`ftyp` box with `heic`/`heix`/`mif1` brands for HEIC), not by extension alone — uploads from some apps have the wrong extension.
- Build an in-memory index: path, size, mtime, date taken (EXIF `DateTimeOriginal` via goexif for JPEG, `heic.DecodeExif` for HEIC, falling back to mtime), width/height via `DecodeConfig` (cheap for all supported formats).
- Each top-level subfolder is an album. Files in the root go in an album called "Unsorted". Uploads go into `Uploads/YYYY/MM/`.
- Rescan when a file is uploaded, and on a timer (every 5 minutes) so photos copied in by SCP/Syncthing appear without a restart. Use `fsnotify` only if the timer approach proves insufficient.

### Thumbnails
- Two sizes: `small` (320px on the long edge, for the grid) and `large` (1600px, for the viewer). Originals are still downloadable.
- Generated lazily on first request, then cached to disk as JPEG quality 80 under `-cache/<size>/<sha1 of relative path>.jpg`. Cache is invalidated when the original's mtime or size changes.
- Apply EXIF orientation so photos aren't sideways. For HEIC the decoder applies the container's `irot`/`imir` transforms itself; do not apply EXIF orientation a second time on top.
- Thumbnails are always JPEG regardless of source format. Browsers other than Safari cannot display HEIC, so the grid and the viewer only ever load the JPEG derivatives; only the "download original" link returns the `.heic` file, with `Content-Type: image/heic`.
- Decode with a bounded worker pool (`-workers`) to cap memory. A 12 MP HEIC decodes to a ~48 MB NRGBA image plus decoder state, so keep `-workers` at 1 on a 1 GB Pi; HEIC decoding is also several times slower than JPEG (expect a few seconds per photo on a Pi 4, longer on a Pi 3), which is why thumbnails are cached permanently and pre-generated in the background. Serve a tiny placeholder while a thumbnail is being generated rather than blocking.
- Use the HEIC's embedded thumbnail (`thmb` item) for the `small` size when present — it avoids a full decode entirely. Full decode only for `large`.
- Optional: a startup background pass that pre-generates `small` thumbnails for everything, one at a time, at low priority.

### HTTP API
| Method | Path | Purpose |
|---|---|---|
| GET | `/` | Serves the embedded web app. |
| GET | `/api/albums` | JSON list of albums with photo count and cover photo id. |
| GET | `/api/albums/{album}` | JSON list of photos in an album, newest first. |
| GET | `/api/photos/{id}/thumb` | Small thumbnail. `Cache-Control: max-age=31536000, immutable`. |
| GET | `/api/photos/{id}/large` | Large thumbnail. |
| GET | `/api/photos/{id}/original` | Original file, `Content-Disposition: attachment` when `?download=1`. |
| POST | `/api/upload` | Multipart upload, one or more files. Returns JSON with created ids. |
| GET | `/healthz` | Returns `ok`. Used by systemd and the Makefile. |

Photo `id` is a URL-safe encoding of the relative path (e.g. base64url). Reject any path that escapes `-photos` (`..`, absolute paths, symlinks pointing outside).

### Upload
- Accept multiple files in one request. Stream each to a temp file in the destination folder, verify it's an image by sniffing content type (including the HEIC `ftyp` check — `http.DetectContentType` does not know HEIC), then rename into place. Never buffer whole files in memory.
- Mobile Safari may offer to convert HEIC to JPEG on upload depending on the user's settings; accept either. Do not convert HEIC to JPEG server-side — store the original as uploaded so no quality is lost.
- Preserve the original filename; on collision append `-1`, `-2`, etc.
- Enforce `-max-upload-mb` with `http.MaxBytesReader`.
- After a successful upload, trigger a library rescan.

### Web UI
- Single page. Top bar with app name, an album selector, and an "Upload" button (triggers a hidden `<input type="file" multiple accept="image/*">`). On phones this opens the camera roll.
- Responsive thumbnail grid (CSS grid, `auto-fill, minmax(120px, 1fr)`), lazy loading via `loading="lazy"`.
- Tap a thumbnail → full-screen viewer showing the `large` image, with prev/next (arrow keys and swipe), a download-original link, and close.
- Upload progress bar; grid refreshes when done.
- Must work in mobile Safari and Chrome. No external fonts or CDN assets — the Pi may be offline.
- Build the UI to the design in the next section. Where the design and this plan disagree on behaviour, the plan wins; where they disagree on looks, the design wins.

## Design

Reference design (six artboards, dark and light, with clickable album pills and tile-to-viewer links): https://claude.ai/artifact/YbPaMM3bnLjEkNdHppFLhJ

The design is a mockup. Its thumbnails are flat placeholder tiles; real photos replace them. Its sample albums, counts and filenames are illustrative.

### Screens

1. **Gallery (desktop, 1280 wide, fluid).** Header: app name with a small photo icon, album pills, a "Last backup HH:MM" label (reads from the backup status; hide if no backup is configured), and the Upload button. Below: photos grouped by date — sections "Today", "Yesterday", then "Month YYYY" — each a square-tile grid. HEIC originals carry a small "HEIC" badge in the tile's top-right corner.
2. **Viewer.** Top bar: filename, "date · time · W × H", a format badge, "Original · size" download link, close button. Centre: the `large` JPEG derivative, letterboxed, max 1600px. Prev/next as 48px round buttons on the left and right edges; a filmstrip of 44px thumbnails below with the current one ringed in the accent colour. Keyboard: arrows, Escape. Touch: swipe.
3. **Gallery (phone, 390 wide).** Same structure, 3-column grid with 3px gaps, album pills in a horizontally scrolling row, the Upload button as a 44px round accent button top-right. An upload card is pinned to the bottom while uploads run: "Uploading N of M", current filename and size, a progress bar, and the hint "Thumbnails appear as the Pi finishes them. HEIC takes a few seconds each." Tiles whose thumbnail isn't ready yet are dimmed with a spinner.

### Colour tokens

Implement as CSS custom properties on `:root`, dark by default, light under `@media (prefers-color-scheme: light)`. Hex values are from the design.

| Token | Dark | Light | Used for |
|---|---|---|---|
| `--bg` | `#141414` | `#F7F7F5` | page background |
| `--bg-raised` | `#181818` | `#FFFFFF` | header, viewer top bar |
| `--surface` | `#1E1E1E` | `#FFFFFF` | cards, secondary buttons |
| `--surface-2` | `#2A2A2A` | `#E9E9E5` | active pill, progress track, format badge |
| `--border` | `#2A2A2A` | `#E4E4E0` | hairlines |
| `--border-strong` | `#3A3A3A` | `#D6D6D0` | active pill border |
| `--text` | `#F2F2F2` | `#1A1A1A` | primary text |
| `--text-2` | `#C9C9C9` | `#3D3D3A` | inactive pill text |
| `--text-muted` | `#A3A3A3` | `#5F5F5A` | section labels, metadata |
| `--text-faint` | `#7A7A7A` | `#6B6B66` | pill counts |
| `--accent` | `#8CC0FF` | `#1F6FD1` | Upload button, filmstrip ring, progress fill, logo |
| `--on-accent` | `#0B1B2E` | `#FFFFFF` | text on the accent |
| `--viewer-bg` | `#0A0A0A` | `#F7F7F5` | viewer background |
| `--scrim` | `rgba(0,0,0,0.55)` | `rgba(255,255,255,0.9)` | HEIC badge background on tiles |
| `--pending` | `rgba(20,20,20,0.55)` | `rgba(247,247,245,0.7)` | overlay on tiles still thumbnailing |

Only one accent. No gradients, shadows beyond a 1px hairline, or decorative colour.

### Typography and spacing

- Font: Inter if installed locally, else `system-ui, -apple-system, Segoe UI, Roboto, sans-serif`. Do not load Google Fonts — the Pi may be offline. (The mockup uses Inter from Google Fonts only because it's a mockup.)
- Sizes: app name 18px/600 (20px on phone); section labels 13–14px/500 muted; pills 14px/500; metadata 13px; badges 11px/600 with 0.04em letter-spacing; body 14px.
- Radii: tiles 4px (3px on phone), buttons 8px, pills fully round (18px on a 36px pill), cards 12px.
- Grid: desktop `repeat(auto-fill, minmax(180px, 1fr))` with 6px gaps; phone 3 fixed columns with 3px gaps. Tile size on desktop is a user setting later; 180px minimum for v1.
- Spacing: header padding 16px 24px (54px top on phone for the status bar area), main padding 20px 24px, 28px between date sections, 12px between a section label and its grid.
- Touch targets at least 44px: Upload button 40px tall on desktop (44px round on phone), prev/next 48px, close 44px.

### Components and states

- **Album pill:** 36px tall, 14px horizontal padding. Inactive: transparent fill, `--border`, `--text-2`. Active: `--surface-2` fill, `--border-strong`, `--text`. Shows a lighter count after the name on desktop; name only on phone.
- **Upload button:** accent fill, `--on-accent` text, up-arrow icon. It's a `<label>` wrapping a visually hidden `<input type="file" multiple accept="image/*,.heic,.heif">`.
- **Tile:** square, `aspect-ratio: 1/1`, `object-fit: cover`, `loading="lazy"`, the whole tile is an `<a>` with an `aria-label`. Hover: none needed; focus: 2px accent outline.
- **HEIC badge:** 11px, positioned 6px from the tile's top-right, on `--scrim`.
- **Viewer buttons:** `--surface` fill on dark, `--surface` with `--border` on light; icon-only buttons have `aria-label`.
- **Upload card:** `--surface` fill with `--border`, 12px radius, 14px 16px padding, 6px-tall progress bar on `--surface-2` with accent fill.
- **Placeholder while thumbnailing:** tile shows `--surface-2` (or the previous thumbnail if one exists) under the `--pending` overlay with a spinner; the grid polls `/api/albums/{album}` every few seconds while any tile is pending.

### Icons

Inline stroke SVG, 2px stroke, round caps, from one consistent set (Lucide is a good match and MIT-licensed). Needed: image, upload (arrow-up-from-line), download, x, chevron-left, chevron-right, loader. No emoji.

### Accessibility

Real `<button>`, `<a>` and `<label>`/`<input>` elements; visible focus rings; all text at least 4.5:1 against its background in both themes (the token pairs above pass); the viewer traps focus while open and returns it to the opened tile on close; `prefers-reduced-motion` disables the spinner animation.

## Non-functional

- Log one line per request to stdout (method, path, status, duration). systemd's journal captures it.
- Graceful shutdown on SIGTERM (finish in-flight requests, up to 5 s).
- All file handles closed; run with `-race` in tests to catch concurrency bugs in the index.

## Build and deploy

- `make build` — local build.
- `make pi` — cross-compile. Default `GOOS=linux GOARCH=arm GOARM=7`; override `ARCH=arm64` for 64‑bit Pi OS. Use `CGO_ENABLED=0`.
- `make deploy PI=pi@192.168.1.50` — scp the binary and unit file, then `systemctl restart piphotos`.
- `deploy/piphotos.service`: runs as a dedicated `piphotos` user, `Restart=on-failure`, `MemoryMax=400M` as a safety net, environment variables for config, `After=network-online.target`.
- README includes: install steps, how to point `-photos` at a USB drive (`/media/...`), how to set a static IP, and a note on remote access via Tailscale.

## Testing

- Unit tests for: path-to-id round trip and path traversal rejection; EXIF orientation handling; thumbnail cache invalidation on mtime change; upload collision renaming; HEIC decode of a real iPhone sample (include a small fixture under `testdata/`, plus a rotated one to confirm orientation is applied exactly once); HEIC content sniffing with a wrong `.jpg` extension.
- Handler tests with `httptest` for every endpoint, including an oversized upload and a non-image upload.
- Manual check on the Pi: upload 20 photos from a phone, watch `systemctl status` / `top` to confirm memory stays under 200 MB.

## Out of scope for v1

- User accounts or passwords (home-network only; add basic auth or Tailscale later).
- Video (including the `.mov` half of Live Photos), RAW formats, HEIC *encoding* (thumbnails are JPEG).
- Face recognition, search, maps, sharing links.
- Automatic phone backup (later: Syncthing or a PWA with background sync).
- HTTPS (handled by Tailscale or a reverse proxy if needed).

## Acceptance criteria

1. `make pi && make deploy` puts a running service on the Pi that comes back after `sudo reboot`.
2. From a phone on the same Wi‑Fi, `http://<pi-ip>:8080` shows all photos in the folder as thumbnails within a few seconds, grouped by album.
3. Uploading 5 photos from the phone's camera roll works, shows progress, and they appear in the grid without a page reload.
4. Tapping a photo opens it full-screen with working prev/next and a download link.
5. Copying a JPEG into the folder over SSH makes it appear within 5 minutes without restarting.
6. Idle RSS of the process is under 50 MB; thumbnailing a 12 MP JPEG does not push it past 200 MB.
7. A request for `/api/photos/<id of ../etc/passwd>/original` returns 400 or 404, never file contents.
8. The UI matches the Design section in both colour schemes: switching the OS between dark and light flips every token, with no hard-coded colours left in the markup.
9. Uploading a HEIC straight from an iPhone (camera set to "High Efficiency") produces a correctly oriented thumbnail and large view in Chrome on Android/Windows, and the download link returns the untouched `.heic`.

## Suggested order of work

1. Scaffold repo, flags, `/healthz`, systemd unit, Makefile with cross-compile. Deploy "hello" to the Pi first so the pipeline is proven.
2. Library scanner and JSON album/photo endpoints.
3. Thumbnail generation and cache; serve the grid, styled to the Design section (tokens first, then components).
4. Viewer, including the light theme check in both.
5. Upload.
6. Periodic rescan, logging, graceful shutdown, tests, README.

## Open questions for the user

- Exact Pi model and OS (32‑ or 64‑bit) for the cross-compile target.
- Where the photos will live (SD card vs. USB drive) and the folder path.
- Whether the Pi runs a 64-bit OS. HEIC decoding is much faster with the arm64 NEON path; on 32-bit Raspberry Pi OS it falls back to plain Go and a 12 MP HEIC may take 10+ seconds to thumbnail. If the Pi is 32-bit capable only (Pi 3 is not — it can run 64-bit), recommend reinstalling with the 64-bit image before building.
