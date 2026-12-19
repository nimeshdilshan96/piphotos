#!/usr/bin/env python3
"""Export OpenCV Zoo YuNet (MIT) + SFace (Apache-2.0) into a single aligned
read-only model binary (FACEV1) for tools/face-worker/face_worker.c, and
optionally verify detections & 128-dim embeddings against ONNX Runtime FP32."""

from __future__ import annotations

import argparse
import hashlib
import json
import pathlib
import struct
import subprocess
import sys

import numpy as np
import onnx
import onnxruntime as ort
from onnx import numpy_helper
from PIL import Image

NONE_OFF = 0xFFFFFFFF

OP_CONV_F32 = 1
OP_CONV_Q8 = 2
OP_MAXPOOL2X2 = 3
OP_UPSAMPLE2X = 4
OP_ADD = 5
OP_BN_F32 = 6
OP_GEMM_Q8 = 7

ACT_NONE = 0
ACT_RELU = 1
ACT_PRELU = 2

SFACE_REF = np.array([
    [38.2946, 51.6963],
    [73.5318, 51.5014],
    [56.0252, 71.7366],
    [41.5493, 92.3655],
    [70.7299, 92.2041],
], dtype=np.float64)


def align64(n: int) -> int:
    return (n + 63) & ~63


def pad64(buf: bytearray) -> None:
    t = align64(len(buf))
    if t > len(buf):
        buf.extend(b"\x00" * (t - len(buf)))


def attr_map(node) -> dict:
    out = {}
    for a in node.attribute:
        if a.type == onnx.AttributeProto.INT:
            out[a.name] = int(a.i)
        elif a.type == onnx.AttributeProto.INTS:
            out[a.name] = [int(v) for v in a.ints]
        elif a.type == onnx.AttributeProto.FLOAT:
            out[a.name] = float(a.f)
        elif a.type == onnx.AttributeProto.STRING:
            out[a.name] = a.s.decode("utf-8", "ignore")
    return out


class WeightArena:
    def __init__(self) -> None:
        self.buf = bytearray()

    def add_f32(self, arr: np.ndarray) -> int:
        pad64(self.buf)
        off = len(self.buf)
        self.buf.extend(np.ascontiguousarray(arr, dtype="<f4").tobytes())
        pad64(self.buf)
        return off

    def add_q8(self, arr: np.ndarray) -> tuple[int, int]:
        w = np.ascontiguousarray(arr, dtype=np.float32)
        rows = w.shape[0]
        flat = w.reshape(rows, -1)
        maxabs = np.max(np.abs(flat), axis=1)
        scales = np.where(maxabs > 0.0, maxabs / 127.0, 0.0).astype("<f4")
        safe = np.where(scales > 0.0, scales, 1.0)[:, None]
        q = np.clip(np.rint(flat / safe), -127, 127).astype(np.int8)
        pad64(self.buf)
        w_off = len(self.buf)
        self.buf.extend(q.tobytes())
        pad64(self.buf)
        s_off = len(self.buf)
        self.buf.extend(scales.tobytes())
        pad64(self.buf)
        return w_off, s_off


def fold_conv_bn(w: np.ndarray, b: np.ndarray | None, gamma: np.ndarray, beta: np.ndarray,
                 mean: np.ndarray, var: np.ndarray, eps: float) -> tuple[np.ndarray, np.ndarray]:
    if b is None:
        b = np.zeros(w.shape[0], dtype=np.float32)
    scale = gamma / np.sqrt(var + eps)
    w_folded = w * scale.reshape(-1, 1, 1, 1)
    b_folded = (b - mean) * scale + beta
    return w_folded.astype(np.float32), b_folded.astype(np.float32)


def pack_op(kind: int, in0: int, in1: int, out: int, k: int = 0, stride: int = 0, pad: int = 0,
            groups: int = 0, act: int = 0, w_off: int = NONE_OFF, s_off: int = NONE_OFF,
            b_off: int = NONE_OFF, p_off: int = NONE_OFF) -> bytes:
    return struct.pack(
        "<16I",
        kind, in0, in1, out,
        k, stride, pad, groups,
        act, w_off, s_off, b_off,
        p_off, 0, 0, 0,
    )


