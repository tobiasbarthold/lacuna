package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// problemSorts maps sort names to a key (higher first) over probEntry; ties: problem score, id.
var problemSorts = map[string]func(p *probEntry) float64{
	"score": func(p *probEntry) float64 { return float64(p.scores[psScore]) },
	"fame":  func(p *probEntry) float64 { return float64(p.scores[psFame]) },
	"momentum": func(p *probEntry) float64 {
		return float64(p.scores[psMomentum]) + float64(p.scores[psMomentum90])*1e-3
	},
	"centrality":   func(p *probEntry) float64 { return float64(p.scores[psPageRank]) },
	"tractability": func(p *probEntry) float64 { return float64(p.scores[psTractability]) },
	"prize":        func(p *probEntry) float64 { return p.prize },
	"newest":       func(p *probEntry) float64 { return float64(p.created) },
	"views":        func(p *probEntry) float64 { return float64(p.scores[psViews]) },
}

// statusFilter: "" = any, "unsolved" = everything but solved.
func statusOK(filter string, st model.ProblemStatus) bool {
	switch filter {
	case "", "any":
		return true
	case "unsolved":
		return st != model.StatusSolved
	default:
		return string(st) == filter
	}
}

func (s *Server) watched(ctx context.Context) (map[string]int64, error) {
	rows, err := s.user.DB.QueryContext(ctx, `SELECT owner_id, last_seen_at FROM watchlist WHERE owner_kind = 'problem'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var seen int64
		if err := rows.Scan(&id, &seen); err != nil {
			return nil, err
		}
		out[id] = seen
	}
	return out, rows.Err()
}

func (s *Server) handleProblems(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	q := r.URL.Query()
	sortName := q.Get("sort")
	key, ok := problemSorts[sortName]
	if !ok {
		sortName, key = "score", problemSorts["score"]
	}
	status := q.Get("status")
	if status == "" {
		status = "unsolved"
	}
	field := model.Field(q.Get("field"))
	source := q.Get("source")
	lean := q.Get("lean") == "1"
	offset := intParam(r, "offset", 0, 0, 1<<30)
	limit := intParam(r, "limit", 40, 1, 200)
	fbit := fieldBit(field)
	type cand struct {
		p *probEntry
		k float64
	}
	var sel []cand
	for i := range sn.problems {
		p := &sn.problems[i]
		if field != "" && p.fields&fbit == 0 || source != "" && p.source != source || !statusOK(status, p.status) || lean && !p.lean {
			continue
		}
		if sortName == "prize" && p.prize <= 0 {
			continue
		}
		sel = append(sel, cand{p, key(p)})
	}
	sort.Slice(sel, func(i, j int) bool {
		a, b := sel[i], sel[j]
		if a.k != b.k {
			return a.k > b.k
		}
		if a.p.scores[psScore] != b.p.scores[psScore] {
			return a.p.scores[psScore] > b.p.scores[psScore]
		}
		return a.p.id < b.p.id
	})
	total := len(sel)
	var ids []string
	for i := offset; i < total && i < offset+limit; i++ {
		ids = append(ids, sel[i].p.id)
	}
	rows, err := sn.problemRows(ctx, ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	wl, err := s.watched(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range rows {
		_, rows[i].Watched = wl[rows[i].ID]
	}
	next := offset + len(rows)
	if next >= total {
		next = -1
	}
	writeJSON(w, map[string]any{
		"sort": sortName, "status": status, "field": field, "source": source,
		"problems": rows, "total": total, "offset": offset, "next_offset": next, "counts": sn.counts,
	})
}

type movementJSON struct {
	ID        string      `json:"id"`
	Kind      string      `json:"kind"`
	Title     string      `json:"title"`
	URL       string      `json:"url"`
	Summary   string      `json:"summary"`
	Date      *time.Time  `json:"date"`
	Field     model.Field `json:"field"`
	Type      string      `json:"type"`
	Origin    string      `json:"origin"`
	Weight    float64     `json:"weight"`
	New       bool        `json:"new,omitempty"`
	Suggested bool        `json:"suggested,omitempty"` // embedding neighbour without a stored edge
}

// strongLink reports whether an item->problem edge counts for "new" badges and momentum.
func strongLink(typ, origin string) bool {
	return typ == string(model.EdgeAddresses) || origin != string(model.OriginEmbed)
}

// movement lists the items linked to problem id (one row per item, its best edge), newest
// first; items first seen after newSince are flagged new.
func (sn *snapshot) movement(ctx context.Context, id string, newSince int64, limit int) ([]movementJSON, error) {
	rows, err := sn.st.DB.QueryContext(ctx, `SELECT i.id, i.kind, i.title, i.url, substr(i.summary, 1, 400), i.published_at, i.first_seen_at,
		e.type, e.origin, e.weight
		FROM edges e JOIN items i ON i.id = e.src WHERE e.dst = ?
		  AND NOT (e.type = 'mentions' AND e.origin = 'embed') -- weak similarity: judged 15 % relevant (docs/embeddings.md §4b)
		ORDER BY i.id, (e.origin = 'embed'), e.weight DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type row struct {
		m    movementJSON
		date int64
	}
	var all []row
	seen := map[string]bool{}
	for rows.Next() {
		var m movementJSON
		var pub, first int64
		if err := rows.Scan(&m.ID, &m.Kind, &m.Title, &m.URL, &m.Summary, &pub, &first, &m.Type, &m.Origin, &m.Weight); err != nil {
			return nil, err
		}
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		d := feedDate(model.Kind(m.Kind), pub, first)
		if i, ok := sn.itemByID[m.ID]; ok {
			d, m.Field = sn.items[i].date, sn.items[i].field
		}
		m.Date = unixTime(d)
		// Only strong links count as new (watchlist badges, "n new since your last visit"):
		// "addresses" or an exact/community/LLM edge – plain embedding "mentions" are listed but
		// never flagged, the same rule as momentum (internal/link).
		m.New = newSince > 0 && max(first, pub) > newSince && strongLink(m.Type, m.Origin)
		all = append(all, row{m, d})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].date != all[j].date {
			return all[i].date > all[j].date
		}
		return all[i].m.ID < all[j].m.ID
	})
	out := make([]movementJSON, 0, min(len(all), limit))
	for i := 0; i < len(all) && i < limit; i++ {
		out = append(out, all[i].m)
	}
	return out, nil
}

