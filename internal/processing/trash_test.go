package processing

import (
	"testing"
)

func TestMarkTrashedAndDeletePhotos(t *testing.T) {
	s, _ := testIndex(t)
	ctx := t.Context()

	// Seed two photos, observations, annotation, job, person, and faces.
	if _, err := s.db.write.Exec(`
		INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,observed_at) VALUES
		  (1,'del1.jpg','',100,1,1,'jpeg',10,10,1,'mtime',1),
		  (2,'keep.jpg','',100,2,1,'jpeg',10,10,2,'mtime',1);
		INSERT INTO observations(path,size,mtime_ns,scan) VALUES
		  ('del1.jpg',100,1,1),
		  ('keep.jpg',100,2,1);
		INSERT INTO annotations(photo,revision,origin,model,vocabulary,value,confidence,decision)
		  VALUES (1,1,'favorite','owner','favorite','favorite',NULL,'accepted');
		INSERT INTO jobs(type,photo,revision,version,status,priority,enqueued_at,available_at)
		  VALUES ('tags',1,1,'v1','completed',0,1,1);
		INSERT INTO people(id,name,cover_face,created_at) VALUES
		  (10,'Solo',100,1),
		  (11,'Shared',101,1);
		INSERT INTO faces(id,photo,revision,model,x,y,w,h,quality,embedding,person,status) VALUES
		  (100,1,1,'m1',0.1,0.1,0.2,0.2,0.9,NULL,10,'suggested'),
		  (101,1,1,'m1',0.5,0.1,0.2,0.2,0.95,NULL,11,'suggested'),
		  (102,2,1,'m1',0.1,0.1,0.2,0.2,0.8,NULL,11,'suggested');
	`); err != nil {
		t.Fatal(err)
	}

	// MarkTrashed sets missing_at immediately while preserving rows for restore.
	if err := s.MarkTrashed(ctx, []string{"del1.jpg"}); err != nil {
		t.Fatal(err)
	}
	var missing int
	if err := s.db.read.QueryRow(`SELECT count(*) FROM photos WHERE path='del1.jpg' AND missing_at IS NOT NULL`).Scan(&missing); err != nil || missing != 1 {
		t.Fatalf("expected del1.jpg marked missing, got %d err=%v", missing, err)
	}

	// DeletePhotos cascades everything for del1.jpg, deletes empty person 10,
	// and updates person 11's cover_face to face 102.
	if err := s.DeletePhotos(ctx, []string{"del1.jpg", "nonexistent.jpg"}); err != nil {
		t.Fatal(err)
	}
	checks := map[string]int{
		"SELECT count(*) FROM photos WHERE path='del1.jpg'":         0,
		"SELECT count(*) FROM observations WHERE path='del1.jpg'":   0,
		"SELECT count(*) FROM annotations WHERE photo=1":            0,
		"SELECT count(*) FROM jobs WHERE photo=1":                   0,
		"SELECT count(*) FROM faces WHERE photo=1":                  0,
		"SELECT count(*) FROM people WHERE id=10":                   0,
		"SELECT count(*) FROM people WHERE id=11 AND cover_face=102": 1,
		"SELECT count(*) FROM photos WHERE path='keep.jpg'":         1,
	}
	for q, want := range checks {
		var got int
		if err := s.db.read.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %d err=%v, want %d", q, got, err, want)
		}
	}
}
