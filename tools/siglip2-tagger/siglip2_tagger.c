#define _POSIX_C_SOURCE 200809L

#include <errno.h>
#include <fcntl.h>
#include <math.h>
#include <pthread.h>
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
#include "stb_image.h"

#ifndef DEFAULT_THREADS
#define DEFAULT_THREADS 2
#endif

#define MAX_JPEG_BYTES (4u * 1024u * 1024u)
#define MAX_LABELS 256
#define MAX_EMIT_LABELS 16
#define LABEL_SLOT 32
#define ALIGN64(x) (((size_t)(x) + 63u) & ~(size_t)63u)

typedef struct {
    char magic[8];
    uint32_t version;
    uint32_t image_size;
    uint32_t patch_size;
    uint32_t num_patches;
    uint32_t hidden_size;
    uint32_t intermediate_size;
    uint32_t num_layers;
    uint32_t num_heads;
    uint32_t num_labels;
    float logit_scale_exp;
    float logit_bias;
    uint32_t reserved[3];
} ModelHeader;

_Static_assert(sizeof(ModelHeader) == 64, "ModelHeader must be exactly 64 bytes");

typedef struct {
    const int8_t *w;
    const float *scale;
    const float *bias;
    uint32_t out_dim;
    uint32_t in_dim;
} Q8Linear;

typedef struct {
    const float *ln1_w, *ln1_b;
    Q8Linear q, k, v, out;
    const float *ln2_w, *ln2_b;
    Q8Linear fc1, fc2;
} LayerWeights;

typedef struct {
    ModelHeader h;
    const char *labels;
    const float *text_embeds;
    Q8Linear patch_emb;
    const float *pos_emb;
    LayerWeights *layers;
    const float *post_ln_w, *post_ln_b;
    const float *probe;
    Q8Linear head_in;
    Q8Linear head_out;
    const float *head_ln_w, *head_ln_b;
    Q8Linear head_fc1, head_fc2;
    const uint8_t *base;
    size_t file_size;
} Model;

static int map_cursor_bytes(const uint8_t *base, size_t total, size_t *off, size_t bytes, const void **out) {
    size_t start = ALIGN64(*off);
    if (start > total || bytes > total - start) {
        return -1;
    }
    *out = base + start;
    *off = ALIGN64(start + bytes);
    return 0;
}

static int map_f32(const uint8_t *base, size_t total, size_t *off, size_t count, const float **out) {
    if (count > SIZE_MAX / sizeof(float)) return -1;
    const void *p = NULL;
    if (map_cursor_bytes(base, total, off, count * sizeof(float), &p) != 0) return -1;
    *out = (const float *)p;
    return 0;
}

static int map_q8(const uint8_t *base, size_t total, size_t *off,
                  uint32_t out_dim, uint32_t in_dim, int has_bias, Q8Linear *lin) {
    size_t w_count = (size_t)out_dim * (size_t)in_dim;
    const void *wp = NULL;
    if (map_cursor_bytes(base, total, off, w_count, &wp) != 0) return -1;
    lin->w = (const int8_t *)wp;
    if (map_f32(base, total, off, out_dim, &lin->scale) != 0) return -1;
    lin->bias = NULL;
    if (has_bias && map_f32(base, total, off, out_dim, &lin->bias) != 0) return -1;
    lin->out_dim = out_dim;
    lin->in_dim = in_dim;
    return 0;
}

