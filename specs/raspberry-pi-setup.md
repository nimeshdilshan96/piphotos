# PiPhotos on a new Raspberry Pi

**A fresh installation needs one storage and configuration pass.** After that, PiPhotos can start at boot, find existing and new photos, generate previews, maintain its SQLite index and resolve places offline. You can unplug the development computer once deployment finishes.

This guide describes the implementation through PR #9. The last section is a proposal for simplifying installation.

## What cloning and running gives you

| Capability | Current behavior |
| --- | --- |
| Clone the repository | Downloads source, frontend and geographic data. Your photos, settings, thumbnails and database stay on the old machine. |
| Run `make run` | Starts a foreground development server with explicit `./photos` and `./cache` paths. Those flags override the corresponding environment variables. It does not install a service or select an external drive. |
| Run `make deploy` | Builds on your computer, installs the binary and systemd service on the Pi, enables startup at boot and checks health. The initial service uses local folders unless configured otherwise. |
| Gallery scan and previews | Enabled by default. The in-memory gallery works without SQLite. Small previews are generated in the background, larger ones on demand. |
| Persistent index and overnight jobs | Set `PIPHOTOS_PROCESSING=true`. PiPhotos creates the database, tables and queue itself. No database server, cron job or separate worker process is required. |
| Location matching | Processing uses the bundled country boundaries and cities. No separate data download, cloud API or API key is needed. |
| Show the location map | Also set `PIPHOTOS_MAP=true`. This shares place labels and their associated photos with gallery viewers. |
| Duplicate detection | Part of processing. Exact checks use same-size candidates. Perceptual checks also require preview generation. Candidates never trigger automatic deletion. |
| Backups | Configure a separate state backup destination. Back up original photos independently. |
| Object tags and faces | Tagging requires a separately configured local provider and model. No classifier ships with the base installation. Face recognition and People review are future features. |

## Fresh installation with an existing USB drive

The example uses 64-bit Raspberry Pi OS, an existing drive mounted at `/mnt/nas_disk1`, and a folder on that drive named `photos`. Substitute your own host, paths and time zone throughout. Keep the library on a trusted network. Anyone who can access the gallery can download originals, including embedded location data.

### 1. Check the new Pi

Install Raspberry Pi OS, enable SSH and confirm that your account can use sudo. On the Pi run

```sh
getconf LONG_BIT
hostname -I
lsblk -f
findmnt -o TARGET,SOURCE,FSTYPE,UUID
command -v curl
```

Record the OS width, host address, drive filesystem, UUID and current mount point. Confirm you have an independent backup of your photos. There is no need to format the drive, move photos into the repository or reorganize albums.

### 2. Install the service from your Mac or another build computer

The build computer needs Git, Make, Go 1.26.4 or newer, SSH and SCP. The Pi does not need Go for this route. Replace the example SSH destination.

```sh
git clone https://github.com/nimeshdilshan96/piphotos.git
cd piphotos
make deploy PI=admin@192.168.1.50 ARCH=arm64
```

For a 32-bit OS use `ARCH=arm`. The deploy target already builds the binary. It creates the service account and default directories, installs the embedded app at `/usr/local/bin/piphotos`, installs the systemd unit and starts it. It preserves `/etc/default/piphotos` on upgrades.

A blank gallery is expected on a new Pi at this point. The default library is `/var/lib/piphotos/photos`. Stop the service on the Pi while configuring the real source.

```sh
sudo systemctl stop piphotos
id piphotos
```

### 3. Mount the existing drive at boot

If the drive already has a stable boot mount, reuse it and skip adding another entry. A desktop mount under `/media` may depend on an interactive login. Avoid mounting the same filesystem twice.

For a new persistent mount, create the empty mount point and edit the filesystem table on the Pi.

```sh
sudo mkdir -p /mnt/nas_disk1
sudoedit /etc/fstab
```

For an existing **ext4** filesystem, the following is an example entry. Replace the UUID with the value from `lsblk -f`.

```text
UUID=YOUR-DRIVE-UUID /mnt/nas_disk1 ext4 defaults,noatime,nofail 0 2
```

For exFAT, FAT or NTFS, use the correct driver and filesystem-specific mount options. Ownership may be set at mount time. Use the numeric IDs from `id piphotos` where required. Do not apply ext4 ownership commands to those filesystems.

For a newly configured, unmounted drive, run

```sh
sudo systemctl daemon-reload
sudo mount /mnt/nas_disk1
findmnt --mountpoint /mnt/nas_disk1 -o TARGET,SOURCE,FSTYPE,UUID
df -h /mnt/nas_disk1 /var/lib/piphotos
```

