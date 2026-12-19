#define _POSIX_C_SOURCE 200809L

#include <errno.h>
#include <fcntl.h>
#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>

#if defined(__ARM_FEATURE_DOTPROD)
#include <arm_neon.h>
#endif

#define STBI_ONLY_JPEG
#define STBI_NO_STDIO
#define STBI_MAX_DIMENSIONS 4096
#define STB_IMAGE_IMPLEMENTATION
#include "../siglip2-tagger/stb_image.h"

#define MAX_JPEG_BYTES (4u * 1024u * 1024u)
#define MAX_FACES 32
#define NONE_OFF 0xFFFFFFFFu
#define ALIGN64(x) (((size_t)(x) + 63u) & ~(size_t)63u)

#define OP_CONV_F32 1
#define OP_CONV_Q8 2
#define OP_MAXPOOL2X2 3
#define OP_UPSAMPLE2X 4
#define OP_ADD 5
#define OP_BN_F32 6
#define OP_GEMM_Q8 7

#define ACT_NONE 0
#define ACT_RELU 1
#define ACT_PRELU 2

typedef struct {
    char magic[8];
    uint32_t version;
    uint32_t yn_num_tensors;
    uint32_t yn_num_ops;
    uint32_t yn_weights_bytes;
    uint32_t sf_num_tensors;
    uint32_t sf_num_ops;
    uint32_t sf_weights_bytes;
    uint32_t reserved[7];
} FaceHeader;

_Static_assert(sizeof(FaceHeader) == 64, "FaceHeader must be 64 bytes");

typedef struct {
    uint32_t c, h, w, pad;
} TensorDesc;

typedef struct {
    uint32_t kind;
    uint32_t in0, in1, out;
    uint32_t k, stride, pad, groups;
    uint32_t act;
    uint32_t w_off, s_off, b_off, p_off;
    uint32_t r0, r1, r2;
} OpDesc;

_Static_assert(sizeof(OpDesc) == 64, "OpDesc must be 64 bytes");

typedef struct {
    FaceHeader h;
    uint32_t yn_outs[12];
    uint32_t sf_out;
    const TensorDesc *yn_t;
    const OpDesc *yn_ops;
    const uint8_t *yn_w;
    const TensorDesc *sf_t;
    const OpDesc *sf_ops;
    const uint8_t *sf_w;
    const uint8_t *base;
    size_t file_size;
} FaceModel;

static int map_bytes(const uint8_t *base, size_t total, size_t *off, size_t bytes, const void **out) {
    size_t start = ALIGN64(*off);
    if (start > total || bytes > total - start) return -1;
    *out = base + start;
    *off = ALIGN64(start + bytes);
    return 0;
}

