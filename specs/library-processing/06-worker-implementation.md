# Worker implementation and handover

This is a work plan for the processing layer. The location graph UI, search filters, owner accounts and People review screens have separate release gates in [the delivery plan](05-delivery.md).

For shipped workers see the [architecture](architecture.md). Offline places now use bundled data by default. The [gallery](../frontend/README.md) includes a working map and place search.

## Build order

1. **Persist the queue.** Use a local SQLite database outside the photos and cache directories. Preserve the existing five-minute reconciliation, immediate upload indexing and on-demand thumbnails. A scan or upload should hand work off without waiting for expensive decoding. Key each task by source revision and processor version.
2. **Process locally.** Read original metadata, distinguish missing GPS from decode failures and store restricted results. Resolve places only from a configured offline dataset. Check same-size candidates for exact duplicates without removing any files. Keep independent stages runnable if another stage is blocked.
3. **Bound nightly work.** Run one heavy job at a time, prioritize recent arrivals, defer under resource pressure and checkpoint progress. Exercise retries, expired leases, obsolete results, restarts and the end of the nightly window.
4. **Gate optional processing.** Keep models off by default. Require approved local models before creating tags and owner authorization before processing faces. Never substitute filenames, guessed identities or dummy scores for inference.
5. **Observe and validate.** Expose aggregate status in Settings. Keep precise locations, names, private paths and face data out of LAN responses. Run the full Go suite, vet, JS syntax checks, ARM builds and an isolated local smoke test.

## Pilot checklist

- Record the current service configuration and executable. Use a separate state directory and a copy of the test collection. Never point a test process at the production database.
- Start with a mix of JPEG, rotated HEIC, untagged and duplicate files. Compare source hashes before and after the run. Check gallery access and original downloads while processing.
- Restart during backfill and verify that completed versions stay completed. Add one photo and check only new work is created. Replace one file and verify stale results cannot overwrite the new revision.
- Observe at least one window boundary. Check pending work, failures, reported pause reasons, memory, temperature and time per item. Keep large backfills and optional models disabled on the production Pi until the resource gates pass.
- Before a production upgrade, test restoring a state snapshot. To roll back, stop workers, retain the database and originals, and restore the previous executable and compatible configuration. Do not clear the state directory as a recovery shortcut.

## Optional tag provider contract

Tagging requires a trusted static Linux classifier, its model and /usr/bin/bwrap with working user namespaces. No model ships with PiPhotos. Keep both files read-only to the service, outside the library and upload directories. Set PIPHOTOS_TAG_PROVIDER and PIPHOTOS_TAG_MODEL to absolute paths, PIPHOTOS_TAG_PROVIDER_SHA256 and PIPHOTOS_TAG_MODEL_SHA256 to their verified SHA-256 digests, and PIPHOTOS_TAG_MODEL_VERSION to the release identifier. Restart after changing them.

The sandbox runs /provider /model without network access. Read one upright sRGB JPEG from standard input (up to 4 MiB, maximum edge 1600 px). Return only a JSON array such as `[{"label":"snow","confidence":0.91}]` on standard output within 30 seconds. Limits are 8192 bytes and 64 candidates, with finite scores between 0 and 1. Only the five highest scoring distinct labels in the 114-label vocabulary v2 in `internal/processing/tags.go` (`tags-v2`) can become suggestions. A valid empty result is `[]`. A failed sandbox launch never falls back to running the provider directly. See [tools/siglip2-tagger/README.md](../../tools/siglip2-tagger/README.md) for the reference static ARM64 SigLIP 2 INT8 provider and Pi 5 benchmark results.
