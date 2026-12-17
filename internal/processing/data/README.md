# Bundled offline places

The Go binary embeds the compressed snapshot and the SHA-256 of the uncompressed JSON. The normal build and the running app use the checked-in files. No geography download, Python install or network lookup is required on the Pi.

## Sources and changes

- [GeoNames cities15000](https://download.geonames.org/export/dump/cities15000.zip), 2026-12-17 snapshot. [GeoNames](https://www.geonames.org/) distributes the [export](https://download.geonames.org/export/dump/readme.txt) under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). PiPhotos selects populated places with supported country codes and retains only the ID, name, country and coordinates. The generator excludes neighborhoods, historic settlements and numbered Paris districts.
- [Natural Earth 1:10m Admin 0 Countries v5.1.2](https://raw.githubusercontent.com/nvkelso/natural-earth-vector/v5.1.2/geojson/ne_10m_admin_0_countries.geojson), [public domain](https://www.naturalearthdata.com/about/terms-of-use/). PiPhotos groups geometry by two-letter ISO_A2_EH, keeps English names and omits unassigned areas.

Input SHA-256 values for this release

```text
239eec57ac17f100a11e2536cffc56752c318b50ae765b0918ff7aab4ce8f255  countries.json
da7dae05e969538610ec7f3cae3f22261a59d38212af5415305d6cb2b6393562  cities.zip
```

The 31,676 places and 239 country or territory codes provide approximate matches. Small islands, coastlines, disputed borders and rural areas may return only a country or no match. The nearest populated place can differ from the administrative city.

For points outside all countries, the resolver estimates the nearest exterior boundary within 2 km. It leaves exact borders and competing countries within 250 m of the best distance ambiguous. The usual city radius still applies from the original coordinate. Only the per-photo resolution gets a `coastal_` prefix. Neither source files nor recorded coordinates change.

## Maintainer refresh

Download the two source files above once on a build machine. The GeoNames URL changes over time. Verify provenance, license, date and input hashes and update this record when refreshing. From the repo root run the following with Python 3 and Go.

```sh
python3 internal/processing/data/build.py /path/to/countries.json /path/to/cities.zip
go test ./...
```

Review counts and known-city tests. Ship world.json.gz and world.sha256 together. The resolver version includes the dataset hash and radius, so a changed snapshot schedules fresh place lookups on reconciliation.
