package library

import (
	"encoding/binary"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gen2brain/h265/heic"
	"github.com/rwcarlsen/goexif/exif"
	"golang.org/x/image/webp"
)

// Format is the real content type of a photo, as found by sniffing its bytes.
type Format string

const (
	JPEG Format = "jpeg"
	PNG  Format = "png"
	GIF  Format = "gif"
	WebP Format = "webp"
	HEIC Format = "heic"
)

// MIME returns the Content-Type used when serving the original file.
func (f Format) MIME() string {
	switch f {
	case JPEG:
		return "image/jpeg"
	case PNG:
		return "image/png"
	case GIF:
		return "image/gif"
	case WebP:
		return "image/webp"
	case HEIC:
		return "image/heic"
	}
	return "application/octet-stream"
}

// Ext is the canonical file extension for the format, with the dot.
func (f Format) Ext() string {
	switch f {
	case JPEG:
		return ".jpg"
	case HEIC:
		return ".heic"
	}
	return "." + string(f)
}

// acceptedExt lists the extensions the scanner considers. The actual format
// is still decided by content sniffing.
var acceptedExt = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true,
	".webp": true, ".heic": true, ".heif": true,
}

// AcceptedExt reports whether a file name has an extension the library reads.
func AcceptedExt(name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return false
	}
	return acceptedExt[strings.ToLower(name[i:])]
}

// SniffLen is how many leading bytes Sniff needs.
const SniffLen = 512

// heicBrands are the ftyp brands of HEVC-coded HEIF files.
var heicBrands = map[string]bool{
	"heic": true, "heix": true, "heim": true, "heis": true,
	"hevc": true, "hevx": true, "hevm": true, "hevs": true,
}

// isHEIC checks the ISOBMFF ftyp box for a HEIC brand. "mif1"/"msf1" are
// generic HEIF brands also used by AVIF, so they only count when no AVIF
// brand is present.
func isHEIC(head []byte) bool {
	if len(head) < 16 || string(head[4:8]) != "ftyp" {
		return false
	}
	size := int(binary.BigEndian.Uint32(head[0:4]))
	if size < 16 || size > len(head) {
		size = len(head) - len(head)%4
	}
	brands := []string{string(head[8:12])}
	for off := 16; off+4 <= size; off += 4 {
		brands = append(brands, string(head[off:off+4]))
	}
	generic, avif := false, false
	for _, b := range brands {
		switch {
		case heicBrands[b]:
			return true
		case b == "mif1" || b == "msf1":
			generic = true
		case b == "avif" || b == "avis":
			avif = true
		}
	}
	return generic && !avif
}

// Sniff identifies a supported image format from the first bytes of a file.
// http.DetectContentType does not know HEIC, so that is checked first.
func Sniff(head []byte) (Format, bool) {
	if isHEIC(head) {
		return HEIC, true
	}
	switch http.DetectContentType(head) {
	case "image/jpeg":
		return JPEG, true
	case "image/png":
		return PNG, true
	case "image/gif":
		return GIF, true
	case "image/webp":
		return WebP, true
	}
	return "", false
}

// SniffFile opens a file and sniffs its format.
func SniffFile(path string) (Format, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	head := make([]byte, SniffLen)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", false, err
	}
	fm, ok := Sniff(head[:n])
	return fm, ok, nil
}

type meta struct {
	format        Format
	width, height int
	taken         time.Time // zero when the file has no usable date
}

const exifLayout = "2006:01:02 15:04:05"

// readMeta sniffs the format, reads dimensions without decoding pixels and
// picks up the date taken from EXIF where the format carries it.
func readMeta(path string) (meta, error) {
	var m meta
	f, err := os.Open(path)
	if err != nil {
		return m, err
	}
	defer f.Close()

	head := make([]byte, SniffLen)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return m, err
	}
	format, ok := Sniff(head[:n])
	if !ok {
		return m, errUnsupported
	}
	m.format = format

	var cfg image.Config
	rewind := func() error { _, err := f.Seek(0, io.SeekStart); return err }
	if err := rewind(); err != nil {
		return m, err
	}
	orientation := 1
	switch format {
	case JPEG:
		cfg, err = jpeg.DecodeConfig(f)
		if err == nil {
			if err := rewind(); err != nil {
				return m, err
			}
			if x, xerr := exif.Decode(f); xerr == nil {
				if t, terr := x.DateTime(); terr == nil {
					m.taken = t
				}
				orientation = exifOrientation(x)
			}
		}
	case HEIC:
		cfg, err = heic.DecodeConfig(f)
		if err == nil {
			if err := rewind(); err != nil {
				return m, err
			}
			if x, xerr := heic.DecodeExif(f); xerr == nil {
				if t, terr := time.ParseInLocation(exifLayout, strings.TrimSpace(x.DateTimeOriginal), time.Local); terr == nil {
					m.taken = t
				}
				// DecodeConfig reports the stored size; the irot box that
				// rotates it on decode mirrors the EXIF orientation, so use
				// that to report display dimensions. Pixels are never
				// transformed from this value.
				orientation = x.Orientation
			}
		}
	case PNG:
		cfg, err = png.DecodeConfig(f)
	case GIF:
		cfg, err = gif.DecodeConfig(f)
	case WebP:
		cfg, err = webp.DecodeConfig(f)
	}
	if err != nil {
		return m, err
	}
	m.width, m.height = cfg.Width, cfg.Height
	if orientation >= 5 && orientation <= 8 {
		m.width, m.height = m.height, m.width
	}
	return m, nil
}

func exifOrientation(x *exif.Exif) int {
	tag, err := x.Get(exif.Orientation)
	if err != nil {
		return 1
	}
	v, err := tag.Int(0)
	if err != nil || v < 1 || v > 8 {
		return 1
	}
	return v
}

// JPEGOrientation reads the EXIF orientation (1–8) of a JPEG stream, or 1
// when there is none.
func JPEGOrientation(r io.Reader) int {
	x, err := exif.Decode(r)
	if err != nil {
		return 1
	}
	return exifOrientation(x)
}

var errUnsupported = errors.New("unsupported image format")