def compile_yunet(onnx_path: pathlib.Path):
    m = onnx.load(str(onnx_path))
    m = onnx.shape_inference.infer_shapes(m)
    inits = {t.name: numpy_helper.to_array(t).astype(np.float32) for t in m.graph.initializer}
    shapes: dict[str, tuple[int, int, int]] = {"input": (3, 640, 640)}
    for vi in list(m.graph.value_info) + list(m.graph.output):
        dims = [d.dim_value for d in vi.type.tensor_type.shape.dim]
        if len(dims) == 4 and all(d > 0 for d in dims):
            shapes[vi.name] = (dims[1], dims[2], dims[3])

    tensor_id: dict[str, int] = {}
    tensors: list[tuple[int, int, int]] = []

    def tid(name: str) -> int:
        if name not in tensor_id:
            if name not in shapes:
                raise RuntimeError(f"Unknown shape for YuNet tensor {name}")
            tensor_id[name] = len(tensors)
            tensors.append(shapes[name])
        return tensor_id[name]

    tid("input")
    # Map trailing outputs back to their pre-Transpose CHW tensor names.
    pre_outputs: dict[str, str] = {}
    consumers: dict[str, list] = {}
    for n in m.graph.node:
        for inp in n.input:
            consumers.setdefault(inp, []).append(n)
    by_out = {o: n for n in m.graph.node for o in n.output}

    for out_name in ("cls_8", "cls_16", "cls_32", "obj_8", "obj_16", "obj_32",
                     "bbox_8", "bbox_16", "bbox_32", "kps_8", "kps_16", "kps_32"):
        n = by_out[out_name]
        if n.op_type == "Sigmoid":
            n = by_out[n.input[0]]
        assert n.op_type == "Reshape", f"Unexpected tail op for {out_name}: {n.op_type}"
        n = by_out[n.input[0]]
        assert n.op_type == "Transpose", f"Unexpected pre-reshape op for {out_name}: {n.op_type}"
        pre_outputs[out_name] = n.input[0]

    arena = WeightArena()
    ops: list[bytes] = []
    skipped: set[int] = set()
    alias: dict[str, str] = {}

    def resolve(name: str) -> str:
        while name in alias:
            name = alias[name]
        return name

    for idx, n in enumerate(m.graph.node):
        if idx in skipped:
            continue
        if n.op_type in ("Transpose", "Reshape", "Sigmoid"):
            continue
        if n.op_type == "Conv":
            a = attr_map(n)
            inp = resolve(n.input[0])
            w = inits[n.input[1]]
            b = inits[n.input[2]] if len(n.input) > 2 else np.zeros(w.shape[0], dtype=np.float32)
            out_name = n.output[0]
            act = ACT_NONE
            next_nodes = consumers.get(out_name, [])
            if len(next_nodes) == 1 and next_nodes[0].op_type == "Relu":
                act = ACT_RELU
                relu_node = next_nodes[0]
                alias[relu_node.output[0]] = out_name
                skipped.add(list(m.graph.node).index(relu_node))
            k = a["kernel_shape"][0]
            stride = a["strides"][0]
            pad = a["pads"][0]
            groups = a.get("group", 1)
            assert a["kernel_shape"][0] == a["kernel_shape"][1]
            assert a["strides"][0] == a["strides"][1]
            assert a["pads"][0] == a["pads"][1] == a["pads"][2] == a["pads"][3]
            w_off = arena.add_f32(w)
            b_off = arena.add_f32(b)
            ops.append(pack_op(OP_CONV_F32, tid(inp), 0, tid(out_name), k, stride, pad, groups, act, w_off, NONE_OFF, b_off))
        elif n.op_type == "MaxPool":
            a = attr_map(n)
            assert a["kernel_shape"] == [2, 2] and a["strides"] == [2, 2] and a["pads"] == [0, 0, 0, 0]
            ops.append(pack_op(OP_MAXPOOL2X2, tid(resolve(n.input[0])), 0, tid(n.output[0])))
        elif n.op_type == "Resize":
            ops.append(pack_op(OP_UPSAMPLE2X, tid(resolve(n.input[0])), 0, tid(n.output[0])))
        elif n.op_type == "Add":
            ops.append(pack_op(OP_ADD, tid(resolve(n.input[0])), tid(resolve(n.input[1])), tid(n.output[0])))
        else:
            raise RuntimeError(f"Unsupported YuNet op: {n.op_type}")

    out_ids = [
        tid(resolve(pre_outputs[name]))
        for name in ("cls_8", "cls_16", "cls_32", "obj_8", "obj_16", "obj_32",
                     "bbox_8", "bbox_16", "bbox_32", "kps_8", "kps_16", "kps_32")
    ]
    return tensors, ops, bytes(arena.buf), out_ids


