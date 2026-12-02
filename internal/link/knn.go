package link

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// Hybrid linking (docs/embeddings.md §4): the daily pipeline computes SPECTER2 document vectors
// in Python on the Actions runner (pipeline/embed/specter_link.py) and hands lacuna link the
// nearest neighbours as a kNN file; the vectors themselves never enter the database. Edges,
// thresholds, mutual top-k and momentum stay here. potion-science-32M vectors are still
// embedded for interactive queries (idea search, For you, search).

// Thresholds are the score cut-offs of one vector space. For SPECTER2 kNN files the
// problem<->problem scores are the ensemble z_potion + z_specter2 (not a cosine).
type Thresholds struct {
	Mention   float32 // item->problem "mentions" (top-k)
	Address   float32 // item->problem "addresses" (the item's best problem only)
	Related   float32 // problem<->problem "related" (mutual top-k)
	Duplicate float32 // one-sided top-k neighbour kept as "related" (near-duplicates)
}

// ModelSpecter2 is the vector space of the kNN files written by pipeline/embed/specter_link.py.
const ModelSpecter2 = "specter2"

// Measured thresholds per vector space (pipeline/embed/calibrate.py, docs/embeddings.md §4).
// SPECTER2: the best problem at cos >= 0.94 is a citing problem in 51 % [44, 59] of cases (potion
// at 0.75: 27 %); top-5 mentions at >= 0.93 keep 60 % of the true hits with 19 random problems
// per paper above the threshold (potion at 0.65: 862). Related: ensemble >= 6.0 ~ potion 0.70 and
// SPECTER2 0.925 together; near-duplicates one-sided at >= 8.5 (~ potion 0.90 + SPECTER2 0.97).
var (
	PotionThresholds   = Thresholds{Mention: DefaultMinMention, Address: DefaultMinAddress, Related: DefaultMinRelated, Duplicate: DefaultMinDuplicate}
	Specter2Thresholds = Thresholds{Mention: 0.93, Address: 0.94, Related: 6.0, Duplicate: 8.5}
)

// ThresholdsFor returns the measured thresholds of a vector model (potion's for unknown models).
func ThresholdsFor(vecModel string) Thresholds {
	if vecModel == ModelSpecter2 {
		return Specter2Thresholds
	}
	return PotionThresholds
}

// Pair is one neighbour in a kNN file.
type Pair struct {
	ID     string
	Score  float32 // compared with the thresholds
	Weight float32 // stored as the edge weight (the cosine; = Score unless given)
}

// KNN is the content of a kNN file: per covered item its best problems, per problem its
// best other problems (both sorted by score, already cut at the file's floor).
type KNN struct {
	Model           string
	Floor           float32           // item->problem pairs below this are not in the file
	RelatedFloor    float32           // problem pairs below this are not in the file
	Items           []string          // items with a vector (their embedding edges are replaced)
	ItemHits        map[string][]Pair // item -> problems
	ProblemHits     map[string][]Pair // problem -> problems
	Problems        int               // problems with a vector
	MissingProblems map[string]bool   // problems without a vector yet (their related edges are kept)
}

// LoadKNN reads a kNN file (gzip if the name ends in .gz).
func LoadKNN(path string) (*KNN, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		defer gz.Close()
		r = gz
	}
	k, err := ReadKNN(r)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

