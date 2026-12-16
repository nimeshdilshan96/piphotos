# Test fixtures

| File | What it is |
|---|---|
| `sample.heic` | 400×200 HEIC written by Apple's ImageIO (`sips -s format heic`) from a test pattern: green strip on top, red left half, blue right half. `irot` is 0. |
| `rotated.heic` | The same pattern written by ImageIO from a JPEG with EXIF orientation 6 and DateTimeOriginal 2021-06-15 10:30:00. Like an iPhone photo, the pixels are stored unrotated with an `irot` box (270° anticlockwise), and the Exif item also says orientation 6. Upright it is 200×400. Used to check rotation is applied exactly once. |
| `with-thumb.heic` | 320×240 HEIC with a 64×48 `thmb` item, copied from the test data of [github.com/gen2brain/h265](https://github.com/gen2brain/h265) (MIT licence). |
| `p3.jpg`, `p3.png`, `p3.heic` | Synthetic 64×64 swatches with the Display P3 profile for preview conversion tests. |

These are test images. The h265 thumbnail sample is covered by `with-thumb.LICENSE`. Before relying on HEIC in production, drop a real iPhone photo (camera set to "High Efficiency") into the photos folder and check the thumbnail and viewer in Chrome.
