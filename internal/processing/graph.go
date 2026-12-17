package processing

// Private views stay current in the same transaction as the index. Keep unknown
// stops in the window so filtering them cannot manufacture a travel link.
const graphViews = `
CREATE VIEW place_counts AS
 SELECT l.dataset_version,l.place,count(*) AS photos
 FROM photos p JOIN locations l ON l.photo=p.id AND l.revision=p.revision
 WHERE p.missing_at IS NULL AND l.place IS NOT NULL
 GROUP BY l.dataset_version,l.place;

CREATE VIEW place_transitions AS
 WITH stops AS (
   SELECT p.id,p.taken_ns,l.dataset_version,
     CASE WHEN p.time_source='exif' AND p.utc_offset IS NOT NULL
       AND count(*) OVER (PARTITION BY p.taken_ns)=1 THEN l.place END AS place
   FROM photos p LEFT JOIN locations l ON l.photo=p.id AND l.revision=p.revision
   WHERE p.missing_at IS NULL
 ), adjacent AS (
   SELECT *,lag(place) OVER w AS prior,lag(dataset_version) OVER w AS prior_version,
     lag(taken_ns) OVER w AS previous_time
   FROM stops WINDOW w AS (ORDER BY taken_ns,id)
 )
 SELECT dataset_version,prior,place,count(*) AS weight FROM adjacent
 WHERE prior_version=dataset_version AND prior<>place
   AND taken_ns-previous_time BETWEEN 1 AND 2592000000000000
 GROUP BY dataset_version,prior,place;
`