**Verify the UUID before creating any folders.** If the drive is absent, the mount path can point at the SD card. Stop and correct the mount if the device or photo directory is wrong.

### 4. Give the service only the access it needs

Recommended layout for a writable external disk

```text
/mnt/nas_disk1/
├── photos/                   existing originals (flat or nested YYYY/MM/ folders)
├── piphotos-cache/           generated previews
└── piphotos-backup/          private nightly SQLite state snapshot (0700)

/var/lib/piphotos/
└── state/                    private local processing state
    └── library.db            created by PiPhotos
```

The service needs directory traversal, directory listing and file read access. Check the actual service account, including a representative file in a nested subfolder. Replace the example filename.

```sh
sudo -u piphotos ls /mnt/nas_disk1/photos
sudo -u piphotos test -r "/mnt/nas_disk1/photos/Album/example.jpg" && echo readable
```

If access fails, grant access through an existing group or a scoped ACL on Linux filesystems. Preserve the ownership of the photo collection. Avoid recursive ownership changes. For browsing alone, the originals can be read-only. For uploads and Trash, the service must be able to create and write subfolders (for example, `find /mnt/nas_disk1/photos -type d -not -path '*/.trash*' -exec setfacl -m u:piphotos:rwx,d:u:piphotos:rwX {} +` so existing and future subfolders inherit write access).

For a writable ext4 drive, create a dedicated cache and a private backup directory, and check that the service can write to both. Keeping the live SQLite database on `/var/lib/piphotos/state` avoids WAL locking issues over non-native filesystems, while nightly snapshots under `/mnt/nas_disk1/piphotos-backup` survive an SD card rebuild without reprocessing the whole library.

```sh
sudo install -d -o piphotos -g piphotos -m 0750 /mnt/nas_disk1/piphotos-cache
sudo -u piphotos test -w /mnt/nas_disk1/piphotos-cache && echo writable
sudo install -d -o piphotos -g piphotos -m 0700 /mnt/nas_disk1/piphotos-backup
sudo -u piphotos test -w /mnt/nas_disk1/piphotos-backup && echo writable
```

`PIPHOTOS_STATE_BACKUP` requires an existing `0700` directory owned by `piphotos` (because backups contain paths and coordinates). On exFAT, FAT or NTFS, per-directory `0700` permissions are not enforced unless the whole drive is mounted privately with `umask=077`, so omit `PIPHOTOS_STATE_BACKUP` or point it at a private ext4 location instead. A state snapshot on the photo drive protects against SD card loss, not external drive failure — keep an independent backup of original photos.

If the external drive is read-only, keep the default cache at `/var/lib/piphotos/cache` and change the next example accordingly. Allow space for generated previews. Keep the state directory on a local filesystem with Unix permissions, separate from originals, cache and backups. PiPhotos creates it with mode 0700. An existing state directory needs that mode and service account ownership.

### 5. Configure the library and workers

Run `sudoedit /etc/default/piphotos` on the Pi. Add or update the following entries, preserving any other local settings. Use the exact mount point for SOURCE_MOUNT and the actual photo folder for DIR.

```ini
PIPHOTOS_DIR=/mnt/nas_disk1/photos
PIPHOTOS_SOURCE_MOUNT=/mnt/nas_disk1
PIPHOTOS_STORAGE_ROOT=/mnt/nas_disk1
PIPHOTOS_CACHE=/mnt/nas_disk1/piphotos-cache
PIPHOTOS_STATE=/var/lib/piphotos/state
PIPHOTOS_STATE_BACKUP=/mnt/nas_disk1/piphotos-backup
PIPHOTOS_ADDR=:8080
PIPHOTOS_PREGEN=true
PIPHOTOS_WORKERS=1
PIPHOTOS_PROCESSING=true
PIPHOTOS_TIME_ZONE=Europe/Oslo
PIPHOTOS_PROCESSING_WINDOW=01:00-05:00
PIPHOTOS_MAP=true
PIPHOTOS_PLACE_RADIUS_KM=25
```

This example opts into location sharing and nightly state backups on the ext4 drive. Set `PIPHOTOS_MAP=false` to keep place associations out of the map API while processing continues, and omit `PIPHOTOS_STATE_BACKUP` on read-only or non-Unix-permissioned drives. The WORKERS value controls thumbnail generation. The processing service has its own single background worker.

When `PIPHOTOS_STATE_BACKUP` is inside `PIPHOTOS_SOURCE_MOUNT`, PiPhotos checks that the mount is active before writing `library-backup.db` during nightly maintenance. Verify backup status via `backupAt` and keep independent copies of the originals.

### 6. Wait for the drive before starting

Run `sudo systemctl edit piphotos`. Save these lines in the drop-in, replacing the mount path if necessary.