// ReadKNN parses the TSV format of pipeline/embed/specter_link.py:
//
//	#lacuna-knn  v1  model=specter2  dim=768  items=N  problems=M  missing_items=..  missing_problems=..  floor=0.9  related=ensemble  related_floor=5
//	X  <item>                                an item with a vector
//	I  <item>  <problem>  <cos>              item -> problem neighbour
//	P  <problem>  <problem>  <score>  [cos]  problem -> problem neighbour (directed top-k)
//	N  <problem>                             a problem without a vector yet
func ReadKNN(r io.Reader) (*KNN, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	k := &KNN{ItemHits: map[string][]Pair{}, ProblemHits: map[string][]Pair{}, MissingProblems: map[string]bool{}}
	line := 0
	for sc.Scan() {
		line++
		f := strings.Split(sc.Text(), "\t")
		if line == 1 {
			if f[0] != "#lacuna-knn" || len(f) < 2 || f[1] != "v1" {
				return nil, fmt.Errorf("not a v1 kNN file")
			}
			for _, kv := range f[2:] {
				key, val, _ := strings.Cut(kv, "=")
				switch key {
				case "model":
					k.Model = val
				case "problems":
					k.Problems, _ = strconv.Atoi(val)
				case "floor", "related_floor":
					v, err := strconv.ParseFloat(val, 32)
					if err != nil {
						return nil, fmt.Errorf("bad header field %q", kv)
					}
					if key == "floor" {
						k.Floor = float32(v)
					} else {
						k.RelatedFloor = float32(v)
					}
				}
			}
			if k.Model == "" {
				return nil, fmt.Errorf("kNN header without model")
			}
			continue
		}
		bad := func() error { return fmt.Errorf("line %d: malformed %q", line, sc.Text()) }
		switch f[0] {
		case "X":
			if len(f) != 2 {
				return nil, bad()
			}
			k.Items = append(k.Items, f[1])
		case "N":
			if len(f) != 2 {
				return nil, bad()
			}
			k.MissingProblems[f[1]] = true
		case "I", "P":
			if len(f) != 4 && (f[0] != "P" || len(f) != 5) {
				return nil, bad()
			}
			v, err := strconv.ParseFloat(f[3], 32)
			if err != nil || f[1] == "" || f[2] == "" {
				return nil, bad()
			}
			p := Pair{ID: f[2], Score: float32(v), Weight: float32(v)}
			if len(f) == 5 {
				w, err := strconv.ParseFloat(f[4], 32)
				if err != nil {
					return nil, bad()
				}
				p.Weight = float32(w)
			}
			if f[0] == "I" {
				k.ItemHits[f[1]] = append(k.ItemHits[f[1]], p)
			} else {
				k.ProblemHits[f[1]] = append(k.ProblemHits[f[1]], p)
			}
		default:
			return nil, bad()
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if line == 0 {
		return nil, fmt.Errorf("empty kNN file")
	}
	for _, m := range []map[string][]Pair{k.ItemHits, k.ProblemHits} {
		for id, ps := range m {
			sort.SliceStable(ps, func(i, j int) bool { return ps[i].Score > ps[j].Score })
			m[id] = ps
		}
	}
	return k, nil
}

type edgeKey struct {
	src, dst string
	typ      model.EdgeType
}

// knnItemEdges replaces the embedding edges of the kNN file's items (all item embedding
// edges when the vector space changed). Unchanged edges are left alone (stable created_at,
// small snapshot deltas).
func knnItemEdges(ctx context.Context, st *store.Store, opt Options, th Thresholds, k *KNN, switched bool) (int, error) {
	known, err := idSet(ctx, st, "problems")
	if err != nil {
		return 0, err
	}
	covered := make(map[string]bool, len(k.Items))
	for _, id := range k.Items {
		covered[id] = true
	}
	want := map[edgeKey]float64{}
	for _, item := range k.Items {
		n := 0
		for _, h := range k.ItemHits[item] {
			if n == opt.TopKItem || h.Score < th.Mention {
				break
			}
			if !known[h.ID] {
				continue
			}
			t := model.EdgeMentions
			if n == 0 && h.Score >= th.Address {
				t = model.EdgeAddresses
			}
			want[edgeKey{item, h.ID, t}] = round4(h.Score)
			n++
		}
	}
	scope := func(e edgeKey) bool { return switched || covered[e.src] }
	return len(covered), syncEdges(ctx, st, opt, `SELECT e.src, e.dst, e.type, e.weight FROM edges e JOIN items i ON i.id = e.src
		WHERE e.origin = 'embed' AND e.type IN ('mentions', 'addresses')`, scope, want)
}

// knnRelated replaces the problem<->problem embedding edges: mutual top-k with cos >= Related, or
// one-sided with cos >= Duplicate (same rule as relateProblems). Pairs touching a problem without
// a vector yet keep their old edge unless the vector space changed.
func knnRelated(ctx context.Context, st *store.Store, opt Options, th Thresholds, k *KNN, switched bool) error {
	known, err := idSet(ctx, st, "problems")
	if err != nil {
		return err
	}
	top := make(map[string]map[string]Pair, len(k.ProblemHits))
	for id, hs := range k.ProblemHits {
		if !known[id] {
			continue
		}
		m := map[string]Pair{}
		for _, h := range hs {
			if len(m) == opt.TopKRelated || h.Score < th.Related {
				break
			}
			if h.ID != id && known[h.ID] {
				m[h.ID] = h
			}
		}
		top[id] = m
	}
	want := map[edgeKey]float64{}
	for a, m := range top {
		for b, h := range m {
			if _, mutual := top[b][a]; !mutual && h.Score < th.Duplicate {
				continue
			}
			x, y := a, b
			if y < x {
				x, y = y, x
			}
			key := edgeKey{x, y, model.EdgeRelated}
			if w := round4(h.Weight); w > want[key] {
				want[key] = w
			}
		}
	}
	scope := func(e edgeKey) bool { return switched || (!k.MissingProblems[e.src] && !k.MissingProblems[e.dst]) }
	return syncEdges(ctx, st, opt, `SELECT e.src, e.dst, e.type, e.weight FROM edges e JOIN problems p ON p.id = e.src
		WHERE e.origin = 'embed' AND e.type = 'related'`, scope, want)
}

// syncEdges makes the origin=embed edges selected by query and inScope equal to want.
func syncEdges(ctx context.Context, st *store.Store, opt Options, query string, inScope func(edgeKey) bool, want map[edgeKey]float64) error {
	rows, err := st.DB.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	have := map[edgeKey]float64{}
	for rows.Next() {
		var e edgeKey
		var t string
		var w float64
		if err := rows.Scan(&e.src, &e.dst, &t, &w); err != nil {
			rows.Close()
			return err
		}
		e.typ = model.EdgeType(t)
		have[e] = w
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	keys := make([]edgeKey, 0, len(want))
	for e := range want {
		keys = append(keys, e)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].src != keys[j].src {
			return keys[i].src < keys[j].src
		}
		if keys[i].dst != keys[j].dst {
			return keys[i].dst < keys[j].dst
		}
		return keys[i].typ < keys[j].typ
	})
	return inTx(ctx, st, func(tx *sql.Tx) error {
		del, err := tx.PrepareContext(ctx, `DELETE FROM edges WHERE src = ? AND dst = ? AND type = ? AND origin = 'embed'`)
		if err != nil {
			return err
		}
		defer del.Close()
		for e := range have {
			if _, ok := want[e]; !ok && inScope(e) {
				if _, err := del.ExecContext(ctx, e.src, e.dst, string(e.typ)); err != nil {
					return err
				}
			}
		}
		for _, e := range keys {
			if w, ok := have[e]; ok && w == want[e] {
				continue
			}
			if err := store.SaveEdge(ctx, tx, model.Edge{Src: e.src, Dst: e.dst, Type: e.typ, Weight: want[e], Origin: model.OriginEmbed}, opt.Now); err != nil {
				return err
			}
		}
		return nil
	})
}

func idSet(ctx context.Context, st *store.Store, table string) (map[string]bool, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT id FROM `+table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