static int load_model(const char *path, FaceModel *m) {
    memset(m, 0, sizeof(*m));
    int fd = open(path, O_RDONLY);
    if (fd < 0) return -1;
    struct stat st;
    if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode) || st.st_size < (off_t)sizeof(FaceHeader)) {
        close(fd);
        return -1;
    }
    size_t fsize = (size_t)st.st_size;
    void *ptr = mmap(NULL, fsize, PROT_READ, MAP_PRIVATE, fd, 0);
    close(fd);
    if (ptr == MAP_FAILED) return -1;
    m->base = (const uint8_t *)ptr;
    m->file_size = fsize;
    memcpy(&m->h, ptr, sizeof(FaceHeader));
    if (memcmp(m->h.magic, "FACEV1\0\0", 8) != 0 || m->h.version != 1) return -1;
    if (m->h.yn_num_tensors == 0 || m->h.sf_num_tensors == 0 || m->h.yn_num_ops == 0 || m->h.sf_num_ops == 0) return -1;
    if (m->h.yn_num_tensors > 1024 || m->h.sf_num_tensors > 1024) return -1;

    size_t off = ALIGN64(sizeof(FaceHeader));
    const void *p = NULL;
    if (map_bytes(m->base, fsize, &off, 13u * sizeof(uint32_t), &p) != 0) return -1;
    memcpy(m->yn_outs, p, 12u * sizeof(uint32_t));
    memcpy(&m->sf_out, (const uint32_t *)p + 12, sizeof(uint32_t));

    if (map_bytes(m->base, fsize, &off, (size_t)m->h.yn_num_tensors * sizeof(TensorDesc), &p) != 0) return -1;
    m->yn_t = (const TensorDesc *)p;
    if (map_bytes(m->base, fsize, &off, (size_t)m->h.yn_num_ops * sizeof(OpDesc), &p) != 0) return -1;
    m->yn_ops = (const OpDesc *)p;
    if (map_bytes(m->base, fsize, &off, m->h.yn_weights_bytes, &p) != 0) return -1;
    m->yn_w = (const uint8_t *)p;

    if (map_bytes(m->base, fsize, &off, (size_t)m->h.sf_num_tensors * sizeof(TensorDesc), &p) != 0) return -1;
    m->sf_t = (const TensorDesc *)p;
    if (map_bytes(m->base, fsize, &off, (size_t)m->h.sf_num_ops * sizeof(OpDesc), &p) != 0) return -1;
    m->sf_ops = (const OpDesc *)p;
    if (map_bytes(m->base, fsize, &off, m->h.sf_weights_bytes, &p) != 0) return -1;
    m->sf_w = (const uint8_t *)p;

    return off == fsize ? 0 : -1;
}

static void free_model(FaceModel *m) {
    if (m->base && m->file_size > 0) munmap((void *)m->base, m->file_size);
    memset(m, 0, sizeof(*m));
}

static uint8_t *read_stdin_all(size_t *out_len) {
    size_t cap = 64u * 1024u, len = 0;
    uint8_t *buf = (uint8_t *)malloc(cap);
    if (!buf) return NULL;
    for (;;) {
        if (len == cap) {
            if (cap >= MAX_JPEG_BYTES) {
                uint8_t extra;
                ssize_t n = read(STDIN_FILENO, &extra, 1);
                if (n > 0) { free(buf); return NULL; }
                if (n < 0 && errno == EINTR) continue;
                break;
            }
            size_t next = cap * 2u;
            if (next > MAX_JPEG_BYTES) next = MAX_JPEG_BYTES;
            uint8_t *nb = (uint8_t *)realloc(buf, next);
            if (!nb) { free(buf); return NULL; }
            buf = nb;
            cap = next;
        }
        ssize_t n = read(STDIN_FILENO, buf + len, cap - len);
        if (n > 0) len += (size_t)n;
        else if (n == 0) break;
        else if (errno != EINTR) { free(buf); return NULL; }
    }
    if (len == 0) { free(buf); return NULL; }
    *out_len = len;
    return buf;
}

static inline int32_t dot_i8(const int8_t *a, const int8_t *b, int k) {
#if defined(__ARM_FEATURE_DOTPROD)
    int32x4_t acc0 = vdupq_n_s32(0);
    int32x4_t acc1 = vdupq_n_s32(0);
    int i = 0;
    for (; i + 32 <= k; i += 32) {
        acc0 = vdotq_s32(acc0, vld1q_s8(a + i), vld1q_s8(b + i));
        acc1 = vdotq_s32(acc1, vld1q_s8(a + i + 16), vld1q_s8(b + i + 16));
    }
    for (; i + 16 <= k; i += 16) {
        acc0 = vdotq_s32(acc0, vld1q_s8(a + i), vld1q_s8(b + i));
    }
    int32_t sum = vaddvq_s32(vaddq_s32(acc0, acc1));
    for (; i < k; i++) sum += (int32_t)a[i] * (int32_t)b[i];
    return sum;
#else
    int32_t sum = 0;
    for (int i = 0; i < k; i++) sum += (int32_t)a[i] * (int32_t)b[i];
    return sum;
#endif
}

