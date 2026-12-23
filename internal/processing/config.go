// Package processing owns the durable index and single background worker.
package processing

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Enabled                                                                                bool
	People                                                                                 bool
	InitialBackfill                                                                        bool
	State, Cache, Backup, Mount, BackupMount, Places, PlacesSHA256, TagsProvider, TagsModel, TagsSHA256 string
	TagsProviderSHA256, TagsVersion                                                        string
	FaceProvider, FaceProviderSHA256, FaceModel, FaceModelSHA256, FaceVersion              string
	Previews                                                                               bool
	Zone                                                                                   *time.Location
	Start, End                                                                             int // minutes since local midnight
	PlaceRadiusKM                                                                          float64
	TagMinConfidence                                                                       float64
	FaceMinQuality                                                                         float64
	FaceMatchThreshold                                                                     float64
	PeopleMinPhotos                                                                        int
	MissingGrace                                                                           time.Duration
}

func ConfigFromEnv(cache string, previews bool) (Config, error) {
	on := os.Getenv("PIPHOTOS_PROCESSING")
	peopleOn := os.Getenv("PIPHOTOS_PEOPLE")
	backfillOn := os.Getenv("PIPHOTOS_INITIAL_BACKFILL")
	c := Config{
		Enabled: on == "true", People: peopleOn == "true", InitialBackfill: backfillOn == "true", Cache: cache, Previews: previews, Zone: time.Local,
		State:              env("PIPHOTOS_STATE", "/var/lib/piphotos/state"),
		Backup:             os.Getenv("PIPHOTOS_STATE_BACKUP"),
		Mount:              os.Getenv("PIPHOTOS_SOURCE_MOUNT"),
		BackupMount:        os.Getenv("PIPHOTOS_BACKUP_MOUNT"),
		Places:             os.Getenv("PIPHOTOS_PLACES"),
		PlacesSHA256:       os.Getenv("PIPHOTOS_PLACES_SHA256"),
		TagsProvider:       os.Getenv("PIPHOTOS_TAG_PROVIDER"),
		TagsProviderSHA256: os.Getenv("PIPHOTOS_TAG_PROVIDER_SHA256"),
		TagsModel:          os.Getenv("PIPHOTOS_TAG_MODEL"),
		TagsSHA256:         os.Getenv("PIPHOTOS_TAG_MODEL_SHA256"),
		TagsVersion:        os.Getenv("PIPHOTOS_TAG_MODEL_VERSION"),
		FaceProvider:       os.Getenv("PIPHOTOS_FACE_PROVIDER"),
		FaceProviderSHA256: os.Getenv("PIPHOTOS_FACE_PROVIDER_SHA256"),
		FaceModel:          os.Getenv("PIPHOTOS_FACE_MODEL"),
		FaceModelSHA256:    os.Getenv("PIPHOTOS_FACE_MODEL_SHA256"),
		FaceVersion:        os.Getenv("PIPHOTOS_FACE_MODEL_VERSION"),
		PlaceRadiusKM:      25, TagMinConfidence: 0.35, FaceMinQuality: 0.55, FaceMatchThreshold: 0.55, PeopleMinPhotos: 1, MissingGrace: 30 * 24 * time.Hour,
	}
	if on != "" && on != "true" && on != "false" {
		return c, fmt.Errorf("invalid_processing_switch")
	}
	if peopleOn != "" && peopleOn != "true" && peopleOn != "false" {
		return c, fmt.Errorf("invalid_people_switch")
	}
	if backfillOn != "" && backfillOn != "true" && backfillOn != "false" {
		return c, fmt.Errorf("invalid_initial_backfill_switch")
	}
	if !c.Enabled {
		return c, nil
	}
	var err error
	if v := os.Getenv("PIPHOTOS_TIME_ZONE"); v != "" {
		c.Zone, err = time.LoadLocation(v)
		if err != nil {
			return c, fmt.Errorf("invalid_time_zone")
		}
	}
	start, end, ok := strings.Cut(env("PIPHOTOS_PROCESSING_WINDOW", "01:00-05:00"), "-")
	if !ok {
		return c, fmt.Errorf("invalid_processing_window")
	}
	c.Start, err = minute(start)
	if err != nil {
		return c, err
	}
	c.End, err = minute(end)
	if err != nil || c.Start == c.End {
		return c, fmt.Errorf("invalid_processing_window")
	}
	if v := os.Getenv("PIPHOTOS_PLACE_RADIUS_KM"); v != "" {
		c.PlaceRadiusKM, err = strconv.ParseFloat(v, 64)
		if err != nil || !(c.PlaceRadiusKM > 0 && c.PlaceRadiusKM <= 100) {
			return c, fmt.Errorf("invalid_place_radius")
		}
	}
	if v := os.Getenv("PIPHOTOS_MISSING_GRACE_DAYS"); v != "" {
		days, err := strconv.Atoi(v)
		if err != nil || days < 1 || days > 3650 {
			return c, fmt.Errorf("invalid_missing_grace")
		}
		c.MissingGrace = time.Duration(days) * 24 * time.Hour
	}
	if v := os.Getenv("PIPHOTOS_TAG_MIN_CONFIDENCE"); v != "" {
		threshold, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(threshold) || math.IsInf(threshold, 0) || threshold < 0 || threshold > 1 {
			return c, fmt.Errorf("invalid_tag_min_confidence")
		}
		c.TagMinConfidence = threshold
	}
	if v := os.Getenv("PIPHOTOS_FACE_MIN_QUALITY"); v != "" {
		q, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(q) || math.IsInf(q, 0) || q < 0 || q > 1 {
			return c, fmt.Errorf("invalid_face_min_quality")
		}
		c.FaceMinQuality = q
	}
	if v := os.Getenv("PIPHOTOS_FACE_MATCH_THRESHOLD"); v != "" {
		th, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(th) || math.IsInf(th, 0) || th < 0 || th > 1 {
			return c, fmt.Errorf("invalid_face_match_threshold")
		}
		c.FaceMatchThreshold = th
	}
	if v := os.Getenv("PIPHOTOS_PEOPLE_MIN_PHOTOS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			return c, fmt.Errorf("invalid_people_min_photos")
		}
		c.PeopleMinPhotos = n
	}
	return c, nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func minute(s string) (int, error) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != 5 {
		return 0, fmt.Errorf("invalid_processing_window")
	}
	return 60*t.Hour() + t.Minute(), nil
}

