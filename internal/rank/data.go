package rank

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

const day = 86400

// obs is one signal observation.
type obs struct {
	at    int64 // unix seconds
	value float64
}

// srcSeen is the first sighting of an item at a source.
type srcSeen struct {
	source string
	seen   int64
}

// itemRow is what ranking needs of an item (no summary: loaded on demand for papers).
type itemRow struct {
	ID        string
	Kind      model.Kind
	Title     string
	Published int64
	FirstSeen int64
	Fields    []model.Field
	Tags      []string
	License   model.License
	Sources   []srcSeen
	Signals   map[string][]obs // sorted by time
}

// Date is the item's feed date: published_at, or first_seen_at when published_at is unknown
// or (except for papers, which are judged by their v1 date) lies more than 30 days before the
// item was first seen (an old repo/model that is news now).
func (it *itemRow) Date() int64 {
	if it.Published <= 0 || it.Kind != model.KindPaper && it.FirstSeen > 0 && it.Published < it.FirstSeen-30*day {
		if it.FirstSeen > 0 {
			return it.FirstSeen
		}
	}
	return it.Published
}

// PrimaryField is the item's field for within-field comparisons: the primary arXiv category's
// field for papers that have one, else the first of the item's fields.
func (it *itemRow) PrimaryField() model.Field {
	if it.Kind == model.KindPaper {
		p := PaperDoc{Cats: ArxivCats(it.Tags), Fields: it.Fields}
		return p.PrimaryField()
	}
	if len(it.Fields) > 0 {
		return it.Fields[0]
	}
	return ""
}

// sourceSeen returns the earliest sighting at source (ok=false if never seen there).
func (it *itemRow) sourceSeen(source string) (int64, bool) {
	best, ok := int64(0), false
	for _, s := range it.Sources {
		if s.source == source && (!ok || s.seen < best) {
			best, ok = s.seen, true
		}
	}
	return best, ok
}

// nSources is the number of distinct sources that reported the item.
func (it *itemRow) nSources() int {
	seen := map[string]bool{}
	for _, s := range it.Sources {
		seen[s.source] = true
	}
	return max(1, len(seen))
}

// PrimaryTag marks the primary arXiv category among an item's tags ("primary:cs.LG"); the
// arXiv source adds it because merging sorts tags.
const PrimaryTag = "primary:"

// ArxivCats returns an item's arXiv categories, primary first: the "primary:" tag if present,
// else the tags that look like arXiv categories in their stored order.
func ArxivCats(tags []string) []string {
	var prim string
	var cats []string
	for _, t := range tags {
		if strings.HasPrefix(t, PrimaryTag) {
			prim = strings.TrimPrefix(t, PrimaryTag)
			continue
		}
		if isArxivCat(t) {
			cats = append(cats, t)
		}
	}
	if prim == "" {
		return cats
	}
	out := []string{prim}
	for _, c := range cats {
		if c != prim {
			out = append(out, c)
		}
	}
	return out
}

// isArxivCat reports whether a tag is an arXiv category (archive or archive.SUB).
func isArxivCat(t string) bool {
	i := strings.IndexByte(t, '.')
	if i < 0 { // categories without a subject class: gr-qc, hep-th, quant-ph, ...
		return arxivArchives[t] && !arxivNeedsSub[t]
	}
	sub := t[i+1:]
	if sub == "" || len(sub) > 8 {
		return false
	}
	for _, r := range sub {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '-') {
			return false
		}
	}
	return arxivArchives[t[:i]]
}

var arxivNeedsSub = map[string]bool{"cs": true, "math": true, "stat": true, "eess": true, "econ": true,
	"q-fin": true, "q-bio": true, "physics": true}

var arxivArchives = map[string]bool{
	"cs": true, "math": true, "stat": true, "eess": true, "econ": true, "q-fin": true, "q-bio": true,
	"physics": true, "astro-ph": true, "cond-mat": true, "gr-qc": true, "hep-ex": true, "hep-lat": true,
	"hep-ph": true, "hep-th": true, "math-ph": true, "nlin": true, "nucl-ex": true, "nucl-th": true, "quant-ph": true,
}

// loadItems reads every item with its sources and signal series, ordered by id.
func loadItems(ctx context.Context, st *store.Store) ([]*itemRow, map[string]*itemRow, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT id, kind, title, published_at, first_seen_at, fields, tags, license FROM items ORDER BY id`)
	if err != nil {
		return nil, nil, err
	}
	var items []*itemRow
	byID := map[string]*itemRow{}
	for rows.Next() {
		it := &itemRow{Signals: map[string][]obs{}}
		var kind, fields, tags, lic string
		if err := rows.Scan(&it.ID, &kind, &it.Title, &it.Published, &it.FirstSeen, &fields, &tags, &lic); err != nil {
			rows.Close()
			return nil, nil, err
		}
		it.Kind, it.License = model.Kind(kind), model.License(lic)
		_ = json.Unmarshal([]byte(fields), &it.Fields)
		_ = json.Unmarshal([]byte(tags), &it.Tags)
		items = append(items, it)
		byID[it.ID] = it
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = st.DB.QueryContext(ctx, `SELECT item_id, source, seen_at FROM item_sources ORDER BY item_id, source, source_ref`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var id string
		var s srcSeen
		if err := rows.Scan(&id, &s.source, &s.seen); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if it := byID[id]; it != nil {
			it.Sources = append(it.Sources, s)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = st.DB.QueryContext(ctx, `SELECT item_id, name, value, observed_at FROM signals ORDER BY item_id, name, observed_at`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		var o obs
		if err := rows.Scan(&id, &name, &o.value, &o.at); err != nil {
			return nil, nil, err
		}
		if it := byID[id]; it != nil && !math.IsNaN(o.value) {
			it.Signals[name] = append(it.Signals[name], o)
		}
	}
	return items, byID, rows.Err()
}

// valueAt returns the observation to use for an item dated t0 with an observation window of
// winDays: the last observation at or before t0 + winDays + 1 day (the training window ends with
// the 8th day), else the earliest later one (the crawler saw the item only afterwards).
func valueAt(series []obs, t0 int64, winDays float64) (obs, bool) {
	if len(series) == 0 {
		return obs{}, false
	}
	limit := t0 + int64((winDays+1)*day)
	i := sort.Search(len(series), func(i int) bool { return series[i].at > limit })
	if i > 0 {
		return series[i-1], true
	}
	return series[0], true
}

// ageNormalise scales a value observed at age (seconds since t0) before the signal's
// maturity time T (days): v / min(1, a/T), with a floored at T/4 (so a fresh observation is
// boosted at most 4x). T <= 0 disables normalisation.
func ageNormalise(v float64, ageSec int64, tDays float64) float64 {
	if tDays <= 0 {
		return v
	}
	a := float64(ageSec) / day
	if a >= tDays {
		return v
	}
	a = math.Max(a, tDays/4)
	return v / (a / tDays)
}