def compile_sface(onnx_path: pathlib.Path):
    m = onnx.load(str(onnx_path))
    m = onnx.shape_inference.infer_shapes(m)
    inits = {t.name: numpy_helper.to_array(t).astype(np.float32) for t in m.graph.initializer}
    shapes: dict[str, tuple[int, int, int]] = {"data": (3, 112, 112)}
    for vi in list(m.graph.value_info) + list(m.graph.output):
        dims = [d.dim_value for d in vi.type.tensor_type.shape.dim]
        if len(dims) == 4 and all(d > 0 for d in dims):
            shapes[vi.name] = (dims[1], dims[2], dims[3])
        elif len(dims) == 2 and all(d > 0 for d in dims):
            shapes[vi.name] = (dims[1], 1, 1)

    nodes = list(m.graph.node)
    # Build shape tracking manually for fused ops.
    tensor_id: dict[str, int] = {}
    tensors: list[tuple[int, int, int]] = []

    def tid(name: str) -> int:
        if name not in tensor_id:
            if name not in shapes:
                raise RuntimeError(f"Unknown shape for SFace tensor {name}")
            tensor_id[name] = len(tensors)
            tensors.append(shapes[name])
        return tensor_id[name]

    tid("data")
    arena = WeightArena()
    ops: list[bytes] = []

    # Skip leading Sub + Mul (handled inline in C: (x - 127.5) * 0.0078125).
    i = 2
    assert nodes[0].op_type == "Sub" and nodes[1].op_type == "Mul"
    cur_in = "data"
    while i < len(nodes):
        n = nodes[i]
        if n.op_type == "Conv":
            a = attr_map(n)
            bn = nodes[i + 1]
            pr = nodes[i + 2]
            assert bn.op_type == "BatchNormalization" and pr.op_type == "PRelu"
            w = inits[n.input[1]]
            b = inits[n.input[2]] if len(n.input) > 2 else None
            bna = attr_map(bn)
            wf, bf = fold_conv_bn(
                w, b,
                inits[bn.input[1]], inits[bn.input[2]],
                inits[bn.input[3]], inits[bn.input[4]],
                bna.get("epsilon", 1e-5),
            )
            prelu_slope = inits[pr.input[1]].reshape(-1).astype(np.float32)
            out_name = pr.output[0]
            k = a["kernel_shape"][0]
            stride = a["strides"][0]
            pad = a["pads"][0]
            groups = a.get("group", 1)
            in_c, in_h, in_w = shapes[cur_in]
            out_c = wf.shape[0]
            out_h = (in_h + 2 * pad - k) // stride + 1
            out_w = (in_w + 2 * pad - k) // stride + 1
            shapes[out_name] = (out_c, out_h, out_w)
            b_off = arena.add_f32(bf)
            p_off = arena.add_f32(prelu_slope)
            if groups == 1 and k == 1:
                w_off, s_off = arena.add_q8(wf)
                ops.append(pack_op(OP_CONV_Q8, tid(cur_in), 0, tid(out_name), k, stride, pad, groups, ACT_PRELU, w_off, s_off, b_off, p_off))
            else:
                w_off = arena.add_f32(wf)
                ops.append(pack_op(OP_CONV_F32, tid(cur_in), 0, tid(out_name), k, stride, pad, groups, ACT_PRELU, w_off, NONE_OFF, b_off, p_off))
            cur_in = out_name
            i += 3
        elif n.op_type == "BatchNormalization":
            bna = attr_map(n)
            gamma = inits[n.input[1]]
            beta = inits[n.input[2]]
            mean = inits[n.input[3]]
            var = inits[n.input[4]]
            eps = bna.get("epsilon", 1e-5)
            scale = (gamma / np.sqrt(var + eps)).astype(np.float32)
            bias = (beta - mean * scale).astype(np.float32)
            out_name = n.output[0]
            shapes[out_name] = shapes[cur_in]
            s_off = arena.add_f32(scale)
            b_off = arena.add_f32(bias)
            ops.append(pack_op(OP_BN_F32, tid(cur_in), 0, tid(out_name), 0, 0, 0, 0, 0, NONE_OFF, s_off, b_off))
            cur_in = out_name
            i += 1
        elif n.op_type in ("Dropout", "Flatten"):
            i += 1
        elif n.op_type == "Gemm":
            w = inits[n.input[1]]
            b = inits[n.input[2]]
            assert i + 1 < len(nodes) and nodes[i + 1].op_type == "BatchNormalization"
            bn = nodes[i + 1]
            bna = attr_map(bn)
            gamma = inits[bn.input[1]]
            beta = inits[bn.input[2]]
            mean = inits[bn.input[3]]
            var = inits[bn.input[4]]
            eps = bna.get("epsilon", 1e-5)
            scale = gamma / np.sqrt(var + eps)
            wf = (w * scale[:, None]).astype(np.float32)
            bf = ((b - mean) * scale + beta).astype(np.float32)
            out_name = bn.output[0]
            shapes[out_name] = (wf.shape[0], 1, 1)
            w_off, s_off = arena.add_q8(wf)
            b_off = arena.add_f32(bf)
            ops.append(pack_op(OP_GEMM_Q8, tid(cur_in), 0, tid(out_name), 0, 0, 0, 0, 0, w_off, s_off, b_off))
            cur_in = out_name
            i += 2
        else:
            raise RuntimeError(f"Unsupported SFace op: {n.op_type} at index {i}")

    return tensors, ops, bytes(arena.buf), tid(cur_in)


