# Photo viewer

Open a tile to browse the current filtered list over a dimmed, blurred gray background. The main photo has square corners. There is no persistent header or pair of arrow buttons.

| Action | Control |
| --- | --- |
| Previous or next | Left and right arrow keys, or swipe horizontally at normal size |
| Jump to a neighbor | Choose a thumbnail in the bottom strip |
| Toggle enlargement | Click or tap the main image |
| Close | Escape, browser Back or the empty backdrop |
| Reach download, favorite, trash and close controls | Tab through the dialog |
| Toggle favorite | `f` key or the Favorite button (`#v-fav`) |
| Move to Trash | Move to trash button (`#v-delete`) |

When `PIPHOTOS_TAGS=true`, the viewer displays clean read-only tag pills at the bottom (`#v-tags`) for photos that have tags and hides the row when none are present.

The strip shows up to ten items and shifts near either end of the list. The current item uses full opacity and 1.08× scale without a selection border. Closing returns focus to the originating tile when available.

## Image quality

Grid and viewer JPEG previews use [sRGB processing](../../README.md#iphone-photos-heic). A grid preview targets 400 px on its short side and caps the long side at 1200 px. The viewer requests a preview with a 1600 px long-edge limit and preloads neighbors. Pending placeholders trigger retries. The viewer delays its spinner and can fall back to an available thumbnail on error. Downloading the original returns the source file, which can include private EXIF data.

Verify first and last items, a list shorter than ten, a slow HEIC preview and a rotated photo. Navigate rapidly while images load and check that a late response cannot replace the current selection.