static int load_model(const char *path, Model *m) {
    memset(m, 0, sizeof(*m));
    int fd = open(path, O_RDONLY);
    if (fd < 0) return -1;
    struct stat st;
    if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode) || st.st_size < (off_t)sizeof(ModelHeader)) {
        close(fd);
        return -1;
    }
    size_t fsize = (size_t)st.st_size;
    void *ptr = mmap(NULL, fsize, PROT_READ, MAP_PRIVATE, fd, 0);
    close(fd);
    if (ptr == MAP_FAILED) return -1;

    const uint8_t *base = (const uint8_t *)ptr;
    m->base = base;
    m->file_size = fsize;
    memcpy(&m->h, base, sizeof(ModelHeader));

    if (memcmp(m->h.magic, "SGLP2Q8", 8) != 0 || m->h.version != 1) return -1;
    uint32_t img = m->h.image_size, patch = m->h.patch_size;
    uint32_t np = m->h.num_patches, D = m->h.hidden_size, F = m->h.intermediate_size;
    uint32_t L = m->h.num_layers, H = m->h.num_heads, C = m->h.num_labels;
    if (img == 0 || patch == 0 || img % patch != 0) return -1;
    uint32_t grid = img / patch;
    if (grid * grid != np || D == 0 || F == 0 || L == 0 || H == 0 || D % H != 0) return -1;
    if (C == 0 || C > MAX_LABELS || L > 64 || D > 4096 || F > 16384 || np > 1024) return -1;
    if (!isfinite(m->h.logit_scale_exp) || !isfinite(m->h.logit_bias)) return -1;

    size_t off = ALIGN64(sizeof(ModelHeader));
    const void *labels_ptr = NULL;
    if (map_cursor_bytes(base, fsize, &off, (size_t)C * LABEL_SLOT, &labels_ptr) != 0) return -1;
    m->labels = (const char *)labels_ptr;

    uint32_t patch_dim = 3u * patch * patch;
    if (map_f32(base, fsize, &off, (size_t)C * D, &m->text_embeds) != 0) return -1;
    if (map_q8(base, fsize, &off, D, patch_dim, 1, &m->patch_emb) != 0) return -1;
    if (map_f32(base, fsize, &off, (size_t)np * D, &m->pos_emb) != 0) return -1;

    m->layers = (LayerWeights *)calloc(L, sizeof(LayerWeights));
    if (!m->layers) return -1;
    for (uint32_t l = 0; l < L; l++) {
        LayerWeights *lw = &m->layers[l];
        if (map_f32(base, fsize, &off, D, &lw->ln1_w) != 0) return -1;
        if (map_f32(base, fsize, &off, D, &lw->ln1_b) != 0) return -1;
        if (map_q8(base, fsize, &off, D, D, 1, &lw->q) != 0) return -1;
        if (map_q8(base, fsize, &off, D, D, 1, &lw->k) != 0) return -1;
        if (map_q8(base, fsize, &off, D, D, 1, &lw->v) != 0) return -1;
        if (map_q8(base, fsize, &off, D, D, 1, &lw->out) != 0) return -1;
        if (map_f32(base, fsize, &off, D, &lw->ln2_w) != 0) return -1;
        if (map_f32(base, fsize, &off, D, &lw->ln2_b) != 0) return -1;
        if (map_q8(base, fsize, &off, F, D, 1, &lw->fc1) != 0) return -1;
        if (map_q8(base, fsize, &off, D, F, 1, &lw->fc2) != 0) return -1;
    }

    if (map_f32(base, fsize, &off, D, &m->post_ln_w) != 0) return -1;
    if (map_f32(base, fsize, &off, D, &m->post_ln_b) != 0) return -1;
    if (map_f32(base, fsize, &off, D, &m->probe) != 0) return -1;
    if (map_q8(base, fsize, &off, 3u * D, D, 1, &m->head_in) != 0) return -1;
    if (map_q8(base, fsize, &off, D, D, 1, &m->head_out) != 0) return -1;
    if (map_f32(base, fsize, &off, D, &m->head_ln_w) != 0) return -1;
    if (map_f32(base, fsize, &off, D, &m->head_ln_b) != 0) return -1;
    if (map_q8(base, fsize, &off, F, D, 1, &m->head_fc1) != 0) return -1;
    if (map_q8(base, fsize, &off, D, F, 1, &m->head_fc2) != 0) return -1;

    if (off != fsize) return -1;
    return 0;
}