def export_bundle(yunet_path: pathlib.Path, sface_path: pathlib.Path, out_path: pathlib.Path) -> None:
    yn_t, yn_ops, yn_w, yn_outs = compile_yunet(yunet_path)
    sf_t, sf_ops, sf_w, sf_out = compile_sface(sface_path)
    print(f"YuNet: tensors={len(yn_t)} ops={len(yn_ops)} weights={len(yn_w):,}B")
    print(f"SFace: tensors={len(sf_t)} ops={len(sf_ops)} weights={len(sf_w):,}B")

    buf = bytearray()
    header = struct.pack(
        "<8sIIIIIII7I",
        b"FACEV1\x00\x00",
        1,
        len(yn_t),
        len(yn_ops),
        len(yn_w),
        len(sf_t),
        len(sf_ops),
        len(sf_w),
        0, 0, 0, 0, 0, 0, 0,
    )
    assert len(header) == 64
    buf.extend(header)
    buf.extend(struct.pack("<13I", *yn_outs, sf_out))
    pad64(buf)
    for c, h, w in yn_t:
        buf.extend(struct.pack("<4I", c, h, w, 0))
    pad64(buf)
    for op in yn_ops:
        buf.extend(op)
    pad64(buf)
    buf.extend(yn_w)
    pad64(buf)
    for c, h, w in sf_t:
        buf.extend(struct.pack("<4I", c, h, w, 0))
    pad64(buf)
    for op in sf_ops:
        buf.extend(op)
    pad64(buf)
    buf.extend(sf_w)
    pad64(buf)

    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_bytes(buf)
    digest = hashlib.sha256(buf).hexdigest()
    print(f"Wrote {out_path} ({len(buf):,} bytes, {len(buf)/1048576:.2f} MiB)")
    print(f"SHA-256: {digest}")


def umeyama_similarity(src: np.ndarray, dst: np.ndarray) -> np.ndarray:
    """2D similarity matrix M (2x3) mapping src (5,2) -> dst (5,2)."""
    sm = src.mean(axis=0)
    dm = dst.mean(axis=0)
    sc = src - sm
    dc = dst - dm
    cov = (dc.T @ sc) / src.shape[0]
    u, s, vt = np.linalg.svd(cov)
    d = np.ones(2)
    if np.linalg.det(u) * np.linalg.det(vt) < 0:
        d[1] = -1.0
    R = u @ np.diag(d) @ vt
    var_s = np.mean(np.sum(sc ** 2, axis=1))
    scale = np.sum(s * d) / var_s
    t = dm - scale * (R @ sm)
    M = np.zeros((2, 3), dtype=np.float64)
    M[:, :2] = scale * R
    M[:, 2] = t
    return M


