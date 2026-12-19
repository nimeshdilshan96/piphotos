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
    m = re.search(r"var\s+vocabulary\s*=\s*\[\]string\s*\{([^}]+)\}", text, re.S)
    if not m:
        raise RuntimeError(f"Could not parse vocabulary slice from {tags_go}")
    labels = re.findall(r'"([^"]+)"', m.group(1))
    if not labels:
        raise RuntimeError(f"Empty vocabulary slice in {tags_go}")
    seen = set()
    for lbl in labels:
        if lbl in seen:
            raise ValueError(f"Duplicate label in vocabulary: {lbl!r}")
        seen.add(lbl)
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


LABEL_PROMPTS: dict[str, list[str]] = {
    "airplane": ["a photo of an airplane.", "a passenger plane in the sky or at an airport."],
    "airport": ["a photo inside an airport terminal.", "an airport gate or runway scene."],
    "animal": ["a photo of an animal or wildlife.", "a close-up photograph of an animal."],
    "apple": ["a photo of an apple fruit.", "a fresh red or green apple."],
    "architecture": ["a photo of notable building architecture.", "an architectural facade or structure."],
    "art": ["a framed painting or poster hanging on a wall.", "artwork displayed in a room or gallery."],
    "autumn": ["an outdoor autumn scene with orange and yellow leaves.", "trees in fall foliage."],
    "bag": ["a photo of a backpack, handbag, or shopping bag.", "a bag placed on a table or floor."],
    "balcony": ["a photo taken from a balcony overlooking outdoors.", "an apartment balcony with a railing."],
    "bar": ["a photo inside a bar or pub.", "drinks and stools at a bar counter."],
    "beach": ["a photo of a sandy beach by the water.", "a coastal beach shoreline."],
    "bedroom": ["a photo of a bedroom with a bed.", "a cozy indoor bedroom interior."],
    "bicycle": ["a photo of a bicycle.", "a bike parked or being ridden outdoors."],
    "bird": ["a photo of a bird.", "a wild bird perched or flying outdoors."],
    "boat": ["a photo of a boat on water.", "a sailboat or small boat floating on the water."],
    "book": ["a photo of a printed book.", "an open book or stack of books."],
    "bottle": ["a photo of a glass or plastic bottle.", "bottles standing on a table or shelf."],
    "bread": ["a photo of freshly baked bread or loaves.", "sliced bread or pastries on a plate."],
    "breakfast": ["a photo of a breakfast meal on a table.", "morning breakfast food with eggs, toast, or fruit."],
    "bridge": ["a photo of a bridge crossing water or a road.", "a large outdoor bridge structure."],
    "building": ["an exterior photo of a building.", "a photograph of buildings on a street or skyline."],
    "bus": ["a photo of a passenger bus.", "a city bus or coach on a road."],
    "cafe": ["a photo inside a cozy cafe or coffee shop.", "a cafe table with drinks and pastries."],
    "cake": ["a photo of a frosted cake or slice of cake.", "a birthday or dessert cake on a plate."],
    "camera": ["a photo of a camera.", "a DSLR or mirrorless camera on a surface."],
    "camping": ["a photo of a camping tent outdoors.", "a campsite in nature with a tent or campfire."],
    "car": ["a photo of a car or automobile.", "a parked or moving car on a road."],
    "castle": ["a photo of a historic castle or fortress.", "stone towers and walls of a castle."],
    "cat": ["a photo of a domestic cat.", "a cute cat sitting or sleeping."],
    "chair": ["a photo of a chair.", "a wooden or upholstered chair indoors."],
    "church": ["a photo of a church or cathedral.", "a church building facade or interior."],
    "city": ["a photo of a city skyline or urban downtown.", "a view of buildings and streets in a city."],
    "clock": ["a photo of a wall clock or wristwatch.", "a clock face showing the time."],
    "cloud": ["a photo of clouds in the sky.", "a cloudy sky outdoors."],
    "coast": ["a photo of a coastline where land meets the sea.", "a rocky or sandy coastal shoreline."],
    "coffee": ["a photo of a cup of coffee or latte.", "a mug of hot coffee on a table."],
    "computer": ["a photo of a desktop computer monitor and keyboard.", "a computer workstation on a desk."],
    "concert": ["a photo of a live music concert on stage.", "stage lights and a crowd at a concert."],
    "desk": ["a photo of a work desk indoors.", "a desk with workspace items."],
    "dessert": ["a photo of a sweet dessert on a plate.", "a dessert dish served after a meal."],
    "dinner": ["a photo of a plated dinner meal on a table.", "an evening dinner spread of food."],
    "dog": ["a photo of a pet dog.", "a dog outdoors or at home."],
    "drink": ["a photo of a glass with a cold drink or cocktail.", "a beverage served in a glass."],
    "fireworks": ["a photo of fireworks bursting in a night sky.", "bright colorful fireworks outdoors at night."],
    "fish": ["a photo of a fish swimming in water.", "a fish in an aquarium, pond, or sea."],
    "flower": ["a photo of a blooming flower.", "colorful flowers in close-up or a bouquet."],
    "fog": ["a foggy outdoor landscape with mist.", "thick fog covering trees, hills, or a street."],
    "food": ["a photo of a meal or dish of food on a plate.", "prepared food served to eat."],
    "forest": ["a photo of a dense forest full of trees.", "a woodland trail surrounded by tall trees."],
    "fruit": ["a photo of fresh fruit.", "a bowl or display of ripe fruits."],
    "gaming": ["a photo of a video game console or gaming screen.", "a gaming setup with a tv and controller."],
    "garden": ["a photo of a garden with flowers and plants.", "a backyard or botanical garden."],
    "grass": ["a photo of green grass or a grassy lawn.", "an open field of grass outdoors."],
    "guitar": ["a photo of an acoustic or electric guitar.", "a guitar instrument indoors or on stage."],
    "harbor": ["a photo of a harbor or marina with boats.", "ships docked along a waterfront harbor."],
    "headphones": ["a photo of headphones or earbuds.", "over-ear headphones resting on a desk."],
    "hiking": ["a photo of a hiking trail in the mountains or woods.", "an outdoor hike through nature."],
    "horse": ["a photo of a horse.", "a horse standing in a field or pasture."],
    "hotel": ["a photo inside a hotel room or lobby.", "a neatly made bed in a hotel room."],
    "ice cream": ["a photo of a scoop or cone of ice cream.", "ice cream dessert in a bowl or cone."],
    "indoor": ["an indoor photo inside a home or room.", "a photograph taken indoors."],
    "kitchen": ["a photo of a home kitchen with counters and appliances.", "a kitchen interior with cabinets."],
    "lake": ["a photo of a calm lake surrounded by land.", "a scenic freshwater lake."],
    "lamp": ["a photo of a glowing lamp or light.", "a lit decorative table lamp or globe lamp."],
    "landscape": ["a wide outdoor landscape photograph.", "a scenic natural vista outdoors."],
    "laptop": ["a photo of an open laptop computer.", "a notebook laptop on a table or desk."],
    "library": ["a photo inside a library with bookshelves.", "rows of books on shelves in a library."],
    "living room": ["a photo of a cozy living room.", "an indoor living room with a sofa and tv."],
    "market": ["a photo of an outdoor market or food stalls.", "vendors and shoppers at a market."],
    "motorcycle": ["a photo of a motorcycle or motorbike.", "a motorcycle parked on a street."],
    "mountain": ["a photo of mountains or mountain peaks.", "a scenic view of a mountain range."],
    "mug": ["a photo of a ceramic mug.", "a drinking mug sitting on a table."],
    "museum": ["a photo inside a museum gallery or exhibition.", "exhibits displayed in a museum."],
    "music": ["a photo of musical instruments, vinyl records, or audio gear.", "a music listening setup or performance."],
    "night": ["an outdoor photograph taken at night in the dark.", "a nighttime scene with a dark sky and city lights."],
    "ocean": ["a photo of the open ocean.", "deep blue ocean waves meeting the horizon."],
    "office": ["a photo of an office workspace with desks and chairs.", "an indoor office room."],
    "park": ["a photo of a public park with trees and grass.", "an outdoor park pathway and greenery."],
    "pasta": ["a photo of a plate or bowl of pasta.", "spaghetti or noodles with sauce."],
    "phone": ["a photo of a smartphone.", "a mobile phone on a table or in hand."],
    "pizza": ["a photo of a pizza with cheese and toppings.", "a slice or whole baked pizza."],
    "plant": ["a photo of a green potted plant or foliage.", "leaves and stems of a living plant."],
    "rain": ["a photo of rain falling outdoors.", "rainy weather with raindrops and wet pavement."],
    "rainbow": ["a photo of a rainbow arching across the sky.", "a colorful rainbow outdoors after rain."],
    "restaurant": ["a photo inside a restaurant dining room.", "restaurant tables set with plates and glasses."],
    "river": ["a photo of a flowing river.", "a river winding through a valley or city."],
    "road": ["a photo of a paved road or highway.", "an outdoor road stretching into the distance."],
    "salad": ["a photo of a bowl of fresh salad.", "leafy green salad with vegetables."],
    "sea": ["a photo of the sea and gentle waves.", "a wide view across the sea."],
    "ship": ["a photo of a large ship or ferry at sea.", "a cruise ship or cargo vessel on water."],
    "sign": ["a photo of a street sign or shop sign.", "a printed sign with readable text outdoors."],
    "sky": ["a photo of the open outdoor sky.", "an expansive view of the sky above the horizon."],
    "snow": ["a photo of white snow covering the ground.", "a snowy outdoor scene in winter."],
    "sofa": ["a photo of a couch or sofa.", "a living room sofa indoors."],
    "soup": ["a photo of a bowl of hot soup.", "warm soup served in a bowl with a spoon."],
    "sports": ["a photo of a sports game, ball, or stadium.", "an athletic sport match or field."],
    "spring": ["an outdoor spring scene with blossoms and fresh green leaves.", "blooming cherry blossoms in spring."],
    "station": ["a photo of a train station platform or subway.", "a public transit station interior."],
    "statue": ["a photo of a stone or bronze statue.", "a sculpture monument outdoors."],
    "store": ["a photo inside a retail store or shop.", "shelves and merchandise inside a store."],
    "street": ["a photo of a city street lined with buildings.", "an outdoor street view with sidewalks."],
    "summer": ["a bright sunny outdoor summer scene.", "warm sunny weather outdoors in summer."],
    "sunrise": ["a photo of sunrise over the horizon in the morning.", "early morning sunlight in the sky."],
    "sunset": ["a photo of a sunset with warm orange or pink sky.", "the sun setting on the horizon at dusk."],
    "table": ["a photo of a wooden table indoors.", "items placed on a coffee table or dining table."],
    "tea": ["a photo of a cup of tea or teapot.", "hot tea served in a cup or glass."],
    "train": ["a photo of a passenger train or locomotive.", "a train running on railway tracks."],
    "tree": ["a photo of a tall tree outdoors.", "trees with green leaves or branches against the sky."],
    "tv": ["a photo of a television screen.", "a flat screen tv on a media stand."],
    "water": ["a photo of clear water surface or ripples.", "a body of water outdoors."],
    "waterfall": ["a photo of a waterfall cascading over rocks.", "falling water in a natural waterfall."],
    "window": ["a photo looking through a window.", "a glass window with daylight coming in."],
    "wine": ["a photo of a glass or bottle of wine.", "red or white wine poured in a wine glass."],
    "winter": ["an outdoor winter scene with snow or frost.", "a cold winter landscape."],
}


def compute_text_embeds(model, tokenizer, labels: list[str]) -> np.ndarray:
    missing = set(labels) - set(LABEL_PROMPTS)
    if missing:
        raise ValueError(f"Missing LABEL_PROMPTS entries: {sorted(missing)}")
    embeds = []
    with torch.no_grad():
        for label in labels:
            prompts = LABEL_PROMPTS[label]
            inputs = tokenizer(prompts, padding="max_length", max_length=64, truncation=True, return_tensors="pt")
            feats = model.get_text_features(**inputs)
            if not isinstance(feats, torch.Tensor):
                feats = feats.pooler_output
            feats = feats.float()
            feats = feats / feats.norm(dim=-1, keepdim=True)
            avg = feats.mean(dim=0)
            avg = avg / avg.norm()
            embeds.append(avg)
    return torch.stack(embeds, dim=0).cpu().numpy().astype("<f4")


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
        assert isinstance(parsed, list) and 1 <= len(parsed) <= 64
        pt_map = {lbl: float(pt_probs[i]) for i, lbl in enumerate(labels)}
        diffs = [abs(pt_map[item["label"]] - float(item["confidence"])) for item in parsed]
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