static inline float apply_act(float v, uint32_t act, const float *prelu, int c) {
    if (act == ACT_RELU) return v > 0.0f ? v : 0.0f;
    if (act == ACT_PRELU) return v >= 0.0f ? v : v * prelu[c];
    return v;
}

static void run_conv_f32(const float *in, const TensorDesc *it,
                         float *out, const TensorDesc *ot,
                         const float *w, const float *b, const float *prelu,
                         const OpDesc *op) {
    int ic = (int)it->c, ih = (int)it->h, iw = (int)it->w;
    int oc = (int)ot->c, oh = (int)ot->h, ow = (int)ot->w;
    int k = (int)op->k, s = (int)op->stride, p = (int)op->pad, g = (int)op->groups;
    int icg = ic / g, ocg = oc / g;

    for (int c = 0; c < oc; c++) {
        int grp = c / ocg;
        int c_in_start = grp * icg;
        float bias = b ? b[c] : 0.0f;
        float *oplane = out + (size_t)c * (size_t)(oh * ow);
        const float *woc = w + (size_t)c * (size_t)(icg * k * k);

        for (int oy = 0; oy < oh; oy++) {
            for (int ox = 0; ox < ow; ox++) {
                float sum = bias;
                for (int ci = 0; ci < icg; ci++) {
                    const float *iplane = in + (size_t)(c_in_start + ci) * (size_t)(ih * iw);
                    const float *wk = woc + (size_t)ci * (size_t)(k * k);
                    for (int ky = 0; ky < k; ky++) {
                        int iy = oy * s - p + ky;
                        if ((unsigned)iy >= (unsigned)ih) continue;
                        const float *irow = iplane + (size_t)iy * (size_t)iw;
                        const float *wkrow = wk + (size_t)ky * (size_t)k;
                        for (int kx = 0; kx < k; kx++) {
                            int ix = ox * s - p + kx;
                            if ((unsigned)ix >= (unsigned)iw) continue;
                            sum += irow[ix] * wkrow[kx];
                        }
                    }
                }
                oplane[oy * ow + ox] = apply_act(sum, op->act, prelu, c);
            }
        }
    }
}

static int run_conv1x1_q8(const float *in, const TensorDesc *it,
                          float *out, const TensorDesc *ot,
                          const int8_t *w, const float *ws, const float *b,
                          const float *prelu, uint32_t act) {
    int ic = (int)it->c, hw = (int)(it->h * it->w);
    int oc = (int)ot->c;
    /* Quantize each spatial pixel vector across channels to int8. */
    int8_t *aq = (int8_t *)malloc((size_t)hw * (size_t)ic);
    float *as = (float *)malloc((size_t)hw * sizeof(float));
    if (!aq || !as) { free(aq); free(as); return -1; }
    for (int i = 0; i < hw; i++) {
        float maxabs = 0.0f;
        for (int c = 0; c < ic; c++) {
            float v = fabsf(in[(size_t)c * (size_t)hw + (size_t)i]);
            if (v > maxabs) maxabs = v;
        }
        int8_t *qrow = aq + (size_t)i * (size_t)ic;
        if (maxabs == 0.0f) {
            as[i] = 0.0f;
            memset(qrow, 0, (size_t)ic);
            continue;
        }
        as[i] = maxabs / 127.0f;
        float inv = 127.0f / maxabs;
        for (int c = 0; c < ic; c++) {
            int iv = (int)lrintf(in[(size_t)c * (size_t)hw + (size_t)i] * inv);
            if (iv > 127) iv = 127;
            if (iv < -127) iv = -127;
            qrow[c] = (int8_t)iv;
        }
    }
    for (int o = 0; o < oc; o++) {
        const int8_t *wrow = w + (size_t)o * (size_t)ic;
        float wsc = ws[o];
        float bias = b ? b[o] : 0.0f;
        float *oplane = out + (size_t)o * (size_t)hw;
        for (int i = 0; i < hw; i++) {
            int32_t acc = dot_i8(aq + (size_t)i * (size_t)ic, wrow, ic);
            float val = (float)acc * as[i] * wsc + bias;
            oplane[i] = apply_act(val, act, prelu, o);
        }
    }
    free(aq);
    free(as);
    return 0;
}

