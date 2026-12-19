# 05 · Delivery plan and release checks

Each milestone should be independently reviewable and reversible. This plan authorizes no change to the running Pi.

| Milestone | Work | Ready when |
| --- | --- | --- |
| 1 · Durable index | Measure the baseline, choose a SQLite driver, add migrations, incremental metadata ingestion, job leases and restore tooling. | Counts reconcile against a complete scan. Restarts preserve progress. Missing drives do not erase records. A backup restores the durable index and job progress. |
| 2 · Location map | Add GPS extraction, offline place lookup, aggregate map endpoints and filtering. Preserve existing responsive layout. | Verified coverage categories sum to the active library. Map labels and graph links pass synthetic tests. Raw coordinates stay private. |
| 3 · Scheduled processing | Add job windows, throttling, progress, retry controls, maintenance and the nightly report. | A forced restart, interrupted job, overlapping scan, low disk and missed window recover without duplicate results. |
| 4 · Search and tags | Benchmark local tagging, add reviewed tags and optional duplicate suggestions. | Search reflects corrections immediately. Existing results survive upgrades. Exact duplicate candidates are confirmed by digest. No files are removed. |
| 5 · People | Implement opt-in local face processing (`PIPHOTOS_PEOPLE=true`, off by default), private vector storage, People review UI, correction and purge (no built-in auth; trusted LAN / Tailscale model). | Opt-in gating tests, model evaluation, correction tests, and purge/restore tests pass before enabling the feature. |

## Evidence to date

The [pilot](07-pi-pilot.md) tested recovery in isolation. [Production results](08-production-results.md) cover the live index, place jobs and map. Milestones 1–3 capabilities (durable index, backups and `-restore-state`, offline map with `coverage`, `from`/`to` date, place and `"No location"` filtering, nightly maintenance reports, and recovery tests) are implemented and verified on the Pi, including physical reboot and unattended window checks. Milestone 4 is complete: opt-in tag search and read-only viewer pills (`PIPHOTOS_TAGS`), rejection/edit persistence across model upgrades, read-only duplicate review confirmed by SHA-256 (`PIPHOTOS_DUPLICATES`), the expanded 114-label non-identity vocabulary (`vocabularyVersion = "2"`, `tags-v2`), and the standalone static ARM64 SigLIP 2 INT8 multi-prompt provider (`tools/siglip2-tagger/`, benchmarked on Pi 5 at `0.239 s/photo`, `94.56 MiB` peak RSS inside `bwrap`, calibrated at `PIPHOTOS_TAG_MIN_CONFIDENCE=0.0008` on upright previews). Milestone 5 (People) uses explicit opt-in (`PIPHOTOS_PEOPLE=true`, off by default) without built-in authentication. Its standalone static ARM64 YuNet + SFace worker (`tools/face-worker/`) is built and benchmarked on the Pi 5 inside `/usr/bin/bwrap --unshare-all` as `piphotos` (`762 KiB` static binary, `9.62 MiB` INT8 model, `1.413 s/photo` average, `11.22 MiB` peak RSS, passing `systemd-run -p MemoryMax=400M -p NoNewPrivileges=yes`, OpenCV Zoo match threshold `0.363`). Use the [operations guide](../operations/deployment.md) for current release steps.

## Validation on the Pi

- Record CPU, memory, temperature, storage use, database size and browse latency on the current deployment. Measure the same values during backfill and normal nightly work. Start with a copied 100-photo mixed-format set. Use a smaller consented subset for face testing.
- Preserve the v1 targets of less than 50 MB idle and 200 MB during ordinary thumbnail generation for the web service. Proposed additional gate for background work is at most 20% regression in warm gallery p95 latency, no out-of-memory kills and no sustained throttling. Reduce concurrency or leave optional features disabled if a gate fails.
- Measure photos per hour by stage. Estimate nights for the backlog using usable seconds per window divided by measured seconds per photo. Recheck after the first three nights. Prioritize steady-state completion of new arrivals over historical throughput.
- Test fixed-clock boundaries around midnight, daylight saving changes and reboots. Inject malformed EXIF, interrupted SQLite writes, missing models, read-only storage and an unavailable backup destination.
- Run the full Go tests and vet, race tests where supported, both Pi cross-builds and a native ARM64 smoke test. Verify gallery, search, map, viewer, uploads and original downloads on desktop and at 320, 390 and 430 px.
- Compare hashes of original files before and after the pilot. Verify sensitive fields are absent from ordinary API responses, logs and committed fixtures.

## Rollout and rollback

Start with features disabled. Snapshot state and keep the previous executable. Run a read-only comparison against the live library before switching index reads. Enable one capability at a time and review the overnight report. Keep the current scan path available for fallback. On failure, stop workers, disable the affected feature and restore the previous executable and compatible state snapshot if required. Preserve newer edits for reconciliation. Never roll back by deleting the photos directory.
