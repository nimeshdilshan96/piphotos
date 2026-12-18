# PiPhotos change history

## December 2026

| Pull request | Changes on main |
| --- | --- |
| [#8](https://github.com/nimeshdilshan96/piphotos/pull/8) | Clustered places by country, softened routes and replaced the floating tooltip with regular 13 px labels. Added the idle 2×2 photo preview. |
| [#7](https://github.com/nimeshdilshan96/piphotos/pull/7) | Upgraded boundaries and added conservative nearest-land matching. The [production comparison](specs/library-processing/08-production-results.md) found 583 additional matches. |
| [#6](https://github.com/nimeshdilshan96/piphotos/pull/6) | Connected the animated graph and search to real SQLite place results behind the map sharing setting. Added cursor tracking and idle glances for Pip. |
| [#5](https://github.com/nimeshdilshan96/piphotos/pull/5) | Bundled offline country and city data with checksum verification and optional overrides. |
| [#4](https://github.com/nimeshdilshan96/piphotos/pull/4) | Added optional SQLite indexing, queued processing, duplicate candidates, place resolution, tag provider support, maintenance and worker progress. Documented the isolated Pi pilot. |
| [#3](https://github.com/nimeshdilshan96/piphotos/pull/3) | Added the library processing design and delivery plan. |
| [#2](https://github.com/nimeshdilshan96/piphotos/pull/2) | Preserved gallery scroll position during background refreshes. |
| [#1](https://github.com/nimeshdilshan96/piphotos/pull/1) | Updated desktop and phone layouts, navigation, search, viewer and preview color handling. Added image fixtures. |

See the [current guides](README.md#guides) for behavior and configuration. Processing and location sharing are separate opt-ins.
