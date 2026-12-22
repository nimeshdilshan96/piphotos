# PiPhotos change history

## December 2026

| Release / PR | Changes on main |
| --- | --- |
| Unreleased | Removed the idle 2×2 photo spotlight overlay (`map-spotlight`). Removed folder-based **Albums** UI, frontend state, `AlbumKey`, and `/api/albums*` endpoints (replaced with `GET /api/photos`). Added read-only **Files** standalone page at `/files` (`files.html`, `files.js`, `GET /api/storage`, `GET /api/storage/dir`, `PIPHOTOS_STORAGE_ROOT` / `-storage-root`) with a compact available-space progress bar and a monospace connector-line file structure tree (lazy inline file listing and direct `/#photo=...` viewer links). Added immediate SQLite database cleanup on Trash (`missing_at` set immediately on soft-delete via `MarkTrashed`; full cascading delete of `photos`, child tables, `observations`, empty `people`, and stale `cover_face` on permanent Delete / Empty Trash via `DeletePhotos`). Raised collapsed homepage map zoom to `2.55×` and added an animated glowing `#2A92FE` curved route trace with a 1.4 s fade-out and pulsing destination node (static link highlights removed). |
| `v1.1.0` | Added Favorites (bottom-left `17 px` hover heart, filled white when favorited, top-nav filter, viewer `f` toggle, backed by SQLite `annotations`), top hover gradient, compact `19 px` multi-select checkmarks (`Shift+click` range, `Escape` clear, isolated tile stacking context behind the sticky date bar), single blue 1-click Delete icon button on the right edge of the sticky date bar, safe `<photos>/.trash/` soft-delete storage with upright HEIC preview support, and the **Settings → Trash** dialog (restore, permanent delete, empty with confirmation). |
| `v1.0.0` | Completed Milestones 4–5 (opt-in SigLIP 2 INT8 tagging with 114 labels and read-only viewer pills, read-only SHA-256 duplicate review, opt-in YuNet + SFace People with centroid clustering, nightly consolidation, `-recluster-people`, `0.85` quality / `0.06` size / `minPhotos=3` filtering), interactive Pi installer (`deploy/install.sh`), `deploy/piphotos.env.example`, `PIPHOTOS_INITIAL_BACKFILL`, `deploy/install_test.sh`, and automated ARM64/ARMv7 GitHub Releases (`.github/workflows/release.yml`). |
| [#8](https://github.com/nimeshdilshan96/piphotos/pull/8) | Clustered places by country, softened routes and replaced the floating tooltip with regular 13 px labels. Added the idle 2×2 photo preview. |
| [#7](https://github.com/nimeshdilshan96/piphotos/pull/7) | Upgraded boundaries and added conservative nearest-land matching. The [production comparison](specs/library-processing/08-production-results.md) found 583 additional matches. |
| [#6](https://github.com/nimeshdilshan96/piphotos/pull/6) | Connected the animated graph and search to real SQLite place results behind the map sharing setting. Added cursor tracking and idle glances for Pip. |
| [#5](https://github.com/nimeshdilshan96/piphotos/pull/5) | Bundled offline country and city data with checksum verification and optional overrides. |
| [#4](https://github.com/nimeshdilshan96/piphotos/pull/4) | Added optional SQLite indexing, queued processing, duplicate candidates, place resolution, tag provider support, maintenance and worker progress. Documented the isolated Pi pilot. |
| [#3](https://github.com/nimeshdilshan96/piphotos/pull/3) | Added the library processing design and delivery plan. |
| [#2](https://github.com/nimeshdilshan96/piphotos/pull/2) | Preserved gallery scroll position during background refreshes. |
| [#1](https://github.com/nimeshdilshan96/piphotos/pull/1) | Updated desktop and phone layouts, navigation, search, viewer and preview color handling. Added image fixtures. |

See the [current guides](README.md#guides) for behavior and configuration. Processing and location sharing are separate opt-ins.