type neighbourJSON struct {
	ID     string        `json:"id"`
	Title  string        `json:"title"`
	Status string        `json:"status"`
	Fields []model.Field `json:"fields"`
	Type   string        `json:"type"`
	Origin string        `json:"origin"`
	Weight float64       `json:"weight"`
	Dir    string        `json:"dir"` // out | in
	Score  float32       `json:"score"`
}

// neighbours lists the problems linked to id by problem↔problem edges, strongest first.
func (sn *snapshot) neighbours(ctx context.Context, id string, limit int) ([]neighbourJSON, error) {
	edges, err := sn.st.EdgesOf(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []neighbourJSON
	seen := map[string]bool{}
	var ids []string
	for _, e := range edges {
		other, dir := e.Dst, "out"
		if e.Dst == id {
			other, dir = e.Src, "in"
		}
		if _, ok := sn.probByID[other]; !ok || seen[other] || other == id {
			continue
		}
		seen[other] = true
		out = append(out, neighbourJSON{ID: other, Type: string(e.Type), Origin: string(e.Origin), Weight: e.Weight, Dir: dir})
		ids = append(ids, other)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Origin == "embed") != (out[j].Origin == "embed") {
			return out[j].Origin == "embed"
		}
		return out[i].Weight > out[j].Weight
	})
	if len(out) > limit {
		out = out[:limit]
	}
	titles, err := sn.titles(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		t := titles[out[i].ID]
		out[i].Title, out[i].Status, out[i].Fields = t.Title, t.Status, t.Fields
		if pi, ok := sn.probByID[out[i].ID]; ok {
			out[i].Score = sn.problems[pi].scores[psScore]
		}
	}
	return out, nil
}

type titleRow struct {
	Title  string
	Status string
	Fields []model.Field
}

func (sn *snapshot) titles(ctx context.Context, ids []string) (map[string]titleRow, error) {
	out := map[string]titleRow{}
	for len(ids) > 0 {
		n := min(len(ids), 400)
		batch := ids[:n]
		ids = ids[n:]
		rows, err := sn.st.DB.QueryContext(ctx, `SELECT id, title, status, fields FROM problems WHERE id IN (`+placeholders(n)+`)`, anySlice(batch)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, fields string
			var t titleRow
			if err := rows.Scan(&id, &t.Title, &t.Status, &fields); err != nil {
				rows.Close()
				return nil, err
			}
			t.Fields = parseFields(fields)
			out[id] = t
		}
		rows.Close()
	}
	return out, nil
}

