# PiPhotos interface

The Go binary embeds [HTML](../../internal/web/static/index.html), [CSS](../../internal/web/static/style.css) and [JavaScript](../../internal/web/static/app.js). Rebuild and restart the binary after editing these files. A preview server serving loose files can show changes before the Pi receives them.

| Guide | What to check |
| --- | --- |
| [Gallery and navigation](01-gallery-and-navigation.md) | Columns, filters, docking and refresh behavior |
| [Photo viewer](02-photo-viewer.md) | Navigation, preview loading and focus |
| [Location map](03-location-map.md) | Graph, labels, interaction and the idle photo |
| [Pip](04-pip-companion.md) | Pointer tracking, idle animation and motion preferences |

Photos, Maps and Settings have working controls. Favorites, Videos and People are placeholders. Settings includes grid density and aggregate worker progress. Access to the gallery also grants access to original downloads. Keep the service on a trusted network.

## Release checks

Use a mixed gallery with at least two rows of thumbnails and several resolved places. Try a desktop viewport, 760 and 761 px, and phone widths of 320, 390 and 430 px. Repeat with reduced motion. Test an empty album, a one-photo search, map sharing disabled and a pending preview. Verify that the grid and viewer remain usable without location data. These are regression checks to run on a release, not a record of completed device tests.
