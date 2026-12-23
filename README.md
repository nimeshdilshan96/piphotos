# PiPhotos

A small photo server for a Raspberry Pi with 1 GB of RAM. Anyone on the home network can open a web page, browse every photo in a folder as a thumbnail grid, view a photo full-size and upload new photos from a phone or laptop.

PiPhotos ships as one static Go binary. The gallery runs with an in-memory index by default. The optional [processing service](#library-processing) keeps its state in an embedded SQLite database.

- Photos can live in the root or nested subfolders (for example `YYYY/MM/`). Uploads go to `Uploads/YYYY/MM/`.
- Formats: JPEG, PNG, GIF, WebP and HEIC/HEIF (iPhone). The format is detected from the file contents, not the extension.
- Thumbnails are JPEGs cached in the cache folder. That folder is safe to delete: everything in it is regenerated.
- Photos copied in over SCP, Samba or Syncthing appear within 5 minutes.

## Guides

- [Gallery, viewer, map and Pip](specs/frontend/README.md)
- [Worker architecture](specs/library-processing/architecture.md) and [production location results](specs/library-processing/08-production-results.md)
- [Deploying an update](specs/operations/deployment.md), [backup and rollback](specs/operations/backup-and-rollback.md) and [troubleshooting](specs/operations/troubleshooting.md)
- [Change history](CHANGELOG.md)

## Which build for your Pi

On the Pi, run:

```sh
getconf LONG_BIT   # 32 or 64: is the OS 32- or 64-bit?
```

| OS | Build with |
|---|---|
| 32-bit Raspberry Pi OS | `make pi` (default, `GOARCH=arm GOARM=7`) |
| 64-bit Raspberry Pi OS | `make pi ARCH=arm64` |

**Use 64-bit Raspberry Pi OS if you can.** The HEIC decoder has NEON-accelerated code on arm64. On 32-bit it falls back to plain Go, and a 12 MP iPhone photo can take 10 seconds or more to thumbnail. Every Pi from the Pi 3 onwards can run the 64-bit image. If yours is on 32-bit and you have iPhone photos, reinstall with the 64-bit image before deploying.

## Install

### Option 1: Interactive installer (recommended on the Pi)

No Go toolchain is needed on the Pi when installing from a release:

```sh
bash deploy/install.sh
```

`deploy/install.sh` detects `arm64`/`armv7`, lists mounted drives, prompts for library/cache/state/backup paths, time zone, and opt-in features (including `PIPHOTOS_INITIAL_BACKFILL`), verifies readability, path separation, free disk space, and SHA-256 checksums, previews planned changes before applying, and configures `systemd` while preserving existing custom keys in `/etc/default/piphotos`. Use `--dry-run` to preview without modifying anything, or see `deploy/piphotos.env.example` for all documented settings.

### Option 2: Build and deploy with `make`

You need Go 1.26.4 or newer on the machine you build on, plus SSH access to the Pi as a user with `sudo`.

```sh
make pi ARCH=arm64                        # or plain `make pi` for 32-bit
make deploy PI=pi@192.168.1.50 ARCH=arm64
```

`make deploy`:

1. cross-compiles the binary;
2. creates a `piphotos` system user and `/var/lib/piphotos/{photos,cache}` the first time;
3. installs `/usr/local/bin/piphotos` and `/etc/systemd/system/piphotos.service`;
4. enables and restarts the service;
5. waits for `/healthz` to answer.

Then open `http://192.168.1.50:8080` on any device on the same Wi-Fi.

The service starts at boot and restarts if it crashes. Run `make logs PI=pi@192.168.1.50` to follow the request log.

### Settings

Settings are flags, with environment variables as fallbacks. On the Pi, put overrides in `/etc/default/piphotos`; `make deploy` never overwrites that file:

```sh
sudo tee /etc/default/piphotos <<'EOF'
PIPHOTOS_DIR=/mnt/photos
PIPHOTOS_CACHE=/var/lib/piphotos/cache
EOF
sudo systemctl restart piphotos
```

| Flag | Env | Default | Meaning |
|---|---|---|---|
| `-photos` | `PIPHOTOS_DIR` | `./photos` | Folder of originals (scanned recursively). |
| `-storage-root` | `PIPHOTOS_STORAGE_ROOT` | `PIPHOTOS_DIR` | Root directory shown in the read-only **Settings → Files** tab. |
| `-cache` | `PIPHOTOS_CACHE` | `./cache` | Thumbnail cache. Safe to delete. |
| `-addr` | `PIPHOTOS_ADDR` | `:8080` | Listen address. If you change the port, also set `PIPHOTOS_HEALTH_URL` and pass `PORT=` to `make deploy`. |
| `-max-upload-mb` | `PIPHOTOS_MAX_UPLOAD_MB` | `50` | Per-file upload limit. |
| `-workers` | `PIPHOTOS_WORKERS` | `1` | Concurrent thumbnail jobs. Keep at 1 on a 1 GB Pi. |
| `-pregen` | `PIPHOTOS_PREGEN` | `true` | Make small thumbnails for the whole library in the background after each scan. |
| `-backup-stamp` | `PIPHOTOS_BACKUP_STAMP` | (none) | A file whose modification time is the last backup. When set, the header shows "Last backup HH:MM". Have your backup job `touch` it. |

The service file sets the Pi defaults: photos in `/var/lib/piphotos/photos`, cache in `/var/lib/piphotos/cache`.

## Library processing

Read the [worker architecture](specs/library-processing/architecture.md) for the data flow, job triggers, recovery rules and operator controls. The [Raspberry Pi pilot](specs/library-processing/07-pi-pilot.md) covers the 100-photo test and remaining rollout checks.

Set `PIPHOTOS_PROCESSING=true` to enable the durable index and single background worker. Keep the state directory on a local filesystem with mode `0700` and ownership by the PiPhotos service account. Use a fresh state directory when pointing an installation at a different library.

| Environment variable | Default | Purpose |
|---|---|---|
| `PIPHOTOS_PROCESSING` | `false` | Enable the durable index and queue. |
| `PIPHOTOS_MAP` | `false` | Allow gallery viewers to see resolved places and associated photos. Requires processing. |
| `PIPHOTOS_STATE` | `/var/lib/piphotos/state` | Private directory for SQLite and its journal files. Use a directory separate from the originals and thumbnails. |
| `PIPHOTOS_TIME_ZONE` | System local zone | IANA time zone for the worker schedule, such as `Europe/Oslo`. |
| `PIPHOTOS_INITIAL_BACKFILL` | `false` | Run one immediate daytime backfill (still pausing for browsing and resource pressure), then return permanently to the overnight schedule. |
| `PIPHOTOS_PROCESSING_WINDOW` | `01:00-05:00` | Local times for nightly work. The last 15 minutes of the default window are reserved for maintenance. |
| `PIPHOTOS_STATE_BACKUP` | Unset | Existing private (`0700`, owned by `piphotos`) directory for `library-backup.db`, such as on an ext4 external drive alongside `photos` and `piphotos-cache`. This backup covers processing state. |
| `PIPHOTOS_SOURCE_MOUNT` | Unset | Exact Linux mount point containing the originals, such as `/mnt/photos`. Set this for removable sources. |
| `PIPHOTOS_MISSING_GRACE_DAYS` | `30` | Retain confirmed missing records for this many days. Records with user corrections are retained. |
| `PIPHOTOS_PLACES`, `PIPHOTOS_PLACES_SHA256` | Unset | Optional override for the bundled dataset. Set both the JSON file path and its SHA-256 digest. |
| `PIPHOTOS_PLACE_RADIUS_KM` | `25` | Maximum distance to a matching city within the photo's country. |
| `PIPHOTOS_TAG_PROVIDER`, `PIPHOTOS_TAG_PROVIDER_SHA256`, `PIPHOTOS_TAG_MODEL`, `PIPHOTOS_TAG_MODEL_SHA256`, `PIPHOTOS_TAG_MODEL_VERSION` | Unset | Opt in to a pinned local tag provider. See the [provider contract](specs/library-processing/06-worker-implementation.md). |

Uploads appear in the gallery before durable jobs finish. Files copied directly to storage appear on the next scan. The processing index waits for two observations of an unchanged file stamp before registering a newly discovered file. A file move can retain its original database identity when a previously computed digest uniquely identifies a missing record. Duplicate results are candidates. PiPhotos never modifies an original during processing.

Use Settings to see worker progress or read `GET /api/processing/status`. Owner controls are local files in the private state directory. Create `pause` to pause background work and remove it to resume. Create an empty `retry` file to retry failed jobs, `run-now` to request up to 15 minutes of work, or `backup-now` to write and restore-verify `library-backup.db` immediately. The service consumes the latter three files. Resource limits also apply to manual runs.

With processing enabled, the app automatically uses the [bundled offline places](internal/processing/data/README.md). No separate geographic download or configuration is required. After an upgrade, the next scan requeues eligible blocked location jobs for the nightly window. Lookups stay on the device. Invalid overrides fail closed.

Set `PIPHOTOS_MAP=true` alongside `PIPHOTOS_PROCESSING=true` and restart to share city and country labels with everyone who can access this gallery. The map reads existing results from SQLite and refreshes with the gallery. Enabling sharing reuses current matches. A new resolver or dataset version schedules fresh lookups for eligible photos during reconciliation. The [map guide](specs/frontend/03-location-map.md) explains the labels, sampling and idle preview. Search by city or country to narrow the grid. Photos without matches remain in Photos. Map positions are abstract. Straight links connect places in the same country and curves connect countries. Links describe neighboring photo times, not verified trips. The map response omits GPS coordinates. Original downloads may still include EXIF.

For a custom dataset, prepare a JSON object with `version`, `attribution`, `license`, `date`, `countries` and `cities`. A country has `code` (two uppercase letters), `name` and `polygons`. Use GeoJSON-style polygon arrays with a closed exterior ring and optional closed holes, splitting polygons at the antimeridian. A city has a unique string `id`, `name`, `country` code and `point` in longitude, latitude order. Keep the file at or below 16 MiB.

Two additional Milestone 4 features are independently opt-in (both default to `false` and require `PIPHOTOS_PROCESSING=true`):
- **Object & scene tags (`PIPHOTOS_TAGS=true`).** Enables tag search and clean read-only tag pills in the photo viewer using the 114-label non-identity vocabulary (`tags-v2` in `internal/processing/tags.go`), filtered by `PIPHOTOS_TAG_MIN_CONFIDENCE` (default `0.35`; calibrated to `0.0008` for the multi-prompt SigLIP 2 INT8 model). Automatic overnight tagging stays in a sandboxed static ARM64 binary configured via the five `PIPHOTOS_TAG_*` variables documented in [tools/siglip2-tagger/README.md](tools/siglip2-tagger/README.md). The core Go server stays 100% ML-free.
- **Read-only duplicate review (`PIPHOTOS_DUPLICATES=true`).** Adds a **Duplicates** modal in Settings listing confirmed `exact` copies (matching SHA-256 digests) and `similar` candidates. Original files are never modified or deleted.

Precise photo locations and raw face embedding vectors stay inside private SQLite state. Face processing is opt-in via `PIPHOTOS_PEOPLE=true` (off by default; no built-in login, designed for trusted LAN / Tailscale).

To restore processing state, stop the service, move any existing state directory aside as a recovery copy, and run `sudo -u piphotos /usr/local/bin/piphotos -restore-state /path/to/library-backup.db` (set `PIPHOTOS_STATE` if using a non-default state path). It verifies the snapshot, refuses to overwrite existing state, and writes `library.db` with mode `0600`. Restart against the same source library. Keep original-photo backups separately.

## Photos on a USB drive


An SD card wears out and is small, so a USB drive is a better home for the originals. Desktop Raspberry Pi OS automounts drives under `/media/<user>/<label>`, but only after someone logs in to the desktop, and only for that user. On a headless server, mount the drive at boot instead:

```sh
lsblk -f                          # find the drive's UUID and filesystem
sudo mkdir -p /mnt/photos
```

Add one line to `/etc/fstab`, choosing by filesystem:

```
# ext4 (best: Linux permissions, hard power-cut safe journal)
UUID=xxxx-xxxx  /mnt/photos  ext4   defaults,noatime,nofail  0  2
# exFAT or FAT32 (readable on Mac/Windows): files are owned by piphotos
UUID=xxxx-xxxx  /mnt/photos  exfat  defaults,noatime,nofail,uid=piphotos,gid=piphotos,umask=022  0  0
```

```sh
sudo mount -a
sudo chown -R piphotos:piphotos /mnt/photos    # ext4 only
echo 'PIPHOTOS_DIR=/mnt/photos' | sudo tee -a /etc/default/piphotos
```

Make the service wait for the drive at boot:

```sh
sudo systemctl edit piphotos
# add:
#   [Unit]
#   RequiresMountsFor=/mnt/photos
sudo systemctl restart piphotos
```

If the drive already holds photos under `/media/pi/MyDrive`, you can point `PIPHOTOS_DIR` straight at that path. The `piphotos` user must be able to read it, and to write to it if you want uploads.

Keep the cache on the SD card (the default) or on the drive. Either works. It is only thumbnails.

## Give the Pi a fixed address

Bookmarks keep working only if the Pi's IP doesn't change. The easiest way is a **DHCP reservation** in your router's admin page: find the Pi in the connected-devices list and choose "always use this address".

To set it on the Pi instead (Raspberry Pi OS Bookworm uses NetworkManager):

```sh
nmcli connection show                       # find the connection name, e.g. "preconfigured" or "Wired connection 1"
sudo nmcli connection modify "preconfigured" \
  ipv4.method manual \
  ipv4.addresses 192.168.1.50/24 \
  ipv4.gateway 192.168.1.1 \
  ipv4.dns "192.168.1.1"
sudo nmcli connection up "preconfigured"
```

Pick an address outside your router's DHCP range. On older Bullseye images, edit `/etc/dhcpcd.conf` instead.

## Remote access with Tailscale

PiPhotos has no passwords and no HTTPS, by design. **Don't forward port 8080 on your router.** To reach it away from home, install [Tailscale](https://tailscale.com) on the Pi and your phone:

```sh
curl -fsSL https://tailscale.com/install.sh | sh
sudo tailscale up
```

Then open `http://<pi-name>:8080` (MagicDNS) or `http://100.x.y.z:8080` from any device on your tailnet. For HTTPS with a real certificate, run `sudo tailscale serve --bg 8080`, which serves the app at `https://<pi-name>.<tailnet>.ts.net`.

## iPhone photos (HEIC)

- The originals are stored exactly as uploaded. The "Original" download link returns the untouched `.heic` with `Content-Type: image/heic`.
- The grid and viewer only load JPEG thumbnails, so HEIC photos display in Chrome and Firefox, not just Safari.
- Rotation comes from the HEIC container (`irot`/`imir`), applied once.
- Colours: small and large JPEG previews use sRGB. Embedded RGB matrix profiles such as Display P3 are converted after resizing. Untagged images are assumed to be sRGB. Unsupported ICC profiles are preserved for browser colour management. Original files are never converted.
- To upload true originals from an iPhone, choose **Options → Current** in the photo picker if your iOS version offers it. Otherwise iOS may send a converted sRGB JPEG with a random name.
- For the grid, the small thumbnail iPhones embed in each HEIC is used when present, which avoids a full decode. The viewer size needs a full decode: a second or two on a Pi 4 with 64-bit OS, longer on a Pi 3 or 32-bit.
- Depending on its settings, iOS Safari may convert HEIC to JPEG when uploading. Either is accepted.
- Live Photos arrive as a `.heic` plus a `.mov`. The `.mov` is ignored.

## How it behaves

- **Scanning.** The whole folder is walked at start-up and every 5 minutes while the app has been used within the last 10 minutes (or during the overnight processing window). When idle outside the night window, periodic walks pause so external HDDs can spin down; returning to the app, uploading, trashing, or restoring triggers an immediate rescan. Unchanged files are not re-read. Hidden files and folders (`.name`) are skipped, as are Synology `@eaDir` folders, and the cache folder if it is inside the photos folder.
- **Thumbnails.** Grid JPEGs target 400 px on the short edge with a 1200 px long-edge cap at quality 85. Viewer JPEGs fit within 1600 px at quality 80. The service never upscales. A bounded pool handles on-demand requests and optional background grid generation. Stamps track the source size, modification time and preview version. During generation the gallery can show a placeholder or previous preview. With processing enabled, maintenance removes matching previews for confirmed missing sources after the grace period.
- **Uploads.** Each file is streamed to a temp file next to its destination and checked to be a real image (by content). It is then renamed into place, so a power cut can't leave a half-written photo. Name collisions get `-1`, `-2`, …
- **Shutdown.** SIGTERM finishes in-flight requests for up to 5 s.
- **Logs.** One line per request (method, path, status, duration) goes to stdout, which lands in the journal.

## HTTP API

| Method | Path | |
|---|---|---|
| GET | `/` | Web app |
| GET | `/files` | Redirects (`302`) to `/settings#files` |
| GET | `/settings` | Unified Settings hub (sidebar tabs: General, Files, People, Trash, Duplicates, Background jobs) |
| GET | `/api/photos` | `{photos: [{id, name, taken, width, height, size, format, thumb, large, original, thumbReady}]}`, newest first. |
| GET | `/api/photos/{id}/thumb` | Grid JPEG. `Cache-Control: immutable` when `?v=` matches. |
| GET | `/api/photos/{id}/large` | 1600 px JPEG |
| GET | `/api/photos/{id}/original` | Original file. Add `?download=1` for `Content-Disposition: attachment`. |
| POST | `/api/upload` | `multipart/form-data`, one or more files. Returns `201 {ids: [...]}`. Errors: `413` too large, `415` not an image. |
| GET | `/api/favorites` | Favorite state and favorited photo IDs when processing is enabled. |
| POST | `/api/photos/{id}/favorite` | Toggle favorite (`{favorite: true|false}`). |
| POST | `/api/photos/trash` | Move selected photo IDs to `<photos>/.trash/` and mark `missing_at` in SQLite. |
| GET | `/api/trash` | List trashed items with upright preview thumbnail URLs. |
| GET | `/api/trash/{id}/thumb` | On-the-fly upright JPEG preview for a trashed item (including HEIC). |
| POST | `/api/trash/{id}/restore` | Restore a trashed photo back to its original folder. |
| DELETE | `/api/trash/{id}` | Permanently delete one trashed photo and purge its SQLite records. |
| POST | `/api/trash/empty` | Permanently delete all trashed photos and purge their SQLite records. |
| GET | `/api/status` | `{photos, lastBackup}` |
| GET | `/api/map` | Sharing state, resolved place labels, gallery photo IDs and adjacent photo pairs. |
| GET | `/api/tags` | Tag state and effective tag-to-photo associations when `PIPHOTOS_TAGS=true` (otherwise `state: "disabled"`). |
| GET | `/api/photos/{id}/tags` | Effective tags for one photo when `PIPHOTOS_TAGS=true`. |
| POST | `/api/photos/{id}/tags` | Tag review action (`add`, `accept`, `reject`, `rename`, `remove`) when `PIPHOTOS_TAGS=true`. |
| GET | `/api/duplicates` | Read-only confirmed exact copy and similar photo groups when `PIPHOTOS_DUPLICATES=true`. |
| GET | `/api/people` | Detected people clusters when `PIPHOTOS_PEOPLE=true` (otherwise `state: "disabled"`). |
| GET | `/api/people/{id}` | Person detail with face records when `PIPHOTOS_PEOPLE=true`. |
| POST | `/api/people/{id}` | Rename/merge/hide person when `PIPHOTOS_PEOPLE=true`. |
| POST | `/api/faces/{id}` | Confirm/reject/split/exclude face when `PIPHOTOS_PEOPLE=true`. |
| GET | `/api/faces/{id}/crop` | Face crop JPEG preview when `PIPHOTOS_PEOPLE=true`. |
| POST | `/api/people/purge` | Purge stored face records, links, and names when `PIPHOTOS_PEOPLE=true`. |
| GET | `/api/storage` | Cached drive capacity and directory tree for `/files` (`?refresh=1` to rescan). |
| GET | `/api/storage/dir` | Direct children of `?path=...` (read-only, traversal-checked) with library photo IDs/thumbnails. |
| GET | `/api/processing/status` | Read-only worker phase, pause reason, scan time, job counts, storage, optional `backupDrive` (`PIPHOTOS_BACKUP_MOUNT` mount/space/mirror status), and backup status. |
| GET | `/api/drives/power` | Live NAS drive power states (`awake`, `sleeping`, `offline`) read from `drive-power.json` without waking idle drives. |
| GET | `/healthz` | `ok` |

A photo `id` is the base64url encoding of its path relative to the photos folder. Ids that decode to an absolute path or contain `..` are rejected with 400. Only indexed files are ever served, and symlinks that resolve outside the photos folder are ignored.

## Development

```sh
make test      # go test -race ./...
make run       # serves ./photos on :8080
```

The layout:

```
main.go              flags, wiring, HTTP server, graceful shutdown
internal/library     folder scan, in-memory index, ids, format sniffing, EXIF
internal/storage     read-only drive usage & directory tree scanner for /files
internal/thumbs      decode, orient, resize, disk cache, worker pool
internal/api         HTTP handlers, upload, request log
internal/web         embedded index.html, app.js, settings.html, settings.js, style.css
deploy/              systemd unit
testdata/            HEIC fixtures (see testdata/README.md)
```

## Checking it on the Pi

1. `make pi && make deploy PI=...`, then `sudo reboot` and check that the site comes back.
2. Upload 20 photos from a phone while watching `systemctl status piphotos` (the `Memory:` line) or `top -p $(pidof piphotos)`. It should stay under 200 MB.
3. `scp` a JPEG into the photos folder. It should appear within 5 minutes without a restart.
4. `curl -i http://<pi>:8080/api/photos/Li4vZXRjL3Bhc3N3ZA/original` (the id of `../etc/passwd`) should return 400.
