# 01 · Durable library and incremental indexing

## Storage contract

Keep originals under the configured photos root. Keep generated JPEG previews under the disposable cache root. Add a separate persistent directory configured by `PIPHOTOS_STATE`, defaulting to `/var/lib/piphotos/state` on the Pi. Store `library.db` there on a local filesystem, outside the cache and photo tree. Validate resolved paths, exclude state from scanning and restrict directory access to the service account. Never serve this directory over HTTP.

Choose a pure-Go SQLite driver after verifying licensing, ARM64 and ARMv7 builds, binary size and the existing memory budget. Use one writer, short transactions, foreign keys, bounded reads, a busy timeout and durable commits. Benchmark WAL on the target disk. Use a consistent SQLite backup API, including committed WAL data. A copy of the main file alone may miss changes.

## Proposed logical tables

| Table | Keys and essential fields |
| --- | --- |
| photos | Immutable internal ID, unique active relative path, size, mtime_ns, source revision, format, dimensions, capture time, time source, optional UTC offset, last complete scan, availability |
| locations | Photo ID, revision, GPS state, restricted latitude and longitude, accuracy if known, extraction version, place ID, resolution status |
| places | Dataset version and place ID, city, country code, display name, representative point, match method |
| annotations | Photo ID, kind, value, origin, revision, model version, confidence and review decision. Keep manual overrides separate from suggestions |
| faces, people, memberships | Optional analysis records defined in [04](04-tags-and-people.md) |
| fingerprints | Photo ID, revision, algorithm version, optional content digest and perceptual hash |
| jobs | Unique logical work key, dependency state, priority, attempts, available time, lease expiry, worker token, error code and completion time |
| runs, migrations | Aggregate job totals and durations per window, schema version and migration history |

Index active photos by capture time and album, locations by place, annotations by normalized value, and jobs by state, priority and due time. Store relative paths only. Preserve current path-based public IDs and path validation. Paths and IDs are not credentials.

## Ingestion and change handling

1. After an upload is finalized, or after a discovered file is stable across observations, record the path and file stamp. Show it without waiting for analysis. Use the same ingestion path for both cases.
2. On the first run, stream the existing collection through bounded batches. Reuse unchanged rows across restarts. A completed scan of unchanged files must enqueue no duplicate work.
3. On change, increase the source revision and enqueue affected jobs in the same transaction. Keep preview cache versions independent of source revisions. Recheck the revision and worker token before committing results. Discard stale output.
4. Treat replacements as new content. Preserve prior corrections separately until identity is confirmed. Reassociate a rename only on an unambiguous digest match to one missing photo. Never merge two active duplicates or transfer a person's name by filename.
5. Mark missing files unavailable only after a successful scan of the relevant subtree. Mount failure, permission errors and partial scans are not deletions. Hide missing items from search and maps. Retain recoverable records during a configurable grace period. Explicit user trash and erasure override passive retention: soft-deleting via Trash immediately marks `photos.missing_at` (`MarkTrashed`) so the item is hidden from Favorites, Tags, Maps, and People while remaining recoverable if restored; permanent deletion or emptying Trash (`DeletePhotos`) immediately deletes the `photos` row (cascading to `photo_metadata`, `photo_places`, `duplicates`, `annotations`, `jobs`, `faces`, and `face_rejections`), deletes matching `observations`, drops now-empty `people` rows, and updates `people.cover_face` for surviving people.
6. Keep user corrections across model updates. If indexing fails, continue serving the existing gallery where possible, expose degraded status, and reconcile missed uploads on recovery. Never silently replace a damaged database.

## Acceptance

Restart midway through import, replace a file while a worker runs, move a file, unplug a source drive and clear the thumbnail cache. Confirm no duplicate active work, incorrect identity transfers or changes to original bytes. Restore a backup into an empty state directory and verify index and job recovery.
