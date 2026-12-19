package processing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Tags are suggestions only. Changing vocabulary or preprocessing invalidates
// the processor version. Keep identity and sensitive traits out of this list.
const vocabularyVersion = "2"

var vocabulary = []string{
	"airplane", "airport", "animal", "apple", "architecture", "art", "autumn",
	"bag", "balcony", "bar", "beach", "bedroom", "bicycle", "bird", "boat",
	"book", "bottle", "bread", "breakfast", "bridge", "building", "bus",
	"cafe", "cake", "camera", "camping", "car", "castle", "cat", "chair",
	"church", "city", "clock", "cloud", "coast", "coffee", "computer",
	"concert", "desk", "dessert", "dinner", "dog", "drink", "fireworks",
	"fish", "flower", "fog", "food", "forest", "fruit", "gaming", "garden",
	"grass", "guitar", "harbor", "headphones", "hiking", "horse", "hotel",
	"ice cream", "indoor", "kitchen", "lake", "lamp", "landscape", "laptop",
	"library", "living room", "market", "motorcycle", "mountain", "mug",
	"museum", "music", "night", "ocean", "office", "park", "pasta", "phone",
	"pizza", "plant", "rain", "rainbow", "restaurant", "river", "road",
	"salad", "sea", "ship", "sign", "sky", "snow", "sofa", "soup", "sports",
	"spring", "station", "statue", "store", "street", "summer", "sunrise",
	"sunset", "table", "tea", "train", "tree", "tv", "water", "waterfall",
	"window", "wine", "winter",
}
var tagVersion = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type tagger struct {
	version         string
	provider, model pinnedFile
}
type tagSuggestion struct {
	value      string
	confidence float64
}
type pinnedFile struct {
	path string
	info os.FileInfo
}

var errTagConfig = errors.New("invalid_tag_configuration")
var errTagData = errors.New("invalid_tag_response")
var errTagPreview = errors.New("invalid_tag_preview")

func pinFile(path, digest string, executable bool) (pinnedFile, error) {
	var empty pinnedFile
	if !filepath.IsAbs(path) || len(digest) != 64 {
		return empty, errTagConfig
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || (executable && info.Mode().Perm()&0111 == 0) {
		return empty, errTagConfig
	}
	file, err := os.Open(path)
	if err != nil {
		return empty, errTagConfig
	}
	defer file.Close()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), digest) {
		return empty, errTagConfig
	}
	return pinnedFile{path, info}, nil
}

func (p pinnedFile) unchanged() bool {
	info, err := os.Lstat(p.path)
	return err == nil && os.SameFile(info, p.info) && info.Size() == p.info.Size() && info.ModTime().Equal(p.info.ModTime()) && info.Mode() == p.info.Mode()
}

const tagSandbox = "/usr/bin/bwrap"

func openTagger(c Config) (*tagger, error) {
	if c.TagsProvider == "" && c.TagsModel == "" && c.TagsProviderSHA256 == "" && c.TagsSHA256 == "" && c.TagsVersion == "" {
		return nil, nil
	}
	if !tagVersion.MatchString(c.TagsVersion) {
		return nil, errTagConfig
	}
	if _, err := exec.LookPath(tagSandbox); err != nil {
		return nil, errors.New("tag_sandbox_unavailable")
	}
	provider, err := pinFile(c.TagsProvider, c.TagsProviderSHA256, true)
	if err != nil {
		return nil, err
	}
	model, err := pinFile(c.TagsModel, c.TagsSHA256, false)
	if err != nil {
		return nil, err
	}
	version := fmt.Sprintf("tags-v2:%s:%s:%s", c.TagsVersion, strings.ToLower(c.TagsProviderSHA256), strings.ToLower(c.TagsSHA256))
	return &tagger{version, provider, model}, nil
}

// Bound output in memory and close the pipe when the provider exceeds it.
type tagOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (o *tagOutput) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > 8192 {
		o.overflow = true
		return 0, errTagData
	}
	return o.buf.Write(p)
}

func (t *tagger) suggest(ctx context.Context, previewPath string) ([]tagSuggestion, error) {
	if !t.provider.unchanged() || !t.model.unchanged() {
		return nil, errTagConfig
	}
	f, err := os.Open(previewPath)
	if err != nil {
		return nil, errTagPreview
	}
	defer f.Close()
	const maxBytes = 4 << 20
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, errTagPreview
	}
	cfg, err := jpeg.DecodeConfig(io.NewSectionReader(f, 0, info.Size()))
	if err != nil || cfg.Width > 1600 || cfg.Height > 1600 || cfg.Width < 1 || cfg.Height < 1 {
		return nil, errTagPreview
	}
	// The provider is a trusted static executable. Give it only the preview
	// on stdin and a read-only model. No host paths, inherited environment,
	// network, shell, or fallback to an unsandboxed command.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tagSandbox, "--unshare-all", "--die-with-parent", "--new-session",
		"--ro-bind", t.provider.path, "/provider", "--ro-bind", t.model.path, "/model",
		"--dev", "/dev", "--chdir", "/", "--", "/provider", "/model")
	cmd.Env = []string{"LANG=C"}
	cmd.Stdin = io.NewSectionReader(f, 0, info.Size())
	out := &tagOutput{}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil || out.overflow {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("tag_provider_failed")
	}
	return decodeSuggestions(out.buf.Bytes())
}

func decodeSuggestions(raw []byte) ([]tagSuggestion, error) {
	var items []struct {
		Label      string   `json:"label"`
		Confidence *float64 `json:"confidence"`
	}
	if len(raw) > 8192 {
		return nil, errTagData
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&items); err != nil || items == nil || len(items) > 64 || decoder.Decode(new(any)) != io.EOF {
		return nil, errTagData
	}
	scores := make(map[string]float64)
	for _, item := range items {
		if item.Confidence == nil || *item.Confidence < 0 || *item.Confidence > 1 {
			return nil, errTagData
		}
		name := strings.ToLower(strings.TrimSpace(item.Label))
		for _, allowed := range vocabulary {
			if name == allowed {
				scores[name] = max(scores[name], *item.Confidence)
				break
			}
		}
	}
	var tags []tagSuggestion
	for name, score := range scores {
		tags = append(tags, tagSuggestion{name, score})
	}
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].confidence == tags[j].confidence {
			return tags[i].value < tags[j].value
		}
		return tags[i].confidence > tags[j].confidence
	})
	return tags[:min(len(tags), 5)], nil
}