```ini
[Unit]
RequiresMountsFor=/mnt/nas_disk1
ConditionPathIsMountPoint=/mnt/nas_disk1
```

The first directive orders startup after the mount. The second skips startup when the path is just a directory. The application's SOURCE_MOUNT check also guards processing. After reconnecting a missing drive, verify the mount and restart the service.

```sh
sudo systemctl daemon-reload
sudo systemctl restart piphotos
sudo systemctl is-enabled piphotos
sudo systemctl is-active piphotos
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/api/status
curl -fsS http://127.0.0.1:8080/api/processing/status
```

Open `http://192.168.1.50:8080/` using your Pi's address. A healthy server can still be scanning. Check Settings for processing progress. If the gallery works but workers do not, check that `enabled` is true and `degraded` is false. Inspect `pauseReason` and the service logs.

## What happens on the first run

1. **Discovery.** The gallery scans supported files at startup and normally every five minutes. Existing subfolders are scanned recursively. The web server can answer requests while scanning.
2. **Indexing.** Files discovered on disk need two observations with unchanged size and modification time before durable registration. Allow another scan cycle after the first pass. App uploads enter processing immediately. The gallery count can lead the SQLite count.
3. **Previews.** Browsing requests get priority. Small sRGB previews are queued in the background. Larger viewer previews are generated on demand. Original files and embedded metadata stay unchanged.
4. **Places.** The index records usable GPS coordinates from supported originals. Overnight, the worker uses bundled boundaries and cities, including a conservative 2 km nearest-land fallback. The default city radius is 25 km. Some results are country-only. Missing GPS does not become a guessed location.
5. **Nightly work.** The default local window runs from 01:00 to 05:00. The last 15 minutes are reserved for maintenance. Eligible duplicate checks and optional configured tagging share worker time with places. Resource pressure or active browsing can slow processing. A large backlog can span multiple nights.
6. **Map and search.** When sharing is enabled, the gallery reads saved matches and refreshes automatically. The map is an abstract graph. Place counts reflect all matches even though the graph samples up to 96 points. On phones, use Maps. Unmatched photos stay in the gallery.

### Start eligible jobs now

Once the durable index has queued jobs, run the following on the Pi if you want to start before the overnight window.

```sh
sudo -u piphotos touch /var/lib/piphotos/state/run-now
curl -fsS http://127.0.0.1:8080/api/processing/status
```

This requests up to 15 minutes across eligible job types. A manual run still respects resource and maintenance limits. It does not redo completed jobs. Remaining work continues in a later window. Do not create a recurring cron task for this.

### Verify state backups now

To take and verify a snapshot immediately without waiting for overnight maintenance, run:

```sh
sudo -u piphotos touch /var/lib/piphotos/state/backup-now
curl -fsS http://127.0.0.1:8080/api/processing/status
```

PiPhotos consumes `backup-now`, writes a consistent `library-backup.db`, runs a restore check (`VACUUM INTO` and `PRAGMA quick_check`) and updates `backupAt` (visible in **Settings → Background jobs**).

### Overnight mirror to a second NAS drive

Set `PIPHOTOS_BACKUP_MOUNT=/mnt/nas_disk2` in `/etc/default/piphotos` and install `deploy/piphotos-mirror.sh`, `deploy/piphotos-mirror.service`, and `deploy/piphotos-mirror.timer` to mirror `photos/` and `piphotos-backup/` (skipping regenerable `piphotos-cache/`) to the second drive daily at `05:10` after overnight maintenance finishes. The script uses `mountpoint -q` guards, `flock`, and `rsync --delete-delay --max-delete=500`, and writes `mirror-status.json` into `PIPHOTOS_STATE` so **Settings → Background jobs** reports mount state, free space, and the last mirror run without pausing normal processing if the backup drive is unplugged.

### Idle drive spin-down & power status

To let mechanical NAS drives rest when unused:

- **`hd-idle`** is configured in `/etc/default/hd-idle` with `-c ata` (verified on the ASMedia USB–SATA enclosure) and a `900 s` (15 minute) idle timeout per stable `/dev/disk/by-id/...` device (`-i 0` default so the SD card is untouched). Logs spin-up activity to `/var/log/hd-idle.log`.
- **Zero-wake status monitor:** Install `deploy/piphotos-drive-power.sh` and `deploy/piphotos-drive-power.service`. It polls `smartctl -n standby` every 5 s and atomically writes `$PIPHOTOS_STATE/drive-power.json` so `GET /api/drives/power` shows live `awake` / `sleeping` / `offline` states on the homepage without waking sleeping drives or giving `piphotos` root privileges.
- **Manual check (does not wake sleeping drives):** `sudo smartctl -n standby /dev/sda /dev/sdb`.

