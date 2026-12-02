package server

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/idea"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// handleDevelopments returns recent feed items about a topic (MCP recent_developments):
// GET /api/developments?q=&field=&kind=&since=&limit=
//
// With q, items are found by full text (BM25, any significant word) and by meaning (embedding
// cosine ≥ 0.45), fused by reciprocal rank; without q, the period's Top items. since accepts
// 2026-11-01, RFC 3339 or a look-back like 7d / 48h (default 30d before the data's reference time).
func (s *Server) handleDevelopments(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 500 {
		q = q[:500]
	}
	field := model.Field(r.URL.Query().Get("field"))
	kind := model.Kind(r.URL.Query().Get("kind"))
	limit := intParam(r, "limit", 20, 1, 100)
	since, ok := parseSinceParam(r.URL.Query().Get("since"), sn.ref)
	if !ok {
		writeErr(w, http.StatusBadRequest, "since: use 2026-11-01, RFC 3339 or a look-back like 7d / 48h")
		return
	}
	keep := func(e *itemEntry) bool {
		return e.date >= since && (field == "" || e.field == field) && (kind == "" || e.kind == kind)
	}
	var ids []string
	sim := map[string]float32{}
	semErr := ""
	if q == "" {
		var sel []*itemEntry
		for i := range sn.items {
			if e := &sn.items[i]; keep(e) {
				sel = append(sel, e)
			}
		}
		sort.SliceStable(sel, func(i, j int) bool {
			if sel[i].impact != sel[j].impact {
				return sel[i].impact > sel[j].impact
			}
			return sel[i].date > sel[j].date
		})
		for i := 0; i < len(sel) && i < limit; i++ {
			ids = append(ids, sel[i].id)
		}
	} else {
		fused := map[string]float64{}
		const k = 60
		if match := idea.ORQuery(q); match != "" {
			rows, err := sn.st.DB.QueryContext(ctx, `SELECT i.id FROM items_fts f JOIN items i ON i.rowid = f.rowid
				WHERE items_fts MATCH ? ORDER BY bm25(items_fts, 3.0, 1.0) LIMIT 400`, match)
			if err == nil {
				r := 0
				for rows.Next() {
					var id string
					if rows.Scan(&id) == nil {
						if p, ok := sn.itemByID[id]; ok && keep(&sn.items[p]) {
							fused[id] += 1 / float64(k+r+1)
							r++
						}
					}
				}
				rows.Close()
			}
		}
		if enc, err := s.encoder(ctx); err != nil {
			semErr = err.Error()
		} else if err := sn.vectors(ctx); err != nil {
			semErr = err.Error()
		} else {
			r := 0
			for _, h := range sn.itemIx.SearchMin(enc.Encode(q), 400, 0.45, nil) {
				if p, ok := sn.itemByID[h.ID]; ok && keep(&sn.items[p]) {
					fused[h.ID] += 1 / float64(k+r+1)
					sim[h.ID] = h.Score
					r++
				}
			}
		}
		for id := range fused {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			a, b := fused[ids[i]], fused[ids[j]]
			if a != b {
				return a > b
			}
			return ids[i] < ids[j]
		})
		if len(ids) > limit {
			ids = ids[:limit]
		}
	}
	items, err := sn.itemRows(ctx, ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range items {
		items[i].Similarity = sim[items[i].ID]
	}
	out := map[string]any{"q": q, "field": field, "kind": kind, "since": unixTime(since), "ref_time": unixTime(sn.ref), "items": items}
	if semErr != "" {
		out["semantic_error"] = semErr
	}
	writeJSON(w, out)
}

// parseSinceParam parses since relative to the data's reference time ref (unix seconds).
func parseSinceParam(s string, ref int64) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return ref - 30*day, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Unix(), true
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.Unix(), true
	}
	if strings.HasSuffix(s, "d") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && n >= 0 {
			return ref - int64(n)*day, true
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return ref - int64(d.Seconds()), true
	}
	return 0, false
}

