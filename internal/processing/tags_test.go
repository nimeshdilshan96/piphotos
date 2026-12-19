package processing

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestTagSuggestions(t *testing.T) {
	tags, err := decodeSuggestions([]byte(`[{"label":"dog","confidence":0.5},{"label":"private name","confidence":1},{"label":"Dog","confidence":0.95},{"label":"snow","confidence":0.7}]`))
	if err != nil || len(tags) != 2 || tags[0].value != "dog" || tags[0].confidence != .95 || tags[1].value != "snow" {
		t.Fatalf("unexpected suggestions %v %v", tags, err)
	}
	for _, bad := range []string{"null", "{}", "[] null", `[{"label":"cat","confidence":2}]`, `[{"label":"cat"}]`, `[{"label":"cat","confidence":1,"id":"x"}]`} {
		if _, err := decodeSuggestions([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	var out tagOutput
	if _, err := out.Write(make([]byte, 8193)); err == nil || !out.overflow {
		t.Fatal("unbounded output")
	}
	multi, err := decodeSuggestions([]byte(`[{"label":"Living Room","confidence":0.82},{"label":"ice cream","confidence":0.5}]`))
	if err != nil || len(multi) != 2 || multi[0].value != "living room" || multi[1].value != "ice cream" {
		t.Fatalf("multi-word labels failed: %+v %v", multi, err)
	}
	seen := make(map[string]bool, len(vocabulary))
	for _, label := range vocabulary {
		if seen[label] {
			t.Fatalf("duplicate vocabulary label: %q", label)
		}
		seen[label] = true
	}
}
func TestTaggerOptIn(t *testing.T) {
	if engine, err := openTagger(Config{}); engine != nil || err != nil {
		t.Fatal("default should be disabled")
	}
	if _, err := openTagger(Config{TagsProvider: "relative"}); err == nil {
		t.Fatal("accepted incomplete config")
	}
	path := filepath.Join(t.TempDir(), "model")
	data := []byte("test")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	if _, err := pinFile(path, hash, true); err == nil {
		t.Fatal("accepted non-executable provider")
	}
	if _, err := pinFile(path, hash+"0", false); err == nil {
		t.Fatal("accepted bad digest")
	}
	f, err := pinFile(path, hash, false)
	if err != nil || !f.unchanged() {
		t.Fatal("verification failed")
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if f.unchanged() {
		t.Fatal("missed replacement")
	}
}
