# Gallery and navigation

**Browse.** The default grid shows six photos per row on desktop and three at widths up to 760 px. **Settings → General** (`/settings`) offers Auto, 3, 4, 6 and 8 columns and date order (persisted in `localStorage`). A manual selection overrides the responsive default. Square corners and 3:4 crops keep rows aligned. Open a tile to see the [full frame](02-photo-viewer.md). When `piphotos-drive-power.service` writes `drive-power.json` in `PIPHOTOS_STATE`, the homepage displays compact live status labels (`<drive> - awake`, `sleeping`, or `offline`) with a Lucide `database` storage cylinder icon and colored status dot (`awake` green, `sleeping` grey at 78% opacity, `offline` amber) directly under the `LIBRARY | <count>` row by polling `GET /api/drives/power` every 5 s without waking idle drives.

**Scroll.** The title, search and Pip dock as the heading reaches the top on desktop. Narrow layouts use a menu. On phones the controls dock as soon as scrolling begins and the header map stays hidden. The sticky date tracks the visible row and the highlighted divider segment follows scroll progress.

**Search.** The browser filters the gallery by a case-insensitive substring in the filename, timestamp, displayed date, format, available place label, suggested/accepted tags (when `PIPHOTOS_TAGS=true`), or named people (when `PIPHOTOS_PEOPLE=true`). Rotating examples change the placeholder only. Names refer to filenames. Clearing the query restores the gallery.

## Favorites

When durable processing is enabled, each tile shows a subtle white-outlined heart (`17 px`, `1.5` stroke width) in the bottom-left corner on hover or focus. Clicking it toggles favorite status immediately without opening the viewer; favorited tiles keep the filled white heart visible. Favorites are stored in the SQLite `annotations` table (`origin='favorite'`, `decision='accepted'`), excluded from tag pills, protected during backups and restores, and filtered via the top-nav **Favorites** tab.

## Selection and Trash

Hovering a tile shows a subtle top dark gradient and a compact circular checkmark (`19 px`) in the top-left corner. Tiles isolate their stacking context (`isolation: isolate`) so overlays stay cleanly behind the sticky date bar (`#products`, `z-index: 3`). Clicking a checkmark enters selection mode (further tile clicks toggle selection, `Shift+click` selects a range, and `Escape` clears selection).

When one or more photos are selected, a single blue Trash icon button (`#2a92fe`) with the selected count appears on the right edge of the sticky date bar aligned with the photo grid. Clicking it moves the selected photos in one click to a hidden `<photos>/.trash/` folder ignored by library scans. **Settings → Trash** (`/settings#trash`) displays upright previews (including HEIC), **Restore** (non-clobbering rename back into the original folder), permanent **Delete**, and **Empty Trash** (both permanent actions ask for confirmation).

Database state stays in sync with Trash actions:

- **Move to Trash** (`POST /api/photos/trash`) moves the original into `<photos>/.trash/` and immediately sets `missing_at` on the SQLite `photos` row (`MarkTrashed`), hiding the photo right away from Favorites, Tags, Maps, and People while preserving its metadata, favorites, tags, and face links in case it is restored.
- **Restore** (`POST /api/trash/{id}/restore`) moves the file back into its original folder (non-clobbering rename); the library index clears `missing_at` so all previously saved metadata, favorites, tags, and people links return automatically.
- **Permanent Delete** (`DELETE /api/trash/{id}`) and **Empty Trash** (`POST /api/trash/empty`) remove the file(s) from disk and immediately purge their SQLite records (`DeletePhotos`): deleting `photos` (cascading via `ON DELETE CASCADE` to `photo_metadata`, `photo_places`, `duplicates`, `annotations`, `jobs`, `faces`, and `face_rejections`), deleting `observations`, removing any `people` rows left with zero faces, and updating `people.cover_face` on surviving people whose cover face was deleted.

## Settings hub & Files browser

**Settings** (`/settings`) uses a warm-monochrome two-column layout (`#F8F8F6` background, `#FDFDFC` `28 px`-rounded elevated panel, `#0A0A0A` active pills/chips/action buttons) with a sticky left sidebar synced to URL hashes, plus compact sidebar callout cards showing the primary drive summary (`nas_disk1`) and, when `PIPHOTOS_BACKUP_MOUNT` is configured, the secondary backup drive (`nas_disk2` mount state, free space, and latest overnight mirror status):

- **General** (`#general`) — `Photos per row` (`Auto`, `3`, `4`, `6`, `8`) and `Date order` chips saved in `localStorage`, plus **Upload photos**.
- **Files** (`#files`, with `GET /files` redirecting to `/settings#files`) — read-only drive view rooted at `PIPHOTOS_STORAGE_ROOT` (flag `-storage-root`; defaults to `PIPHOTOS_DIR`). Queries `GET /api/storage` (cached 30 s, `?refresh=1` to rescan) and `GET /api/storage/dir?path=...` to show a compact available-space bar and a warm-monochrome monospace connector-line tree (lazy inline file listing, file counts, direct `/#photo=...` links, and restricted badges). Symlinks are skipped and path traversal is rejected.
- **People** (`#people`, shown when `PIPHOTOS_PEOPLE=true`) — avatar grid and inline detail view (rename, merge, forget, confirm/reject/split/exclude faces, `Show in Photos` via `/#search=...`, and `Purge face data`).
- **Trash** (`#trash`) — soft-deleted photo cards with upright previews, **Restore**, **Delete**, and **Empty Trash**.
- **Duplicates** (`#duplicates`, shown when `PIPHOTOS_DUPLICATES=true`) — read-only exact-copy and similar-photo groups linking to `/#photo=...`.
- **Background jobs** (`#jobs`) — live phase badge (pulsing dot when jobs are running), per-job monochrome progress cards (percentage, animated bar, and `completed / total` plus active/queued/retry/failed/blocked counts updated in place without DOM flicker), optional secondary backup drive card (`PIPHOTOS_BACKUP_MOUNT`) showing mount status, space bar, and latest overnight mirror status from `mirror-status.json`, worker metrics, and disk usage. Polls `GET /api/processing/status` adaptively: every 2 s while active jobs are visible on `#jobs`, every 5 s while idle on `#jobs`, and every 15 s on other Settings tabs.

## Keeping the scroll position

The server normally scans every five minutes while someone has used the app within the last ten minutes (or during the overnight processing window), and pauses periodic directory walks when idle so external hard drives can spin down. Returning to the app after an idle pause—or uploading, trashing, or restoring a photo—triggers an immediate rescan. The browser refreshes the gallery every minute, or every three seconds while thumbnails are pending. These are independent schedules. The scroll fix in PR #2 keeps existing tiles mounted on unchanged refreshes and updates thumbnail readiness in place. The renderer reuses tiles by photo ID when reconciling the visible list. An old map response cannot overwrite a newer refresh.

To check for regressions, scroll several screens down and wait through a refresh. Check the visible photo, date and scroll position again after a thumbnail becomes ready and after returning from another browser tab. Open and close the viewer. None of those actions should jump to the first row. Changing filters or column count can move rows.
