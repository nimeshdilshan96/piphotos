package processing

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"piphotos/internal/library"
)

func syntheticVec(dim int, angle float64) []float64 {
	vec := make([]float64, dim)
	vec[0] = math.Cos(angle)
	vec[1] = math.Sin(angle)
	return vec
}

func TestSchemaMigrationV1ToV2AndRestore(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "photos")
	cache := filepath.Join(base, "cache")
	state := filepath.Join(base, "state")
	backupV1 := filepath.Join(base, "v1-backup.db")
	for _, d := range []string{root, cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}

	// Build a v1 SQLite database fixture.
	v1Path := filepath.Join(state, "library.db")
	createSQLiteFixture(t, v1Path, schema+`
		INSERT INTO settings VALUES ('last_scan','12345');
		INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,observed_at)
		VALUES (1,'a.jpg','',10,1,1,'jpeg',100,100,1,'mtime',1);`)
	if err := os.Chmod(v1Path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(v1Path, backupV1); err != nil {
		t.Fatal(err)
	}

	// Opening v1 migrates cleanly to v2 preserving existing rows.
	st, err := openStore(t.Context(), state, root, cache, "")
	if err != nil {
		t.Fatal(err)
	}
	var ver, photos int
	if err := st.read.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&ver); err != nil || ver != 2 {
		t.Fatalf("user_version = %d err=%v, want 2", ver, err)
	}
	if err := st.read.QueryRowContext(t.Context(), "SELECT count(*) FROM photos").Scan(&photos); err != nil || photos != 1 {
		t.Fatalf("photos = %d err=%v, want 1", photos, err)
	}
	// RestoreState accepts v1 backup into a fresh directory.
	restoreV1Dir := filepath.Join(base, "restore-v1")
	if err := RestoreState(t.Context(), backupV1, restoreV1Dir, root, cache); err != nil {
		t.Fatalf("restore v1 failed: %v", err)
	}
	// Create a v2 backup and verify RestoreState accepts v2 as well.
	backupV2 := filepath.Join(base, "v2-backup.db")
	if _, err := st.write.ExecContext(t.Context(), "VACUUM INTO ?", backupV2); err != nil {
		t.Fatal(err)
	}
	st.read.Close()
	st.write.Close()

	restoreV2Dir := filepath.Join(base, "restore-v2")
	if err := RestoreState(t.Context(), backupV2, restoreV2Dir, root, cache); err != nil {
		t.Fatalf("restore v2 failed: %v", err)
	}
}

