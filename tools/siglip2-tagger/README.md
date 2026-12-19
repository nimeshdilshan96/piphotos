# SigLIP 2 INT8 Local Tag Provider

Standalone, offline, sandbox-ready image tagger implementing the PiPhotos optional tag provider contract in `specs/library-processing/06-worker-implementation.md` and `internal/processing/tags.go`.

The core `piphotos` Go server stays 100% ML-free. When enabled, it runs this binary inside `/usr/bin/bwrap --unshare-all` with only `/provider` and `/model` mounted read-only, streams one sRGB JPEG on `stdin`, reads a JSON array of label probabilities on `stdout`, and exits immediately.

## Licenses & Provenance
- **Model:** [`google/siglip2-base-patch32-256`](https://huggingface.co/google/siglip2-base-patch32-256) — **Apache-2.0** (Google DeepMind / Google Research). Only the vision encoder and precomputed L2-normalized multi-prompt text embeddings for the 114 safe non-identity labels in `internal/processing/tags.go` (`vocabularyVersion = "2"`) are exported (per-output-channel symmetric INT8).
- **JPEG decoder:** `stb_image.h` — Public Domain / MIT ([nothings/stb](https://github.com/nothings/stb)), SHA-256 `dfc2aadda6295f67f677587773f25e5bf8c8ad427ed0db7c518525c91e72e020`.

## Build & Export

1. **Export the quantized model (offline prep step on a dev machine):**
   ```sh
   python3 tools/siglip2-tagger/export_model.py --out /tmp/siglip2-build/siglip2-b32-256-q8.bin
   ```
2. **Build locally & verify accuracy against PyTorch FP32:**
   ```sh
   make -C tools/siglip2-tagger local
   python3 tools/siglip2-tagger/export_model.py --skip-export \
     --out /tmp/siglip2-build/siglip2-b32-256-q8.bin \
     --verify tools/siglip2-tagger/siglip2-tagger sample1.jpg sample2.jpg
   ```
3. **Build the static Linux ARM64 binary (on the Pi 5):**
   ```sh
   make -C tools/siglip2-tagger linux-arm64-static
   ```

## PiPhotos Configuration

```sh
PIPHOTOS_TAGS=true
PIPHOTOS_TAG_PROVIDER=/var/lib/piphotos/tagger/siglip2-tagger-linux-arm64
PIPHOTOS_TAG_PROVIDER_SHA256=<sha256>
PIPHOTOS_TAG_MODEL=/var/lib/piphotos/tagger/siglip2-b32-256-q8.bin
PIPHOTOS_TAG_MODEL_SHA256=<sha256>
PIPHOTOS_TAG_MODEL_VERSION=siglip2-base-patch32-256-q8-v3-114
PIPHOTOS_TAG_MIN_CONFIDENCE=0.0008
```

Keep both files read-only (`0755` for the binary, `0644` for the model) outside the photos and upload directories. Restart `piphotos` after changing them.

## Pi 5 Benchmark Results

Measured on Raspberry Pi 5 Model B Rev 1.1 (`aarch64`, 4× Cortex-A76, 990 MiB RAM, Debian 13, `bubblewrap 0.12.0`) running inside `/usr/bin/bwrap --unshare-all --die-with-parent --new-session` as user `piphotos` (also verified under `systemd-run` with `MemoryMax=400M` and `NoNewPrivileges=yes`):

- **Binary (`siglip2-tagger-linux-arm64`):** `844 KiB`, statically linked, NEON `vdotq_s32` dotprod
  - SHA-256: `8c538350b4f23a242bf217a7490ad91ab3f3f0f2e42ae09f8c036dee3d5aa4bb`
- **Model (`siglip2-b32-256-q8.bin`):** `91.37 MiB` (`95,810,176` bytes), single read-only `mmap` file (114 labels, disambiguated 2-prompt embeddings)
  - SHA-256: `155aedc1f1d8daf9b921e9da73c765374b29ca7f715eb533fefae4aec3b99490`
- **Peak RSS (direct, including mmap'd model):** `94.56 MiB` (~3.4 MiB working RAM above model file; fits comfortably within `MemoryMax=400M`, measured on 45-label `91.17 MiB` build)
- **Numerical accuracy vs PyTorch FP32:** `mean_abs_diff <= 0.00001`, `max_abs_diff = 0.00016`
- **Throughput (10 alternating runs on public `cats.jpg` & resized `bee_preview.jpg`):**
  | Threads | Avg s/photo | Min–Max s | CPU Temp | Est. 4,919 photos |
  | ---: | ---: | ---: | :---: | ---: |
  | 1 | 0.345 s | 0.341–0.349 s | 53.5 → 57.3 °C | ~28.3 min |
  | **2 (default)** | **0.239 s** | **0.233–0.252 s** | **57.3 → 59.0 °C** | **~19.6 min** |
  | 4 | 0.251 s | 0.236–0.292 s | 59.0 → 60.6 °C | ~20.6 min |

### Score calibration note
`google/siglip2-base-patch32-256` uses `logit_scale_exp = 111.83` and `logit_bias = -16.77`, calibrated for full descriptive captions (e.g. `"a photo of two cats sleeping on a pink couch"` scores `0.943`). For shorter label prompts, strong true positives score around `0.0008–0.14` (while negatives score `~0.0000`). Always score **upright** previews (EXIF-rotated thumbnails from PiPhotos' cache), not sideways raw pixels.

Measured with the 114-label multi-prompt model across 36 upright local previews:
- **`0.0008`** *(recommended)*: 20 / 36 photos tagged, 53 total tags (`1.47` / photo) — strong recall including `living room`, `indoor`, `tv`, `gaming`, `table`, `lamp`, `snow`, `food`, `dinner`, `fireworks`.
- **`0.0020`**: 17 / 36 photos tagged, 37 total tags (`1.03` / photo) — stricter.
