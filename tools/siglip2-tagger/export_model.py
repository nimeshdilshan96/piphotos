#!/usr/bin/env python3
"""Export google/siglip2-base-patch32-256 (Apache-2.0) to a single INT8 file
for tools/siglip2-tagger/siglip2_tagger.c, and optionally verify outputs
against PyTorch FP32."""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import pathlib
import re
import struct
import subprocess
import sys

import numpy as np
import torch
from PIL import Image
from transformers import AutoImageProcessor, AutoModel, AutoTokenizer

MODEL_ID = "google/siglip2-base-patch32-256"
LABEL_SLOT = 32
DEFAULT_TAGS_GO = pathlib.Path(__file__).resolve().parents[2] / "internal" / "processing" / "tags.go"


def align64(n: int) -> int:
    return (n + 63) & ~63


def pad64(buf: bytearray) -> None:
    target = align64(len(buf))
    if target > len(buf):
        buf.extend(b"\x00" * (target - len(buf)))


def load_vocabulary(tags_go: pathlib.Path) -> list[str]:
    text = tags_go.read_text(encoding="utf-8")
    m = re.search(r'var\s+vocabulary\s*=\s*strings\.Fields\("([^"]+)"\)', text)
    if not m:
        raise RuntimeError(f"Could not parse vocabulary from {tags_go}")
    labels = m.group(1).split()
    for lbl in labels:
        if len(lbl.encode("ascii")) >= LABEL_SLOT:
            raise ValueError(f"Label too long for {LABEL_SLOT}-byte slot: {lbl!r}")
    return labels


def append_f32(buf: bytearray, arr: np.ndarray) -> None:
    pad64(buf)
    buf.extend(np.ascontiguousarray(arr, dtype="<f4").tobytes())
    pad64(buf)


def append_q8(buf: bytearray, weight: np.ndarray, bias: np.ndarray | None = None) -> None:
    w = np.ascontiguousarray(weight, dtype=np.float32)
    assert w.ndim == 2, f"expected 2D weight, got {w.shape}"
    maxabs = np.max(np.abs(w), axis=1)
    scales = np.where(maxabs > 0.0, maxabs / 127.0, 0.0).astype("<f4")
    safe_scales = np.where(scales > 0.0, scales, 1.0)[:, None]
    q = np.clip(np.rint(w / safe_scales), -127, 127).astype(np.int8)
    pad64(buf)
    buf.extend(q.tobytes())
    pad64(buf)
    buf.extend(scales.tobytes())
    pad64(buf)
    if bias is not None:
        buf.extend(np.ascontiguousarray(bias, dtype="<f4").tobytes())
        pad64(buf)


def compute_text_embeds(model, tokenizer, labels: list[str]) -> np.ndarray:
    prompts = [f"this is a photo of {label}." for label in labels]
    inputs = tokenizer(prompts, padding="max_length", max_length=64, truncation=True, return_tensors="pt")
    with torch.no_grad():
        feats = model.get_text_features(**inputs)
        if not isinstance(feats, torch.Tensor):
            feats = feats.pooler_output
        feats = feats.float()
        feats = feats / feats.norm(dim=-1, keepdim=True)
    return feats.cpu().numpy().astype("<f4")