static int run_gemm_q8(const float *in, int in_len, float *out, int out_len,
                       const int8_t *w, const float *ws, const float *b) {
    int8_t *aq = (int8_t *)malloc((size_t)in_len);
    if (!aq) return -1;
    float maxabs = 0.0f;
    for (int i = 0; i < in_len; i++) {
        float v = fabsf(in[i]);
        if (v > maxabs) maxabs = v;
    }
    float as = maxabs / 127.0f;
    if (maxabs == 0.0f) {
        memset(aq, 0, (size_t)in_len);
    } else {
        float inv = 127.0f / maxabs;
        for (int i = 0; i < in_len; i++) {
            int iv = (int)lrintf(in[i] * inv);
            if (iv > 127) iv = 127;
            if (iv < -127) iv = -127;
            aq[i] = (int8_t)iv;
        }
    }
    for (int o = 0; o < out_len; o++) {
        int32_t acc = dot_i8(aq, w + (size_t)o * (size_t)in_len, in_len);
        out[o] = (float)acc * as * ws[o] + (b ? b[o] : 0.0f);
    }
    free(aq);
    return 0;
}

static int run_graph(const TensorDesc *td, uint32_t nt, const OpDesc *ops, uint32_t nops,
                     const uint8_t *weights, float *input_buf, float **bufs_out) {
    float **bufs = (float **)calloc(nt, sizeof(float *));
    if (!bufs) return -1;
    bufs[0] = input_buf;
    for (uint32_t i = 0; i < nops; i++) {
        const OpDesc *op = &ops[i];
        const TensorDesc *ot = &td[op->out];
        size_t osize = (size_t)ot->c * (size_t)ot->h * (size_t)ot->w;
        float *out = (float *)malloc(osize * sizeof(float));
        if (!out) {
            for (uint32_t j = 1; j < nt; j++) free(bufs[j]);
            free(bufs);
            return -1;
        }
        bufs[op->out] = out;
        const TensorDesc *it = &td[op->in0];
        const float *in0 = bufs[op->in0];
        const float *b = op->b_off != NONE_OFF ? (const float *)(weights + op->b_off) : NULL;
        const float *prelu = op->p_off != NONE_OFF ? (const float *)(weights + op->p_off) : NULL;

        switch (op->kind) {
        case OP_CONV_F32:
            run_conv_f32(in0, it, out, ot, (const float *)(weights + op->w_off), b, prelu, op);
            break;
        case OP_CONV_Q8:
            if (run_conv1x1_q8(in0, it, out, ot, (const int8_t *)(weights + op->w_off),
                               (const float *)(weights + op->s_off), b, prelu, op->act) != 0) {
                for (uint32_t j = 1; j < nt; j++) free(bufs[j]);
                free(bufs);
                return -1;
            }
            break;
        case OP_MAXPOOL2X2: {
            int c = (int)it->c, ih = (int)it->h, iw = (int)it->w;
            int oh = (int)ot->h, ow = (int)ot->w;
            for (int ch = 0; ch < c; ch++) {
                const float *ip = in0 + (size_t)ch * (size_t)(ih * iw);
                float *optr = out + (size_t)ch * (size_t)(oh * ow);
                for (int y = 0; y < oh; y++) {
                    for (int x = 0; x < ow; x++) {
                        float a = ip[(y * 2) * iw + x * 2];
                        float bb = ip[(y * 2) * iw + x * 2 + 1];
                        float cc = ip[(y * 2 + 1) * iw + x * 2];
                        float d = ip[(y * 2 + 1) * iw + x * 2 + 1];
                        float mx = a > bb ? a : bb;
                        if (cc > mx) mx = cc;
                        if (d > mx) mx = d;
                        optr[y * ow + x] = mx;
                    }
                }
            }
            break;
        }
        case OP_UPSAMPLE2X: {
            int c = (int)it->c, ih = (int)it->h, iw = (int)it->w;
            int oh = (int)ot->h, ow = (int)ot->w;
            for (int ch = 0; ch < c; ch++) {
                const float *ip = in0 + (size_t)ch * (size_t)(ih * iw);
                float *optr = out + (size_t)ch * (size_t)(oh * ow);
                for (int y = 0; y < oh; y++) {
                    int sy = y / 2;
                    for (int x = 0; x < ow; x++) {
                        optr[y * ow + x] = ip[sy * iw + (x / 2)];
                    }
                }
            }
            break;
        }
        case OP_ADD: {
            const float *in1 = bufs[op->in1];
            for (size_t k = 0; k < osize; k++) out[k] = in0[k] + in1[k];
            break;
        }
        case OP_BN_F32: {
            const float *sc = (const float *)(weights + op->s_off);
            int hw = (int)(it->h * it->w);
            for (int ch = 0; ch < (int)it->c; ch++) {
                const float *ip = in0 + (size_t)ch * (size_t)hw;
                float *optr = out + (size_t)ch * (size_t)hw;
                float s = sc[ch], bv = b[ch];
                for (int k = 0; k < hw; k++) optr[k] = ip[k] * s + bv;
            }
            break;
        }
        case OP_GEMM_Q8: {
            int in_len = (int)(it->c * it->h * it->w);
            if (run_gemm_q8(in0, in_len, out, (int)ot->c,
                            (const int8_t *)(weights + op->w_off),
                            (const float *)(weights + op->s_off), b) != 0) {
                for (uint32_t j = 1; j < nt; j++) free(bufs[j]);
                free(bufs);
                return -1;
            }
            break;
        }
        default:
            for (uint32_t j = 1; j < nt; j++) free(bufs[j]);
            free(bufs);
            return -1;
        }
    }
    *bufs_out = (float *)bufs;
    return 0;
}

