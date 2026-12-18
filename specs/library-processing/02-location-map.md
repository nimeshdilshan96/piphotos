# 02 · Photo location graph

## Shipped behavior

The optional map uses [bundled country boundaries and cities](../../internal/processing/data/README.md). The [worker](architecture.md) stores a per-photo resolution and keeps source GPS private. The [frontend guide](../frontend/03-location-map.md) describes country clusters, inline labels, selection and the gallery preview.

`GET /api/map?album=_all` returns state, aggregate `coverage` counts, places with label, country and photo IDs, and links between photo IDs. Omitting album selects the entire gallery, and optional `from` / `to` (`YYYY-MM-DD`) parameters filter by capture date. The browser filters by search (including `"No location"`) and samples points. Selecting a node opens inspection with jump-to-photo and place-filter actions. The extended paginated drill-down API below remains a proposal.

## Original design goals for EXIF and places

Read the original's metadata once per source revision. Reuse HEIC and JPEG decoders already in the Go service. Validate both coordinate tags and hemisphere references. Preserve valid zero latitude or longitude. Treat an ambiguous zero pair as unknown unless independently confirmed. Reject non-finite or out-of-range values. Track missing, invalid, unreadable and unsupported metadata separately. Add PNG and WebP support only with tested metadata readers.

Resolve coordinates locally using a versioned offline country boundary index followed by a nearest populated-place lookup within that country. Evaluate GeoNames and an appropriate boundary dataset. Record licenses, attribution, checksums and data dates before packaging. Use an indexed lookup and cache repeated queries. Recheck border cells against exact coordinates. A nearest city is approximate. Use a configurable maximum distance, initially 25 km, and fall back to country only or unknown for ambiguous matches. Never infer a country from an album or the previous photo.

Missing locations remain searchable under “No location”. Keep originals unchanged. Re-resolve existing coordinates when the dataset changes without decoding images again.

## Graph and interactions

- Aggregate **all** matching photos by place before sampling the animated display. Collapse dense cities at low zoom. Limit the header to 96 visible nodes, with stable placement and representative thumbnails. Counts reflect the full filter.
- Order by reliable capture time. Collapse consecutive visits to the same place and count transitions between neighboring known visits. Break the sequence on unknown stops, ambiguous timestamps or gaps over 30 days. Show these as photo associations, never verified travel routes.
- Draw straight links within one country and curved links across known countries. Omit uncertain edges. Keep blue nodes and links, full-header gray dots, automatic pan, inline place labels and photo counts in the regular gallery font. Respect reduced motion.
- Keep the phone header map hidden. Maps opens the interactive view. Selecting a place filters Photos. Clearing the filter restores the previous search and scroll position. Show clear states for indexing, no locations, one location and missing offline data.

## Proposed read API

`GET /api/map?album=…&from=…&to=…&limit=96` returns the filtered photo count, located count, pending count, coverage by reason, nodes, weighted edges and a dataset version. Each node has a place ID, display label, country code, count, approximate city center and a representative thumbnail ID. Allow paginated drill-down via `GET /api/places/{id}/photos?cursor=…`. Apply the same visibility and search filters server-side.

The current LAN app lacks user authentication. Keep the map disabled until the owner opts into sharing coarse place labels with gallery viewers. Never return exact photo coordinates in the graph, HTML, logs or analytics. Original downloads may already contain GPS. Protecting metadata in the map cannot redact original downloads.

## Proposed acceptance checks

Use synthetic locations in Oslo, Colombo and Kandy. Test domestic and international edges, repeat visits, border ambiguity, absent EXIF, equator coordinates and a disconnected network. Verify counts reconcile with the gallery and no location request leaves the Pi. Retire the album/month graph once the location feature is enabled.
