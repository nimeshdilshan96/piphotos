"""Build the offline snapshot from two local upstream exports. No network access."""
import gzip
import hashlib
import json
import sys
import zipfile
from pathlib import Path

here = Path(__file__).resolve().parent
borders, cities = map(Path, sys.argv[1:])
countries = {}
for feature in json.loads(borders.read_bytes())["features"]:
    props = feature["properties"]
    code = props["ISO_A2_EH"]
    if len(code) != 2 or not code.isalpha():
        continue  # Do not guess the jurisdiction of unassigned areas.
    geom = feature["geometry"]
    assert geom["type"] in ("Polygon", "MultiPolygon")
    coords = geom["coordinates"]
    polygons = coords if geom["type"] == "MultiPolygon" else [coords]
    entry = countries.setdefault(code, dict(code=code, polygons=[]))
    if "name" not in entry or props["ISO_A2"] == code:
        entry["name"] = props["NAME_EN"]
    entry["polygons"].extend(polygons)

rows = []
with zipfile.ZipFile(cities) as archive:
    date = "%04d-%02d-%02d" % archive.getinfo("cities15000.txt").date_time[:3]
    for line in archive.open("cities15000.txt"):
        f = line.decode("utf-8").split("\t")
        # Skip neighborhoods, abandoned settlements and historic records.
        if f[7] not in {"PPL", "PPLC", "PPLG", "PPLA", "PPLA2", "PPLA3", "PPLA4", "PPLA5"}:
            continue
        # GeoNames also classifies numbered Paris arrondissements as PPL.
        if f[8] == "FR" and f[1].startswith("Paris ") and f[1][6:8].isdigit():
            continue
        if f[8] in countries:
            rows.append(dict(id=f[0], name=f[1], country=f[8], point=[float(f[5]), float(f[4])]))

def digest(data):
    return hashlib.sha256(data).hexdigest()

snapshot = dict(version="ne5.1.2-geonames-" + date, date=date,
                attribution="GeoNames (geonames.org) cities15000 and Natural Earth 1:50m",
                license="GeoNames CC BY 4.0, Natural Earth public domain",
                countries=list(countries.values()), cities=rows)
raw = json.dumps(snapshot, ensure_ascii=False, separators=(",", ":"), allow_nan=False).encode()
if len(raw) > 16 << 20 or len(rows) > 60000:
    raise ValueError("exceeds resolver limits")
with (here / "world.json.gz").open("wb") as file, gzip.GzipFile(filename="", mode="wb", fileobj=file, mtime=0, compresslevel=9) as out:
    out.write(raw)
(here / "world.sha256").write_text(digest(raw) + "\n")
print(date, len(countries), len(rows), len(raw), digest(raw))
for path in (borders, cities):
    print(path.name, digest(path.read_bytes()))
