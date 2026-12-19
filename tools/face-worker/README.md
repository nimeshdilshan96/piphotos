# YuNet + SFace Local Face Worker

Standalone, offline, sandbox-ready face detector and 128-dim embedder implementing the opt-in People contract in `internal/processing/faces.go`. The core `piphotos` Go server stays 100% ML-free.

## Licenses & Provenance
- **Face detector:** [OpenCV Zoo YuNet (`face_detection_yunet_2023mar.onnx`)](https://github.com/opencv/opencv_zoo/tree/main/models/face_detection_yunet) — **MIT**.
- **Face embedder:** [OpenCV Zoo SFace (`face_recognition_sface_2021dec.onnx`)](https://github.com/opencv/opencv_zoo/tree/main/models/face_recognition_sface) — **Apache-2.0** (99.4% LFW accuracy; OpenCV Zoo reference cosine match threshold: `0.363`).
- **JPEG decoder:** Reuses `../siglip2-tagger/stb_image.h` (Public Domain / MIT).

## Export, Build & Verify

```sh
python3 tools/face-worker/export_face_model.py \
  --yunet /tmp/face-build/yunet.onnx \
  --sface /tmp/face-build/sface.onnx \
  --out /tmp/face-build/face-yunet-sface-q8.bin

make -C tools/face-worker local

python3 tools/face-worker/export_face_model.py \
  --yunet /tmp/face-build/yunet.onnx \
  --sface /tmp/face-build/sface.onnx \
  --out /tmp/face-build/face-yunet-sface-q8.bin \
  --skip-export \
  --verify tools/face-worker/face-worker sample1.jpg sample2.jpg
```

Static Linux ARM64 build (on the Pi 5):
```sh
make -C tools/face-worker linux-arm64-static
```

## PiPhotos Configuration

```sh
PIPHOTOS_PEOPLE=true
PIPHOTOS_FACE_PROVIDER=/var/lib/piphotos/face/face-worker-linux-arm64
PIPHOTOS_FACE_PROVIDER_SHA256=<sha256>
PIPHOTOS_FACE_MODEL=/var/lib/piphotos/face/face-yunet-sface-q8.bin
PIPHOTOS_FACE_MODEL_SHA256=<sha256>
PIPHOTOS_FACE_MODEL_VERSION=yunet-2023mar-sface-2021dec-q8-v1
PIPHOTOS_FACE_MIN_QUALITY=0.60
PIPHOTOS_FACE_MATCH_THRESHOLD=0.363
```

## Local Verification Results
- **Combined model (`face-yunet-sface-q8.bin`):** `9.62 MiB` (`10,086,080` bytes), SHA-256 `92e3f3f78abc4595e6505ebe486a9fba02d180bdd82ac9ba70af89b391ee4c41`
- **Local binary (`face-worker`):** `86 KiB`, compiled cleanly with `-Wall -Wextra`
- **Accuracy vs ONNX Runtime FP32:**
  - `face1.jpg`: `ort_score = 0.913`, `c_score = 0.913`, **`IoU = 0.9967`**, **`emb_cos = 0.99736`**
  - `face2.jpg`: `ort_score = 0.919`, `c_score = 0.918`, **`IoU = 0.9987`**, **`emb_cos = 0.99884`**
- **Different-person cosine similarity:** `0.1909` (well below OpenCV Zoo's `0.363` match threshold)
- **Local Mac speed (single-threaded):** `~595 ms/photo`

## Pi 5 Static ARM64 Benchmark (`admin@10.0.0.24`)
- **Static binary (`face-worker-linux-arm64`):** `762 KiB` (`not a dynamic executable`), SHA-256 `494408db46fa26e4ff17970ed9d24013788d087288ce6eafbb0467a14d626b25`
- **Combined model (`face-yunet-sface-q8.bin`):** `9.62 MiB`, SHA-256 `92e3f3f78abc4595e6505ebe486a9fba02d180bdd82ac9ba70af89b391ee4c41`
- **Sandboxed execution:** `/usr/bin/bwrap --unshare-all --die-with-parent --new-session` as `piphotos`, verified under `systemd-run -p MemoryMax=400M -p NoNewPrivileges=yes`
- **Speed (single-threaded, 3 runs each):** **`1.413 s/photo`** average (`face1.jpg`: `1.456s`, `1.516s`, `1.375s`; `face2.jpg`: `1.373s`, `1.367s`, `1.390s`)
- **Peak RSS:** **`11.22 MiB`** (`11,488 KiB`)
- **Output check:** `face1.jpg` quality `0.9135` (norm `1.00003`), `face2.jpg` quality `0.9184` (norm `0.99998`), cross-person cosine `0.18693` (vs `0.363` match threshold)
