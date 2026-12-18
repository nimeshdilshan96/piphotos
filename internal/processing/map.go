package processing

import (
	"context"
	"time"

	"piphotos/internal/library"
)

// MapData intentionally excludes GPS, timestamps and private database IDs.
// Photo references use the same IDs already visible in the selected gallery.
type MapData struct {
	State    string       `json:"state"`
	Coverage *MapCoverage `json:"coverage,omitempty"`
	Places   []MapPlace   `json:"places"`
	Links    [][2]string  `json:"links"`
}

// MapCoverage summarizes how every active filtered photo maps to place data.
// All buckets sum to Total without exposing coordinates or filenames.
type MapCoverage struct {
	Total       int `json:"total"`
	Located     int `json:"located"`
	Pending     int `json:"pending"`
	NoGPS       int `json:"noGps"`
	Unsupported int `json:"unsupported"`
	Invalid     int `json:"invalid"`
	Unknown     int `json:"unknown"`
}

type MapPlace struct {
	Label   string   `json:"label"`
	Country string   `json:"country"`
	Photos  []string `json:"photos"`
}

// LocationMap retains unknown stops in the sequence before filtering. Link
// endpoints identify the two shots so search can hide excluded transitions.
func (s *Service) LocationMap(ctx context.Context, photos []*library.Photo) (MapData, error) {
	out := MapData{State: "ready", Places: []MapPlace{}, Links: [][2]string{}}
	if s.places == nil || !s.sourceAvailable() {
		out.State = "unavailable"
		return out, nil
	}
	visible := make(map[string]*library.Photo, len(photos))
	for _, p := range photos {
		visible[p.Path] = p
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	rows, err := s.db.read.QueryContext(ctx, `
 SELECT p.path,p.size,p.mtime_ns,p.taken_ns,
        p.time_source='exif' AND p.utc_offset IS NOT NULL AND count(*) OVER (PARTITION BY p.taken_ns)=1,
        coalesce(a.id,''),coalesce(a.label,''),coalesce(a.country,''),
        l.gps_state='valid' AND (l.dataset_version IS NULL OR l.dataset_version<>?),
        l.gps_state
 FROM photos p JOIN locations l ON p.id=l.photo AND p.revision=l.revision
 LEFT JOIN places a ON l.dataset_version=? AND a.version=l.dataset_version AND a.id=l.place
 WHERE p.missing_at IS NULL ORDER BY p.taken_ns DESC,p.id DESC`, s.places.version, s.places.version)
	if err != nil {
		return MapData{}, err
	}
	defer rows.Close()
	cov := MapCoverage{Total: len(photos)}
	index := map[string]int{}
	var prevPhoto, prevPlace string
	var prevTime int64
	seen := 0
	for rows.Next() {
		var path, id, label, code, gpsState string
		var size, mtime, taken int64
		var reliable, pending bool
		if err := rows.Scan(&path, &size, &mtime, &taken, &reliable, &id, &label, &code, &pending, &gpsState); err != nil {
			return MapData{}, err
		}
		p := visible[path]
		if p == nil || p.Size != size || p.ModTime.UnixNano() != mtime {
			prevPhoto = ""
			continue
		}
		seen++
		if pending {
			out.State = "indexing"
		}
		if id != "" {
			cov.Located++
		} else if pending {
			cov.Pending++
		} else {
			switch gpsState {
			case "missing":
				cov.NoGPS++
			case "unsupported":
				cov.Unsupported++
			case "invalid", "unreadable":
				cov.Invalid++
			default:
				cov.Unknown++
			}
		}
		if id == "" {
			prevPhoto = ""
			continue
		}
		i, ok := index[id]
		if !ok {
			i = len(out.Places)
			index[id] = i
			if id != "country:"+code && s.places.names[code] != "" {
				label += ", " + s.places.names[code]
			}
			out.Places = append(out.Places, MapPlace{Label: label, Country: code})
		}
		out.Places[i].Photos = append(out.Places[i].Photos, p.ID)
		if !reliable {
			prevPhoto = ""
			continue
		}
		if prevPhoto != "" && prevPlace != id && prevTime > taken && prevTime-taken <= int64(30*24*time.Hour) {
			out.Links = append(out.Links, [2]string{p.ID, prevPhoto})
		}
		prevPhoto, prevPlace, prevTime = p.ID, id, taken
	}
	if seen < len(photos) {
		cov.Pending += len(photos) - seen
		out.State = "indexing"
	}
	out.Coverage = &cov
	return out, rows.Err()
}