/* Pillow-matching separable bilinear resize -> letterboxed 640x640 BGR CHW. */
static int letterbox_bgr_chw(const uint8_t *rgb, int sw, int sh, float *dst, float *out_scale, int *out_ox, int *out_oy) {
    float scale = 640.0f / (float)sw;
    float sh_s = 640.0f / (float)sh;
    if (sh_s < scale) scale = sh_s;
    int nw = (int)lrintf((float)sw * scale);
    int nh = (int)lrintf((float)sh * scale);
    if (nw < 1) nw = 1;
    if (nh < 1) nh = 1;
    if (nw > 640) nw = 640;
    if (nh > 640) nh = 640;
    int ox = (640 - nw) / 2;
    int oy = (640 - nh) / 2;
    *out_scale = scale;
    *out_ox = ox;
    *out_oy = oy;

    memset(dst, 0, 3u * 640u * 640u * sizeof(float));
    /* Simple bilinear resize into BGR CHW. */
    for (int y = 0; y < nh; y++) {
        float fy = ((float)y + 0.5f) * ((float)sh / (float)nh) - 0.5f;
        if (fy < 0.0f) fy = 0.0f;
        if (fy > (float)(sh - 1)) fy = (float)(sh - 1);
        int y0 = (int)fy, y1 = y0 + 1 < sh ? y0 + 1 : y0;
        float wy = fy - (float)y0;
        for (int x = 0; x < nw; x++) {
            float fx = ((float)x + 0.5f) * ((float)sw / (float)nw) - 0.5f;
            if (fx < 0.0f) fx = 0.0f;
            if (fx > (float)(sw - 1)) fx = (float)(sw - 1);
            int x0 = (int)fx, x1 = x0 + 1 < sw ? x0 + 1 : x0;
            float wx = fx - (float)x0;
            for (int ch = 0; ch < 3; ch++) {
                int src_c = 2 - ch; /* RGB -> BGR */
                float p00 = rgb[((size_t)y0 * sw + x0) * 3u + src_c];
                float p10 = rgb[((size_t)y0 * sw + x1) * 3u + src_c];
                float p01 = rgb[((size_t)y1 * sw + x0) * 3u + src_c];
                float p11 = rgb[((size_t)y1 * sw + x1) * 3u + src_c];
                float v = (p00 * (1.0f - wx) + p10 * wx) * (1.0f - wy) +
                          (p01 * (1.0f - wx) + p11 * wx) * wy;
                dst[(size_t)ch * 640u * 640u + (size_t)(oy + y) * 640u + (size_t)(ox + x)] = v;
            }
        }
    }
    return 0;
}

