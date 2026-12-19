package processing

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"strings"
	"time"
)

type faceDetector struct {
	version         string
	provider, model pinnedFile
	minQuality      float64
}

type detectedFace struct {
	x, y, w, h float64
	quality    float64
	embedding  []float32
}

var (
	errFaceConfig  = errors.New("invalid_face_configuration")
	errFaceData    = errors.New("invalid_face_response")
	errFacePreview = errors.New("invalid_face_preview")
)

func openFaceDetector(c Config) (*faceDetector, error) {
	if !c.People {
		return nil, nil
	}
	if c.FaceProvider == "" && c.FaceModel == "" && c.FaceProviderSHA256 == "" && c.FaceModelSHA256 == "" && c.FaceVersion == "" {
		return nil, nil
	}
	if !tagVersion.MatchString(c.FaceVersion) {
		return nil, errFaceConfig
	}
	if _, err := exec.LookPath(tagSandbox); err != nil {
		return nil, errors.New("face_sandbox_unavailable")
	}
	provider, err := pinFile(c.FaceProvider, c.FaceProviderSHA256, true)
	if err != nil {
		return nil, errFaceConfig
	}
	model, err := pinFile(c.FaceModel, c.FaceModelSHA256, false)
	if err != nil {
		return nil, errFaceConfig
	}
	version := fmt.Sprintf("faces-v1:%s:%s:%s", c.FaceVersion, strings.ToLower(c.FaceProviderSHA256), strings.ToLower(c.FaceModelSHA256))
	return &faceDetector{version: version, provider: provider, model: model, minQuality: c.FaceMinQuality}, nil
}

type faceOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (o *faceOutput) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > 65536 {
		o.overflow = true
		return 0, errFaceData
	}
	return o.buf.Write(p)
}

func (f *faceDetector) detect(ctx context.Context, previewPath string) ([]detectedFace, error) {
	if !f.provider.unchanged() || !f.model.unchanged() {
		return nil, errFaceConfig
	}
	file, err := os.Open(previewPath)
	if err != nil {
		return nil, errFacePreview
	}
	defer file.Close()
	const maxBytes = 4 << 20
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, errFacePreview
	}
	cfg, err := jpeg.DecodeConfig(io.NewSectionReader(file, 0, info.Size()))
	if err != nil || cfg.Width > 1600 || cfg.Height > 1600 || cfg.Width < 1 || cfg.Height < 1 {
		return nil, errFacePreview
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tagSandbox, "--unshare-all", "--die-with-parent", "--new-session",
		"--ro-bind", f.provider.path, "/provider", "--ro-bind", f.model.path, "/model",
		"--dev", "/dev", "--chdir", "/", "--", "/provider", "/model")
	cmd.Env = []string{"LANG=C"}
	cmd.Stdin = io.NewSectionReader(file, 0, info.Size())
	out := &faceOutput{}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil || out.overflow {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("face_provider_failed")
	}
	return decodeFaces(out.buf.Bytes(), f.minQuality)
}

const minFaceBoxSize = 0.06

func decodeFaces(raw []byte, minQuality float64) ([]detectedFace, error) {
	if len(raw) > 65536 {
		return nil, errFaceData
	}
	var items []struct {
		X         *float64  `json:"x"`
		Y         *float64  `json:"y"`
		W         *float64  `json:"w"`
		H         *float64  `json:"h"`
		Quality   *float64  `json:"quality"`
		Embedding []float64 `json:"embedding"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&items); err != nil || items == nil || len(items) > 32 || dec.Decode(new(any)) != io.EOF {
		return nil, errFaceData
	}
	faces := make([]detectedFace, 0, len(items))
	for _, it := range items {
		if it.X == nil || it.Y == nil || it.W == nil || it.H == nil || it.Quality == nil {
			return nil, errFaceData
		}
		x, y, w, h, q := *it.X, *it.Y, *it.W, *it.H, *it.Quality
		if !finite(x) || !finite(y) || !finite(w) || !finite(h) || !finite(q) {
			return nil, errFaceData
		}
		if x < 0 || x > 1 || y < 0 || y > 1 || w <= 0 || w > 1 || h <= 0 || h > 1 || q < 0 || q > 1 {
			return nil, errFaceData
		}
		if len(it.Embedding) < 64 || len(it.Embedding) > 1024 {
			return nil, errFaceData
		}
		vec := make([]float32, len(it.Embedding))
		var nsq float64
		for i, v := range it.Embedding {
			if !finite(v) {
				return nil, errFaceData
			}
			nsq += v * v
			vec[i] = float32(v)
		}
		if nsq <= 1e-12 {
			return nil, errFaceData
		}
		inv := float32(1.0 / math.Sqrt(nsq))
		for i := range vec {
			vec[i] *= inv
		}
		// Skip tiny or low-quality detections cleanly without failing the photo.
		if w < minFaceBoxSize || h < minFaceBoxSize || q < minQuality {
			continue
		}
		faces = append(faces, detectedFace{x: x, y: y, w: w, h: h, quality: q, embedding: vec})
	}
	return faces, nil
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func encodeEmbedding(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return buf
}

func decodeEmbedding(raw []byte) []float32 {
	if len(raw) == 0 || len(raw)%4 != 0 {
		return nil
	}
	vec := make([]float32, len(raw)/4)
	for i := range vec {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return vec
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return -1
	}
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}
