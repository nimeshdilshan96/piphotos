package processing

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"piphotos/internal/library"
)

func TestTagReviewLifecycleAndUpgradePersistence(t *testing.T) {
	s, root := testIndex(t)
	s.cfg.TagMinConfidence = 0.35
	s.tagger = &tagger{version: "tags-v1:model-v1:aa:bb"}

	data := []byte("synthetic-photo-bytes")
	photoPath := filepath.Join(root, "sample.jpg")
	if err := os.WriteFile(photoPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(photoPath)
	if err != nil {
		t.Fatal(err)
	}
	p := &library.Photo{
		ID:      library.EncodeID("sample.jpg"),
		Path:    "sample.jpg",
		Name:    "sample.jpg",
		Size:    fi.Size(),
		ModTime: fi.ModTime(),
	}

	if _, err := s.db.write.Exec(`
		INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,observed_at)
		VALUES (1,?,'',?,?,1,'jpeg',100,100,1,'mtime',1);
		INSERT INTO annotations(photo,revision,origin,model,vocabulary,value,confidence,decision)
		VALUES
			(1,1,'suggestion','tags-v1:model-v1:aa:bb','1','dog',0.91,NULL),
			(1,1,'suggestion','tags-v1:model-v1:aa:bb','1','beach',0.72,NULL),
			(1,1,'suggestion','tags-v1:model-v1:aa:bb','1','sunset',0.20,NULL),
			(1,1,'suggestion','tags-v1:model-v1:aa:bb','1','snow',0.64,NULL);`,
		p.Path, p.Size, p.ModTime.UnixNano()); err != nil {
		t.Fatal(err)
	}

	// Below-threshold suggestion ("sunset" 0.20) is hidden.
	tags, err := s.PhotoTags(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 3 || tags[0].Value != "beach" || tags[1].Value != "dog" || tags[2].Value != "snow" {
		t.Fatalf("unexpected initial tags: %+v", tags)
	}

	// Validation checks.
	for _, bad := range []TagAction{
		{Action: "bogus", Value: "dog"},
		{Action: "add", Value: "   "},
		{Action: "add", Value: "bad!tag"},
		{Action: "add", Value: strings.Repeat("a", 65)},
		{Action: "rename", Value: "dog", NewValue: "Dog"},
		{Action: "accept", Value: "missing"},
		{Action: "remove", Value: "missing"},
		{Action: "rename", Value: "missing", NewValue: "other"},
	} {
		if _, err := s.UpdatePhotoTag(t.Context(), p, bad); err == nil {
			t.Errorf("expected error for %+v", bad)
		}
	}

	// Accept "dog", reject "beach", rename "snow" -> "Winter Storm", add manual "Favorite".
	if _, err := s.UpdatePhotoTag(t.Context(), p, TagAction{Action: "accept", Value: "dog"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdatePhotoTag(t.Context(), p, TagAction{Action: "reject", Value: "beach"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdatePhotoTag(t.Context(), p, TagAction{Action: "rename", Value: "snow", NewValue: "  Winter   Storm "}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdatePhotoTag(t.Context(), p, TagAction{Action: "add", Value: "Favorite"}); err != nil {
		t.Fatal(err)
	}

	// Verify immediate Tags() summary and privacy hygiene.
	summary, err := s.Tags(t.Context(), []*library.Photo{p})
	if err != nil {
		t.Fatal(err)
	}
	if summary.State != "ready" || len(summary.Tags) != 3 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	raw, _ := json.Marshal(summary)
	for _, forbidden := range []string{"sample.jpg", root} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("leaked %q in tags response: %s", forbidden, raw)
		}
	}

	// Simulate upgrade to model-v2 returning rejected "beach", rejected-via-rename "snow",
	// plus a new suggestion "ocean".
	s.tagger = &tagger{version: "tags-v1:model-v2:cc:dd"}
	newSuggestions := []tagSuggestion{
		{value: "beach", confidence: 0.99},
		{value: "snow", confidence: 0.95},
		{value: "ocean", confidence: 0.80},
	}
	tx, err := s.db.write.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range newSuggestions {
		if _, err := tx.ExecContext(t.Context(), `
			INSERT INTO annotations(photo,revision,origin,model,vocabulary,value,confidence)
			SELECT ?,?,'suggestion',?,'1',?,?
			WHERE NOT EXISTS (
				SELECT 1 FROM annotations
				WHERE photo=? AND revision=? AND value=? AND decision='rejected'
			)
			ON CONFLICT DO NOTHING`,
			1, 1, s.tagger.version, tag.value, tag.confidence,
			1, 1, tag.value); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	// Also insert an unreviewed model-v1 suggestion to verify obsolete pending tags are hidden.
	if _, err := tx.ExecContext(t.Context(), `
		INSERT INTO annotations(photo,revision,origin,model,vocabulary,value,confidence)
		VALUES (1,1,'suggestion','tags-v1:model-v1:aa:bb','1','cloud',0.88)`); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	after, err := s.PhotoTags(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]PhotoTag{}
	for _, tag := range after {
		got[tag.Value] = tag
	}
	if len(got) != 4 {
		t.Fatalf("after upgrade got %+v, want 4 tags (dog, favorite, winter storm, ocean)", after)
	}
	if got["dog"].Decision != "accepted" || got["dog"].Origin != "suggestion" {
		t.Errorf("accepted suggestion lost on upgrade: %+v", got["dog"])
	}
	if got["favorite"].Origin != "manual" || got["winter storm"].Origin != "manual" {
		t.Errorf("manual tags lost on upgrade: %+v", got)
	}
	if got["ocean"].Decision != "pending" || got["ocean"].Origin != "suggestion" {
		t.Errorf("new model suggestion missing: %+v", got["ocean"])
	}
	if _, ok := got["beach"]; ok {
		t.Errorf("rejected tag reappeared after upgrade: %+v", after)
	}
	if _, ok := got["snow"]; ok {
		t.Errorf("renamed source tag reappeared after upgrade: %+v", after)
	}
	if _, ok := got["cloud"]; ok {
		t.Errorf("obsolete unreviewed model-v1 tag leaked through: %+v", after)
	}

	// Remove manual tag and verify photo-not-indexed error on unknown file.
	if _, err := s.UpdatePhotoTag(t.Context(), p, TagAction{Action: "remove", Value: "favorite"}); err != nil {
		t.Fatal(err)
	}
	unindexed := &library.Photo{ID: "x", Path: "missing.jpg", Size: 1, ModTime: time.Unix(0, 1)}
	if _, err := s.UpdatePhotoTag(t.Context(), unindexed, TagAction{Action: "add", Value: "cat"}); !errors.Is(err, ErrPhotoNotIndexed) {
		t.Fatalf("want ErrPhotoNotIndexed, got %v", err)
	}
}

func TestDuplicateReviewConfirmedByDigest(t *testing.T) {
	s, root := testIndex(t)
	same := []byte("identical-photo-content-123456")
	other := []byte("different-photo-content-123456") // same length as same!
	sim1 := []byte("similar-photo-a")
	sim2 := []byte("similar-photo-b")

	writeFile := func(name string, body []byte) (*library.Photo, [32]byte) {
		full := filepath.Join(root, name)
		if err := os.WriteFile(full, body, 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(full)
		if err != nil {
			t.Fatal(err)
		}
		return &library.Photo{
			ID:      library.EncodeID(name),
			Path:    name,
			Name:    name,
			Size:    fi.Size(),
			ModTime: fi.ModTime(),
		}, sha256.Sum256(body)
	}

	p1, h1 := writeFile("a.jpg", same)
	p2, h2 := writeFile("b.jpg", same)
	p3, h3 := writeFile("c.jpg", same)
	p4, h4 := writeFile("d.jpg", other)
	p5, h5 := writeFile("e.jpg", sim1)
	p6, h6 := writeFile("f.jpg", sim2)
	p7, h7 := writeFile("g.jpg", same) // missing in DB

	sameSum := sha256.Sum256(same)
	otherSum := sha256.Sum256(other)
	all := []*library.Photo{p1, p2, p3, p4, p5, p6, p7}
	for i, p := range all {
		var missing any
		if i == 6 {
			missing = time.Now().Unix()
		}
		if _, err := s.db.write.Exec(`
			INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,observed_at,missing_at)
			VALUES (?,?, '', ?, ?, 1, 'jpeg', 10, 10, ?, 'mtime', 1, ?)`,
			i+1, p.Path, p.Size, p.ModTime.UnixNano(), int64(i+1), missing); err != nil {
			t.Fatal(err)
		}
	}
	// Confirmed exact digests for p1, p2, p3; mismatched digest for p4.
	for _, id := range []int{1, 2, 3, 7} {
		if _, err := s.db.write.Exec(`INSERT INTO fingerprints(photo,revision,version,digest) VALUES (?,1,'exact-1',?)`, id, sameSum[:]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.write.Exec(`INSERT INTO fingerprints(photo,revision,version,digest) VALUES (4,1,'exact-1',?)`, otherSum[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.write.Exec(`
		INSERT INTO duplicates(photo,revision,candidate,candidate_revision,method) VALUES
			(1,1,2,1,'exact'),
			(2,1,3,1,'exact'),
			(1,1,4,1,'exact'),
			(1,1,7,1,'exact'),
			(5,1,6,1,'similar')`); err != nil {
		t.Fatal(err)
	}

	data, err := s.Duplicates(t.Context(), all)
	if err != nil {
		t.Fatal(err)
	}
	if data.State != "ready" || len(data.Groups) != 2 {
		t.Fatalf("unexpected duplicates: %+v", data)
	}
	if data.Groups[0].Method != "exact" || len(data.Groups[0].Photos) != 3 {
		t.Fatalf("expected exact group of 3 (excluding mismatched p4 and missing p7), got %+v", data.Groups[0])
	}
	if data.Groups[1].Method != "similar" || len(data.Groups[1].Photos) != 2 {
		t.Fatalf("expected similar group of 2, got %+v", data.Groups[1])
	}
	raw, _ := json.Marshal(data)
	for _, forbidden := range []string{"a.jpg", "b.jpg", "digest", root} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("leaked %q in duplicates response: %s", forbidden, raw)
		}
	}
	// Verify original files were untouched.
	for _, check := range []struct {
		p *library.Photo
		h [32]byte
	}{{p1, h1}, {p2, h2}, {p3, h3}, {p4, h4}, {p5, h5}, {p6, h6}, {p7, h7}} {
		gotBytes, err := os.ReadFile(filepath.Join(root, check.p.Path))
		if err != nil {
			t.Fatalf("missing original %s: %v", check.p.Path, err)
		}
		if sha256.Sum256(gotBytes) != check.h {
			t.Fatalf("original modified: %s", check.p.Path)
		}
	}
}
