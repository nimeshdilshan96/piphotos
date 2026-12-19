# PiPhotos worker architecture

**Implementation through Milestone 4 · December 2026**

PiPhotos runs one scheduler inside the Go web service. It claims one durable job at a time so a 1 GB Pi can keep serving the gallery. The existing thumbnail pool handles image decoding for both browsing and background work. SQLite stores progress across restarts. The default installation keeps processing off.

[Configuration and restore instructions](../../README.md#library-processing) · [Pilot measurements](07-pi-pilot.md) · [Release checks](05-delivery.md)

## How a photo moves through the system

```mermaid
flowchart TD
    Upload["Upload API"] -->|finalized file| Files["Originals on disk"]
    Copy["File copy or sync"] --> Files
    Files -->|startup and every 5 minutes| Library["Scanner and in-memory gallery"]
    Upload -->|immediate registration| Library
    Library -->|upload or scan snapshot| Ingest["Metadata and revision checks"]
    Ingest -->|transaction| DB[("Private SQLite index and queue")]
    DB -->|claim eligible job| Worker["Single background worker"]
    Worker -->|commit results| DB
    Worker -->|low priority| Pool["Shared thumbnail pool"]
    Gallery["Gallery requests"] -->|foreground priority| Pool
    Gallery --> Library
    Pool --> Cache["Rebuildable JPEG cache"]
    Worker -->|optional| Local["Offline places or local tag provider"]
    DB -->|aggregate status| Settings["Settings"]
    DB -->|configured snapshot| Backup["Private state backup"]
```

1. **Discovery.** An upload becomes visible once validated and saved. The upload callback sends it directly to ingestion. A file copied externally can appear in the gallery on the first scan. Ingestion waits for two observations with the same size and modification time to reduce the risk of indexing a partial copy. If the callback buffer fills, the service requests another scan.
2. **Metadata.** The scanner reuses stored metadata when path, size, modification time and extraction version match. Otherwise it reads the file. JPEG and HEIC readers extract EXIF capture details and check GPS. Missing, invalid, unreadable and unsupported metadata have distinct states. An unchanged size and timestamp can conceal a replacement.
3. **Registration.** Ingestion writes the current revision, location state and eligible jobs in a transaction. The web gallery continues serving its in-memory index. Database IDs are internal. Public photo IDs encode relative paths and can change on a move.
4. **Processing.** The scheduler selects eligible work by time, priority and available resources. Job completion and private derived results commit together. JPEGs are published separately by atomic rename. Reconciliation checks the cache on disk and requeues missing or outdated small previews.

See [startup](../../main.go), [scanner](../../internal/library/library.go), [EXIF](../../internal/library/exif.go) and [ingestion](../../internal/processing/ingest.go).

## What runs and when

The [job handlers](../../internal/processing/jobs.go) implement four durable job types. Indexing and EXIF extraction happen during discovery. Maintenance runs once per scheduled night under its own run record.

| Queue type | Eligibility and schedule | Output and limits |
| --- | --- | --- |
| `preview` | Small preview generation enabled (`PIPHOTOS_PREGEN=true`), daytime or overnight outside maintenance | Versioned sRGB grid JPEG. Viewer images are requested on demand. |
| `duplicates` | Overnight. Equal-size candidates trigger exact checks. Small preview generation also enables perceptual checks. | SHA-256 confirms identical content. Perceptual checks compare up to 2,048 other fingerprints and keep up to 32 matches within six bit differences. Candidates never cause file deletion. |
| `places` | Valid GPS, overnight. Uses the [embedded dataset](../../internal/processing/data/README.md) by default. | Offline country lookup with a [2 km coastal fallback](../../internal/processing/data/README.md) and nearest eligible city, normally within 25 km. A city match is approximate. Custom files require a matching checksum. |
| `tags` | Overnight, opt-in. A fully unconfigured installation creates no tag jobs. | A pinned static classifier reads a bounded upright preview inside `/usr/bin/bwrap --unshare-all` and retains up to five distinct suggestions from the 114 non-identity labels (`vocabularyVersion = "2"`, `tags-v2`), skipping previously rejected labels across model upgrades. Reference static ARM64 SigLIP 2 INT8 provider: [tools/siglip2-tagger/](../../tools/siglip2-tagger/README.md). See the [provider contract](06-worker-implementation.md#optional-tag-provider-contract). |

For example, an evening upload with valid GPS and a unique file size can receive a preview immediately. With default preview generation, the next nightly window can compute its perceptual fingerprint. The location job uses the bundled snapshot unless overridden. With tagging unconfigured, there is no tag job to wait for.

**Feature boundaries.** The [private graph views](../../internal/processing/graph.go) aggregate place counts and transitions. Unknown stops, ambiguous capture times and gaps over 30 days break links. With `PIPHOTOS_MAP=true`, the [map endpoint](../../internal/processing/map.go) joins the active dataset to current photo revisions and checks them against the visible gallery. It returns city or country labels, photo IDs and reliable transition pairs so search can exclude filtered stops. The header counts all matching photos before sampling up to 96 blue dots. No GPS coordinates enter the map response. With `PIPHOTOS_TAGS=true`, `/api/tags` and `/api/photos/{id}/tags` expose effective tags above `PIPHOTOS_TAG_MIN_CONFIDENCE` (default `0.35`; calibrated to `0.0008` for multi-prompt SigLIP 2 INT8), powering immediate gallery search and read-only tag pills in the photo viewer. With `PIPHOTOS_DUPLICATES=true`, `/api/duplicates` powers a read-only modal in Settings grouping `exact` copies (confirmed by matching non-null `exact-1` SHA-256 digests) and `similar` candidates; original files are never modified or deleted. People is gated behind `PIPHOTOS_PEOPLE=true` (off by default, no built-in login on trusted LAN / Tailscale) and pinned local face detector/embedder binaries via `/usr/bin/bwrap --unshare-all`. Raw face vectors stay private inside SQLite. See the [People spec](04-tags-and-people.md).

## Scheduling and foreground priority

The [scheduler](../../internal/processing/service.go) uses the [configured local time zone](../../internal/processing/config.go). The default window is 01:00–05:00. It supports midnight crossings and daylight saving changes.

| Local time by default | Behavior |
| --- | --- |
| 05:00–01:00 | Discovery and small previews continue. A local manual request can temporarily enable nightly jobs. |
| 01:00–04:45 | Rotate eligible job types. Prefer uploads and give older work first choice about every fifth claim. Existing photos use the same queue for backfill. |
| 04:45–05:00 | Stop claiming image jobs. Run maintenance when resources permit. Reserve the shorter of 15 minutes or one quarter of a custom window. |

The scheduler checks resources before claiming a job and during execution. [Media requests](../../internal/thumbs/background.go), including cache hits, original downloads and uploads, defer new background work until two seconds after the last response. A decode already in the thumbnail pool can finish. The worker checks again on its next scheduling cycle.

On Linux, low available RAM (below 256 MiB), a thermal reading of 80°C or higher, or free space below the larger of 1 GiB and 5% on either state or cache storage can pause work. The worker also checks source availability, clock validity and a cgroup memory reading where available. Non-foreground resource pressure adds a ten-second recovery delay. See [Linux checks](../../internal/processing/resource_linux.go).

## Durability and recovery

[SQLite](../../internal/processing/store.go) uses write-ahead logging, one writer and up to two reader connections. Keep the private state directory separate from originals, cache and backups.

| State | Responsibility |
| --- | --- |
| `photos`, `observations`, `settings`, `migrations` | Source identity, stable file observations, revisions, schema and scan progress |
| `locations`, `places` | Restricted coordinates, extraction state and dataset-specific place resolution |
| `fingerprints`, `duplicates`, `annotations` | Derived hashes, candidate pairs and versioned suggestions |
| `jobs`, `runs` | Queue ownership, attempts, scheduling and nightly summaries |

The [queue](../../internal/processing/queue.go) keys each job by type, photo ID, source revision and processor version. Repeated scans reuse completed work. Changes can create new jobs without discarding unrelated results.

- **Queued → running.** A claim assigns a token and a 60-second lease. The worker renews it every 20 seconds. An expired claim becomes eligible again. A late worker cannot commit against a replaced revision or another worker's token.
- **Running → completed.** The worker rechecks source identity and the file stamp. A crash may repeat computation before a commit. Successful results survive a restart.
- **Running → retry or failed.** A deferral waits 15 seconds without consuming a failure attempt. Transient errors retry after 5 minutes, 30 minutes and 2 hours, subject to eligibility. A further failure surfaces as failed.
- **Blocked.** Remove or correct an invalid dataset override or repair provider configuration, then restart and allow reconciliation. Other eligible jobs continue.

A complete scan can mark absent files missing. An incomplete scan cannot establish deletion. A unique previously computed digest can reconnect a moved file to a missing record. Otherwise a move may create a new identity. After the default 30-day grace period, [maintenance](../../internal/processing/maintenance.go) removes eligible missing records while retaining records with manual decisions. [Preview expiry](../../internal/thumbs/prune.go) checks the source is still absent and only removes matching stamped derivatives.

## Operating the service

[Configuration](../../README.md#library-processing) lists paths, defaults and prerequisites. With processing disabled, the in-memory gallery and ordinary thumbnail generation remain available. If processing fails to start, check Settings for degraded status. A healthy HTTP server alone does not establish worker health.

Open **Settings → Background jobs** or query the read-only [status endpoint](../../internal/processing/status.go).

```sh
curl -fsS http://127.0.0.1:8080/api/processing/status
```

Check `enabled`, `degraded`, `phase` and `pauseReason` first. Compare `lastSuccessfulScan` and `activePhotos` with the gallery count. The `jobs` array counts jobs by type and status, so its counts can exceed the photo count. A blocked job can contribute to `oldestPendingAt`. Check `processedLastHour`, storage, `lastRun` and `backupAt` separately.

| File in the private state directory | Owner action |
| --- | --- |
| `pause` | Create to pause background execution. Remove to resume. Discovery continues. |
| `retry` | Create once to requeue failed jobs for current active revisions. |
| `run-now` | Create once for up to 15 minutes of work outside maintenance. Resource and privacy checks still apply. |
| `backup-now` | Create once to write and restore-verify `library-backup.db` immediately when `PIPHOTOS_STATE_BACKUP` is configured. |

The last three files are consumed. There are no LAN write endpoints for worker controls. Aggregate status excludes precise locations, labels and filenames. Original downloads can still carry EXIF, and public photo IDs are reversible. Treat the gallery as a trusted-network service.

Nightly maintenance checkpoints SQLite, cleans abandoned temporary files, retains 30 days of reports and writes a verified state snapshot when a backup destination is configured. When `PIPHOTOS_STATE_BACKUP` is inside `PIPHOTOS_SOURCE_MOUNT`, backups also require the mount to be active before writing. Sunday maintenance adds database and sampled digest checks and tests restoring a configured snapshot. The state snapshot excludes original photos. Back up originals independently. To roll back, stop processing, preserve the current state and follow the [restore instructions](../../README.md#library-processing).

## Validation scope

The [100-photo ARM64 pilot](07-pi-pilot.md) exercised process interruption, automatic recovery, preview repair, backup restoration and foreground priority in isolation. It used shifted windows. The subsequent [production run](08-production-results.md) indexed 4,919 photos and completed all 4,280 eligible place jobs. Milestones 1–3 passed live physical reboot and unattended overnight window checks on the Pi 5. Milestone 4's standalone static ARM64 SigLIP 2 INT8 tagger was benchmarked on the Pi 5 inside `/usr/bin/bwrap --unshare-all` as `piphotos` (`0.239 s/photo` at 2 threads, `94.56 MiB` peak RSS including `mmap`'d model, passing `systemd-run MemoryMax=400M`). See the [deployment guide](../operations/deployment.md) for release verification.
