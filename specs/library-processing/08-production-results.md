# Production location results

These measurements come from the December 2026 production run and the PR #8 deployment check. They describe a single library. They are not installation defaults or targets for other libraries.

| Measure | Initial map | After PR #7 |
| --- | ---: | ---: |
| Active photos | 4,919 | 4,919 |
| Valid GPS and completed place lookups | 4,280 | 4,280 |
| Mapped photos | 3,683 | 4,266 |
| Share of the gallery | 74.9% | 86.7% |
| Valid GPS with unknown country | 597 | 14 |
| Place groups | 69 | 74 |
| Countries | 11 | 12 |
| Transition pairs | 102 | 120 |

The resolver matched 99.7% of valid GPS records. The early metadata survey estimated 4,281 usable GPS records. The production index classified one HEIC record as invalid. Use the validated worker counts for operational comparisons.

## What changed

The [bundled data](../../internal/processing/data/README.md) moved from Natural Earth 1:50m to 1:10m. Of 597 previously unknown locations, 445 matched directly and 138 matched through the 2 km nearest-land fallback. No previously mapped photo lost its match. Thirteen existing matches now use the fallback, giving 151 coastal estimates overall. The pre-run SQLite snapshot and final records had zero changed GPS coordinate pairs. The worker writes place associations in SQLite and leaves original files alone.

| Final resolution | Photos |
| --- | ---: |
| nearest_city | 3,611 |
| country | 504 |
| coastal_nearest_city | 137 |
| coastal_country | 14 |
| unknown with valid GPS | 14 |
| unresolved without usable GPS | 639 |

The 653 unmapped photos include 14 unknown locations, 497 missing GPS pairs (229 HEIC and 268 JPEG), one invalid HEIC and 141 PNGs unsupported by the GPS reader. A separate read-only check found EXIF in all 141 PNGs and XMP in 139. It found no GPS pairs or alternative location fields and recorded no read errors. This sample does not establish that PNGs in other libraries lack GPS. No PNG reader or timestamp-based location inference was added.

## Repeat the aggregate check

Run after scanning and place jobs finish, with map sharing enabled. This example prints aggregate counts only. The response itself includes photo IDs, so avoid saving it to a public location.

```sh
python3 - <<'PY'
import json
from urllib.request import urlopen
def get(path):
    with urlopen("http://127.0.0.1:8080/api/" + path, timeout=15) as response:
        return json.load(response)
total = get("status")["photos"]
data = get("map?album=_all")
places = data.get("places") or []
mapped = len({photo for p in places for photo in p["photos"]})
print(data["state"], mapped, "of", total, "photos")
print(len(places), "groups", len({p["country"] for p in places}), "countries")
print(len(data.get("links") or []), "transition pairs")
PY
```

PR #8 preserved the post-upgrade counts. The service health check, frontend asset comparison, gallery count and a thumbnail check passed. The [isolated pilot](07-pi-pilot.md) covers separate recovery tests. This manual run does not establish unattended multi-night reliability, reboot recovery or face and tag inference performance.