static void free_model(Model *m) {
    free(m->layers);
    if (m->base && m->file_size > 0) {
        munmap((void *)m->base, m->file_size);
    }
    memset(m, 0, sizeof(*m));
}

static uint8_t *read_stdin_all(size_t *out_len) {
    size_t cap = 64u * 1024u;
    size_t len = 0;
    uint8_t *buf = (uint8_t *)malloc(cap);
    if (!buf) return NULL;
    for (;;) {
        if (len == cap) {
            if (cap >= MAX_JPEG_BYTES) {
                /* Check for EOF vs overflow. */
                uint8_t extra;
                ssize_t n = read(STDIN_FILENO, &extra, 1);
                if (n > 0) {
                    free(buf);
                    return NULL;
                }
                if (n < 0 && errno == EINTR) continue;
                break;
            }
            size_t next = cap * 2u;
            if (next > MAX_JPEG_BYTES) next = MAX_JPEG_BYTES;
            uint8_t *nbuf = (uint8_t *)realloc(buf, next);
            if (!nbuf) {
                free(buf);
                return NULL;
            }
            buf = nbuf;
            cap = next;
        }
        ssize_t n = read(STDIN_FILENO, buf + len, cap - len);
        if (n > 0) {
            len += (size_t)n;
        } else if (n == 0) {
            break;
        } else if (errno != EINTR) {
            free(buf);
            return NULL;
        }
    }
    if (len == 0) {
        free(buf);
        return NULL;
    }
    *out_len = len;
    return buf;
}

/* Separable anti-aliased bilinear (triangle) filter matching Pillow Image.BILINEAR. */
static float *build_resize_table(int in_size, int out_size, int *out_ksize, int **out_bounds) {
    double scale = (double)in_size / (double)out_size;
    double filterscale = scale < 1.0 ? 1.0 : scale;
    double support = 1.0 * filterscale;
    int ksize = (int)ceil(support) * 2 + 1;

    float *coeffs = (float *)calloc((size_t)out_size * (size_t)ksize, sizeof(float));
    int *bounds = (int *)calloc((size_t)out_size * 2u, sizeof(int));
    if (!coeffs || !bounds) {
        free(coeffs);
        free(bounds);
        return NULL;
    }

    for (int xx = 0; xx < out_size; xx++) {
        double center = (xx + 0.5) * scale;
        double ss = 1.0 / filterscale;
        int xmin = (int)(center - support + 0.5);
        if (xmin < 0) xmin = 0;
        int xmax = (int)(center + support + 0.5);
        if (xmax > in_size) xmax = in_size;
        int count = xmax - xmin;
        double ww = 0.0;
        for (int x = 0; x < count; x++) {
            double d = fabs((x + xmin - center + 0.5) * ss);
            double w = d < 1.0 ? 1.0 - d : 0.0;
            coeffs[xx * ksize + x] = (float)w;
            ww += w;
        }
        if (ww != 0.0) {
            for (int x = 0; x < count; x++) {
                coeffs[xx * ksize + x] = (float)(coeffs[xx * ksize + x] / ww);
            }
        }
        bounds[xx * 2] = xmin;
        bounds[xx * 2 + 1] = count;
    }
    *out_ksize = ksize;
    *out_bounds = bounds;
    return coeffs;
}