## How to tell whether setup worked

| Check | Expected result |
| --- | --- |
| Gallery | The photo count stabilizes and a known original opens through its preview. |
| Index | After stable scans, activePhotos approaches the supported gallery count and lastSuccessfulScan advances. |
| Worker | Settings shows queued or completed work. Compare counts by job type. A photo can have multiple jobs or no location job. |
| Map | With sharing enabled, resolved city and country labels appear after processing. Search for a known place. |
| New arrivals | A file copied directly to the drive appears on a later scan and enters the durable queue after stable observations. |
| Reboot | After a planned reboot, confirm the expected drive UUID, service health and gallery count without a desktop login. |
| Backups | If configured, verify backupAt after maintenance and test restoration separately. |

For comparison, the [December production run](library-processing/08-production-results.md) indexed 4,919 photos, had 4,280 valid GPS records and mapped 4,266 photos. These are historical results for one collection. A new library will have different coverage.

If something stalls, run `sudo journalctl -u piphotos -n 80 --no-pager`. Check the mount, access permissions, available disk space, time zone, feature switches and worker status before retrying. See [troubleshooting](operations/troubleshooting.md).

## Upgrading or moving to another Pi

- **Same library, routine upgrade.** Back up the executable, settings and processing state. Deploy the reviewed version with the same architecture. The deploy target preserves the environment file. Keep drive dependencies in a systemd drop-in. Unchanged records are reused. A resolver version change can queue new lookups.
- **Same drive, new Pi.** A fresh state directory rebuilds the index from originals, which cannot reconstruct private edits or job history. If you enabled `PIPHOTOS_STATE_BACKUP` on the ext4 drive, restore `library-backup.db` onto the new Pi after mounting the drive and configuring `/etc/default/piphotos` (including `PIPHOTOS_SOURCE_MOUNT`, which keeps `source_identity` tied to the directory inode so the restored database recognizes the drive on a new Pi):

```sh
sudo systemctl stop piphotos
# If /var/lib/piphotos/state already has a fresh database, move it aside first:
# sudo mv /var/lib/piphotos/state /var/lib/piphotos/state.before-restore
sudo -u piphotos /usr/local/bin/piphotos -restore-state /mnt/nas_disk1/piphotos-backup/library-backup.db
sudo systemctl start piphotos
```

Set `PIPHOTOS_STATE=...` on the `-restore-state` command if you use a non-default state directory. `-restore-state` verifies the snapshot's integrity and schema, refuses to overwrite existing state, and writes a clean `library.db` with mode `0600`. See the [restore guide](operations/backup-and-rollback.md) for manual recovery from an old Pi's live state. Do not copy a live database file alone without its WAL or SQLite's backup API.
- **Different photo library.** Use a fresh private state directory and separate cache. Do not reuse another library's identity or job history.
- **Unexpected power loss.** The durable queue supports recovery of interrupted jobs. Verify the drive and service first. Do not delete the database to clear a temporary pause.

## Installer milestone (implemented)

The repository now includes the automated installer workflow alongside the Makefile workflow:

| Improvement | Current behavior |
| --- | --- |
| Interactive installer | [`deploy/install.sh`](../deploy/install.sh) detects `arm64`/`armv7`, lists mounted drives, prompts for paths, time zone, and opt-in switches, verifies readability, path separation, free space, and SHA-256 checksums, previews all planned changes before applying (with `--dry-run` and `--non-interactive`), and configures `systemd`. Never formats a drive or recursively `chown`s originals. |
| Release binaries | `make release-artifacts` builds ARM64 and ARMv7 binaries with `piphotos.service`, `piphotos.env.example`, `install.sh`, and `SHA256SUMS`; [`.github/workflows/release.yml`](../.github/workflows/release.yml) publishes them on `v*` tags after passing Go, vet, and installer tests. |
| Configuration template | [`deploy/piphotos.env.example`](../deploy/piphotos.env.example) documents core paths, processing/backfill defaults, backup destination, and optional features. Repeat installer runs preserve existing custom keys. |
| First-run processing | `PIPHOTOS_INITIAL_BACKFILL=true` runs queued jobs immediately during daytime while pausing for foreground previews and resource limits, persists `initial_backfill_done` in SQLite once caught up, and drops back to the normal overnight schedule. |
| Installer tests | [`deploy/install_test.sh`](../deploy/install_test.sh) verifies fresh install, repeat install preserving custom keys, missing photo dir, read-only photo library, low disk space, `--dry-run`, SHA-256 checksum verification (valid & tampered), and `/api/map` disabled when `PIPHOTOS_MAP=false`. |

The target experience is to select the existing photo folder once, start browsing and let PiPhotos maintain the library automatically.