type window struct {
	start, stop, cutoff time.Time
}

func windowAt(now time.Time, c Config) window {
	local := now.In(c.Zone)
	for _, offset := range []int{-1, 0, 1} {
		date := local.AddDate(0, 0, offset)
		start := wallTime(date, c.Start)
		endDate := date
		if c.End < c.Start {
			endDate = date.AddDate(0, 0, 1)
		}
		stop := wallTime(endDate, c.End)
		w := window{start: start, stop: stop, cutoff: stop.Add(-min(15*time.Minute, stop.Sub(start)/4))}
		if now.Before(stop) && stop.After(start) || offset == 1 {
			return w
		}
	}
	panic("unreachable processing window")
}

// Resolve a skipped local hour to the first real minute after that clock
// time. A repeated hour chooses its first occurrence.
func wallTime(date time.Time, minutes int) time.Time {
	y, m, d := date.Date()
	rough := time.Date(y, m, d, minutes/60, minutes%60, 0, 0, date.Location())
	_, oldOffset := rough.Add(-4 * time.Hour).Zone()
	_, newOffset := rough.Add(4 * time.Hour).Zone()
	if oldOffset == newOffset && rough.Hour()*60+rough.Minute() == minutes {
		return rough
	}
	for t := rough.Add(-4 * time.Hour); !t.After(rough.Add(4 * time.Hour)); t = t.Add(time.Minute) {
		v := t.In(date.Location())
		a, b, c := v.Date()
		if a == y && b == m && c == d && v.Hour()*60+v.Minute() >= minutes {
			return t
		}
	}
	return rough
}
