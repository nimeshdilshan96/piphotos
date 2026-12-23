# PiPhotos interface

The Go binary embeds [HTML](../../internal/web/static/index.html), [CSS](../../internal/web/static/style.css) and [JavaScript](../../internal/web/static/app.js). Rebuild and restart the binary after editing these files. A preview server serving loose files can show changes before the Pi receives them.

| Guide | What to check |
| --- | --- |
| [Gallery and navigation](01-gallery-and-navigation.md) | Columns, filters, docking, Favorites, Trash, `/files`, and refresh behavior |
| [Photo viewer](02-photo-viewer.md) | Navigation, preview loading and focus |
| [Location map](03-location-map.md) | Graph, labels, interaction and autoplay |
| [Pip](04-pip-companion.md) | Pointer tracking, idle animation and motion preferences |

The top navigation bar contains **Photos**, **Favorites**, **Maps**, **Videos** (placeholder), and **Settings** (`/settings`). The unified warm-monochrome **Settings** hub provides a sticky left sidebar for **General** (`localStorage` display chips and Upload), **Files** (read-only drive space bar and connector-line tree), **People** (opt-in via `PIPHOTOS_PEOPLE=true`), **Trash**, **Duplicates** (opt-in via `PIPHOTOS_DUPLICATES=true`), and **Background jobs**. Access to the gallery also grants access to original downloads, favorites, and Trash. Keep the service on a trusted network.

## Release checks

Use a mixed gallery with at least two rows of thumbnails and several resolved places. Try a desktop viewport, 760 and 761 px, and phone widths of 320, 390 and 430 px. Repeat with reduced motion. Test an empty gallery, a one-photo search, map sharing disabled and a pending preview. Verify that the grid and viewer remain usable without location data. These are regression checks to run on a release, not a record of completed device tests.
