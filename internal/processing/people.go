package processing

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"piphotos/internal/library"
)

// PersonSummary and PersonDetail intentionally exclude raw face embedding
// vectors and private filesystem paths.
type PersonSummary struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Count     int      `json:"count"`
	CoverFace int64    `json:"coverFace"`
	Photos    []string `json:"photos"`
}

type PeopleData struct {
	State  string          `json:"state"`
	People []PersonSummary `json:"people"`
}

type FaceItem struct {
	ID      int64   `json:"id"`
	Photo   string  `json:"photo"`
	Status  string  `json:"status"`
	Quality float64 `json:"quality"`
}

type PersonDetail struct {
	ID    int64      `json:"id"`
	Name  string     `json:"name"`
	Faces []FaceItem `json:"faces"`
}

type PersonAction struct {
	Action   string `json:"action"`             // "rename", "merge", "forget"
	Name     string `json:"name,omitempty"`     // for rename (empty clears name)
	TargetID int64  `json:"targetId,omitempty"` // for merge
}

type FaceAction struct {
	Action string `json:"action"` // "confirm", "reject", "exclude", "split"
}

type FaceCropBox struct {
	PhotoPath  string
	X, Y, W, H float64
}

var (
	ErrPersonNotFound     = errors.New("person_not_found")
	ErrFaceNotFound       = errors.New("face_not_found")
	ErrInvalidPersonInput = errors.New("invalid_person_input")
)

func (s *Service) runFacesJob(ctx context.Context, j *work) result {
	if !s.cfg.People || s.faces == nil {
		return result{status: "deferred", code: "people_disabled"}
	}
	if !s.preview.Ready(&j.p) {
		ok, err := s.preview.Generate(ctx, &j.p)
		if err != nil && s.preview.Busy != nil && s.preview.Busy() {
			return result{status: "deferred", code: "foreground_preview"}
		}
		if err != nil || !ok {
			return result{status: "retry", code: "face_preview_error"}
		}
	}
	faces, err := s.faces.detect(ctx, s.preview.Path(&j.p))
	if err != nil {
		if errors.Is(err, errFaceConfig) {
			return result{status: "blocked", code: "face_provider_unavailable"}
		}
		return result{status: "retry", code: "face_provider_error"}
	}
	return result{apply: func(ctx context.Context, tx *sql.Tx) error {
		if !s.cfg.People {
			return nil
		}
		return s.storeDetectedFaces(ctx, tx, j.photo, j.revision, j.version, faces)
	}}
}

type personCluster struct {
	id             int64
	name           string
	sum            []float32
	centroid       []float32
	count          int
	photos         map[int64]bool
	rejectedPeople map[int64]bool
}

func (c *personCluster) add(vec []float32, photoID int64) {
	if len(vec) == 0 {
		return
	}
	if len(c.sum) == 0 {
		c.sum = make([]float32, len(vec))
	}
	if len(c.sum) == len(vec) {
		for i, v := range vec {
			c.sum[i] += v
		}
		c.centroid = normalizeVec(c.sum)
	}
	c.count++
	if photoID > 0 {
		if c.photos == nil {
			c.photos = make(map[int64]bool)
		}
		c.photos[photoID] = true
	}
}

func (c *personCluster) mergeFrom(other *personCluster) {
	if len(other.sum) > 0 && len(c.sum) == len(other.sum) {
		for i, v := range other.sum {
			c.sum[i] += v
		}
		c.centroid = normalizeVec(c.sum)
	} else if len(c.sum) == 0 && len(other.sum) > 0 {
		c.sum = append([]float32(nil), other.sum...)
		c.centroid = normalizeVec(c.sum)
	}
	c.count += other.count
	if c.photos == nil {
		c.photos = make(map[int64]bool)
	}
	for pid := range other.photos {
		c.photos[pid] = true
	}
	if len(other.rejectedPeople) > 0 {
		if c.rejectedPeople == nil {
			c.rejectedPeople = make(map[int64]bool)
		}
		for pid := range other.rejectedPeople {
			c.rejectedPeople[pid] = true
		}
	}
}

