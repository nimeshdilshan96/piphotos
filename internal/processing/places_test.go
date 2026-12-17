package processing

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOfflinePlacesAndExactBorders(t *testing.T) {
	const dataset = `{
		"version":"synthetic-v1","attribution":"Synthetic data","license":"CC0","date":"2026-01-01",
		"countries":[
			{"code":"NO","name":"Norway","polygons":[[[[9,59],[12,59],[12,62],[9,62],[9,59]]]]},
			{"code":"LK","name":"Sri Lanka","polygons":[[[[79,6],[82,6],[82,10],[79,10],[79,6]]]]},
			{"code":"SE","name":"Sweden","polygons":[[[[12,59],[15,59],[15,62],[12,62],[12,59]]]]}
		],
		"cities":[
			{"id":"123","name":"Oslo","country":"NO","point":[10.75,59.91]},
			{"id":"124","name":"Colombo","country":"LK","point":[79.86,6.93]},
			{"id":"125","name":"Kandy","country":"LK","point":[80.63,7.29]}
		]
	}`
	file := filepath.Join(t.TempDir(), "synthetic.json")
	if err := os.WriteFile(file, []byte(dataset), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Places: file, PlacesSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(dataset))), PlaceRadiusKM: 25}
	index, err := openPlaces(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label, country, method string
		lat, lon               float64
	}{
		{"Oslo", "NO", "nearest_city", 59.92, 10.76},
		{"Colombo", "LK", "nearest_city", 6.91, 79.88},
		{"Kandy", "LK", "nearest_city", 7.31, 80.60},
		{"Sri Lanka", "LK", "country", 8.7, 80.1},
		{"", "", "ambiguous", 60, 12},
		{"", "", "unknown", 0, 10},
		{"Norway", "NO", "coastal_country", 58.99, 10},
		{"Sri Lanka", "LK", "coastal_country", 5.99, 80},
		{"", "", "ambiguous", 58.99, 12},
		{"", "", "unknown", 58.97, 10},
	} {
		p := index.resolve(tc.lat, tc.lon)
		if p.label != tc.label || p.country != tc.country || p.method != tc.method {
			t.Errorf("want %s/%s/%s, got %+v", tc.label, tc.country, tc.method, p)
		}
	}
	cfg.PlacesSHA256 = "bad"
	if _, err := openPlaces(cfg); err == nil {
		t.Fatal("unverified dataset accepted")
	}
}

func TestOvernightWindowAcrossMidnightAndDST(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Oslo")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Zone: zone, Start: 22 * 60, End: 4 * 60}
	night := time.Date(2026, 1, 1, 2, 0, 0, 0, zone)
	w := windowAt(night, cfg)
	if phaseAt(night, w) != "overnight" || w.start.Day() != 31 || w.stop.Day() != 1 || w.cutoff.Hour() != 3 {
		t.Fatalf("cross-midnight: %+v", w)
	}
	cfg.Start, cfg.End = 2*60+30, 4*60
	spring := time.Date(2026, 3, 29, 3, 10, 0, 0, zone)
	w = windowAt(spring, cfg)
	if w.start.Hour() != 3 || w.start.Minute() != 0 || phaseAt(spring, w) != "overnight" {
		t.Fatalf("spring forward: %+v", w)
	}
	fall := time.Date(2026, 10, 25, 0, 35, 0, 0, time.UTC)
	w = windowAt(fall, cfg)
	if !w.start.Equal(time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)) || w.stop.Sub(w.start) != 150*time.Minute {
		t.Fatalf("fall back: %+v", w)
	}
}

func TestBundledPlaces(t *testing.T) {
	idx, err := openPlaces(Config{PlaceRadiusKM: 25})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		lat, lon   float64
		city, code string
	}{
		{59.9139, 10.7522, "Oslo", "NO"},
		{6.9271, 79.8612, "Colombo", "LK"},
		{7.2906, 80.6337, "Kandy", "LK"},
		{48.8566, 2.3522, "Paris", "FR"},
		{0, -30, "", ""},
	} {
		got := idx.resolve(tc.lat, tc.lon)
		if got.label != tc.city || got.country != tc.code {
			t.Errorf("%s: %+v", tc.city, got)
		}
	}
	if _, err := openPlaces(Config{PlacesSHA256: "incomplete"}); err == nil {
		t.Fatal("ignored partial override")
	}
}