static int resize_rgb_bilinear(const uint8_t *src, int sw, int sh, int dw, int dh, float *dst_norm) {
    int kx = 0, ky = 0;
    int *bx = NULL, *by = NULL;
    float *cx = build_resize_table(sw, dw, &kx, &bx);
    float *cy = build_resize_table(sh, dh, &ky, &by);
    float *tmp = (float *)malloc((size_t)sh * (size_t)dw * 3u * sizeof(float));
    if (!cx || !cy || !tmp) {
        free(cx);
        free(bx);
        free(cy);
        free(by);
        free(tmp);
        return -1;
    }

    /* Horizontal pass: uint8 HWC -> float HWC */
    for (int y = 0; y < sh; y++) {
        const uint8_t *srow = src + (size_t)y * (size_t)sw * 3u;
        float *trow = tmp + (size_t)y * (size_t)dw * 3u;
        for (int x = 0; x < dw; x++) {
            int xmin = bx[x * 2];
            int count = bx[x * 2 + 1];
            const float *w = cx + x * kx;
            float r = 0.0f, g = 0.0f, b = 0.0f;
            for (int i = 0; i < count; i++) {
                const uint8_t *px = srow + (size_t)(xmin + i) * 3u;
                float wi = w[i];
                r += px[0] * wi;
                g += px[1] * wi;
                b += px[2] * wi;
            }
            trow[x * 3 + 0] = r;
            trow[x * 3 + 1] = g;
            trow[x * 3 + 2] = b;
        }
    }

    /* Vertical pass: float HWC -> float HWC normalized to [-1, 1] */
    const float inv = 1.0f / 127.5f;
    for (int y = 0; y < dh; y++) {
        int ymin = by[y * 2];
        int count = by[y * 2 + 1];
        const float *w = cy + y * ky;
        float *drow = dst_norm + (size_t)y * (size_t)dw * 3u;
        for (int x = 0; x < dw; x++) {
            float r = 0.0f, g = 0.0f, b = 0.0f;
            for (int i = 0; i < count; i++) {
                const float *px = tmp + ((size_t)(ymin + i) * (size_t)dw + (size_t)x) * 3u;
                float wi = w[i];
                r += px[0] * wi;
                g += px[1] * wi;
                b += px[2] * wi;
            }
            /* Clamp rounded byte range matching Pillow intermediate uint8 resize. */
            if (r < 0.0f) r = 0.0f;
            if (r > 255.0f) r = 255.0f;
            if (g < 0.0f) g = 0.0f;
            if (g > 255.0f) g = 255.0f;
            if (b < 0.0f) b = 0.0f;
            if (b > 255.0f) b = 255.0f;
            drow[x * 3 + 0] = floorf(r + 0.5f) * inv - 1.0f;
            drow[x * 3 + 1] = floorf(g + 0.5f) * inv - 1.0f;
            drow[x * 3 + 2] = floorf(b + 0.5f) * inv - 1.0f;
        }
    }

    free(cx);
    free(bx);
    free(cy);
    free(by);
    free(tmp);
    return 0;
}

static void quantize_rows_i8(const float *x, int rows, int cols, int8_t *q, float *scales) {
    for (int r = 0; r < rows; r++) {
        const float *row = x + (size_t)r * (size_t)cols;
        int8_t *qrow = q + (size_t)r * (size_t)cols;
        float maxabs = 0.0f;
        for (int c = 0; c < cols; c++) {
            float v = fabsf(row[c]);
            if (v > maxabs) maxabs = v;
        }
        if (maxabs == 0.0f) {
            scales[r] = 0.0f;
            memset(qrow, 0, (size_t)cols);
            continue;
        }
        float scale = maxabs / 127.0f;
        float inv = 127.0f / maxabs;
        scales[r] = scale;
        for (int c = 0; c < cols; c++) {
            int iv = (int)lrintf(row[c] * inv);
            if (iv > 127) iv = 127;
            if (iv < -127) iv = -127;
            qrow[c] = (int8_t)iv;
        }
    }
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
    for (int i = 0; i < k; i++) {
        sum += (int32_t)a[i] * (int32_t)b[i];
    }
    return sum;
#endif
}

typedef struct {
    const int8_t *aq;
    const float *as;
    const Q8Linear *lin;
    float *out;
    int rows;
    int start_o;
    int end_o;
    int out_stride;
    int accum;
} MatmulTask;