def warp_affine_bilinear(img_bgr: np.ndarray, M: np.ndarray, out_w: int = 112, out_h: int = 112) -> np.ndarray:
    A = M[:, :2]
    b = M[:, 2]
    Ainv = np.linalg.inv(A)
    h, w, _ = img_bgr.shape
    out = np.zeros((out_h, out_w, 3), dtype=np.float32)
    for y in range(out_h):
        for x in range(out_w):
            src = Ainv @ (np.array([x, y], dtype=np.float64) - b)
            sx, sy = src[0], src[1]
            if sx < 0 or sy < 0 or sx >= w - 1 or sy >= h - 1:
                continue
            x0, y0 = int(sx), int(sy)
            fx, fy = sx - x0, sy - y0
            p00 = img_bgr[y0, x0]
            p10 = img_bgr[y0, x0 + 1]
            p01 = img_bgr[y0 + 1, x0]
            p11 = img_bgr[y0 + 1, x0 + 1]
            out[y, x] = (
                p00 * (1 - fx) * (1 - fy)
                + p10 * fx * (1 - fy)
                + p01 * (1 - fx) * fy
                + p11 * fx * fy
            )
    return out


def decode_yunet(outputs, img_w: int, img_h: int, scale: float, ox: int, oy: int, score_th: float = 0.6):
    cls8, cls16, cls32, obj8, obj16, obj32, bb8, bb16, bb32, kp8, kp16, kp32 = outputs
    dets = []
    for stride, cls, obj, bb, kp in (
        (8, cls8, obj8, bb8, kp8),
        (16, cls16, obj16, bb16, kp16),
        (32, cls32, obj32, bb32, kp32),
    ):
        cols = 640 // stride
        rows = 640 // stride
        cls = np.clip(cls.reshape(rows, cols), 0.0, 1.0)
        obj = np.clip(obj.reshape(rows, cols), 0.0, 1.0)
        scores = np.sqrt(cls * obj)
        bb = bb.reshape(rows, cols, 4)
        kp = kp.reshape(rows, cols, 10)
        ys, xs = np.where(scores >= score_th)
        for r, c in zip(ys, xs):
            dx, dy, dw, dh = bb[r, c]
            cx = (c + dx) * stride
            cy = (r + dy) * stride
            bw = np.exp(dw) * stride
            bh = np.exp(dh) * stride
            x1 = (cx - bw / 2 - ox) / scale
            y1 = (cy - bh / 2 - oy) / scale
            rw = bw / scale
            rh = bh / scale
            lms = np.zeros((5, 2), dtype=np.float64)
            for k in range(5):
                lms[k, 0] = ((c + kp[r, c, 2 * k]) * stride - ox) / scale
                lms[k, 1] = ((r + kp[r, c, 2 * k + 1]) * stride - oy) / scale
            dets.append((float(scores[r, c]), x1, y1, rw, rh, lms))
    dets.sort(key=lambda d: -d[0])
    keep = []
    for d in dets:
        ok = True
        for k in keep:
            ix1 = max(d[1], k[1])
            iy1 = max(d[2], k[2])
            ix2 = min(d[1] + d[3], k[1] + k[3])
            iy2 = min(d[2] + d[4], k[2] + k[4])
            inter = max(0.0, ix2 - ix1) * max(0.0, iy2 - iy1)
            union = d[3] * d[4] + k[3] * k[4] - inter
            if union > 0 and inter / union > 0.3:
                ok = False
                break
        if ok:
            keep.append(d)
    return keep


def box_iou(a, b) -> float:
    ax1, ay1, aw, ah = a
    bx1, by1, bw, bh = b
    ix1, iy1 = max(ax1, bx1), max(ay1, by1)
    ix2, iy2 = min(ax1 + aw, bx1 + bw), min(ay1 + ah, by1 + bh)
    inter = max(0.0, ix2 - ix1) * max(0.0, iy2 - iy1)
    union = aw * ah + bw * bh - inter
    return inter / union if union > 0 else 0.0