func (s *Server) handleProblem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	p, ok, err := sn.st.GetProblem(ctx, r.URL.Query().Get("id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "problem not found")
		return
	}
	var added, lastSeen int64
	watched := true
	if err := s.user.DB.QueryRowContext(ctx, `SELECT added_at, last_seen_at FROM watchlist WHERE owner_kind = 'problem' AND owner_id = ?`, p.ID).
		Scan(&added, &lastSeen); errors.Is(err, sql.ErrNoRows) {
		watched = false
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	newSince := int64(0)
	if watched {
		newSince = max(lastSeen, added)
	}
	mv, err := sn.movement(ctx, p.ID, newSince, 60)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(mv) < 3 {
		mv = append(mv, s.suggestedPapers(ctx, sn, p.ID, mv, 5)...)
	}
	nb, err := sn.neighbours(ctx, p.ID, 40)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	notes, err := s.notes(ctx, p.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	community := ""
	if cb, ok := p.Meta["corrected_by"]; ok && cb != nil {
		community = "corrected"
	}
	for _, r := range p.Refs {
		if r.Source == "community" {
			community = "contributed"
		}
	}
	if p.Source == "community" {
		community = "contributed"
	}
	writeJSON(w, map[string]any{
		"problem": p, "scores": sn.problemScores(p.ID), "watched": watched, "last_seen": unixTime(newSince),
		"movement": mv, "neighbours": nb, "notes": notes, "rank": sn.problemRank(p.ID),
		"community": community, "votes": sn.votesOf(model.OwnerProblem, p.ID), "my_vote": s.myVoteDir(ctx, model.OwnerProblem, p.ID),
	})
}

// problemRank is the 1-based position of id by problem score among all problems.
func (sn *snapshot) problemRank(id string) int {
	pi, ok := sn.probByID[id]
	if !ok {
		return 0
	}
	v := sn.problems[pi].scores[psScore]
	if v <= 0 {
		return 0
	}
	n := 1
	for i := range sn.problems {
		if sn.problems[i].scores[psScore] > v {
			n++
		}
	}
	return n
}

// suggestedPapers adds the nearest recent items by embedding (no stored edge, cos >= 0.5) so a
// problem without links still shows what is close; they are flagged "suggested".
func (s *Server) suggestedPapers(ctx context.Context, sn *snapshot, id string, have []movementJSON, k int) []movementJSON {
	if err := sn.vectors(ctx); err != nil {
		return nil
	}
	pos, ok := sn.probPos[id]
	if !ok || sn.itemIx.Len() == 0 {
		return nil
	}
	skip := map[string]bool{}
	for _, m := range have {
		skip[m.ID] = true
	}
	hits := sn.itemIx.SearchMin(sn.probIx.Vector(pos), k+len(have), 0.5, func(i int) bool { return !skip[sn.itemIx.IDs[i]] })
	var ids []string
	score := map[string]float32{}
	for _, h := range hits {
		ids = append(ids, h.ID)
		score[h.ID] = h.Score
	}
	if len(ids) > k {
		ids = ids[:k]
	}
	rows, err := sn.itemRows(ctx, ids)
	if err != nil {
		return nil
	}
	var out []movementJSON
	for _, it := range rows {
		sum := it.Summary
		if len(sum) > 400 {
			sum = sum[:400]
		}
		out = append(out, movementJSON{ID: it.ID, Kind: it.Kind, Title: it.Title, URL: it.URL, Summary: sum, Date: it.Date,
			Field: it.Field, Type: "similar", Origin: "embed", Weight: float64(score[it.ID]), Suggested: true})
	}
	return out
}

type graphNode struct {
	ID     string        `json:"id"`
	Title  string        `json:"title"`
	Status string        `json:"status"`
	Fields []model.Field `json:"fields"`
	Depth  int           `json:"depth"`
	Score  float32       `json:"score"`
}

func (s *Server) handleGraph(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	root, ok, err := store.ResolveProblem(ctx, sn.st.DB, r.URL.Query().Get("id"))
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "problem not found")
		return
	}
	depth := intParam(r, "depth", 2, 1, 3)
	perNode := []int{0, 12, 4, 3}
	const maxNodes = 40
	depthOf := map[string]int{root: 0}
	order := []string{root}
	type edge struct {
		Src    string  `json:"src"`
		Dst    string  `json:"dst"`
		Type   string  `json:"type"`
		Origin string  `json:"origin"`
		Weight float64 `json:"weight"`
	}
	edgeSeen := map[[2]string]bool{}
	var edges []edge
	frontier := []string{root}
	for d := 1; d <= depth && len(frontier) > 0; d++ {
		var next []string
		for _, id := range frontier {
			nb, err := sn.neighbours(ctx, id, perNode[d])
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			for _, n := range nb {
				if _, ok := depthOf[n.ID]; !ok {
					if len(order) >= maxNodes {
						continue
					}
					depthOf[n.ID] = d
					order = append(order, n.ID)
					next = append(next, n.ID)
				}
				a, b := id, n.ID
				if n.Dir == "in" {
					a, b = n.ID, id
				}
				k := [2]string{min(a, b), max(a, b)}
				if !edgeSeen[k] {
					edgeSeen[k] = true
					edges = append(edges, edge{a, b, n.Type, n.Origin, n.Weight})
				}
			}
		}
		frontier = next
	}
	titles, err := sn.titles(ctx, order)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	nodes := make([]graphNode, 0, len(order))
	for _, id := range order {
		t := titles[id]
		n := graphNode{ID: id, Title: t.Title, Status: t.Status, Fields: t.Fields, Depth: depthOf[id]}
		if pi, ok := sn.probByID[id]; ok {
			n.Score = sn.problems[pi].scores[psScore]
		}
		nodes = append(nodes, n)
	}
	if edges == nil {
		edges = []edge{}
	}
	writeJSON(w, map[string]any{"root": root, "nodes": nodes, "edges": edges})
}

func parseFields(js string) []model.Field {
	var fs []model.Field
	for _, f := range strings.Split(strings.Trim(js, "[]"), ",") {
		f = strings.Trim(strings.TrimSpace(f), `"`)
		if f != "" {
			fs = append(fs, model.Field(f))
		}
	}
	return fs
}
