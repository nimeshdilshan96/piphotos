# Raspberry Pi worker pilot, 17 December 2026

## Scope

The ARM64 Pi had 990 MiB of RAM and 4,919 live gallery entries. The pilot ran as a separate low-priority process bound to loopback with a private database, cache and backup on local storage. The production process and library stayed in place. The pilot used a shifted processing window and a separate maintenance window, with no system clock change. It did not reboot the Pi or observe a full wall-clock night.

Select only genuine gallery items. A file extension scan initially included 52 AppleDouble sidecars. After replacing them, the 227 MiB sample contained 76 HEIC, 17 JPEG and 7 PNG files. Verify SHA-256 at copy and after the pilot. Keep filenames, coordinates, images and backups out of the report.

## Recovery and maintenance

- With one preview worker, GOMAXPROCS=2, GOMEMLIMIT=160MiB and niceness 10, two discovery scans registered all 100 photos. Two scans are required for new files copied into the library. Restarting between scans shortened the wait.
- A forced process kill left one job running after 10 completions. All 10 completion IDs and times survived. The queue recovered and finished 100 small previews and 100 perceptual checks in 102.8 seconds including the interruption. The database reported one similar pair. No exact digest jobs were needed. The 74 eligible location jobs stayed blocked because no offline dataset was installed.
- All 100 thumbnail requests returned JPEG data. An original download matched the copy manifest. A removed small preview regenerated on rescan. Maintenance recorded 200 completions and zero failures. A 192,512-byte SQLite snapshot passed integrity checking and started in a fresh state directory with all 100 photos and completed jobs. Original-file backup is separate.
- Sampled process peak was 151 MiB and idle RSS was 18 MiB. Peak temperature was 66.65 °C. The sampled current throttle bits stayed clear. The Pi had historical throttle flags before testing. Process CPU including probes averaged about 123% of one core. The pilot used local storage and a Go memory target. The Pi did not expose a cgroup memory controller, so do not assume the systemd memory limit was enforced.

## Gallery latency and foreground priority

An initial cross-process probe of the live cached thumbnail rose from 0.696 to 2.020 ms p95 under load. The isolated pilot cannot see foreground traffic to another process. That probe also used different sampling intervals, so repeat inside the worker-enabled server.

For the matched test use GOMAXPROCS=1, GOMEMLIMIT=160MiB, niceness 15, one worker, 10 warm previews and 90 pending. Request the 100-photo listing and six cached thumbnails sequentially over loopback every 200 ms. Measure 150 baseline cycles with the private pause file present. Remove it, wait for a completion, then repeat during a continuous browsing burst. These are HTTP timings, excluding browser rendering.

| Build | Manually paused p95 | Browsing with processing enabled p95 |
| --- | ---: | ---: |
| Before foreground fix | 4.946 ms | 230.269 ms over 250 cycles |
| After foreground fix | 4.988 ms | 4.920 ms over 150 cycles |

Previously only cache misses signalled demand. Now media requests, downloads and uploads stop new background work until two seconds after the last response. An in-flight decode can finish. The worker reported foreground-preview with 88 queued previews. All 88 resumed automatically and finished after browsing stopped. The final idle p95 was 4.999 ms and the 100 source hashes remained unchanged. The matched test met the 20% p95 regression limit. Check tail latency again on production storage with normal service settings before broad rollout.

## Limits

The [later full-library run](08-production-results.md) separately validated live indexing and place resolution.

This is a small copied-library pilot. It does not validate unattended multi-night processing, physical reboot, a full-library backfill, model inference, real geographic resolution, or a full system restore. Leave optional providers disabled until measured separately. Local tests exercise preview expiry after the missing-file grace period, including protection for returned sources and newer revisions. Only matching stamped derivatives of confirmed missing records are eligible.