typedef struct {
    float score;
    float x, y, w, h;
    float lms[5][2];
} Det;

static int cmp_det(const void *a, const void *b) {
    const Det *da = (const Det *)a, *db = (const Det *)b;
    if (da->score < db->score) return 1;
    if (da->score > db->score) return -1;
    return 0;
}

static inline float sigmoidf_clamped(float x) {
    float s = 1.0f / (1.0f + expf(-x));
    if (s < 0.0f) return 0.0f;
    if (s > 1.0f) return 1.0f;
    return s;
}

static int decode_yunet(float **bufs, const FaceModel *m, int iw, int ih,
                        float scale, int ox, int oy, Det *out_dets) {
    int strides[3] = {8, 16, 32};
    Det cands[512];
    int nc = 0;

    for (int si = 0; si < 3; si++) {
        int stride = strides[si];
        int rows = 640 / stride, cols = 640 / stride;
        int hw = rows * cols;
        const float *cls = bufs[m->yn_outs[si]];
        const float *obj = bufs[m->yn_outs[3 + si]];
        const float *bb = bufs[m->yn_outs[6 + si]];
        const float *kp = bufs[m->yn_outs[9 + si]];

        for (int r = 0; r < rows; r++) {
            for (int c = 0; c < cols; c++) {
                int idx = r * cols + c;
                float cv = sigmoidf_clamped(cls[idx]);
                float ov = sigmoidf_clamped(obj[idx]);
                float sc = sqrtf(cv * ov);
                if (sc < 0.6f) continue;
                float dx = bb[0 * hw + idx];
                float dy = bb[1 * hw + idx];
                float dw = bb[2 * hw + idx];
                float dh = bb[3 * hw + idx];
                float cx = ((float)c + dx) * (float)stride;
                float cy = ((float)r + dy) * (float)stride;
                float bw = expf(dw) * (float)stride;
                float bh = expf(dh) * (float)stride;
                if (nc >= 512) continue;
                Det *d = &cands[nc++];
                d->score = sc;
                d->x = (cx - bw * 0.5f - (float)ox) / scale;
                d->y = (cy - bh * 0.5f - (float)oy) / scale;
                d->w = bw / scale;
                d->h = bh / scale;
                for (int k = 0; k < 5; k++) {
                    d->lms[k][0] = (((float)c + kp[(2 * k) * hw + idx]) * (float)stride - (float)ox) / scale;
                    d->lms[k][1] = (((float)r + kp[(2 * k + 1) * hw + idx]) * (float)stride - (float)oy) / scale;
                }
            }
        }
    }

    qsort(cands, (size_t)nc, sizeof(Det), cmp_det);
    int kept = 0;
    for (int i = 0; i < nc && kept < MAX_FACES; i++) {
        const Det *d = &cands[i];
        int ok = 1;
        for (int j = 0; j < kept; j++) {
            const Det *k = &out_dets[j];
            float ix1 = d->x > k->x ? d->x : k->x;
            float iy1 = d->y > k->y ? d->y : k->y;
            float ix2 = (d->x + d->w) < (k->x + k->w) ? (d->x + d->w) : (k->x + k->w);
            float iy2 = (d->y + d->h) < (k->y + k->h) ? (d->y + d->h) : (k->y + k->h);
            float iw_i = ix2 - ix1, ih_i = iy2 - iy1;
            if (iw_i > 0.0f && ih_i > 0.0f) {
                float inter = iw_i * ih_i;
                float uni = d->w * d->h + k->w * k->h - inter;
                if (uni > 0.0f && inter / uni > 0.3f) { ok = 0; break; }
            }
        }
        if (ok && d->w / (float)iw >= 0.03f && d->h / (float)ih >= 0.03f) {
            out_dets[kept++] = *d;
        }
    }
    return kept;
}