static void *matmul_worker(void *arg) {
    const MatmulTask *t = (const MatmulTask *)arg;
    int K = (int)t->lin->in_dim;
    int M = t->rows;
    const int8_t *W = t->lin->w;
    const float *WS = t->lin->scale;
    const float *B = t->lin->bias;

    for (int o = t->start_o; o < t->end_o; o++) {
        const int8_t *wrow = W + (size_t)o * (size_t)K;
        float ws = WS[o];
        float b = B ? B[o] : 0.0f;
        for (int m = 0; m < M; m++) {
            const int8_t *arow = t->aq + (size_t)m * (size_t)K;
            int32_t acc = dot_i8(arow, wrow, K);
            float val = (float)acc * t->as[m] * ws + b;
            float *dst = t->out + (size_t)m * (size_t)t->out_stride + (size_t)o;
            if (t->accum) *dst += val;
            else *dst = val;
        }
    }
    return NULL;
}

/* Computes out[M, out_dim] = aq @ lin.w^T + lin.bias (or += when accum != 0). */
static void q8_matmul_range(const int8_t *aq, const float *as, int M,
                            const Q8Linear *lin, float *out, int out_stride,
                            int accum, int nthreads) {
    int N = (int)lin->out_dim;
    if (nthreads <= 1 || N < 64) {
        MatmulTask task = {aq, as, lin, out, M, 0, N, out_stride, accum};
        matmul_worker(&task);
        return;
    }
    if (nthreads > 8) nthreads = 8;
    MatmulTask tasks[8];
    pthread_t threads[8];
    int chunk = (N + nthreads - 1) / nthreads;
    int started = 0;
    for (int i = 0; i < nthreads; i++) {
        int s = i * chunk;
        int e = s + chunk;
        if (s >= N) break;
        if (e > N) e = N;
        tasks[i] = (MatmulTask){aq, as, lin, out, M, s, e, out_stride, accum};
        if (i == 0) continue;
        if (pthread_create(&threads[i], NULL, matmul_worker, &tasks[i]) == 0) {
            started |= (1 << i);
        } else {
            matmul_worker(&tasks[i]);
        }
    }
    matmul_worker(&tasks[0]);
    for (int i = 1; i < nthreads; i++) {
        if (started & (1 << i)) pthread_join(threads[i], NULL);
    }
}

static void layernorm(const float *x, const float *w, const float *b, int rows, int cols, float *out) {
    const float eps = 1e-6f;
    for (int r = 0; r < rows; r++) {
        const float *xr = x + (size_t)r * (size_t)cols;
        float *orow = out + (size_t)r * (size_t)cols;
        double sum = 0.0;
        for (int c = 0; c < cols; c++) sum += xr[c];
        float mean = (float)(sum / (double)cols);
        double var = 0.0;
        for (int c = 0; c < cols; c++) {
            double d = (double)xr[c] - (double)mean;
            var += d * d;
        }
        float inv = 1.0f / sqrtf((float)(var / (double)cols) + eps);
        for (int c = 0; c < cols; c++) {
            orow[c] = (xr[c] - mean) * inv * w[c] + b[c];
        }
    }
}

static inline float gelu_pytorch_tanh(float x) {
    const float k = 0.7978845608028654f; /* sqrt(2 / pi) */
    float x3 = x * x * x;
    return 0.5f * x * (1.0f + tanhf(k * (x + 0.044715f * x3)));
}

static void multihead_attn(const float *Q, int qlen, const float *K, const float *V, int kvlen,
                           int D, int H, float *out, float *scores) {
    int hd = D / H;
    float scale = 1.0f / sqrtf((float)hd);
    for (int h = 0; h < H; h++) {
        int hoff = h * hd;
        for (int qi = 0; qi < qlen; qi++) {
            const float *qh = Q + (size_t)qi * (size_t)D + (size_t)hoff;
            float maxs = -1e30f;
            for (int ki = 0; ki < kvlen; ki++) {
                const float *kh = K + (size_t)ki * (size_t)D + (size_t)hoff;
                float dot = 0.0f;
                for (int j = 0; j < hd; j++) dot += qh[j] * kh[j];
                float s = dot * scale;
                scores[ki] = s;
                if (s > maxs) maxs = s;
            }
            float sumexp = 0.0f;
            for (int ki = 0; ki < kvlen; ki++) {
                float e = expf(scores[ki] - maxs);
                scores[ki] = e;
                sumexp += e;
            }
            float inv = sumexp > 0.0f ? (1.0f / sumexp) : 0.0f;
            float *oh = out + (size_t)qi * (size_t)D + (size_t)hoff;
            for (int j = 0; j < hd; j++) oh[j] = 0.0f;
            for (int ki = 0; ki < kvlen; ki++) {
                float p = scores[ki] * inv;
                const float *vh = V + (size_t)ki * (size_t)D + (size_t)hoff;
                for (int j = 0; j < hd; j++) oh[j] += p * vh[j];
            }
        }
    }
}