def export_model(out_path: pathlib.Path, model, tokenizer, labels: list[str]) -> None:
    sd = {k: v.detach().cpu().float().numpy() for k, v in model.state_dict().items()}
    vcfg = model.config.vision_config
    image_size = int(vcfg.image_size)
    patch_size = int(vcfg.patch_size)
    hidden = int(vcfg.hidden_size)
    intermediate = int(vcfg.intermediate_size)
    num_layers = int(vcfg.num_hidden_layers)
    num_heads = int(vcfg.num_attention_heads)
    num_patches = (image_size // patch_size) ** 2

    logit_scale_exp = float(math.exp(float(sd["logit_scale"].reshape(-1)[0])))
    logit_bias = float(sd["logit_bias"].reshape(-1)[0])

    print(
        f"Exporting {MODEL_ID}: image={image_size} patch={patch_size} "
        f"patches={num_patches} D={hidden} F={intermediate} L={num_layers} H={num_heads} labels={len(labels)}"
    )
    print(f"logit_scale_exp={logit_scale_exp:.6f} logit_bias={logit_bias:.6f}")

    text_embeds = compute_text_embeds(model, tokenizer, labels)

    buf = bytearray()
    header = struct.pack(
        "<8sIIIIIIIIIff3I",
        b"SGLP2Q8\x00",
        1,
        image_size,
        patch_size,
        num_patches,
        hidden,
        intermediate,
        num_layers,
        num_heads,
        len(labels),
        logit_scale_exp,
        logit_bias,
        0,
        0,
        0,
    )
    assert len(header) == 64, len(header)
    buf.extend(header)

    for lbl in labels:
        raw = lbl.encode("ascii")
        buf.extend(raw + b"\x00" * (LABEL_SLOT - len(raw)))
    pad64(buf)

    append_f32(buf, text_embeds)
    patch_w = sd["vision_model.embeddings.patch_embedding.weight"].reshape(hidden, 3 * patch_size * patch_size)
    append_q8(buf, patch_w, sd["vision_model.embeddings.patch_embedding.bias"])
    append_f32(buf, sd["vision_model.embeddings.position_embedding.weight"])

    for l in range(num_layers):
        p = f"vision_model.encoder.layers.{l}"
        append_f32(buf, sd[f"{p}.layer_norm1.weight"])
        append_f32(buf, sd[f"{p}.layer_norm1.bias"])
        append_q8(buf, sd[f"{p}.self_attn.q_proj.weight"], sd[f"{p}.self_attn.q_proj.bias"])
        append_q8(buf, sd[f"{p}.self_attn.k_proj.weight"], sd[f"{p}.self_attn.k_proj.bias"])
        append_q8(buf, sd[f"{p}.self_attn.v_proj.weight"], sd[f"{p}.self_attn.v_proj.bias"])
        append_q8(buf, sd[f"{p}.self_attn.out_proj.weight"], sd[f"{p}.self_attn.out_proj.bias"])
        append_f32(buf, sd[f"{p}.layer_norm2.weight"])
        append_f32(buf, sd[f"{p}.layer_norm2.bias"])
        append_q8(buf, sd[f"{p}.mlp.fc1.weight"], sd[f"{p}.mlp.fc1.bias"])
        append_q8(buf, sd[f"{p}.mlp.fc2.weight"], sd[f"{p}.mlp.fc2.bias"])

    append_f32(buf, sd["vision_model.post_layernorm.weight"])
    append_f32(buf, sd["vision_model.post_layernorm.bias"])

    hp = "vision_model.head"
    append_f32(buf, sd[f"{hp}.probe"].reshape(hidden))
    append_q8(buf, sd[f"{hp}.attention.in_proj_weight"], sd[f"{hp}.attention.in_proj_bias"])
    append_q8(buf, sd[f"{hp}.attention.out_proj.weight"], sd[f"{hp}.attention.out_proj.bias"])
    append_f32(buf, sd[f"{hp}.layernorm.weight"])
    append_f32(buf, sd[f"{hp}.layernorm.bias"])
    append_q8(buf, sd[f"{hp}.mlp.fc1.weight"], sd[f"{hp}.mlp.fc1.bias"])
    append_q8(buf, sd[f"{hp}.mlp.fc2.weight"], sd[f"{hp}.mlp.fc2.bias"])

    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_bytes(buf)
    digest = hashlib.sha256(buf).hexdigest()
    print(f"Wrote {out_path} ({len(buf):,} bytes, {len(buf)/1048576:.2f} MiB)")
    print(f"SHA-256: {digest}")


def verify_binary(model, tokenizer, image_processor, labels: list[str], model_bin: pathlib.Path, binary: pathlib.Path, images: list[pathlib.Path]) -> None:
    text_embeds = torch.from_numpy(compute_text_embeds(model, tokenizer, labels))
    logit_scale_exp = model.logit_scale.detach().cpu().float().exp()
    logit_bias = model.logit_bias.detach().cpu().float()

    max_overall = 0.0
    for img_path in images:
        pil_img = Image.open(img_path).convert("RGB")
        inputs = image_processor(images=pil_img, return_tensors="pt")
        with torch.no_grad():
            img_feat = model.get_image_features(**inputs)
            if not isinstance(img_feat, torch.Tensor):
                img_feat = img_feat.pooler_output
            img_feat = img_feat.float()
            img_feat = img_feat / img_feat.norm(dim=-1, keepdim=True)
            logits = (img_feat @ text_embeds.T) * logit_scale_exp + logit_bias
            pt_probs = torch.sigmoid(logits).squeeze(0).numpy()

        raw = img_path.read_bytes()
        proc = subprocess.run([str(binary), str(model_bin)], input=raw, capture_output=True, check=True)
        out_bytes = proc.stdout
        assert len(out_bytes) <= 8192, f"Output exceeded 8192 bytes: {len(out_bytes)}"
        parsed = json.loads(out_bytes.decode("utf-8"))
        assert isinstance(parsed, list) and len(parsed) == len(labels)
        c_map = {item["label"]: float(item["confidence"]) for item in parsed}

        diffs = [abs(float(pt_probs[i]) - c_map[lbl]) for i, lbl in enumerate(labels)]
        max_diff = max(diffs)
        mean_diff = sum(diffs) / len(diffs)
        max_overall = max(max_overall, max_diff)

        pt_top = sorted(zip(labels, pt_probs.tolist()), key=lambda x: -x[1])[:5]
        c_top = [(x["label"], x["confidence"]) for x in parsed[:5]]
        print(f"\nImage: {img_path.name} (stdout={len(out_bytes)} bytes)")
        print("  PyTorch top-5:", [(k, round(v, 4)) for k, v in pt_top])
        print("  C INT8  top-5:", c_top)
        print(f"  mean_abs_diff={mean_diff:.5f} max_abs_diff={max_diff:.5f}")
        if max_diff >= 0.03:
            raise AssertionError(f"max_abs_diff {max_diff:.5f} >= 0.03 for {img_path.name}")
    print(f"\nPASS: all images verified (overall max_abs_diff={max_overall:.5f} < 0.03)")


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", type=pathlib.Path, default=pathlib.Path("siglip2-b32-256-q8.bin"))
    ap.add_argument("--tags-go", type=pathlib.Path, default=DEFAULT_TAGS_GO)
    ap.add_argument("--verify", nargs="+", metavar=("BINARY", "IMAGE"), help="Verify C binary against PyTorch FP32 on image(s)")
    ap.add_argument("--skip-export", action="store_true")
    args = ap.parse_args()

    labels = load_vocabulary(args.tags_go)
    print(f"Loaded {len(labels)} labels from {args.tags_go}")
    tokenizer = AutoTokenizer.from_pretrained(MODEL_ID)
    image_processor = AutoImageProcessor.from_pretrained(MODEL_ID)
    model = AutoModel.from_pretrained(MODEL_ID).eval()

    if not args.skip_export:
        export_model(args.out, model, tokenizer, labels)

    if args.verify:
        binary = pathlib.Path(args.verify[0])
        images = [pathlib.Path(p) for p in args.verify[1:]]
        if not images:
            sys.exit("--verify requires at least one image path")
        verify_binary(model, tokenizer, image_processor, labels, args.out, binary, images)


if __name__ == "__main__":
    main()