/* Closed-form 2D similarity transform (Umeyama) from 5 src points -> SFace 112x112 ref points. */
static void warp_aligned_face_norm(const uint8_t *rgb, int sw, int sh,
                                   const float lms[5][2], float *out_chw) {
    static const double ref[5][2] = {
        {38.2946, 51.6963},
        {73.5318, 51.5014},
        {56.0252, 71.7366},
        {41.5493, 92.3655},
        {70.7299, 92.2041},
    };
    double smx = 0, smy = 0, dmx = 0, dmy = 0;
    for (int i = 0; i < 5; i++) {
        smx += lms[i][0]; smy += lms[i][1];
        dmx += ref[i][0]; dmy += ref[i][1];
    }
    smx /= 5.0; smy /= 5.0; dmx /= 5.0; dmy /= 5.0;
    double a = 0, b = 0, var_s = 0;
    for (int i = 0; i < 5; i++) {
        double sx = lms[i][0] - smx, sy = lms[i][1] - smy;
        double dx = ref[i][0] - dmx, dy = ref[i][1] - dmy;
        a += sx * dx + sy * dy;
        b += sx * dy - sy * dx;
        var_s += sx * sx + sy * sy;
    }
    double denom = var_s > 1e-12 ? var_s : 1e-12;
    /* Forward similarity: dst = [m00 -m10; m10 m00] * src + [tx; ty]. */
    double m00 = a / denom;
    double m10 = b / denom;
    double tx = dmx - (m00 * smx - m10 * smy);
    double ty = dmy - (m10 * smx + m00 * smy);
    double det = m00 * m00 + m10 * m10;
    double idet = det > 1e-12 ? 1.0 / det : 0.0;

    for (int y = 0; y < 112; y++) {
        for (int x = 0; x < 112; x++) {
            double ux = (double)x - tx;
            double uy = (double)y - ty;
            double sx = (m00 * ux + m10 * uy) * idet;
            double sy = (-m10 * ux + m00 * uy) * idet;
            for (int ch = 0; ch < 3; ch++) {
                float val = 0.0f;
                if (sx >= 0.0 && sy >= 0.0 && sx < (double)(sw - 1) && sy < (double)(sh - 1)) {
                    int x0 = (int)sx, y0 = (int)sy;
                    double fx = sx - (double)x0, fy = sy - (double)y0;
                    int src_c = 2 - ch; /* RGB -> BGR */
                    double p00 = rgb[((size_t)y0 * sw + x0) * 3u + src_c];
                    double p10 = rgb[((size_t)y0 * sw + x0 + 1) * 3u + src_c];
                    double p01 = rgb[((size_t)(y0 + 1) * sw + x0) * 3u + src_c];
                    double p11 = rgb[((size_t)(y0 + 1) * sw + x0 + 1) * 3u + src_c];
                    val = (float)((p00 * (1.0 - fx) + p10 * fx) * (1.0 - fy) +
                                  (p01 * (1.0 - fx) + p11 * fx) * fy);
                }
                /* Inline SFace Sub(127.5) * Mul(0.0078125). */
                out_chw[(size_t)ch * 112u * 112u + (size_t)y * 112u + (size_t)x] = (val - 127.5f) * 0.0078125f;
            }
        }
    }
}

