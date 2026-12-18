# Gallery and navigation

**Browse.** The default grid shows six photos per row on desktop and three at widths up to 760 px. Settings offers 3, 4, 6 and 8 columns. A manual selection overrides the responsive default. Square corners and 3:4 crops keep rows aligned. Open a tile to see the [full frame](02-photo-viewer.md).

**Scroll.** The title, search and Pip dock as the heading reaches the top on desktop. Narrow layouts use a menu. On phones the controls dock as soon as scrolling begins and the header map stays hidden. The sticky date tracks the visible row and the highlighted divider segment follows scroll progress.

**Search.** The browser filters the active album by a case-insensitive substring in the album, filename, timestamp, displayed date, format or available place label. Rotating examples change the placeholder only. Names refer to filenames. Face and object search are unavailable. Clearing the query restores the album.

## Keeping the scroll position

The server normally scans every five minutes. The browser refreshes the gallery every minute, or every three seconds while thumbnails are pending. These are independent schedules. The scroll fix in PR #2 keeps existing tiles mounted on unchanged refreshes and updates thumbnail readiness in place. The renderer reuses tiles by photo ID when reconciling the visible list. An old map response cannot replace a newer album selection.

To check for regressions, scroll several screens down and wait through a refresh. Check the visible photo, date and scroll position again after a thumbnail becomes ready and after returning from another browser tab. Open and close the viewer. None of those actions should jump to the first row. Changing filters or column count can move rows.
