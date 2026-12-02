package server

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/idea"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// semantic holds embedding search results (or why they are unavailable).
type semantic struct {
	Items    []itemJSON    `json:"items"`
	Problems []problemJSON `json:"problems"`
	Error    string        `json:"error,omitempty"`
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, map[string]any{"q": "", "items": []itemJSON{}, "problems": []problemJSON{}, "semantic": semantic{Items: []itemJSON{}, Problems: []problemJSON{}}})
		return
	}
	its, err := sn.st.SearchItems(ctx, q, 20)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "search: "+err.Error())
		return
	}
	ps, err := sn.st.SearchProblems(ctx, q, 30)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "search: "+err.Error())
		return
	}
	var itemIDs, probIDs []string
	for _, it := range its {
		itemIDs = append(itemIDs, it.ID)
	}
	for _, p := range ps {
		probIDs = append(probIDs, p.ID)
	}
	items, err := sn.itemRows(ctx, itemIDs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	probs, err := sn.problemRows(ctx, probIDs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sem := s.semanticSearch(ctx, sn, q, 12, 8)
	writeJSON(w, map[string]any{"q": q, "items": items, "problems": probs, "semantic": sem})
}

// semanticSearch embeds q and returns the nearest problems and items with cos >= idea.MatchThreshold.
func (s *Server) semanticSearch(ctx context.Context, sn *snapshot, q string, kp, ki int) semantic {
	out := semantic{Items: []itemJSON{}, Problems: []problemJSON{}}
	enc, err := s.encoder(ctx)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	if err := sn.vectors(ctx); err != nil {
		out.Error = err.Error()
		return out
	}
	v := enc.Encode(q)
	var pids []string
	match := map[string]idea.Hit{}
	for _, h := range sn.probIx.SearchMin(v, kp, idea.MatchThreshold, nil) {
		pids = append(pids, h.ID)
		match[h.ID] = idea.Hit{ID: h.ID, Score: h.Score, Strength: idea.Label(h.Score)}
	}
	probs, err := sn.problemRows(ctx, pids)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	for i := range probs {
		m := match[probs[i].ID]
		probs[i].Match = &m
	}
	out.Problems = probs
	var iids []string
	sim := map[string]float32{}
	for _, h := range sn.itemIx.SearchMin(v, ki, idea.MatchThreshold, nil) {
		iids = append(iids, h.ID)
		sim[h.ID] = h.Score
	}
	items, err := sn.itemRows(ctx, iids)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	for i := range items {
		items[i].Similarity = sim[items[i].ID]
	}
	out.Items = items
	return out
}

func (s *Server) handleIdea(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 2000 {
		q = q[:2000]
	}
	enc, err := s.encoder(ctx)
	if err != nil {
		writeJSON(w, map[string]any{"q": q, "error": err.Error(), "code": "no_model"})
		return
	}
	if err := sn.vectors(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	k := intParam(r, "k", 20, 1, 50)
	concepts := conceptParams(r.URL.Query()["concept"])
	xctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	// hybrid: embeddings + FTS5 (BM25) fused, optional LLM sub-queries (package F, docs/llm.md).
	// Concepts from the caller (an agent that decomposed the idea, MCP related_problems) replace
	// the LLM expansion: each concept is a sub-query.
	var exp idea.Expander = s.ideaExpander()
	if len(concepts) > 0 {
		exp = conceptExpander(concepts)
	}
	srch := idea.Searcher{Problems: idea.NewIndex(enc, sn.probIx), Lexical: idea.FTS{DB: sn.st.DB}, Expander: exp, Indexed: sn.probIx.Len()}
	if len(concepts) > 0 {
		srch.MaxSubQueries = maxConcepts
	}
	res := srch.Search(xctx, q, k)
	rowsFor := func(hits []idea.Hit) ([]problemJSON, error) {
		var ids []string
		by := map[string]idea.Hit{}
		for _, h := range hits {
			ids = append(ids, h.ID)
			by[h.ID] = h
		}
		rows, err := sn.problemRows(ctx, ids)
		for i := range rows {
			h := by[rows[i].ID]
			rows[i].Match = &h
		}
		return rows, err
	}
	matches, err := rowsFor(res.Matches)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	weak, err := rowsFor(res.Weak)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	wl, _ := s.watched(ctx)
	for i := range matches {
		_, matches[i].Watched = wl[matches[i].ID]
	}
	// Recent papers close to the idea (same encoder, items), and close to each concept.
	var papers []itemJSON
	if q != "" {
		papers = s.semanticSearch(ctx, sn, q, 0, 6).Items
	}
	if papers == nil {
		papers = []itemJSON{}
	}
	out := map[string]any{
		"q": q, "result": res, "matches": matches, "weak": weak, "papers": papers,
		"threshold": idea.MatchThreshold, "strong_threshold": idea.StrongThreshold,
	}
	if len(concepts) > 0 {
		cvs := make([][]float32, len(concepts))
		for i, c := range concepts {
			cvs[i] = enc.Encode(c)
		}
		for _, rows := range [][]problemJSON{matches, weak} {
			for i := range rows {
				rows[i].Why = sn.conceptScores(rows[i].ID, concepts, cvs)
			}
		}
		seen := map[string]bool{}
		for _, p := range papers {
			seen[p.ID] = true
		}
		for _, c := range concepts {
			for _, it := range s.semanticSearch(ctx, sn, c, 0, 3).Items {
				if !seen[it.ID] && it.Similarity >= 0.4 {
					seen[it.ID] = true
					it.Why = "concept: " + c
					papers = append(papers, it)
				}
			}
		}
		out["papers"] = papers
		out["concepts"] = concepts
	}
	writeJSON(w, out)
}

// maxConcepts bounds the caller's concepts per idea search.
const maxConcepts = 12

// conceptParams cleans the concept query parameters (trimmed, de-duplicated, ≤ 200 chars).
func conceptParams(vals []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if len(v) > 200 {
			v = v[:200]
		}
		if v == "" || seen[strings.ToLower(v)] {
			continue
		}
		seen[strings.ToLower(v)] = true
		out = append(out, v)
		if len(out) == maxConcepts {
			break
		}
	}
	return out
}

// conceptExpander returns the caller's concepts as the idea's sub-queries.
type conceptExpander []string

func (c conceptExpander) Name() string { return "concepts" }
func (c conceptExpander) Expand(context.Context, string) ([]string, error) {
	return c, nil
}

// conceptMatch is the cosine between one concept and a problem statement.
type conceptMatch struct {
	Concept string  `json:"concept"`
	Score   float32 `json:"score"`
}

// conceptScores explains a hit: the concepts closest to the problem (cosine ≥ 0.35, at most 3,
// best first; at least the best one).
func (sn *snapshot) conceptScores(id string, concepts []string, cvs [][]float32) []conceptMatch {
	pos, ok := sn.probPos[id]
	if !ok {
		return nil
	}
	pv := sn.probIx.Vector(pos)
	var out []conceptMatch
	for i, cv := range cvs {
		var d float32
		for j := range pv {
			d += pv[j] * cv[j]
		}
		out = append(out, conceptMatch{concepts[i], d})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	n := 0
	for n < len(out) && n < 3 && (n == 0 || out[n].Score >= 0.35) {
		n++
	}
	return out[:n]
}

func (s *Server) handleForYou(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	fb, err := s.feedback(ctx, model.OwnerItem)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	wl, err := s.watched(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	stars, hides := 0, 0
	for _, a := range fb {
		if a == "star" {
			stars++
		} else {
			hides++
		}
	}
	base := map[string]any{"stars": stars, "hides": hides, "watched": len(wl), "items": []itemJSON{}, "total": 0, "next_offset": -1}
	if stars == 0 && len(wl) == 0 {
		base["needs_feedback"] = true
		writeJSON(w, base)
		return
	}
	if err := sn.vectors(ctx); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Profile: starred items + watched problems (half weight) − hidden items (half weight).
	type anchor struct {
		title string
		v     []float32
	}
	var anchors []anchor
	prof := make([]float32, vecDim)
	add := func(v []float32, wgt float32) {
		for i := range prof {
			prof[i] += wgt * v[i]
		}
	}
	var starIDs []string
	for id, a := range fb {
		pos, ok := sn.itemPos[id]
		if !ok {
			continue
		}
		v := sn.itemIx.Vector(pos)
		if a == "star" {
			add(v, 1)
			starIDs = append(starIDs, id)
			anchors = append(anchors, anchor{title: id, v: v})
		} else {
			add(v, -0.5/float32(max(1, hides))*float32(max(1, stars)))
		}
	}
	var probIDs []string
	for id := range wl {
		if pos, ok := sn.probPos[id]; ok {
			v := sn.probIx.Vector(pos)
			add(v, 0.5)
			probIDs = append(probIDs, id)
			anchors = append(anchors, anchor{title: "problem:" + id, v: v})
		}
	}
	if len(anchors) == 0 {
		base["needs_feedback"] = true
		base["no_vectors"] = true
		writeJSON(w, base)
		return
	}
	// Anchor titles for the "because …" hint.
	itemTitles := map[string]string{}
	if rows, err := sn.itemRows(ctx, starIDs); err == nil {
		for _, it := range rows {
			itemTitles[it.ID] = it.Title
		}
	}
	probTitles, _ := sn.titles(ctx, probIDs)
	for i := range anchors {
		if strings.HasPrefix(anchors[i].title, "problem:") {
			anchors[i].title = "watching " + probTitles[strings.TrimPrefix(anchors[i].title, "problem:")].Title
		} else {
			anchors[i].title = "starred " + itemTitles[anchors[i].title]
		}
	}
	normalize(prof)
	field := model.Field(r.URL.Query().Get("field"))
	since := sn.ref - 30*day
	type cand struct {
		id    string
		score float64
		sim   float32
		why   int
	}
	var cands []cand
	for i := range sn.items {
		e := &sn.items[i]
		if e.date < since || fb[e.id] != "" || field != "" && e.field != field {
			continue
		}
		pos, ok := sn.itemPos[e.id]
		if !ok {
			continue
		}
		v := sn.itemIx.Vector(pos)
		sim := dot(prof, v)
		why, best := 0, float32(-2)
		for ai, a := range anchors {
			if c := dot(a.v, v); c > best {
				why, best = ai, c
			}
		}
		// Similarity dominates; impact breaks near-ties and lifts strong items.
		cands = append(cands, cand{e.id, float64(sim) + 0.25*float64(e.impact), best, why})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].id < cands[j].id
	})
	offset := intParam(r, "offset", 0, 0, 1<<30)
	limit := intParam(r, "limit", 30, 1, 100)
	var ids []string
	for i := offset; i < len(cands) && i < offset+limit; i++ {
		ids = append(ids, cands[i].id)
	}
	items, err := sn.itemRows(ctx, ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	byID := map[string]cand{}
	for _, c := range cands {
		byID[c.id] = c
	}
	for i := range items {
		c := byID[items[i].ID]
		items[i].Similarity = c.sim
		items[i].Why = anchors[c.why].title
	}
	next := offset + len(items)
	if next >= len(cands) {
		next = -1
	}
	base["items"], base["total"], base["next_offset"] = items, len(cands), next
	writeJSON(w, base)
}

func dot(a, b []float32) float32 {
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func normalize(v []float32) {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n == 0 {
		return
	}
	inv := float32(1 / math.Sqrt(n))
	for i := range v {
		v[i] *= inv
	}
}
