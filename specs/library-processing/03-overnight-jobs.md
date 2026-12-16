# 03 · Overnight jobs and scheduling

## Schedule

Use an in-process scheduler backed by a durable queue. Start with one heavy worker shared across background image jobs. Store timestamps in UTC and evaluate the window in a configured IANA time zone, defaulting to the Pi's local zone. The proposed 01:00–05:00 window is a budget. A full library may take many nights. Foreground browsing and uploads always take precedence.

| When | Job | Input and output |
| --- | --- | --- |
| On upload, startup and every 5 minutes | Discover and index | Register new and changed files, validate paths, read basic metadata, queue work. Keep the existing scanner. |
| Immediately, as capacity permits | Small previews and EXIF | Prioritize visible and new photos. Produce sRGB previews and validated metadata. Serve large previews on demand. |
| 01:00 | Preflight and reconciliation | Check mounts, clock, free space and database. Reconcile missed events and expired leases. Repair missing or outdated small previews. |
| Next | Resolve places and refresh graph | Resolve new GPS records offline. Update affected place counts, edges and search results. Skip photos without coordinates. |
| Next, optional | Object and scene tagging | Use bounded, oriented image inputs. Save versioned suggestions for new or changed photos. |
| Next, optional | Detect faces and group people | Detect faces, calculate embeddings and compare with permitted local clusters. Queue uncertain matches for review. |
| Remaining budget | Duplicate candidates | Group by size before hashing for exact matches. Use perceptual hashes for similar images. Present candidates only. Never delete or move files. |
| Remaining budget | Historical backfill | Fill gaps and recompute stale model or dataset versions. Rotate job types so one large queue cannot monopolize every night. |
| 04:45 | Maintenance and report | Stop taking heavy jobs. Checkpoint, clean abandoned temporary files, check backup freshness and write a summary. |
| 05:00 | End of window | Release resources, unload models and defer unfinished work. Continue normal gallery operations. |
| Weekly, staggered | Health and restore checks | Run SQLite quick checks, verify a sample of file digests, prune expired derived cache entries and test restoring the latest state backup in isolation. |

Reserve time for a consistent state snapshot before upgrades and daily if a backup destination is configured. Keep original-photo backup independent. A successful database snapshot must never update the existing original-photo backup stamp. If no destination exists, show “Backup not configured”. Never prune originals, user corrections or the only valid backup.

## Queue rules

- Use a unique key of job type, entity ID, source revision and processor version. Global maintenance uses job type and local date. An upload and scan of the same version produce one job. A settings change invalidates only dependent stages.
- Metadata feeds location resolution. Oriented pixels feed tagging and face detection independently. A failed place lookup cannot block tagging. Commit derived rows and downstream jobs atomically.
- Move work through queued, running, completed, retry, blocked and failed states. Claim work in a short transaction with an expiring lease. Renew long jobs. On crash, reclaim expired leases and reject late results from previous owners.
- Retry transient failures after 5 minutes, 30 minutes and 2 hours within permitted windows. After three retries, surface the failure. Unsupported formats are terminal for that decoder version. Missing models or storage block the relevant job until restored.
- Process one photo at a time. Give new uploads priority, reserving approximately one in five slots for older work when both queues have items. Use fair rotation across enabled job types. Checkpoint before sleeping or stopping. Avoid duplicate runs on clock changes. After missed nights, resume in the next window.
- Pause heavy work on foreground preview demand, low memory, thermal throttling or low disk. Initial thresholds are 256 MiB available RAM and the larger of 1 GiB or 5% free on the state/cache volumes. Tune against measurements. Resume only after stable recovery. Keep the web service under its existing 400 MB systemd limit and test the combined memory footprint.
- An owner may pause, resume, retry failures or request a bounded run now. Manual runs still respect resource and privacy limits. Do not expose write controls on the unauthenticated LAN API.

## Example night

An upload of 100 photos at 18:00 appears in the gallery before bedtime. If 82 have GPS, only those 82 enter location resolution. With tagging enabled, all 100 eligible images enter tagging. People remains independent. If the worker finishes 60 tag jobs by cutoff, the remaining 40 stay queued. Tomorrow's scan does not repeat those 60 successes.

## Operations

Expose aggregate progress in Settings. Report last successful scan, window start/end, counts by job and status, oldest pending age, recent throughput, pause reason, disk use and backup freshness. Log error codes and opaque work IDs only. Estimate completion from measured throughput, never from a fixed promise. Retain daily summaries for 30 days by default.
