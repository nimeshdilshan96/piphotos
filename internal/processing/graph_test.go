package processing

import "testing"

func TestPrivateGraph(t *testing.T) {
	s, _ := testIndex(t)
	_, err := s.db.write.Exec(`
 INSERT INTO places VALUES ('v','a','NO','A',1,1,'city'),('v','b','NO','B',2,2,'city');
 INSERT INTO photos(id,path,album,size,mtime_ns,revision,format,width,height,taken_ns,time_source,utc_offset,observed_at)
 SELECT n,n,'',1,1,1,'jpeg',1,1,n*86400000000000,'exif',0,1 FROM
 (SELECT 1 n UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 40);
 INSERT INTO locations(photo,revision,gps_state,extraction_version,dataset_version,place,resolution)
 SELECT id,1,'valid','1','v',CASE WHEN id IN (1,2,5) THEN 'a' ELSE 'b' END,'city'
 FROM photos WHERE id<>4;`)
	if err != nil {
		t.Fatal(err)
	}
	var count, weight int
	if err = s.db.read.QueryRow("SELECT photos FROM place_counts WHERE place='a'").Scan(&count); err != nil || count != 3 {
		t.Fatal(count, err)
	}
	if err = s.db.read.QueryRow("SELECT sum(weight) FROM place_transitions").Scan(&weight); err != nil || weight != 1 {
		t.Fatal(weight, err)
	}
}
