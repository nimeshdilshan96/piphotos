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

	// Verify PeopleMinPhotos hides unnamed clusters below the minimum while keeping named ones.
	s.cfg.PeopleMinPhotos = 3
	filtered, err := s.People(t.Context(), photos)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.People) != 0 {
		t.Fatalf("expected 0 visible people (all unnamed < 3 photos), got %+v", filtered.People)
	}
	s.cfg.PeopleMinPhotos = 1

	// Rename top person (count 2) to "Alice".
	aliceID := data.People[0].ID
	otherID := data.People[1].ID
	thirdID := data.People[2].ID
	if err := s.UpdatePerson(t.Context(), aliceID, PersonAction{Action: "rename", Name: "Alice"}); err != nil {
		t.Fatal(err)
	}
	s.cfg.PeopleMinPhotos = 3
	filteredNamed, err := s.People(t.Context(), photos)
	if err != nil {
		t.Fatal(err)
	}
	if len(filteredNamed.People) != 1 || filteredNamed.People[0].ID != aliceID {
		t.Fatalf("expected named person Alice kept despite count < 3, got %+v", filteredNamed.People)
	}
	s.cfg.PeopleMinPhotos = 1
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

func TestCentroidClusteringConsolidationAndRecluster(t *testing.T) {
	s, root := testIndex(t)
	s.cfg.People = true
	s.cfg.FaceMinQuality = 0.55
	// cos(0.75) ~= 0.7317, cos(0.60) ~= 0.8253, cos(1.20) ~= 0.3624
	s.cfg.FaceMatchThreshold = 0.75

	addPhoto := func(id int64, name string) {
		full := filepath.Join(root, name)
		if err := os.WriteFile(full, []byte("img"), 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(full)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.write.Exec(`
			INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,observed_at)
			VALUES (?,?,'',?,?,1,'jpeg',100,100,?,'mtime',1)`,
			id, name, fi.Size(), fi.ModTime().UnixNano(), id); err != nil {
			t.Fatal(err)
		}
	}
	toFace := func(x, q, angle float64) detectedFace {
		v64 := syntheticVec(64, angle)
		v32 := make([]float32, 64)
		for i, v := range v64 {
			v32[i] = float32(v)
		}
		return detectedFace{x: x, y: 0.1, w: 0.2, h: 0.2, quality: q, embedding: v32}
	}

	// 1. Centroid matching prevents single-linkage drift/chaining:
	// Face 1 at 0.0 seeds cluster A (centroid 0.0).
	// Face 2 at 0.65 joins A (cos(0.65)=0.796 >= 0.75); centroid moves to 0.325.
	// Face 3 at 1.25 has cos(1.25-0.65)=0.825 against Face 2 (would chain under single-linkage!),
	// but cos(1.25-0.325)=0.602 < 0.75 against centroid -> MUST form a separate cluster!
	for i := 1; i <= 3; i++ {
		addPhoto(int64(i), fmt.Sprintf("c%d.jpg", i))
	}
	if err := transaction(t.Context(), s.db.write, func(tx *sql.Tx) error {
		if err := s.storeDetectedFaces(t.Context(), tx, 1, 1, "m1", []detectedFace{toFace(0.1, 0.9, 0.0)}); err != nil {
			return err
		}
		if err := s.storeDetectedFaces(t.Context(), tx, 2, 1, "m1", []detectedFace{toFace(0.1, 0.9, 0.65)}); err != nil {
			return err
		}
		return s.storeDetectedFaces(t.Context(), tx, 3, 1, "m1", []detectedFace{toFace(0.1, 0.9, 1.25)})
	}); err != nil {
		t.Fatal(err)
	}
	var distinct int
	if err := s.db.read.QueryRow(`SELECT count(DISTINCT person) FROM faces WHERE status<>'excluded'`).Scan(&distinct); err != nil || distinct != 2 {
		t.Fatalf("expected 2 clusters (no single-linkage chaining), got %d err=%v", distinct, err)
	}

	// 2. consolidatePeopleTx merges close unnamed clusters, preserves same-photo
	// separation, and never merges two differently named people.
	addPhoto(4, "c4.jpg")
	addPhoto(5, "c5.jpg")
	addPhoto(6, "c6.jpg")
	addPhoto(7, "c7.jpg")
	var pU1, pU2, pSame, pNamed1, pNamed2 int64
	if err := transaction(t.Context(), s.db.write, func(tx *sql.Tx) error {
		insertP := func(name string) int64 {
			var n any
			if name != "" {
				n = name
			}
			r, err := tx.Exec(`INSERT INTO people(name,created_at) VALUES(?,1)`, n)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := r.LastInsertId()
			return id
		}
		insertF := func(photo, person int64, x, q, angle float64, status string) {
			f := toFace(x, q, angle)
			if _, err := tx.Exec(`INSERT INTO faces(photo,revision,model,x,y,w,h,quality,embedding,person,status) VALUES(?,1,'m2',?,0.1,0.2,0.2,?,?,?,?)`,
				photo, x, q, encodeEmbedding(f.embedding), person, status); err != nil {
				t.Fatal(err)
			}
		}
		pU1 = insertP("")
		pU2 = insertP("")
		pSame = insertP("")
		pNamed1 = insertP("Alice")
		pNamed2 = insertP("Bob")

		// pU1 and pU2 are very close on different photos -> MUST merge.
		insertF(4, pU1, 0.1, 0.9, 0.0, "suggested")
		insertF(5, pU2, 0.1, 0.9, 0.01, "suggested")
		// pSame shares photo 4 with pU1 -> MUST NOT merge with pU1/pU2.
		insertF(4, pSame, 0.5, 0.9, 0.05, "suggested")
		// Two named people very close on different photos -> MUST NOT merge.
		insertF(6, pNamed1, 0.1, 0.9, 2.0, "suggested")
		insertF(7, pNamed2, 0.1, 0.9, 2.02, "suggested")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var merges int
	if err := transaction(t.Context(), s.db.write, func(tx *sql.Tx) error {
		var err error
		merges, err = consolidatePeopleTx(t.Context(), tx, "m2", 0.75)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if merges != 1 {
		t.Fatalf("expected exactly 1 safe merge (pU1+pU2), got %d", merges)
	}
	var stillNamed int
	if err := s.db.read.QueryRow(`SELECT count(*) FROM people WHERE id IN (?,?)`, pNamed1, pNamed2).Scan(&stillNamed); err != nil || stillNamed != 2 {
		t.Fatalf("named people must never merge, got %d err=%v", stillNamed, err)
	}
	var pSamePerson int64
	if err := s.db.read.QueryRow(`SELECT person FROM faces WHERE photo=4 AND x=0.5`).Scan(&pSamePerson); err != nil || pSamePerson != pSame {
		t.Fatalf("same-photo face should stay separate, got %d err=%v", pSamePerson, err)
	}

	// 3. ReclusterPeople preserves named people, confirmed faces, excluded faces,
	// and face_rejections while regrouping suggested faces cleanly.
	stateDir := s.cfg.State
	cacheDir := s.cfg.Cache
	addPhoto(8, "c8.jpg")
	addPhoto(9, "c9.jpg")
	addPhoto(10, "c10.jpg")
	addPhoto(11, "c11.jpg")
	// Add a confirmed face, an excluded face, a rejection, and low-q/tiny faces on m2.
	var rejFaceID int64
	if err := transaction(t.Context(), s.db.write, func(tx *sql.Tx) error {
		// Face on photo 8 near Alice (angle 2.01) but explicitly rejected from Alice.
		f8 := toFace(0.1, 0.85, 2.01)
		res, err := tx.Exec(`INSERT INTO faces(photo,revision,model,x,y,w,h,quality,embedding,person,status) VALUES(8,1,'m2',0.1,0.1,0.2,0.2,0.85,?,?, 'suggested')`,
			encodeEmbedding(f8.embedding), pU1)
		if err != nil {
			return err
		}
		rejFaceID, _ = res.LastInsertId()
		if _, err := tx.Exec(`INSERT INTO face_rejections(face,person) VALUES(?,?)`, rejFaceID, pNamed1); err != nil {
			return err
		}
		// Excluded face on photo 9 must remain excluded.
		f9 := toFace(0.1, 0.85, 2.01)
		if _, err := tx.Exec(`INSERT INTO faces(photo,revision,model,x,y,w,h,quality,embedding,person,status) VALUES(9,1,'m2',0.1,0.1,0.2,0.2,0.85,?,NULL,'excluded')`,
			encodeEmbedding(f9.embedding)); err != nil {
			return err
		}
		// Unlocked low-quality face on photo 10 -> MUST be pruned.
		f10 := toFace(0.1, 0.30, 0.0)
		if _, err := tx.Exec(`INSERT INTO faces(photo,revision,model,x,y,w,h,quality,embedding,person,status) VALUES(10,1,'m2',0.1,0.1,0.2,0.2,0.30,?,?, 'suggested')`,
			encodeEmbedding(f10.embedding), pU1); err != nil {
			return err
		}
		// Unlocked tiny face on photo 11 -> MUST be pruned.
		f11 := toFace(0.1, 0.90, 0.0)
		if _, err := tx.Exec(`INSERT INTO faces(photo,revision,model,x,y,w,h,quality,embedding,person,status) VALUES(11,1,'m2',0.1,0.1,0.04,0.04,0.90,?,?, 'suggested')`,
			encodeEmbedding(f11.embedding), pU1); err != nil {
			return err
		}
		// Mark photo 6's face confirmed.
		if _, err := tx.Exec(`UPDATE faces SET status='confirmed' WHERE photo=6`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Close service DB handles before ReclusterPeople opens store.
	s.db.read.Close()
	s.db.write.Close()
	clusters, _, err := ReclusterPeople(t.Context(), stateDir, root, cacheDir, "m2", 0.75, 0.55, 0.06)
	if err != nil {
		t.Fatalf("ReclusterPeople failed: %v", err)
	}
	if clusters < 3 {
		t.Fatalf("expected at least 3 clusters (Alice, Bob, pU/pSame), got %d", clusters)
	}
	// Re-open to verify invariants.
	st, err := openStore(t.Context(), stateDir, root, cacheDir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer st.read.Close()
	defer st.write.Close()
	var pruned int
	if err := st.read.QueryRow(`SELECT count(*) FROM faces WHERE photo IN (10,11)`).Scan(&pruned); err != nil || pruned != 0 {
		t.Fatalf("low-quality/tiny unlocked faces should be pruned, got %d err=%v", pruned, err)
	}
	var rejPerson int64
	if err := st.read.QueryRow(`SELECT person FROM faces WHERE id=?`, rejFaceID).Scan(&rejPerson); err != nil || rejPerson == pNamed1 {
		t.Fatalf("rejected face must not be assigned back to Alice (%d), got %d err=%v", pNamed1, rejPerson, err)
	}
	var exclStatus string
	if err := st.read.QueryRow(`SELECT status FROM faces WHERE photo=9`).Scan(&exclStatus); err != nil || exclStatus != "excluded" {
		t.Fatalf("excluded face status changed: %q err=%v", exclStatus, err)
	}
	var confStatus string
	if err := st.read.QueryRow(`SELECT status FROM faces WHERE photo=6`).Scan(&confStatus); err != nil || confStatus != "confirmed" {
		t.Fatalf("confirmed face status changed: %q err=%v", confStatus, err)
	}
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}
