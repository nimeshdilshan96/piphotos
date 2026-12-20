# Homepage and expanded map

Enable both [processing and map sharing](../../README.md#library-processing). The gallery pairs the current album with the [map response](../library-processing/02-location-map.md) using photo IDs. The client applies the current search before grouping. Photos without resolved places stay in the gallery.

## Reading the graph

- A label such as “Oslo, Norway · 12” counts matching photos in that place. Country-only matches can have a country label. The position is abstract and distances have no geographic scale.
- The renderer counts all matches, then gives the largest places one representative each up to 96 points. Extra slots are shared across additional photos. Multiple dots can belong to one place. A short spoke to another photo in a group does not imply a trip.
- For eight or more groups the layout moves cities toward their country cluster and connected domestic neighbors, then separates crowded points. It runs on data changes. Rotation and pan project those positions on each frame.
- Straight lines join domestic points. Curves join different countries. Repeated place pairs share a line. Static links keep a uniform subtle style without active link highlights. The background dots span the header.
- Both views use regular 13 px text in the page font. Labels sit beside nodes. The homepage gives the active place priority, limits the number of labels according to available width and skips conflicts near the title, edges and other points. There is no floating tooltip.

## Interaction

Choose Maps or click a header node to expand. Drag to rotate, use the wheel or plus and minus to zoom, and use left and right arrows on the focused canvas to step between photos. Select a node to inspect a photo, date and place. The inspection action returns to the matching gallery tile. To filter by place, type its label in search. Reset restores the default view. Escape closes the expanded map.

## Idle photo

On desktop the collapsed header map uses a `2.55×` base zoom, pans between points about every seven seconds, and pulses the active node. Transitions between places draw a glowing `#2A92FE` curved route trace (2 s travel with a bright traveler dot followed by a 1.4 s fade-out) while keeping the destination node pulsing. After five seconds without input at the top of the page, its photo can cover the first two columns and rows. The overlay uses a thumbnail and leaves gallery order, tile count and scroll height intact. It needs enough tiles to reach the second column of row two. Movement, keyboard input or scrolling clears it.

Check with an empty search, the viewer closed, the map visible and the pointer away from nodes. Wait for two selections. Verify the photo changes with the active point and the four tiles reappear when browsing resumes. The expanded map, hidden tabs and reduced motion pause autoplay. The mobile header omits the map and spotlight. Maps still opens separately.
