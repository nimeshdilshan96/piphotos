package processing

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
)

type point [2]float64 // longitude, latitude

type country struct {
	Code, Name string
	Polygons   [][][]point // polygons of rings, with exterior first
}

type city struct {
	ID, Name, Country string
	Point             point
}

type placeDataset struct {
	Version, Attribution, License, Date string
	Countries                           []country
	Cities                              []city
}

type polygon struct {
	country *country
	rings   [][]point
}

type cell struct{ x, y int }

type placeIndex struct {
	version   string
	radius    float64
	countries map[cell][]polygon
	names     map[string]string
	cities    map[string]map[cell][]city
}

type placeResult struct {
	id, label, country, method string
	lat, lon                   *float64
}

//go:embed data/world.json.gz
var bundledPlaces []byte

//go:embed data/world.sha256
var bundledDigest string

func openPlaces(cfg Config) (*placeIndex, error) {
	const maxDataset = 16 << 20
	var reader io.ReadCloser
	digest := cfg.PlacesSHA256
	if cfg.Places == "" {
		if digest != "" {
			return nil, errors.New("missing_dataset_path")
		}
		gz, err := gzip.NewReader(bytes.NewReader(bundledPlaces))
		if err != nil {
			return nil, errors.New("dataset_compression")
		}
		reader = gz
		digest = strings.TrimSpace(bundledDigest)
	} else {
		f, err := os.Open(cfg.Places)
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxDataset {
			f.Close()
			return nil, errors.New("invalid_dataset_file")
		}
		reader = f
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxDataset+1))
	if err != nil || len(data) > maxDataset {
		return nil, errors.New("dataset_read")
	}
	check := sha256.Sum256(data)
	if !strings.EqualFold(digest, hex.EncodeToString(check[:])) {
		return nil, errors.New("dataset_checksum")
	}
	var d placeDataset
	r := json.NewDecoder(bytes.NewReader(data))
	r.DisallowUnknownFields()
	if err := r.Decode(&d); err != nil {
		return nil, errors.New("dataset_format")
	}
	if r.Decode(new(any)) != io.EOF || !validLabel(d.Version) || !validLabel(d.Attribution) || !validLabel(d.License) || !validLabel(d.Date) {
		return nil, errors.New("dataset_metadata")
	}
	if len(d.Countries) == 0 || len(d.Countries) > 300 || len(d.Cities) > 60000 {
		return nil, errors.New("dataset_size")
	}
	index := &placeIndex{
		version: fmt.Sprintf("land2-v1:%s:%x:%.6g", d.Version, check, cfg.PlaceRadiusKM), radius: cfg.PlaceRadiusKM,
		countries: map[cell][]polygon{}, cities: map[string]map[cell][]city{},
		names: map[string]string{},
	}
	for i := range d.Countries {
		c := &d.Countries[i]
		if !validCountry(c.Code) || !validLabel(c.Name) || index.cities[c.Code] != nil || len(c.Polygons) == 0 {
			return nil, errors.New("dataset_country")
		}
		index.names[c.Code] = c.Name
		index.cities[c.Code] = map[cell][]city{}
		for _, rings := range c.Polygons {
			if len(rings) == 0 {
				return nil, errors.New("dataset_polygon")
			}
			lo, hi := point{180, 90}, point{-180, -90}
			for j, ring := range rings {
				if len(ring) < 4 || ring[0] != ring[len(ring)-1] {
					return nil, errors.New("dataset_ring")
				}
				for k, p := range ring {
					if !validPoint(p) || (k > 0 && math.Abs(p[0]-ring[k-1][0]) > 180) {
						return nil, errors.New("dataset_coordinate")
					}
					if j == 0 {
						lo = point{min(lo[0], p[0]), min(lo[1], p[1])}
						hi = point{max(hi[0], p[0]), max(hi[1], p[1])}
					}
				}
			}
			a, b := cellFor(lo), cellFor(hi)
			for x := a.x; x <= b.x; x++ {
				for y := a.y; y <= b.y; y++ {
					k := cell{x, y}
					if len(index.countries[k]) >= 1024 {
						return nil, errors.New("dataset_density")
					}
					index.countries[k] = append(index.countries[k], polygon{c, rings})
				}
			}
		}
	}
	ids := map[string]bool{}
	for _, p := range d.Cities {
		if !validPoint(p.Point) || !validLabel(p.ID) || !validLabel(p.Name) || index.cities[p.Country] == nil || ids[p.ID] {
			return nil, errors.New("dataset_city")
		}
		ids[p.ID] = true
		key := cellFor(p.Point)
		index.cities[p.Country][key] = append(index.cities[p.Country][key], p)
	}
	return index, nil
}

func validPoint(p point) bool { return math.Abs(p[0]) <= 180 && math.Abs(p[1]) <= 90 }

func validCountry(code string) bool {
	return len(code) == 2 && code[0] >= 'A' && code[0] <= 'Z' && code[1] >= 'A' && code[1] <= 'Z'
}

func validLabel(s string) bool {
	return s != "" && len(s) <= 512 && !strings.ContainsAny(s, "\x00\n\r\t")
}

func cellFor(p point) cell {
	return cell{min(179, int((p[0]+180)/2)), min(89, int((p[1]+90)/2))}
}

