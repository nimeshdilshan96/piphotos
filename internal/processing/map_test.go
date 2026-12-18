package processing

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"piphotos/internal/library"
)

func TestLocationMap(t *testing.T) {
	s, _ := testIndex(t)
	s.places = &placeIndex{version: "v", names: map[string]string{"NO": "Norway", "LK": "Sri Lanka"}}
	_, err := s.db.write.Exec(`
 INSERT INTO places VALUES ('v','a','NO','Oslo',59.91234,10,'city'),('v','b','LK','Colombo',7,80,'city'),('v','c','LK','Kandy',7,81,'city'),('v','country:NO','NO','Norway',NULL,NULL,'country');
 INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,utc_offset,observed_at)
 SELECT n,n,'',1,1,1,'jpeg',1,1,n*86400000000000,'exif',CASE WHEN n<>7 THEN 0 END,1 FROM
 (SELECT 1 n UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 40);
 INSERT INTO locations(photo,revision,gps_state,latitude,longitude,extraction_version,dataset_version,place,resolution)
 SELECT id,1,'valid',59.91234,10.74987,'1','v',CASE WHEN id IN(1,2,6) THEN 'a' WHEN id IN(3,7) THEN 'b' WHEN id=5 THEN NULL WHEN id=40 THEN 'country:NO' ELSE 'c' END,'city'
 FROM photos;`)
	if err != nil {
		t.Fatal(err)
	}
	var photos []*library.Photo
	for _, n := range []int{1, 2, 3, 4, 5, 6, 7, 8, 40} {
		photos = append(photos, &library.Photo{Path: fmt.Sprint(n), ID: fmt.Sprint("id", n), Size: 1, ModTime: time.Unix(0, 1)})
	}
	m, err := s.LocationMap(t.Context(), photos)
	if err != nil {
		t.Fatal(err)
	}
	if m.State != "ready" || len(m.Places) != 4 || len(m.Links) != 2 || m.Links[0] != [2]string{"id3", "id4"} || m.Links[1] != [2]string{"id2", "id3"} {
		t.Fatalf("%+v", m)
	}
	raw, _ := json.Marshal(m)
	for _, v := range []string{"latitude", "longitude", "59.91234", "10.74987", "id5", "Norway, Norway"} {
		if strings.Contains(string(raw), v) {
			t.Fatal(v)
		}
	}
	for _, v := range []string{"Oslo, Norway", "Kandy, Sri Lanka", "Colombo, Sri Lanka"} {
		if !strings.Contains(string(raw), v) {
			t.Fatal(v)
		}
	}
	photos[2].Size++
	m, err = s.LocationMap(t.Context(), photos[:4])
	if err != nil || len(m.Links) != 0 || len(m.Places) != 2 || m.State != "indexing" {
		t.Fatalf("stale/filtered: %+v %v", m, err)
	}
}

func TestLocationMapCoverageSumsToLibrary(t *testing.T) {
	s, _ := testIndex(t)
	s.places = &placeIndex{version: "v1", names: map[string]string{"NO": "Norway"}}
	_, err := s.db.write.Exec(`
		INSERT INTO places VALUES ('v1','oslo','NO','Oslo',59.91,10.75,'city'),('v1','country:NO','NO','Norway',NULL,NULL,'country');
		INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,utc_offset,observed_at)
		VALUES
			(1,'1.jpg','',1,1,1,'jpeg',1,1,1,'exif',0,1),
			(2,'2.jpg','',1,1,1,'jpeg',1,1,2,'exif',0,1),
			(3,'3.jpg','',1,1,1,'jpeg',1,1,3,'exif',0,1),
			(4,'4.jpg','',1,1,1,'jpeg',1,1,4,'exif',0,1),
			(5,'5.jpg','',1,1,1,'jpeg',1,1,5,'exif',0,1),
			(6,'6.png','',1,1,1,'png',1,1,6,'mtime',NULL,1),
			(7,'7.jpg','',1,1,1,'jpeg',1,1,7,'exif',0,1);
		INSERT INTO locations(photo,revision,gps_state,latitude,longitude,extraction_version,dataset_version,place,resolution)
		VALUES
			(1,1,'valid',59.91,10.75,'1','v1','oslo','city'),
			(2,1,'valid',60.0,10.0,'1','v1','country:NO','country'),
			(3,1,'valid',0.0,10.0,'1','v1',NULL,'unknown'),
			(4,1,'valid',59.91,10.75,'1',NULL,NULL,'pending'),
			(5,1,'missing',NULL,NULL,'1',NULL,NULL,'skipped'),
			(6,1,'unsupported',NULL,NULL,'1',NULL,NULL,'skipped'),
			(7,1,'invalid',NULL,NULL,'1',NULL,NULL,'skipped');`)
	if err != nil {
		t.Fatal(err)
	}
	var photos []*library.Photo
	for i := 1; i <= 7; i++ {
		ext := ".jpg"
		if i == 6 {
			ext = ".png"
		}
		photos = append(photos, &library.Photo{Path: fmt.Sprintf("%d%s", i, ext), ID: fmt.Sprintf("id%d", i), Size: 1, ModTime: time.Unix(0, 1)})
	}
	// Photo 8 is visible in the gallery but not yet registered in SQLite.
	photos = append(photos, &library.Photo{Path: "8.jpg", ID: "id8", Size: 1, ModTime: time.Unix(0, 1)})

	m, err := s.LocationMap(t.Context(), photos)
	if err != nil {
		t.Fatal(err)
	}
	if m.State != "indexing" || m.Coverage == nil {
		t.Fatalf("unexpected state/coverage: %+v", m)
	}
	want := MapCoverage{Total: 8, Located: 2, Pending: 2, NoGPS: 1, Unsupported: 1, Invalid: 1, Unknown: 1}
	if *m.Coverage != want {
		t.Fatalf("coverage = %+v, want %+v", *m.Coverage, want)
	}
	sum := m.Coverage.Located + m.Coverage.Pending + m.Coverage.NoGPS + m.Coverage.Unsupported + m.Coverage.Invalid + m.Coverage.Unknown
	if sum != m.Coverage.Total {
		t.Fatalf("coverage sum %d != total %d", sum, m.Coverage.Total)
	}
	raw, _ := json.Marshal(m)
	for _, forbidden := range []string{"latitude", "longitude", "59.91", "10.75", "1.jpg", "8.jpg"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("leaked %q in map response: %s", forbidden, raw)
		}
	}
}
