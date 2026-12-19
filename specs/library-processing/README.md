# PiPhotos • Library metadata and overnight processing

**Current implementation** · Start with the [worker architecture](architecture.md) for current behavior, the [Pi pilot](07-pi-pilot.md) for isolated tests and the [production report](08-production-results.md) for full-library measurements. Processing is off by default.

**Design scope** · Specs 01–05 describe the proposed v2 system against baseline `fdcdad7`. They include planned capabilities such as People and public map filtering. The [implementation checklist](06-worker-implementation.md) also defines the optional tag provider contract.

## Available today

Uploads appear before background processing finishes. With processing and sharing enabled, the gallery supports [place labels and search](../frontend/03-location-map.md). Milestone 4 adds opt-in object/scene tags (`PIPHOTOS_TAGS=true` with immediate tag search, read-only viewer tag pills, and `PIPHOTOS_TAG_MIN_CONFIDENCE`) powered by the standalone static ARM64 SigLIP 2 INT8 provider in [tools/siglip2-tagger/](../../tools/siglip2-tagger/README.md) (114 non-identity labels, `tags-v2`), plus opt-in read-only duplicate review (`PIPHOTOS_DUPLICATES=true`). People is opt-in via `PIPHOTOS_PEOPLE=true` (off by default, no built-in login).

## Target experience for later milestones

A new photo appears in Photos immediately after upload. The Pi extracts its date and location, then adds a place label when available. By morning, search can find it by place and suggested tags. With People enabled, the owner can review possible face matches. The gallery stays usable even if processing takes several nights.

| Read in order | Decision |
| --- | --- |
| [01 · Library and SQLite](01-library.md) | Keep originals on disk and persist metadata, user edits and work progress |
| [02 · Location map](02-location-map.md) | Replace album-based links with real places and offline city and country labels |
| [03 · Overnight jobs](03-overnight-jobs.md) | Prioritize new photos, limit resource use and recover from interruptions |
| [04 · Tags and People](04-tags-and-people.md) | Run optional local analysis with user review and deletion controls |
| [05 · Milestones and verification](05-delivery.md) | Ship in stages with measurable release criteria and rollback |

## Historical baseline before processing

PiPhotos indexes uploads immediately, scans folders at startup and every five minutes, and keeps its index in memory. The original animated graph samples up to 96 photos grouped by album and month. It does not represent actual locations.

The December 2026 audit found usable GPS on **4,281 of 4,919 photos (87%)**. Of these, 4,255 were HEIC and 26 were JPEG. Another 487 had no detected GPS, 10 had unreadable or missing EXIF and 141 PNGs were unchecked. The 360 occupied 0.01-degree grid cells are a coverage estimate, not a city count. No coordinates belong in the repository.

## Original scope and proposed defaults

- Preserve the lightweight Go gallery, offline operation, original files and existing URLs. Keep the 1 GB baseline from the v1 plan.
- Introduce embedded SQLite for durable state. The original v1 plan excludes ML. Make analysis a separately enabled capability with no model or inference cost in the base install.
- Ship indexing and the map first. Tagging follows device benchmarks. People requires owner access controls and explicit opt-in.
- Proposed defaults are a local 01:00–05:00 window, one heavy job at a time, and automatic processing of new or changed files. Confirm the time zone, storage capacity, backup destination and optional model choices before rollout.
- Exclude automatic photo deletion, cloud analysis, identification against public databases and changes to original EXIF.