func contains(p point, ring []point) (inside, onEdge bool) {
	for i := 1; i < len(ring); i++ {
		a, b := ring[i-1], ring[i]
		cross := (b[0]-a[0])*(p[1]-a[1]) - (b[1]-a[1])*(p[0]-a[0])
		if math.Abs(cross) < 1e-10 && p[0] >= min(a[0], b[0]) && p[0] <= max(a[0], b[0]) && p[1] >= min(a[1], b[1]) && p[1] <= max(a[1], b[1]) {
			return false, true
		}
		if (a[1] > p[1]) != (b[1] > p[1]) && (p[0] < (b[0]-a[0])*(p[1]-a[1])/(b[1]-a[1])+a[0]) {
			inside = !inside
		}
	}
	return inside, false
}

func (idx *placeIndex) resolve(lat, lon float64) placeResult {
	p := point{lon, lat}
	var c *country
	for _, poly := range idx.countries[cellFor(p)] {
		inside, edge := contains(p, poly.rings[0])
		if edge {
			return placeResult{method: "ambiguous"}
		}
		if !inside {
			continue
		}
		for _, hole := range poly.rings[1:] {
			in, edge := contains(p, hole)
			if edge {
				return placeResult{method: "ambiguous"}
			}
			if in {
				inside = false
				break
			}
		}
		if inside {
			if c != nil && c != poly.country {
				return placeResult{method: "ambiguous"}
			}
			c = poly.country
		}
	}
	if c == nil {
		nearest, ambiguous := idx.nearestLand(p)
		if ambiguous {
			return placeResult{method: "ambiguous"}
		}
		if nearest == nil {
			return placeResult{method: "unknown"}
		}
		result := idx.labelFor(p, nearest)
		result.method = "coastal_" + result.method
		return result
	}
	return idx.labelFor(p, c)
}

func (idx *placeIndex) labelFor(p point, c *country) placeResult {
	lat := p[1]
	bestDistance, second := math.Inf(1), math.Inf(1)
	var best city
	spanLat := idx.radius / 110
	spanLon := 180.0
	if maxLat := math.Abs(lat) + spanLat; maxLat < 90 {
		spanLon = min(180, spanLat/math.Cos(maxLat*math.Pi/180))
	}
	low, high := cellFor(point{0, max(-90, lat-spanLat)}), cellFor(point{0, min(90, lat+spanLat)})
	current := cellFor(p)
	width := min(180, int(math.Ceil(spanLon/2))+1)
	for x := max(current.x-width, current.x-179); x <= current.x+width && x < max(current.x-width, current.x-179)+180; x++ {
		for y := low.y; y <= high.y; y++ {
			for _, candidate := range idx.cities[c.Code][cell{(x + 180) % 180, y}] {
				d := distance(p, candidate.Point)
				if d < bestDistance {
					bestDistance, second, best = d, bestDistance, candidate
				} else if d < second {
					second = d
				}
			}
		}
	}
	if bestDistance <= idx.radius && second-bestDistance > 0.25 {
		return placeResult{"city:" + best.ID, best.Name, c.Code, "nearest_city", &best.Point[1], &best.Point[0]}
	}
	return placeResult{id: "country:" + c.Code, label: c.Name, country: c.Code, method: "country"}
}

func distance(a, b point) float64 {
	toRad := math.Pi / 180
	dLat, dLon := (a[1]-b[1])*toRad, (a[0]-b[0])*toRad
	x, y := math.Sin(dLat/2), math.Sin(dLon/2)
	h := x*x + math.Cos(a[1]*toRad)*math.Cos(b[1]*toRad)*y*y
	return 2 * 6371 * math.Asin(math.Sqrt(min(1, h)))
}

// nearestLand measures short distances in a local tangent plane. Check adjacent
// grid cells too, including across the date line. Skip polar distortion.
func (idx *placeIndex) nearestLand(p point) (*country, bool) {
	const limit = 2.0
	const margin = 0.25
	if math.Abs(p[1]) > 89 {
		return nil, false
	}
	const km = 6371 * math.Pi / 180
	scale := km * math.Cos(p[1]*math.Pi/180)
	origin := cellFor(p)
	distances := map[*country]float64{}
	for x := origin.x - 1; x <= origin.x+1; x++ {
		for y := origin.y - 1; y <= origin.y+1; y++ {
			for _, poly := range idx.countries[cell{(x + 180) % 180, y}] {
				ring := poly.rings[0]
				for i := 1; i < len(ring); i++ {
					a, b := ring[i-1], ring[i]
					if min(a[1], b[1])-p[1] > (limit+margin)/km || p[1]-max(a[1], b[1]) > (limit+margin)/km {
						continue
					}
					ax, ay := math.Remainder(a[0]-p[0], 360)*scale, (a[1]-p[1])*km
					dx, dy := (b[0]-a[0])*scale, (b[1]-a[1])*km
					t := 0.0
					if length2 := dx*dx + dy*dy; length2 > 0 {
						t = max(0, min(1, -(ax*dx+ay*dy)/length2))
					}
					d := math.Hypot(ax+t*dx, ay+t*dy)
					if prev, ok := distances[poly.country]; d <= limit+margin && (!ok || d < prev) {
						distances[poly.country] = d
					}
				}
			}
		}
	}
	var best *country
	first, second := math.Inf(1), math.Inf(1)
	for c, d := range distances {
		if d < first {
			best, first, second = c, d, first
		} else {
			second = min(second, d)
		}
	}
	if first > limit {
		return nil, false
	}
	return best, second-first <= margin
}