static int run_inference(const Model *m, const float *img_hwc, int nthreads, float *probs_out) {
    const uint32_t img = m->h.image_size;
    const uint32_t patch = m->h.patch_size;
    const uint32_t grid = img / patch;
    const int np = (int)m->h.num_patches;
    const int D = (int)m->h.hidden_size;
    const int F = (int)m->h.intermediate_size;
    const int H = (int)m->h.num_heads;
    const int pdim = (int)(3u * patch * patch);

    float *patches = (float *)malloc((size_t)np * (size_t)pdim * sizeof(float));
    float *x = (float *)malloc((size_t)np * (size_t)D * sizeof(float));
    float *norm = (float *)malloc((size_t)np * (size_t)D * sizeof(float));
    float *Q = (float *)malloc((size_t)np * (size_t)D * sizeof(float));
    float *K = (float *)malloc((size_t)np * (size_t)D * sizeof(float));
    float *V = (float *)malloc((size_t)np * (size_t)D * sizeof(float));
    float *attn = (float *)malloc((size_t)np * (size_t)D * sizeof(float));
    float *ff = (float *)malloc((size_t)np * (size_t)F * sizeof(float));
    float *scores = (float *)malloc((size_t)np * sizeof(float));
    float *head_qkv = (float *)malloc((size_t)np * (size_t)(3 * D) * sizeof(float));
    float *head_q_buf = (float *)malloc((size_t)(3 * D) * sizeof(float));
    float *pooled = (float *)malloc((size_t)D * sizeof(float));
    float *pooled_norm = (float *)malloc((size_t)D * sizeof(float));
    float *head_ff = (float *)malloc((size_t)F * sizeof(float));
    int max_k = pdim > F ? pdim : F;
    if (D > max_k) max_k = D;
    int8_t *aq = (int8_t *)malloc((size_t)np * (size_t)max_k);
    float *as = (float *)malloc((size_t)np * sizeof(float));

    if (!patches || !x || !norm || !Q || !K || !V || !attn || !ff || !scores ||
        !head_qkv || !head_q_buf || !pooled || !pooled_norm || !head_ff || !aq || !as) {
        free(patches); free(x); free(norm); free(Q); free(K); free(V); free(attn);
        free(ff); free(scores); free(head_qkv); free(head_q_buf); free(pooled);
        free(pooled_norm); free(head_ff); free(aq); free(as);
        return -1;
    }

    /* Extract patches in CHW order [3, patch, patch] per token. */
    for (uint32_t py = 0; py < grid; py++) {
        for (uint32_t px = 0; px < grid; px++) {
            int tok = (int)(py * grid + px);
            float *dst = patches + (size_t)tok * (size_t)pdim;
            for (uint32_t c = 0; c < 3; c++) {
                for (uint32_t dy = 0; dy < patch; dy++) {
                    uint32_t sy = py * patch + dy;
                    for (uint32_t dx = 0; dx < patch; dx++) {
                        uint32_t sx = px * patch + dx;
                        dst[(c * patch + dy) * patch + dx] = img_hwc[((size_t)sy * img + sx) * 3u + c];
                    }
                }
            }
        }
    }

    /* Patch embedding + position embedding. */
    quantize_rows_i8(patches, np, pdim, aq, as);
    q8_matmul_range(aq, as, np, &m->patch_emb, x, D, 0, nthreads);
    for (int i = 0; i < np * D; i++) x[i] += m->pos_emb[i];

    /* 12 transformer encoder layers. */
    for (uint32_t l = 0; l < m->h.num_layers; l++) {
        const LayerWeights *lw = &m->layers[l];
        layernorm(x, lw->ln1_w, lw->ln1_b, np, D, norm);
        quantize_rows_i8(norm, np, D, aq, as);
        q8_matmul_range(aq, as, np, &lw->q, Q, D, 0, nthreads);
        q8_matmul_range(aq, as, np, &lw->k, K, D, 0, nthreads);
        q8_matmul_range(aq, as, np, &lw->v, V, D, 0, nthreads);
        multihead_attn(Q, np, K, V, np, D, H, attn, scores);
        quantize_rows_i8(attn, np, D, aq, as);
        q8_matmul_range(aq, as, np, &lw->out, x, D, 1, nthreads);

        layernorm(x, lw->ln2_w, lw->ln2_b, np, D, norm);
        quantize_rows_i8(norm, np, D, aq, as);
        q8_matmul_range(aq, as, np, &lw->fc1, ff, F, 0, nthreads);
        for (int i = 0; i < np * F; i++) ff[i] = gelu_pytorch_tanh(ff[i]);
        quantize_rows_i8(ff, np, F, aq, as);
        q8_matmul_range(aq, as, np, &lw->fc2, x, D, 1, nthreads);
    }

    /* Post LayerNorm. */
    layernorm(x, m->post_ln_w, m->post_ln_b, np, D, norm);

    /* MAP head: q = probe @ in_proj_q^T + b, K/V = norm @ in_proj_kv^T + b. */
    quantize_rows_i8(m->probe, 1, D, aq, as);
    q8_matmul_range(aq, as, 1, &m->head_in, head_q_buf, 3 * D, 0, 1);

    quantize_rows_i8(norm, np, D, aq, as);
    q8_matmul_range(aq, as, np, &m->head_in, head_qkv, 3 * D, 0, nthreads);
    for (int i = 0; i < np; i++) {
        memcpy(K + (size_t)i * (size_t)D, head_qkv + (size_t)i * (size_t)(3 * D) + (size_t)D, (size_t)D * sizeof(float));
        memcpy(V + (size_t)i * (size_t)D, head_qkv + (size_t)i * (size_t)(3 * D) + (size_t)(2 * D), (size_t)D * sizeof(float));
    }

    multihead_attn(head_q_buf, 1, K, V, np, D, H, attn, scores);
    /* No residual with probe in SiglipMultiheadAttentionPoolingHead. */
    quantize_rows_i8(attn, 1, D, aq, as);
    q8_matmul_range(aq, as, 1, &m->head_out, pooled, D, 0, 1);

    layernorm(pooled, m->head_ln_w, m->head_ln_b, 1, D, pooled_norm);
    quantize_rows_i8(pooled_norm, 1, D, aq, as);
    q8_matmul_range(aq, as, 1, &m->head_fc1, head_ff, F, 0, 1);
    for (int i = 0; i < F; i++) head_ff[i] = gelu_pytorch_tanh(head_ff[i]);
    quantize_rows_i8(head_ff, 1, F, aq, as);
    q8_matmul_range(aq, as, 1, &m->head_fc2, pooled, D, 1, 1);

    /* L2-normalize pooled embedding. */
    double nsq = 0.0;
    for (int i = 0; i < D; i++) nsq += (double)pooled[i] * (double)pooled[i];
    float ninv = nsq > 1e-24 ? (float)(1.0 / sqrt(nsq)) : 0.0f;
    for (int i = 0; i < D; i++) pooled[i] *= ninv;

    /* Independent sigmoid probabilities against precomputed L2-normalized text embeddings. */
    for (uint32_t c = 0; c < m->h.num_labels; c++) {
        const float *te = m->text_embeds + (size_t)c * (size_t)D;
        double dot = 0.0;
        for (int i = 0; i < D; i++) dot += (double)pooled[i] * (double)te[i];
        double logit = dot * (double)m->h.logit_scale_exp + (double)m->h.logit_bias;
        double prob = 1.0 / (1.0 + exp(-logit));
        if (!isfinite(prob)) prob = 0.0;
        if (prob < 0.0) prob = 0.0;
        if (prob > 1.0) prob = 1.0;
        probs_out[c] = (float)prob;
    }

    free(patches); free(x); free(norm); free(Q); free(K); free(V); free(attn);
    free(ff); free(scores); free(head_qkv); free(head_q_buf); free(pooled);
    free(pooled_norm); free(head_ff); free(aq); free(as);
    return 0;
}

