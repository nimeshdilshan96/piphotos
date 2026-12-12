# Test fixtures

| File | What it is |
|---|---|
| `sample.heic` | 400×200 HEIC written by Apple's ImageIO (`sips -s format heic`) from a test pattern: green strip on top, red left half, blue right half. `irot` is 0. |
| `rotated.heic` | The same pattern written by ImageIO from a JPEG with EXIF orientation 6. Like an iPhone photo, the pixels are stored unrotated with an `irot` box (270° anticlockwise), and the Exif item also says orientation 6. Upright it is 200×400. Used to check rotation is applied exactly once. |
| `with-thumb.heic` | 320×240 HEIC with a 64×48 `thmb` item, copied from the test data of [github.com/gen2brain/h265](https://github.com/gen2brain/h265) (MIT licence). |

These are produced by Apple's encoder, not captured on an iPhone. Before relying on HEIC in production, drop a real iPhone photo (camera set to "High Efficiency") into the photos folder and check the thumbnail and viewer in Chrome.