int main(int argc, char **argv) {
    if (argc != 2) {
        fprintf(stderr, "usage: %s <face-model.bin>\n", argc > 0 ? argv[0] : "face-worker");
        return 2;
    }
    FaceModel m;
    if (load_model(argv[1], &m) != 0) {
        fprintf(stderr, "failed to load face model\n");
        free_model(&m);
        return 1;
    }
    size_t jlen = 0;
    uint8_t *jpeg = read_stdin_all(&jlen);
    if (!jpeg) {
        fprintf(stderr, "invalid jpeg input\n");
        free_model(&m);
        return 1;
    }
    int sw = 0, sh = 0, comp = 0;
    stbi_uc *rgb = stbi_load_from_memory(jpeg, (int)jlen, &sw, &sh, &comp, 3);
    free(jpeg);
    if (!rgb || sw <= 0 || sh <= 0) {
        fprintf(stderr, "failed to decode jpeg\n");
        stbi_image_free(rgb);
        free_model(&m);
        return 1;
    }

    float *yn_in = (float *)malloc(3u * 640u * 640u * sizeof(float));
    if (!yn_in) { stbi_image_free(rgb); free_model(&m); return 1; }
    float scale = 1.0f;
    int ox = 0, oy = 0;
    letterbox_bgr_chw(rgb, sw, sh, yn_in, &scale, &ox, &oy);

    float **yn_bufs = NULL;
    if (run_graph(m.yn_t, m.h.yn_num_tensors, m.yn_ops, m.h.yn_num_ops, m.yn_w, yn_in, (float **)&yn_bufs) != 0) {
        fprintf(stderr, "yunet failed\n");
        free(yn_in);
        stbi_image_free(rgb);
        free_model(&m);
        return 1;
    }

    Det dets[MAX_FACES];
    int nfaces = decode_yunet(yn_bufs, &m, sw, sh, scale, ox, oy, dets);
    for (uint32_t j = 1; j < m.h.yn_num_tensors; j++) free(yn_bufs[j]);
    free(yn_bufs);
    free(yn_in);

    float *sf_in = (float *)malloc(3u * 112u * 112u * sizeof(float));
    if (!sf_in) { stbi_image_free(rgb); free_model(&m); return 1; }

    putchar('[');
    for (int i = 0; i < nfaces; i++) {
        Det *d = &dets[i];
        warp_aligned_face_norm(rgb, sw, sh, d->lms, sf_in);
        float **sf_bufs = NULL;
        if (run_graph(m.sf_t, m.h.sf_num_tensors, m.sf_ops, m.h.sf_num_ops, m.sf_w, sf_in, (float **)&sf_bufs) != 0) {
            fprintf(stderr, "sface failed\n");
            free(sf_in);
            stbi_image_free(rgb);
            free_model(&m);
            return 1;
        }
        const float *emb = sf_bufs[m.sf_out];
        double nsq = 0.0;
        for (int k = 0; k < 128; k++) nsq += (double)emb[k] * (double)emb[k];
        float inv = nsq > 1e-12 ? (float)(1.0 / sqrt(nsq)) : 0.0f;

        float bx = d->x < 0.0f ? 0.0f : d->x;
        float by = d->y < 0.0f ? 0.0f : d->y;
        float bw = d->w;
        float bh = d->h;
        if (bx + bw > (float)sw) bw = (float)sw - bx;
        if (by + bh > (float)sh) bh = (float)sh - by;

        if (i > 0) putchar(',');
        printf("{\"x\":%.4f,\"y\":%.4f,\"w\":%.4f,\"h\":%.4f,\"quality\":%.4f,\"embedding\":[",
               bx / (float)sw, by / (float)sh, bw / (float)sw, bh / (float)sh, d->score);
        for (int k = 0; k < 128; k++) {
            if (k > 0) putchar(',');
            printf("%.4f", emb[k] * inv);
        }
        printf("]}");

        for (uint32_t j = 1; j < m.h.sf_num_tensors; j++) free(sf_bufs[j]);
        free(sf_bufs);
    }
    puts("]");
    fflush(stdout);

    free(sf_in);
    stbi_image_free(rgb);
    free_model(&m);
    return 0;
}
