# Troubleshooting on the Pi

Start with the [service checks](deployment.md#on-the-pi). Read recent logs locally with `sudo journalctl -u piphotos -n 80 --no-pager`. Redact paths, photo IDs and personal metadata before sharing logs.

| Symptom | Check and next action |
| --- | --- |
| Healthy service, empty gallery | Wait for the startup scan. Verify the drive is mounted, the directory is correct and piphotos has permission to traverse it. Avoid scanning an empty replacement mount as a new library. |
| New files are missing | Direct copies wait for scanning. Durable indexing requires two stable observations. Check the last successful scan and confirm the copy finished. |
| Jobs appear stuck | Check enabled, degraded, phase, pauseReason, disk space and time zone. Check the pause file and provider configuration. Fix the cause before requesting a retry. |
| Map is empty | Verify both feature flags, restart after changes and inspect the map state. Clear the search. A changed dataset needs new place jobs. Phones show the map through Maps. |
| Fewer points than photos | The display samples up to 96 dots. Compare unique photo IDs using the [aggregate check](../library-processing/08-production-results.md). Missing or unsupported GPS never enters the place queue. |
| Old styling or a tooltip persists | Confirm the browser is on the intended server. Verify the embedded assets were rebuilt and the service restarted. Reload without cache. |
| No enlarged idle photo | Return to the top, clear search, close the viewer, move off nodes and wait five seconds. Check [spotlight conditions](../frontend/03-location-map.md#idle-photo). |
| Scroll resets | Check the [refresh regression steps](../frontend/01-gallery-and-navigation.md#keeping-the-scroll-position). Record viewport, active filter and whether the gallery actually changed. |
| Backup degraded or missing `backupAt` | Verify `PIPHOTOS_STATE_BACKUP` exists with mode `0700` owned by `piphotos`, is outside `photos`/`cache`/`state`, and its mount is active if inside `PIPHOTOS_SOURCE_MOUNT`. Touch `backup-now` in the state directory to run a verified snapshot and clear the error. |
| Delete returns "photos directory is read-only" | Subfolders may be missing write ACLs for `piphotos`. Grant access and default ACLs so existing and future subfolders inherit them: `find /mnt/nas_disk1/photos -type d -not -path '*/.trash*' -exec setfacl -m u:piphotos:rwx,d:u:piphotos:rwX {} +`. Verify with `sudo -u piphotos test -w <subfolder>`. |

## Request a manual run

On the Pi, use the configured private state directory. With default paths and processing enabled, run the following as an operator.

```sh
sudo -u piphotos touch /var/lib/piphotos/state/run-now
curl -fsS http://127.0.0.1:8080/api/processing/status
```

Watch job counts in Settings. This requests up to 15 minutes of eligible work across enabled job types. It does not force completed jobs to rerun or bypass maintenance, pause or resource checks. Use the [owner controls](../library-processing/architecture.md) for failed jobs and pauses. Location resolution reads saved coordinates and updates SQLite. A fresh scan schedules eligible jobs when the resolver version changes.
