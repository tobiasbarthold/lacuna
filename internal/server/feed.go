package server

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// periods are relative to the snapshot's reference time (latest crawl), not the wall clock.
var periods = map[string]int64{"day": day, "week": 7 * day, "month": 30 * day}

func intParam(r *http.Request, name string, def, lo, hi int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil {
		return def
	}
	return min(max(v, lo), hi)
}

type tagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// feedback returns the user's star/hide marks for owner kind.
func (s *Server) feedback(ctx context.Context, kind string) (map[string]string, error) {
	rows, err := s.user.DB.QueryContext(ctx, `SELECT owner_id, action FROM feedback WHERE owner_kind = ?`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, a string
		if err := rows.Scan(&id, &a); err != nil {
			return nil, err
		}
		out[id] = a
	}
	return out, rows.Err()
}

func (s *Server) handleFeed(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	q := r.URL.Query()
	view := q.Get("view")
	if view != "new" {
		view = "top"
	}
	field := model.Field(q.Get("field"))
	kind := model.Kind(q.Get("kind"))
	tag := q.Get("tag")
	period := q.Get("period")
	offset := intParam(r, "offset", 0, 0, 1<<30)
	limit := intParam(r, "limit", 30, 1, 100)
	fb, err := s.feedback(ctx, model.OwnerItem)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	since := int64(0)
	if d, ok := periods[period]; ok {
		since = sn.ref - d
	} else {
		period = "all"
	}
	tagID := int32(-1)
	if tag != "" {
		if id, ok := sn.tagIDs[tag]; ok {
			tagID = id
		} else {
			tagID = -2 // unknown tag: nothing matches
		}
	}
	var sel []*itemEntry
	tagN := map[int32]int{}
	kindN := map[string]int{}
	hidden := 0
	for i := range sn.items {
		e := &sn.items[i]
		if field != "" && e.field != field || e.date < since {
			continue
		}
		if fb[e.id] == "hide" {
			hidden++
			continue
		}
		kindN[string(e.kind)]++
		if kind != "" && e.kind != kind {
			continue
		}
		for _, t := range e.tags {
			tagN[t]++
		}
		if tagID != -1 && !hasTag(e.tags, tagID) {
			continue
		}
		sel = append(sel, e)
	}
	switch {
	case view == "new":
		// sn.items is already date desc
	case since > 0: // top within a period: comparable impact percentile
		sort.SliceStable(sel, func(i, j int) bool {
			if sel[i].impact != sel[j].impact {
				return sel[i].impact > sel[j].impact
			}
			return sel[i].date > sel[j].date
		})
	default:
		sort.SliceStable(sel, func(i, j int) bool {
			if sel[i].top != sel[j].top {
				return sel[i].top > sel[j].top
			}
			return sel[i].date > sel[j].date
		})
	}
	total := len(sel)
	var ids []string
	for i := offset; i < total && i < offset+limit; i++ {
		ids = append(ids, sel[i].id)
	}
	items, err := sn.itemRows(ctx, ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range items {
		items[i].Feedback = fb[items[i].ID]
	}
	tags := make([]tagCount, 0, len(tagN))
	for t, n := range tagN {
		tags = append(tags, tagCount{sn.tags[t], n})
	}
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].Count != tags[j].Count {
			return tags[i].Count > tags[j].Count
		}
		return tags[i].Tag < tags[j].Tag
	})
	if len(tags) > 30 {
		tags = tags[:30]
	}
	next := offset + len(items)
	if next >= total {
		next = -1
	}
	writeJSON(w, map[string]any{
		"view": view, "period": period, "field": field, "kind": kind, "tag": tag,
		"items": items, "total": total, "offset": offset, "next_offset": next,
		"tags": tags, "kinds": kindN, "hidden": hidden, "ref_time": unixTime(sn.ref),
	})
}

func hasTag(tags []int32, id int32) bool {
	for _, t := range tags {
		if t == id {
			return true
		}
	}
	return false
}

type linkJSON struct {
	ID     string  `json:"id"`
	Title  string  `json:"title"`
	Status string  `json:"status,omitempty"`
	Type   string  `json:"type"`
	Origin string  `json:"origin"`
	Weight float64 `json:"weight"`
	Score  float32 `json:"score,omitempty"`
}

func (s *Server) handleItem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	id := r.URL.Query().Get("id")
	if c, ok, err := store.ResolveKey(ctx, sn.st.DB, id); err == nil && ok {
		id = c
	}
	rows, err := sn.itemRows(ctx, []string{id})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(rows) == 0 {
		writeErr(w, http.StatusNotFound, "item not found")
		return
	}
	it := rows[0]
	var fbAction string
	_ = s.user.DB.QueryRowContext(ctx, `SELECT action FROM feedback WHERE owner_kind = 'item' AND owner_id = ?`, id).Scan(&fbAction)
	it.Feedback = fbAction
	full, _, err := sn.st.GetItem(ctx, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	edges, err := sn.st.EdgesOf(ctx, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var pids []string
	edgeBy := map[string]linkJSON{}
	for _, e := range edges {
		if e.Src != id {
			continue
		}
		if _, ok := sn.probByID[e.Dst]; !ok {
			continue
		}
		if cur, ok := edgeBy[e.Dst]; ok && !betterEdge(e.Origin, e.Weight, cur) {
			continue
		}
		if _, ok := edgeBy[e.Dst]; !ok {
			pids = append(pids, e.Dst)
		}
		edgeBy[e.Dst] = linkJSON{ID: e.Dst, Type: string(e.Type), Origin: string(e.Origin), Weight: e.Weight}
	}
	probs, err := sn.problemRows(ctx, pids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	links := make([]map[string]any, 0, len(probs))
	for _, p := range probs {
		l := edgeBy[p.ID]
		links = append(links, map[string]any{"problem": p, "type": l.Type, "origin": l.Origin, "weight": l.Weight})
	}
	sort.SliceStable(links, func(i, j int) bool {
		a, b := links[i], links[j]
		if (a["origin"] == "embed") != (b["origin"] == "embed") {
			return b["origin"] == "embed"
		}
		return a["weight"].(float64) > b["weight"].(float64)
	})
	type sourceRef struct {
		Source string `json:"source"`
		Ref    string `json:"ref"`
		URL    string `json:"url,omitempty"`
	}
	var refs []sourceRef
	for _, sr := range full.Sources {
		ref := sourceRef{Source: sr.Source, Ref: sr.Ref}
		if strings.HasPrefix(sr.Ref, "http://") || strings.HasPrefix(sr.Ref, "https://") {
			ref.URL = sr.Ref
		}
		refs = append(refs, ref)
	}
	writeJSON(w, map[string]any{"item": it, "authors": full.Authors, "problems": links, "source_refs": refs, "my_vote": s.myVoteDir(ctx, model.OwnerItem, id)})
}

// betterEdge prefers exact (non-embedding) edges, then higher weights.
func betterEdge(origin model.EdgeOrigin, weight float64, cur linkJSON) bool {
	if (origin == model.OriginEmbed) != (cur.Origin == string(model.OriginEmbed)) {
		return origin != model.OriginEmbed
	}
	return weight > cur.Weight
}