func TestFaceDecodeAndClusteringLifecycle(t *testing.T) {
	s, root := testIndex(t)
	s.cfg.People = true
	s.cfg.FaceMinQuality = 0.55
	s.cfg.FaceMatchThreshold = 0.75

	// Decode validation: valid, low-quality/tiny skipped, malformed rejected.
	rawValid, _ := json.Marshal([]map[string]any{
		{"x": 0.1, "y": 0.1, "w": 0.2, "h": 0.2, "quality": 0.9, "embedding": syntheticVec(64, 0.0)},
		{"x": 0.5, "y": 0.1, "w": 0.01, "h": 0.01, "quality": 0.9, "embedding": syntheticVec(64, 0.5)}, // tiny -> skip
		{"x": 0.5, "y": 0.5, "w": 0.2, "h": 0.2, "quality": 0.2, "embedding": syntheticVec(64, 0.5)},   // low quality -> skip
	})
	decoded, err := decodeFaces(rawValid, 0.55)
	if err != nil || len(decoded) != 1 {
		t.Fatalf("decodeFaces valid = %d err=%v, want 1", len(decoded), err)
	}
	for _, bad := range []string{
		`null`,
		`{}`,
		`[{"x":-0.1,"y":0,"w":0.2,"h":0.2,"quality":0.9,"embedding":[1]}]`,
		`[{"x":0.1,"y":0.1,"w":0.2,"h":0.2,"quality":0.9,"embedding":[0,0]}]`,
		`[{"x":0.1,"y":0.1,"w":0.2,"h":0.2,"quality":0.9,"extra":1,"embedding":[1]}]`,
	} {
		if _, err := decodeFaces([]byte(bad), 0.55); err == nil {
			t.Errorf("accepted invalid faces payload: %s", bad)
		}
	}

	// Create 3 synthetic photos.
	var photos []*library.Photo
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("p%d.jpg", i)
		full := filepath.Join(root, name)
		if err := os.WriteFile(full, []byte("img"), 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(full)
		if err != nil {
			t.Fatal(err)
		}
		p := &library.Photo{ID: library.EncodeID(name), Path: name, Name: name, Size: fi.Size(), ModTime: fi.ModTime()}
		photos = append(photos, p)
		if _, err := s.db.write.Exec(`
			INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,observed_at)
			VALUES (?,?,'',?,?,1,'jpeg',100,100,?,'mtime',1)`,
			i, p.Path, p.Size, p.ModTime.UnixNano(), int64(i)); err != nil {
			t.Fatal(err)
		}
	}

	toDetected := func(x float64, angle float64) detectedFace {
		v64 := syntheticVec(64, angle)
		v32 := make([]float32, 64)
		for i, v := range v64 {
			v32[i] = float32(v)
		}
		return detectedFace{x: x, y: 0.1, w: 0.2, h: 0.2, quality: 0.9, embedding: v32}
	}

	// Photo 1: group shot with two identical-angle faces -> must NOT be merged into the same person!
	// Photo 2: matches person A (angle 0.05 -> cos ~0.999).
	// Photo 3: distinct person B (angle 1.5 -> cos ~0.07).
	if err := transaction(t.Context(), s.db.write, func(tx *sql.Tx) error {
		if err := s.storeDetectedFaces(t.Context(), tx, 1, 1, "faces-v1:m1", []detectedFace{
			toDetected(0.1, 0.0),
			toDetected(0.5, 0.0),
		}); err != nil {
			return err
		}
		if err := s.storeDetectedFaces(t.Context(), tx, 2, 1, "faces-v1:m1", []detectedFace{
			toDetected(0.2, 0.05),
		}); err != nil {
			return err
		}
		return s.storeDetectedFaces(t.Context(), tx, 3, 1, "faces-v1:m1", []detectedFace{
			toDetected(0.2, 1.5),
		})
	}); err != nil {
		t.Fatal(err)
	}

	data, err := s.People(t.Context(), photos)
	if err != nil {
		t.Fatal(err)
	}
	if data.State != "ready" || len(data.People) != 3 {
		t.Fatalf("expected 3 people (same-photo split + 1 match + 1 distinct), got %+v", data)
	}
	raw, _ := json.Marshal(data)
	for _, forbidden := range []string{"embedding", "p1.jpg", root} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("leaked %q in people response: %s", forbidden, raw)
		}
	}

	// Rename top person (count 2) to "Alice".
	aliceID := data.People[0].ID
	otherID := data.People[1].ID
	thirdID := data.People[2].ID
	if err := s.UpdatePerson(t.Context(), aliceID, PersonAction{Action: "rename", Name: "Alice"}); err != nil {
		t.Fatal(err)
	}
	detail, err := s.Person(t.Context(), aliceID, photos)
	if err != nil || detail.Name != "Alice" || len(detail.Faces) != 2 {
		t.Fatalf("unexpected detail: %+v %v", detail, err)
	}
	faceID := detail.Faces[0].ID
	if err := s.UpdateFace(t.Context(), faceID, FaceAction{Action: "confirm"}); err != nil {
		t.Fatal(err)
	}
	// Reject second face from Alice -> moves to new unnamed group and records rejection.
	secondFace := detail.Faces[1].ID
	if err := s.UpdateFace(t.Context(), secondFace, FaceAction{Action: "reject"}); err != nil {
		t.Fatal(err)
	}
	var rejCount int
	if err := s.db.read.QueryRow(`SELECT count(*) FROM face_rejections WHERE face=? AND person=?`, secondFace, aliceID).Scan(&rejCount); err != nil || rejCount != 1 {
		t.Fatalf("expected rejection recorded, got %d %v", rejCount, err)
	}
	// Merge otherID into aliceID, then split & exclude.
	if err := s.UpdatePerson(t.Context(), otherID, PersonAction{Action: "merge", TargetID: aliceID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Person(t.Context(), otherID, photos); !errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("merged person should be gone, got %v", err)
	}
	// Forget thirdID.
	if err := s.UpdatePerson(t.Context(), thirdID, PersonAction{Action: "forget"}); err != nil {
		t.Fatal(err)
	}
	// FaceCrop returns normalized box for active face, ErrFaceNotFound for excluded.
	box, err := s.FaceCrop(t.Context(), faceID)
	if err != nil || box.PhotoPath == "" {
		t.Fatalf("unexpected FaceCrop: %+v %v", box, err)
	}
	// PurgePeople wipes all faces, people, rejections, face jobs, and logs purge row.
	if err := s.PurgePeople(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"faces", "people", "face_rejections"} {
		var n int
		if err := s.db.read.QueryRow("SELECT count(*) FROM " + tbl).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s not empty after purge: %d %v", tbl, n, err)
		}
	}
	var purges int
	if err := s.db.read.QueryRow("SELECT count(*) FROM people_purges").Scan(&purges); err != nil || purges != 1 {
		t.Fatalf("expected 1 purge record, got %d %v", purges, err)
	}
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}
