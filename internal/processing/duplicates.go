package processing

import (
	"context"
	"sort"
	"time"

	"piphotos/internal/library"
)

// DuplicateGroup lists public photo IDs sharing an exact digest or visual
// similarity candidate. Review is strictly read-only.
type DuplicateGroup struct {
	Method string   `json:"method"`
	Photos []string `json:"photos"`
}

type DuplicatesData struct {
	State  string           `json:"state"`
	Groups []DuplicateGroup `json:"groups"`
}

type unionFind struct {
	parent map[string]string
}

func newUnionFind() *unionFind {
	return &unionFind{parent: make(map[string]string)}
}

func (u *unionFind) find(x string) string {
	p, ok := u.parent[x]
	if !ok {
		u.parent[x] = x
		return x
	}
	if p != x {
		u.parent[x] = u.find(p)
	}
	return u.parent[x]
}

func (u *unionFind) union(a, b string) {
	ra, rb := u.find(a), u.find(b)
	if ra != rb {
		u.parent[rb] = ra
	}
}

func (u *unionFind) components() [][]string {
	groups := make(map[string][]string)
	for x := range u.parent {
		r := u.find(x)
		groups[r] = append(groups[r], x)
	}
	out := make([][]string, 0, len(groups))
	for _, list := range groups {
		if len(list) >= 2 {
			out = append(out, list)
		}
	}
	return out
}

func (s *Service) Duplicates(ctx context.Context, photos []*library.Photo) (DuplicatesData, error) {
	out := DuplicatesData{State: "ready", Groups: []DuplicateGroup{}}
	if !s.sourceAvailable() {
		out.State = "unavailable"
		return out, nil
	}
	visible := make(map[string]*library.Photo, len(photos))
	order := make(map[string]int, len(photos))
	for i, p := range photos {
		visible[p.Path] = p
		order[p.ID] = i
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	rows, err := s.db.read.QueryContext(ctx, `
		SELECT d.method,
		       a.path, a.size, a.mtime_ns,
		       b.path, b.size, b.mtime_ns
		FROM duplicates d
		JOIN photos a ON a.id=d.photo AND a.revision=d.revision AND a.missing_at IS NULL
		JOIN photos b ON b.id=d.candidate AND b.revision=d.candidate_revision AND b.missing_at IS NULL
		LEFT JOIN fingerprints fa ON fa.photo=a.id AND fa.revision=a.revision AND fa.version='exact-1'
		LEFT JOIN fingerprints fb ON fb.photo=b.id AND fb.revision=b.revision AND fb.version='exact-1'
		WHERE d.method IN ('exact','similar')
		  AND (d.method <> 'exact' OR (fa.digest IS NOT NULL AND fb.digest IS NOT NULL AND fa.digest=fb.digest))`)
	if err != nil {
		return DuplicatesData{}, err
	}
	defer rows.Close()

	exactUF := newUnionFind()
	similarUF := newUnionFind()
	for rows.Next() {
		var method, pathA, pathB string
		var sizeA, mtimeA, sizeB, mtimeB int64
		if err := rows.Scan(&method, &pathA, &sizeA, &mtimeA, &pathB, &sizeB, &mtimeB); err != nil {
			return DuplicatesData{}, err
		}
		pa := visible[pathA]
		pb := visible[pathB]
		if pa == nil || pb == nil || pa.ID == pb.ID {
			continue
		}
		if pa.Size != sizeA || pa.ModTime.UnixNano() != mtimeA || pb.Size != sizeB || pb.ModTime.UnixNano() != mtimeB {
			continue
		}
		if method == "exact" {
			exactUF.union(pa.ID, pb.ID)
		} else if method == "similar" {
			similarUF.union(pa.ID, pb.ID)
		}
	}
	if err := rows.Err(); err != nil {
		return DuplicatesData{}, err
	}

	appendGroups := func(method string, uf *unionFind) {
		for _, members := range uf.components() {
			sort.Slice(members, func(i, j int) bool {
				oi, oj := order[members[i]], order[members[j]]
				if oi != oj {
					return oi < oj
				}
				return members[i] < members[j]
			})
			out.Groups = append(out.Groups, DuplicateGroup{
				Method: method,
				Photos: members,
			})
		}
	}
	appendGroups("exact", exactUF)
	appendGroups("similar", similarUF)

	sort.Slice(out.Groups, func(i, j int) bool {
		if out.Groups[i].Method != out.Groups[j].Method {
			return out.Groups[i].Method == "exact"
		}
		if len(out.Groups[i].Photos) != len(out.Groups[j].Photos) {
			return len(out.Groups[i].Photos) > len(out.Groups[j].Photos)
		}
		return order[out.Groups[i].Photos[0]] < order[out.Groups[j].Photos[0]]
	})
	return out, nil
}