func normalizeVec(v []float32) []float32 {
	if len(v) == 0 {
		return nil
	}
	var nsq float64
	for _, x := range v {
		nsq += float64(x) * float64(x)
	}
	if nsq <= 1e-12 {
		return nil
	}
	inv := float32(1.0 / math.Sqrt(nsq))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

func (s *Service) storeDetectedFaces(ctx context.Context, tx *sql.Tx, photoID, revision int64, modelVersion string, faces []detectedFace) error {
	if len(faces) == 0 {
		return nil
	}
	// Track people already assigned to this photo so two faces in one group
	// shot are never merged into the same person.
	usedPeople := make(map[int64]bool)
	rows, err := tx.QueryContext(ctx, `
		SELECT person FROM faces
		WHERE photo=? AND revision=? AND person IS NOT NULL AND status<>'excluded'`,
		photoID, revision)
	if err != nil {
		return err
	}
	for rows.Next() {
		var pid int64
		if err := rows.Scan(&pid); err != nil {
			rows.Close()
			return err
		}
		usedPeople[pid] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	// Load per-person centroids from same-model embeddings to prevent
	// single-linkage chaining/drift.
	clusters := make(map[int64]*personCluster)
	erows, err := tx.QueryContext(ctx, `
		SELECT f.person, f.embedding FROM faces f
		JOIN photos p ON p.id=f.photo AND p.revision=f.revision AND p.missing_at IS NULL
		WHERE f.model=? AND f.person IS NOT NULL AND f.status<>'excluded' AND f.embedding IS NOT NULL`,
		modelVersion)
	if err != nil {
		return err
	}
	for erows.Next() {
		var pid int64
		var blob []byte
		if err := erows.Scan(&pid, &blob); err != nil {
			erows.Close()
			return err
		}
		if vec := decodeEmbedding(blob); len(vec) > 0 {
			pc := clusters[pid]
			if pc == nil {
				pc = &personCluster{id: pid}
				clusters[pid] = pc
			}
			pc.add(vec, 0)
		}
	}
	if err := erows.Err(); err != nil {
		erows.Close()
		return err
	}
	erows.Close()

	now := time.Now().Unix()
	for _, f := range faces {
		blob := encodeEmbedding(f.embedding)
		// Check if this exact face already exists on (photo, revision, model).
		var faceID int64
		var existingPerson sql.NullInt64
		err := tx.QueryRowContext(ctx, `
			SELECT id, person FROM faces
			WHERE photo=? AND revision=? AND model=? AND x=? AND y=? AND w=? AND h=?`,
			photoID, revision, modelVersion, f.x, f.y, f.w, f.h).Scan(&faceID, &existingPerson)
		if err == nil {
			if existingPerson.Valid {
				usedPeople[existingPerson.Int64] = true
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO faces(photo,revision,model,x,y,w,h,quality,embedding,status)
			VALUES(?,?,?,?,?,?,?,?,?,'suggested')`,
			photoID, revision, modelVersion, f.x, f.y, f.w, f.h, f.quality, blob)
		if err != nil {
			return err
		}
		faceID, err = res.LastInsertId()
		if err != nil {
			return err
		}

		rejected := make(map[int64]bool)
		rrows, err := tx.QueryContext(ctx, `SELECT person FROM face_rejections WHERE face=?`, faceID)
		if err != nil {
			return err
		}
		for rrows.Next() {
			var pid int64
			if err := rrows.Scan(&pid); err != nil {
				rrows.Close()
				return err
			}
			rejected[pid] = true
		}
		rrows.Close()

		// Find highest-scoring person by centroid cosine similarity.
		bestPerson := int64(0)
		bestScore := s.cfg.FaceMatchThreshold
		first := true
		for pid, pc := range clusters {
			if usedPeople[pid] || rejected[pid] || len(pc.centroid) == 0 {
				continue
			}
			sim := cosineSimilarity(f.embedding, pc.centroid)
			if sim >= s.cfg.FaceMatchThreshold && (first || sim > bestScore || (sim == bestScore && pid < bestPerson)) {
				bestScore = sim
				bestPerson = pid
				first = false
			}
		}
		if bestPerson == 0 {
			pres, err := tx.ExecContext(ctx, `INSERT INTO people(name,cover_face,created_at) VALUES(NULL,?,?)`, faceID, now)
			if err != nil {
				return err
			}
			bestPerson, err = pres.LastInsertId()
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE faces SET person=? WHERE id=?`, bestPerson, faceID); err != nil {
			return err
		}
		usedPeople[bestPerson] = true
		pc := clusters[bestPerson]
		if pc == nil {
			pc = &personCluster{id: bestPerson}
			clusters[bestPerson] = pc
		}
		pc.add(f.embedding, photoID)
	}
	return nil
}

func (s *Service) People(ctx context.Context, photos []*library.Photo) (PeopleData, error) {
	out := PeopleData{State: "ready", People: []PersonSummary{}}
	if !s.sourceAvailable() {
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
		SELECT pe.id, coalesce(pe.name,''), coalesce(pe.cover_face,0),
		       f.id, f.quality, p.path, p.size, p.mtime_ns
		FROM people pe
		JOIN faces f ON f.person=pe.id AND f.status<>'excluded'
		JOIN photos p ON p.id=f.photo AND p.revision=f.revision AND p.missing_at IS NULL
		ORDER BY pe.id, f.quality DESC, f.id`)
	if err != nil {
		return PeopleData{}, err
	}
	defer rows.Close()

	type acc struct {
		id         int64
		name       string
		coverFace  int64
		seenCover  bool
		bestFace   int64
		seenPhotos map[string]bool
		photos     []string
	}
	groups := make(map[int64]*acc)
	for rows.Next() {
		var pid, cover, fid, size, mtime int64
		var name, path string
		var quality float64
		if err := rows.Scan(&pid, &name, &cover, &fid, &quality, &path, &size, &mtime); err != nil {
			return PeopleData{}, err
		}
		p := visible[path]
		if p == nil || p.Size != size || p.ModTime.UnixNano() != mtime {
			continue
		}
		g := groups[pid]
		if g == nil {
			g = &acc{id: pid, name: name, coverFace: cover, bestFace: fid, seenPhotos: map[string]bool{}}
			groups[pid] = g
		}
		if fid == cover {
			g.seenCover = true
		}
		if !g.seenPhotos[p.ID] {
			g.seenPhotos[p.ID] = true
			g.photos = append(g.photos, p.ID)
		}
	}
	if err := rows.Err(); err != nil {
		return PeopleData{}, err
	}
	minPhotos := s.cfg.PeopleMinPhotos
	if minPhotos < 1 {
		minPhotos = 1
	}
	for _, g := range groups {
		if g.name == "" && len(g.photos) < minPhotos {
			continue
		}
		cover := g.coverFace
		if !g.seenCover || cover == 0 {
			cover = g.bestFace
		}
		out.People = append(out.People, PersonSummary{
			ID:        g.id,
			Name:      g.name,
			Count:     len(g.photos),
			CoverFace: cover,
			Photos:    g.photos,
		})
	}
	sort.Slice(out.People, func(i, j int) bool {
		ni := out.People[i].Name != ""
		nj := out.People[j].Name != ""
		if ni != nj {
			return ni
		}
		if out.People[i].Count != out.People[j].Count {
			return out.People[i].Count > out.People[j].Count
		}
		if out.People[i].Name != out.People[j].Name {
			return out.People[i].Name < out.People[j].Name
		}
		return out.People[i].ID < out.People[j].ID
	})
	return out, nil
}

func (s *Service) Person(ctx context.Context, personID int64, photos []*library.Photo) (PersonDetail, error) {
	if !s.sourceAvailable() {
		return PersonDetail{}, ErrSourceUnavailable
	}
	visible := make(map[string]*library.Photo, len(photos))
	for _, p := range photos {
		visible[p.Path] = p
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var name string
	if err := s.db.read.QueryRowContext(ctx, `SELECT coalesce(name,'') FROM people WHERE id=?`, personID).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PersonDetail{}, ErrPersonNotFound
		}
		return PersonDetail{}, err
	}
	rows, err := s.db.read.QueryContext(ctx, `
		SELECT f.id, f.status, f.quality, p.path, p.size, p.mtime_ns
		FROM faces f
		JOIN photos p ON p.id=f.photo AND p.revision=f.revision AND p.missing_at IS NULL
		WHERE f.person=? AND f.status<>'excluded'
		ORDER BY f.status='confirmed' DESC, f.quality DESC, f.id`, personID)
	if err != nil {
		return PersonDetail{}, err
	}
	defer rows.Close()
	detail := PersonDetail{ID: personID, Name: name, Faces: []FaceItem{}}
	for rows.Next() {
		var fid, size, mtime int64
		var status, path string
		var quality float64
		if err := rows.Scan(&fid, &status, &quality, &path, &size, &mtime); err != nil {
			return PersonDetail{}, err
		}
		p := visible[path]
		if p == nil || p.Size != size || p.ModTime.UnixNano() != mtime {
			continue
		}
		detail.Faces = append(detail.Faces, FaceItem{
			ID:      fid,
			Photo:   p.ID,
			Status:  status,
			Quality: quality,
		})
	}
	return detail, rows.Err()
}

func (s *Service) UpdatePerson(ctx context.Context, personID int64, req PersonAction) error {
	if !s.sourceAvailable() {
		return ErrSourceUnavailable
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM people WHERE id=?`, personID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrPersonNotFound
		}
		switch action {
		case "rename":
			name := strings.TrimSpace(req.Name)
			if utf8.RuneCountInString(name) > 64 {
				return ErrInvalidPersonInput
			}
			var val any
			if name != "" {
				val = name
			}
			_, err := tx.ExecContext(ctx, `UPDATE people SET name=? WHERE id=?`, val, personID)
			return err
		case "merge":
			if req.TargetID <= 0 || req.TargetID == personID {
				return ErrInvalidPersonInput
			}
			var targetExists int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM people WHERE id=?`, req.TargetID).Scan(&targetExists); err != nil {
				return err
			}
			if targetExists == 0 {
				return ErrPersonNotFound
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO face_rejections(face, person)
				SELECT face, ? FROM face_rejections WHERE person=?`, req.TargetID, personID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE faces SET person=? WHERE person=?`, req.TargetID, personID); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM people WHERE id=?`, personID)
			return err
		case "forget":
			if _, err := tx.ExecContext(ctx, `UPDATE faces SET person=NULL, status='excluded' WHERE person=?`, personID); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM people WHERE id=?`, personID)
			return err
		default:
			return ErrInvalidPersonInput
		}
	})
}

func (s *Service) UpdateFace(ctx context.Context, faceID int64, req FaceAction) error {
	if !s.sourceAvailable() {
		return ErrSourceUnavailable
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		var oldPerson sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT person FROM faces WHERE id=?`, faceID).Scan(&oldPerson); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrFaceNotFound
			}
			return err
		}
		now := time.Now().Unix()
		switch action {
		case "confirm":
			if !oldPerson.Valid {
				return ErrInvalidPersonInput
			}
			_, err := tx.ExecContext(ctx, `UPDATE faces SET status='confirmed' WHERE id=?`, faceID)
			return err
		case "exclude":
			_, err := tx.ExecContext(ctx, `UPDATE faces SET person=NULL, status='excluded' WHERE id=?`, faceID)
			return err
		case "reject":
			if oldPerson.Valid {
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO face_rejections(face,person) VALUES(?,?)`, faceID, oldPerson.Int64); err != nil {
					return err
				}
			}
			pres, err := tx.ExecContext(ctx, `INSERT INTO people(name,cover_face,created_at) VALUES(NULL,?,?)`, faceID, now)
			if err != nil {
				return err
			}
			newPID, err := pres.LastInsertId()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE faces SET person=?, status='suggested' WHERE id=?`, newPID, faceID); err != nil {
				return err
			}
			return cleanupEmptyPeople(ctx, tx, oldPerson)
		case "split":
			pres, err := tx.ExecContext(ctx, `INSERT INTO people(name,cover_face,created_at) VALUES(NULL,?,?)`, faceID, now)
			if err != nil {
				return err
			}
			newPID, err := pres.LastInsertId()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE faces SET person=?, status='suggested' WHERE id=?`, newPID, faceID); err != nil {
				return err
			}
			return cleanupEmptyPeople(ctx, tx, oldPerson)
		default:
			return ErrInvalidPersonInput
		}
	})
}

func cleanupEmptyPeople(ctx context.Context, tx *sql.Tx, person sql.NullInt64) error {
	if !person.Valid {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		DELETE FROM people WHERE id=?
		AND NOT EXISTS (SELECT 1 FROM faces WHERE person=? AND status<>'excluded')`,
		person.Int64, person.Int64)
	return err
}