typedef struct {
    const char *label;
    float score;
} LabelScore;

static int cmp_label_score(const void *a, const void *b) {
    const LabelScore *la = (const LabelScore *)a;
    const LabelScore *lb = (const LabelScore *)b;
    if (la->score < lb->score) return 1;
    if (la->score > lb->score) return -1;
    return strcmp(la->label, lb->label);
}

int main(int argc, char **argv) {
    if (argc < 2 || argc > 3) {
        fprintf(stderr, "usage: %s <model.bin> [threads]\n", argc > 0 ? argv[0] : "siglip2-tagger");
        return 2;
    }
    int nthreads = DEFAULT_THREADS;
    if (argc == 3) {
        char *end = NULL;
        long v = strtol(argv[2], &end, 10);
        if (!end || *end != '\0' || v < 1 || v > 8) {
            fprintf(stderr, "invalid thread count\n");
            return 2;
        }
        nthreads = (int)v;
    }

    Model m;
    if (load_model(argv[1], &m) != 0) {
        fprintf(stderr, "failed to load model\n");
        free_model(&m);
        return 1;
    }

    size_t jpeg_len = 0;
    uint8_t *jpeg = read_stdin_all(&jpeg_len);
    if (!jpeg) {
        fprintf(stderr, "invalid jpeg input\n");
        free_model(&m);
        return 1;
    }

    int sw = 0, sh = 0, comp = 0;
    stbi_uc *rgb = stbi_load_from_memory(jpeg, (int)jpeg_len, &sw, &sh, &comp, 3);
    free(jpeg);
    if (!rgb || sw <= 0 || sh <= 0) {
        fprintf(stderr, "failed to decode jpeg\n");
        stbi_image_free(rgb);
        free_model(&m);
        return 1;
    }

    int img = (int)m.h.image_size;
    float *resized = (float *)malloc((size_t)img * (size_t)img * 3u * sizeof(float));
    if (!resized || resize_rgb_bilinear(rgb, sw, sh, img, img, resized) != 0) {
        fprintf(stderr, "failed to resize image\n");
        free(resized);
        stbi_image_free(rgb);
        free_model(&m);
        return 1;
    }
    stbi_image_free(rgb);

    float probs[MAX_LABELS];
    int rc = run_inference(&m, resized, nthreads, probs);
    free(resized);
    if (rc != 0) {
        fprintf(stderr, "inference failed\n");
        free_model(&m);
        return 1;
    }

    LabelScore items[MAX_LABELS];
    uint32_t C = m.h.num_labels;
    for (uint32_t c = 0; c < C; c++) {
        items[c].label = m.labels + (size_t)c * LABEL_SLOT;
        items[c].score = probs[c];
    }
    qsort(items, C, sizeof(LabelScore), cmp_label_score);

    uint32_t emit = C < MAX_EMIT_LABELS ? C : MAX_EMIT_LABELS;
    putchar('[');
    for (uint32_t c = 0; c < emit; c++) {
        if (c > 0) putchar(',');
        printf("{\"label\":\"%s\",\"confidence\":%.4f}", items[c].label, items[c].score);
    }
    puts("]");
    fflush(stdout);

    free_model(&m);
    return 0;
}