def verify(yunet_path: pathlib.Path, sface_path: pathlib.Path, bundle_path: pathlib.Path,
           binary_path: pathlib.Path, images: list[pathlib.Path]) -> None:
    yn_sess = ort.InferenceSession(str(yunet_path))
    sf_sess = ort.InferenceSession(str(sface_path))

    for img_path in images:
        pil = Image.open(img_path).convert("RGB")
        rgb = np.array(pil, dtype=np.float32)
        bgr = rgb[:, :, ::-1]
        ih, iw, _ = bgr.shape
        scale = min(640.0 / iw, 640.0 / ih)
        nw, nh = int(round(iw * scale)), int(round(ih * scale))
        ox, oy = (640 - nw) // 2, (640 - nh) // 2
        resized_rgb = np.array(pil.resize((nw, nh), Image.BILINEAR), dtype=np.float32)
        canvas = np.zeros((640, 640, 3), dtype=np.float32)
        canvas[oy:oy + nh, ox:ox + nw] = resized_rgb[:, :, ::-1]
        yn_in = np.transpose(canvas, (2, 0, 1))[None, ...]
        yn_outs = yn_sess.run(None, {"input": yn_in})
        ort_dets = decode_yunet(yn_outs, iw, ih, scale, ox, oy)
        ort_dets = [d for d in ort_dets if d[3] / iw >= 0.03 and d[4] / ih >= 0.03]

        raw = img_path.read_bytes()
        proc = subprocess.run([str(binary_path), str(bundle_path)], input=raw, capture_output=True, check=True)
        out_bytes = proc.stdout
        assert len(out_bytes) <= 65536, f"stdout too large: {len(out_bytes)}"
        c_faces = json.loads(out_bytes.decode("utf-8"))
        assert isinstance(c_faces, list) and len(c_faces) <= 32

        print(f"\nImage: {img_path.name} (ort_faces={len(ort_dets)}, c_faces={len(c_faces)}, stdout={len(out_bytes)}B)")
        assert len(ort_dets) == len(c_faces), f"Face count mismatch: ort={len(ort_dets)} c={len(c_faces)}"
        for idx, od in enumerate(ort_dets):
            score, x1, y1, w, h, lms = od
            ob = (max(0.0, x1) / iw, max(0.0, y1) / ih, min(w, iw - max(0.0, x1)) / iw, min(h, ih - max(0.0, y1)) / ih)
            M = umeyama_similarity(lms, SFACE_REF)
            aligned = warp_affine_bilinear(bgr, M, 112, 112)
            sf_in = np.transpose(aligned, (2, 0, 1))[None, ...]
            ovec = sf_sess.run(None, {"data": sf_in})[0].reshape(-1).astype(np.float64)
            ovec /= np.linalg.norm(ovec)

            # Match to best C face by IoU
            best = max(c_faces, key=lambda cf: box_iou(ob, (cf["x"], cf["y"], cf["w"], cf["h"])))
            iou = box_iou(ob, (best["x"], best["y"], best["w"], best["h"]))
            cvec = np.array(best["embedding"], dtype=np.float64)
            cvec /= np.linalg.norm(cvec)
            cos = float(np.dot(ovec, cvec))
            print(f"  face {idx}: ort_score={score:.3f} c_score={best['quality']:.3f} IoU={iou:.4f} emb_cos={cos:.5f}")
            assert iou >= 0.90, f"Low IoU: {iou:.4f}"
            assert cos >= 0.985, f"Low embedding cosine: {cos:.5f}"

    print("\nPASS: all face detections and embeddings match ONNX Runtime FP32!")


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--yunet", type=pathlib.Path, required=True)
    ap.add_argument("--sface", type=pathlib.Path, required=True)
    ap.add_argument("--out", type=pathlib.Path, default=pathlib.Path("face-yunet-sface-q8.bin"))
    ap.add_argument("--skip-export", action="store_true")
    ap.add_argument("--verify", nargs="+", metavar=("BINARY", "IMAGE"))
    args = ap.parse_args()

    if not args.skip_export:
        export_bundle(args.yunet, args.sface, args.out)
    if args.verify:
        verify(args.yunet, args.sface, args.out, pathlib.Path(args.verify[0]), [pathlib.Path(p) for p in args.verify[1:]])


if __name__ == "__main__":
    main()
