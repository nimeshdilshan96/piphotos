# 04 · Local photo tagging and People

## Feature boundaries

Offer two independent switches, both off by default. Object and scene tags can run without face processing. People needs an authenticated owner interface before activation. The existing LAN gallery provides no such access control. Until then, keep face processing, naming, face search and management endpoints disabled.

Run only locally installed, licensed models with pinned versions and verified checksums. No remote inference, telemetry, runtime model downloads or external identity lookup. Benchmark an optional ARM64 worker separately from the web server. If memory or latency targets fail, leave the feature unavailable and keep normal indexing working. Do not require ML dependencies for the standard Go build.

## Tagging

1. Read an upright sRGB preview at the model's required size. If insufficient, request a bounded decode through the shared image queue.
2. Predict broad labels such as dog, beach, snow or food. Normalize synonyms and store score, source revision, model version and label vocabulary version. Limit the number of suggestions per image.
3. Calibrate per-label thresholds on a reviewed local sample before enabling automatic display. Suppress unsupported and sensitive personal inferences.
4. Distinguish suggestions from user tags. Allow accept, reject, rename and manual addition. Preserve rejections and manual edits across reprocessing. Update search incrementally.

> **Current implementation (Milestone 4):** Ships the 114-label non-identity vocabulary (`vocabularyVersion = "2"`, `tags-v2` in `internal/processing/tags.go`), the standalone static ARM64 SigLIP 2 INT8 provider (`tools/siglip2-tagger/`), calibrated threshold filtering (`PIPHOTOS_TAG_MIN_CONFIDENCE`, tuned to `0.0008` on upright previews), immediate gallery search, and clean **read-only tag pills** in the photo viewer (omitting manual tag-entry UI clutter). Backend decision/rejection APIs (`POST /api/photos/{id}/tags`) remain implemented and enforced across reprocessing and model upgrades. People stays disabled pending Milestone 5 owner authentication.

## People

1. Detect faces in oriented images. Store normalized boxes, quality, detector version and source revision. Skip tiny, blurred or obscured faces when recognition would be unreliable.
2. Generate local embeddings only for eligible faces. Compare within the owner's library and the same model version. Group similar faces as unnamed suggestions. Never assign a real name without owner confirmation.
3. Let the owner name a group, confirm or reject matches, merge or split groups, exclude a photo and forget a person. Keep rejected associations out of future suggestions. A single photo may belong to multiple people.
4. Keep face vectors, crops and names in restricted storage. Never include vectors in gallery responses or logs. Require explicit permission before sharing a named collection with other viewers. Do not infer sensitive traits.
5. On disable, stop queued and running face work and reject late writes. Offer a separate purge for vectors, crops, links and names. Explain backup retention and prevent purged records from reappearing after restore. A model change requires fresh embeddings and review of uncertain associations.

## Acceptance

Use synthetic or consented fixtures only. Test group photos, no faces, repeated appearances, incorrect matches, user corrections, revoked consent, model upgrades and removal. Measure peak memory, seconds per image, false matches and missed matches. Prefer leaving a face unassigned to a low-confidence match. No personal photos or trained identifiers in Git.