func (s *Service) FaceCrop(ctx context.Context, faceID int64) (FaceCropBox, error) {
	if !s.sourceAvailable() {
		return FaceCropBox{}, ErrSourceUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var box FaceCropBox
	err := s.db.read.QueryRowContext(ctx, `
		SELECT p.path, f.x, f.y, f.w, f.h
		FROM faces f
		JOIN photos p ON p.id=f.photo AND p.revision=f.revision AND p.missing_at IS NULL
		WHERE f.id=? AND f.status<>'excluded'`, faceID).Scan(&box.PhotoPath, &box.X, &box.Y, &box.W, &box.H)
	if errors.Is(err, sql.ErrNoRows) {
		return FaceCropBox{}, ErrFaceNotFound
	}
	return box, err
}

func (s *Service) PurgePeople(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return transaction(ctx, s.db.write, func(tx *sql.Tx) error {
		for _, stmt := range []string{
			`DELETE FROM face_rejections`,
			`DELETE FROM faces`,
			`DELETE FROM people`,
			`DELETE FROM jobs WHERE type='faces'`,
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO people_purges(purged_at,scope) VALUES(?, 'all')`, time.Now().Unix())
		return err
	})
}

func consolidatePeopleTx(ctx context.Context, tx *sql.Tx, modelVersion string, threshold float64) (int, error) {
	mergeThreshold := threshold + 0.03
	if mergeThreshold > 0.95 {
		mergeThreshold = 0.95
	}
	clusters := make(map[int64]*personCluster)
	rows, err := tx.QueryContext(ctx, `
		SELECT f.id, f.person, coalesce(pe.name,''), f.photo, f.embedding
		FROM faces f
		JOIN people pe ON pe.id=f.person
		JOIN photos p ON p.id=f.photo AND p.revision=f.revision AND p.missing_at IS NULL
		WHERE f.model=? AND f.person IS NOT NULL AND f.status<>'excluded' AND f.embedding IS NOT NULL`,
		modelVersion)
	if err != nil {
		return 0, err
	}
	facePerson := make(map[int64]int64)
	for rows.Next() {
		var fid, pid, photoID int64
		var name string
		var blob []byte
		if err := rows.Scan(&fid, &pid, &name, &photoID, &blob); err != nil {
			rows.Close()
			return 0, err
		}
		vec := decodeEmbedding(blob)
		if len(vec) == 0 {
			continue
		}
		pc := clusters[pid]
		if pc == nil {
			pc = &personCluster{
				id:     pid,
				name:   strings.TrimSpace(name),
				photos: make(map[int64]bool),
			}
			clusters[pid] = pc
		}
		pc.add(vec, photoID)
		facePerson[fid] = pid
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	rrows, err := tx.QueryContext(ctx, `SELECT face, person FROM face_rejections`)
	if err != nil {
		return 0, err
	}
	for rrows.Next() {
		var fid, rejPID int64
		if err := rrows.Scan(&fid, &rejPID); err != nil {
			rrows.Close()
			return 0, err
		}
		if ownerPID, ok := facePerson[fid]; ok {
			if pc := clusters[ownerPID]; pc != nil {
				if pc.rejectedPeople == nil {
					pc.rejectedPeople = make(map[int64]bool)
				}
				pc.rejectedPeople[rejPID] = true
			}
		}
	}
	if err := rrows.Err(); err != nil {
		rrows.Close()
		return 0, err
	}
	rrows.Close()

	sharedPhotoCount := func(a, b *personCluster) int {
		if len(a.photos) > len(b.photos) {
			a, b = b, a
		}
		n := 0
		for pid := range a.photos {
			if b.photos[pid] {
				n++
			}
		}
		return n
	}

	pickOrder := func(a, b *personCluster) (dst, src *personCluster) {
		switch {
		case a.name != "" && b.name == "":
			return a, b
		case b.name != "" && a.name == "":
			return b, a
		case a.count > b.count:
			return a, b
		case b.count > a.count:
			return b, a
		case a.id < b.id:
			return a, b
		default:
			return b, a
		}
	}

	merges := 0
	for {
		ids := make([]int64, 0, len(clusters))
		for id := range clusters {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

		var bestDst, bestSrc *personCluster
		bestSim := mergeThreshold
		found := false
		for i := 0; i < len(ids); i++ {
			a := clusters[ids[i]]
			if len(a.centroid) == 0 {
				continue
			}
			for j := i + 1; j < len(ids); j++ {
				b := clusters[ids[j]]
				if len(b.centroid) == 0 {
					continue
				}
				if a.name != "" && b.name != "" {
					continue
				}
				dst, src := pickOrder(a, b)
				if a.rejectedPeople[b.id] || b.rejectedPeople[a.id] {
					continue
				}
				overlap := sharedPhotoCount(a, b)
				minCount := a.count
				if b.count < minCount {
					minCount = b.count
				}
				maxOverlap := minCount / 50
				if maxOverlap < 1 {
					maxOverlap = 1
				}
				sim := cosineSimilarity(a.centroid, b.centroid)
				eligible := (overlap == 0 && sim >= mergeThreshold) ||
					(minCount >= 10 && overlap <= maxOverlap && sim >= 0.65)
				if eligible && sim >= mergeThreshold && (!found || sim > bestSim) {
					bestSim = sim
					bestDst = dst
					bestSrc = src
					found = true
				}
			}
		}
		if !found {
			break
		}
		if _, err := tx.ExecContext(ctx, `UPDATE faces SET person=? WHERE person=?`, bestDst.id, bestSrc.id); err != nil {
			return merges, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM face_rejections WHERE person=?`, bestSrc.id); err != nil {
			return merges, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM people WHERE id=?`, bestSrc.id); err != nil {
			return merges, err
		}
		bestDst.mergeFrom(bestSrc)
		delete(clusters, bestSrc.id)
		merges++
	}
	return merges, nil
}

// ReclusterPeople reassigns unnamed suggested faces using centroid matching
// (highest-quality faces first) and consolidates split unnamed clusters while
// preserving named people, confirmed faces, excluded faces, and rejections.
func ReclusterPeople(ctx context.Context, stateDir, rootDir, cacheDir, modelVersion string, threshold, minQuality, minSize float64) (int, int, error) {
	if threshold < 0 || threshold > 1 || minQuality < 0 || minQuality > 1 || minSize < 0 || minSize > 1 {
		return 0, 0, ErrInvalidPersonInput
	}
	st, err := openStore(ctx, stateDir, rootDir, cacheDir, "")
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		st.read.Close()
		st.write.Close()
	}()

	var finalClusters, merges int
	err = transaction(ctx, st.write, func(tx *sql.Tx) error {
		mv := strings.TrimSpace(modelVersion)
		if mv == "" {
			err := tx.QueryRowContext(ctx, `
				SELECT model FROM faces
				WHERE status<>'excluded' AND embedding IS NOT NULL
				ORDER BY id DESC LIMIT 1`).Scan(&mv)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
		}

		// Prune unlocked suggested faces below minimum quality or box size.
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM faces
			WHERE model=? AND status='suggested'
			  AND (person IS NULL OR person IN (SELECT id FROM people WHERE name IS NULL OR trim(name)=''))
			  AND (quality < ? OR w < ? OR h < ?)`,
			mv, minQuality, minSize, minSize); err != nil {
			return err
		}

		clusters := make(map[int64]*personCluster)
		// Seed clusters from locked faces (confirmed or belonging to a named person).
		lrows, err := tx.QueryContext(ctx, `
			SELECT f.person, coalesce(pe.name,''), f.photo, f.embedding
			FROM faces f
			JOIN people pe ON pe.id=f.person
			JOIN photos p ON p.id=f.photo AND p.revision=f.revision AND p.missing_at IS NULL
			WHERE f.model=? AND f.person IS NOT NULL AND f.status<>'excluded' AND f.embedding IS NOT NULL
			  AND (f.status='confirmed' OR (pe.name IS NOT NULL AND trim(pe.name)<>''))`,
			mv)
		if err != nil {
			return err
		}
		for lrows.Next() {
			var pid, photoID int64
			var name string
			var blob []byte
			if err := lrows.Scan(&pid, &name, &photoID, &blob); err != nil {
				lrows.Close()
				return err
			}
			vec := decodeEmbedding(blob)
			if len(vec) == 0 {
				continue
			}
			pc := clusters[pid]
			if pc == nil {
				pc = &personCluster{
					id:     pid,
					name:   strings.TrimSpace(name),
					photos: make(map[int64]bool),
				}
				clusters[pid] = pc
			}
			pc.add(vec, photoID)
		}
		if err := lrows.Err(); err != nil {
			lrows.Close()
			return err
		}
		lrows.Close()

		// Load unlocked faces ordered by quality DESC, id ASC.
		type faceRec struct {
			id      int64
			photoID int64
			vec     []float32
		}
		var unlocked []faceRec
		urows, err := tx.QueryContext(ctx, `
			SELECT f.id, f.photo, f.embedding
			FROM faces f
			LEFT JOIN people pe ON pe.id=f.person
			JOIN photos p ON p.id=f.photo AND p.revision=f.revision AND p.missing_at IS NULL
			WHERE f.model=? AND f.status='suggested' AND f.embedding IS NOT NULL
			  AND (f.person IS NULL OR pe.name IS NULL OR trim(pe.name)='')
			ORDER BY f.quality DESC, f.id ASC`,
			mv)
		if err != nil {
			return err
		}
		for urows.Next() {
			var fid, photoID int64
			var blob []byte
			if err := urows.Scan(&fid, &photoID, &blob); err != nil {
				urows.Close()
				return err
			}
			if vec := decodeEmbedding(blob); len(vec) > 0 {
				unlocked = append(unlocked, faceRec{id: fid, photoID: photoID, vec: vec})
			}
		}
		if err := urows.Err(); err != nil {
			urows.Close()
			return err
		}
		urows.Close()

		// Load face rejections map.
		rejections := make(map[int64]map[int64]bool)
		rrows, err := tx.QueryContext(ctx, `SELECT face, person FROM face_rejections`)
		if err != nil {
			return err
		}
		for rrows.Next() {
			var fid, pid int64
			if err := rrows.Scan(&fid, &pid); err != nil {
				rrows.Close()
				return err
			}
			m := rejections[fid]
			if m == nil {
				m = make(map[int64]bool)
				rejections[fid] = m
			}
			m[pid] = true
		}
		if err := rrows.Err(); err != nil {
			rrows.Close()
			return err
		}
		rrows.Close()

		now := time.Now().Unix()
		for _, f := range unlocked {
			rej := rejections[f.id]
			bestPerson := int64(0)
			bestScore := threshold
			first := true
			for pid, pc := range clusters {
				if pc.photos[f.photoID] || rej[pid] || len(pc.centroid) == 0 {
					continue
				}
				sim := cosineSimilarity(f.vec, pc.centroid)
				if sim >= threshold && (first || sim > bestScore || (sim == bestScore && pid < bestPerson)) {
					bestScore = sim
					bestPerson = pid
					first = false
				}
			}
			if bestPerson == 0 {
				pres, err := tx.ExecContext(ctx, `INSERT INTO people(name,cover_face,created_at) VALUES(NULL,?,?)`, f.id, now)
				if err != nil {
					return err
				}
				bestPerson, err = pres.LastInsertId()
				if err != nil {
					return err
				}
				clusters[bestPerson] = &personCluster{
					id:     bestPerson,
					photos: make(map[int64]bool),
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE faces SET person=? WHERE id=?`, bestPerson, f.id); err != nil {
				return err
			}
			clusters[bestPerson].add(f.vec, f.photoID)
		}

		// Remove orphaned unnamed people and stale rejection targets.
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM people
			WHERE (name IS NULL OR trim(name)='')
			  AND NOT EXISTS (SELECT 1 FROM faces f WHERE f.person=people.id AND f.status<>'excluded')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM face_rejections
			WHERE NOT EXISTS (SELECT 1 FROM people p WHERE p.id=face_rejections.person)`); err != nil {
			return err
		}

		merges, err = consolidatePeopleTx(ctx, tx, mv, threshold)
		if err != nil {
			return err
		}

		// Refresh cover_face for unnamed people whose cover_face no longer belongs to them.
		if _, err := tx.ExecContext(ctx, `
			UPDATE people
			SET cover_face = (
				SELECT f.id FROM faces f
				WHERE f.person=people.id AND f.status<>'excluded'
				ORDER BY f.quality DESC, f.id ASC LIMIT 1
			)
			WHERE (name IS NULL OR trim(name)='')
			  AND NOT EXISTS (
				SELECT 1 FROM faces f
				WHERE f.id=people.cover_face AND f.person=people.id AND f.status<>'excluded'
			  )`); err != nil {
			return err
		}

		return tx.QueryRowContext(ctx, `
			SELECT count(DISTINCT f.person) FROM faces f
			JOIN photos p ON p.id=f.photo AND p.revision=f.revision AND p.missing_at IS NULL
			WHERE f.person IS NOT NULL AND f.status<>'excluded'`).Scan(&finalClusters)
	})
	return finalClusters, merges, err
}
