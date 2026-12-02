package server

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// handleFeedback sets or clears a star/hide mark: {"kind":"item","id":"…","action":"star|hide|"}.
func (s *Server) handleFeedback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if err := readJSON(r, &req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, "need {kind, id, action}")
		return
	}
	if req.Kind == "" {
		req.Kind = model.OwnerItem
	}
	if req.Kind != model.OwnerItem && req.Kind != model.OwnerProblem {
		writeErr(w, http.StatusBadRequest, "kind must be item or problem")
		return
	}
	ctx := r.Context()
	var err error
	switch req.Action {
	case "":
		_, err = s.user.DB.ExecContext(ctx, `DELETE FROM feedback WHERE owner_kind = ? AND owner_id = ?`, req.Kind, req.ID)
	case "star", "hide":
		_, err = s.user.DB.ExecContext(ctx, `INSERT INTO feedback(owner_kind, owner_id, action, created_at) VALUES(?, ?, ?, ?)
			ON CONFLICT(owner_kind, owner_id) DO UPDATE SET action = excluded.action, created_at = excluded.created_at`,
			req.Kind, req.ID, req.Action, s.opt.Now().Unix())
	default:
		writeErr(w, http.StatusBadRequest, "action must be star, hide or empty")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "kind": req.Kind, "id": req.ID, "action": req.Action})
}

type watchJSON struct {
	problemJSON
	AddedAt  *time.Time     `json:"added_at"`
	LastSeen *time.Time     `json:"last_seen"`
	NewCount int            `json:"new_count"`
	Linked   int            `json:"linked"`
	Notes    int            `json:"notes"`
	Missing  bool           `json:"missing,omitempty"` // no longer in the snapshot
	Latest   []movementJSON `json:"latest"`
}

func (s *Server) handleWatchlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.user.DB.QueryContext(ctx, `SELECT owner_id, added_at, last_seen_at FROM watchlist WHERE owner_kind = 'problem' ORDER BY added_at DESC, owner_id`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type wrow struct {
		id          string
		added, seen int64
	}
	var wl []wrow
	for rows.Next() {
		var x wrow
		if err := rows.Scan(&x.id, &x.added, &x.seen); err != nil {
			rows.Close()
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		wl = append(wl, x)
	}
	rows.Close()
	noteN := map[string]int{}
	if nr, err := s.user.DB.QueryContext(ctx, `SELECT owner_id, COUNT(*) FROM notes WHERE owner_kind = 'problem' GROUP BY owner_id`); err == nil {
		for nr.Next() {
			var id string
			var n int
			if nr.Scan(&id, &n) == nil {
				noteN[id] = n
			}
		}
		nr.Close()
	}
	out := []watchJSON{}
	sn, snErr := s.snapshot(ctx)
	if snErr != nil && len(wl) > 0 {
		s.writeDataErr(w, snErr)
		return
	}
	for _, x := range wl {
		wj := watchJSON{AddedAt: unixTime(x.added), LastSeen: unixTime(max(x.seen, x.added)), Notes: noteN[x.id], Latest: []movementJSON{}}
		id := x.id
		if c, ok, err := store.ResolveProblem(ctx, sn.st.DB, id); err == nil && ok {
			id = c
		}
		ps, err := sn.problemRows(ctx, []string{id})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if len(ps) == 0 {
			wj.ID, wj.Title, wj.Missing = x.id, x.id, true
			out = append(out, wj)
			continue
		}
		wj.problemJSON = ps[0]
		wj.ID = x.id // keep the watchlist key for unwatch/notes
		wj.Watched = true
		mv, err := sn.movement(ctx, id, max(x.seen, x.added), 200)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		wj.Linked = len(mv)
		for _, m := range mv {
			if m.New {
				wj.NewCount++
				if len(wj.Latest) < 3 {
					wj.Latest = append(wj.Latest, m)
				}
			}
		}
		out = append(out, wj)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].NewCount > out[j].NewCount })
	writeJSON(w, map[string]any{"watchlist": out})
}

// handleWatch adds or removes a problem: {"id":"…","watch":true|false}.
func (s *Server) handleWatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID    string `json:"id"`
		Watch bool   `json:"watch"`
	}
	if err := readJSON(r, &req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, "need {id, watch}")
		return
	}
	ctx := r.Context()
	var err error
	if req.Watch {
		now := s.opt.Now().Unix()
		_, err = s.user.DB.ExecContext(ctx, `INSERT INTO watchlist(owner_kind, owner_id, added_at, last_seen_at) VALUES('problem', ?, ?, ?)
			ON CONFLICT(owner_kind, owner_id) DO NOTHING`, req.ID, now, now)
	} else {
		_, err = s.user.DB.ExecContext(ctx, `DELETE FROM watchlist WHERE owner_kind = 'problem' AND owner_id = ?`, req.ID)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "id": req.ID, "watched": req.Watch})
}

// handleSeen marks a watched problem as visited now ({"id":"…"}); the UI calls it after showing
// the highlighted new papers, so they are highlighted once per visit.
func (s *Server) handleSeen(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := readJSON(r, &req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, "need {id}")
		return
	}
	_, err := s.user.DB.ExecContext(r.Context(), `UPDATE watchlist SET last_seen_at = ? WHERE owner_kind = 'problem' AND owner_id = ?`,
		s.opt.Now().Unix(), req.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

type noteJSON struct {
	ID        int64      `json:"id"`
	Body      string     `json:"body"`
	CreatedAt *time.Time `json:"created_at"`
	UpdatedAt *time.Time `json:"updated_at"`
}

func (s *Server) notes(ctx context.Context, problemID string) ([]noteJSON, error) {
	rows, err := s.user.DB.QueryContext(ctx, `SELECT id, body, created_at, updated_at FROM notes
		WHERE owner_kind = 'problem' AND owner_id = ? ORDER BY created_at, id`, problemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []noteJSON{}
	for rows.Next() {
		var n noteJSON
		var c, u int64
		if err := rows.Scan(&n.ID, &n.Body, &c, &u); err != nil {
			return nil, err
		}
		n.CreatedAt, n.UpdatedAt = unixTime(c), unixTime(u)
		out = append(out, n)
	}
	return out, rows.Err()
}

// handleNoteSave creates ({"problem":"…","body":"…"}) or updates ({"id":n,"body":"…"}) a note.
func (s *Server) handleNoteSave(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      int64  `json:"id"`
		Problem string `json:"problem"`
		Body    string `json:"body"`
	}
	if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Body) == "" || req.ID == 0 && req.Problem == "" {
		writeErr(w, http.StatusBadRequest, "need {problem, body} or {id, body}")
		return
	}
	if len(req.Body) > 100_000 {
		writeErr(w, http.StatusBadRequest, "note too long")
		return
	}
	ctx := r.Context()
	now := s.opt.Now().Unix()
	if req.ID != 0 {
		res, err := s.user.DB.ExecContext(ctx, `UPDATE notes SET body = ?, updated_at = ? WHERE id = ?`, req.Body, now, req.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			writeErr(w, http.StatusNotFound, "note not found")
			return
		}
		writeJSON(w, map[string]any{"ok": true, "id": req.ID})
		return
	}
	res, err := s.user.DB.ExecContext(ctx, `INSERT INTO notes(owner_kind, owner_id, body, created_at, updated_at) VALUES('problem', ?, ?, ?, ?)`,
		req.Problem, req.Body, now, now)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleNoteDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID int64 `json:"id"`
	}
	if err := readJSON(r, &req); err != nil || req.ID == 0 {
		writeErr(w, http.StatusBadRequest, "need {id}")
		return
	}
	if _, err := s.user.DB.ExecContext(r.Context(), `DELETE FROM notes WHERE id = ?`, req.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// uiPrefs are the keys the UI may read and write through /api/prefs. The LLM backend choice
// (llm, llm_url) is changed only through /api/llm, which validates it.
var uiPrefs = map[string]bool{"theme": true}

func (s *Server) handlePrefsGet(w http.ResponseWriter, r *http.Request) {
	rows, err := s.user.DB.QueryContext(r.Context(), `SELECT key, value FROM prefs ORDER BY key`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil && uiPrefs[k] {
			out[k] = v
		}
	}
	writeJSON(w, out)
}

// handlePrefsSet upserts string prefs ({"theme":"dark"}); an empty value deletes the key.
func (s *Server) handlePrefsSet(w http.ResponseWriter, r *http.Request) {
	var req map[string]string
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "need a JSON object of strings")
		return
	}
	ctx := r.Context()
	for k, v := range req {
		if !uiPrefs[k] {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("unknown pref %q", k))
			return
		}
		if len(v) > 4096 {
			writeErr(w, http.StatusBadRequest, "pref too long")
			return
		}
		var err error
		if v == "" {
			_, err = s.user.DB.ExecContext(ctx, `DELETE FROM prefs WHERE key = ?`, k)
		} else {
			_, err = s.user.DB.ExecContext(ctx, `INSERT INTO prefs(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, v)
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, map[string]any{"ok": true})
}

// --- context pack export ---

// ContextPack is the agent-facing export of watched problems.
type ContextPack struct {
	Generated time.Time     `json:"generated_at"`
	DataAsOf  *time.Time    `json:"data_as_of,omitempty"`
	Tool      string        `json:"tool"`
	Problems  []PackProblem `json:"problems"`
}

// PackProblem is one problem with its graph neighbourhood, recent papers and the user's notes.
type PackProblem struct {
	model.Problem
	Scores       map[string]float32 `json:"scores,omitempty"`
	Neighbours   []neighbourJSON    `json:"neighbours"`
	RecentPapers []movementJSON     `json:"recent_papers"`
	Notes        []noteJSON         `json:"notes"`
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	var ids []string
	if id := r.URL.Query().Get("id"); id != "" {
		ids = []string{id}
	} else {
		wl, err := s.watched(ctx)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for id := range wl {
			ids = append(ids, id)
		}
		sort.Strings(ids)
	}
	pack, err := s.contextPack(ctx, sn, ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	name := "lacuna-context-" + s.opt.Now().UTC().Format("2006-01-02")
	if r.URL.Query().Get("format") == "json" {
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.json"`)
		writeJSON(w, pack)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.md"`)
	_, _ = w.Write([]byte(pack.Markdown()))
}

func (s *Server) contextPack(ctx context.Context, sn *snapshot, ids []string) (ContextPack, error) {
	pack := ContextPack{Generated: s.opt.Now().UTC().Truncate(time.Second), DataAsOf: unixTime(sn.ref),
		Tool: "Lacuna (https://github.com/tobiasbarthold/lacuna)", Problems: []PackProblem{}}
	for _, id := range ids {
		p, ok, err := sn.st.GetProblem(ctx, id)
		if err != nil {
			return pack, err
		}
		if !ok {
			continue
		}
		nb, err := sn.neighbours(ctx, p.ID, 15)
		if err != nil {
			return pack, err
		}
		mv, err := sn.movement(ctx, p.ID, 0, 25)
		if err != nil {
			return pack, err
		}
		notes, err := s.notes(ctx, id)
		if err != nil {
			return pack, err
		}
		if nb == nil {
			nb = []neighbourJSON{}
		}
		pack.Problems = append(pack.Problems, PackProblem{Problem: p, Scores: sn.problemScores(p.ID), Neighbours: nb, RecentPapers: mv, Notes: notes})
	}
	return pack, nil
}

// Markdown renders the pack for pasting into an agent's context.
func (c ContextPack) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Lacuna context pack\n\nGenerated %s", c.Generated.Format(time.RFC3339))
	if c.DataAsOf != nil {
		fmt.Fprintf(&b, " · data as of %s", c.DataAsOf.Format("2006-01-02"))
	}
	fmt.Fprintf(&b, " · %s\n\n", c.Tool)
	b.WriteString("Open problems I want to work on, with their neighbourhood in the problem graph, recent linked papers and my notes. " +
		"Links marked `embed` are similarity suggestions, not citations.\n")
	if len(c.Problems) == 0 {
		b.WriteString("\n_No problems in the watchlist._\n")
	}
	for _, p := range c.Problems {
		fmt.Fprintf(&b, "\n---\n\n## %s\n\n", p.Title)
		fmt.Fprintf(&b, "- **ID:** `%s`\n- **Status:** %s\n", p.ID, p.Status)
		if len(p.Fields) > 0 {
			fs := make([]string, len(p.Fields))
			for i, f := range p.Fields {
				fs[i] = string(f)
			}
			fmt.Fprintf(&b, "- **Fields:** %s\n", strings.Join(fs, ", "))
		}
		fmt.Fprintf(&b, "- **Source:** %s", p.Source)
		if p.SourceURL != "" {
			fmt.Fprintf(&b, " – %s", p.SourceURL)
		}
		b.WriteString("\n")
		if p.License != "" || p.Attribution != "" {
			fmt.Fprintf(&b, "- **License:** %s", orDash(string(p.License)))
			if p.Attribution != "" {
				fmt.Fprintf(&b, " · %s", p.Attribution)
			}
			b.WriteString("\n")
		}
		if p.Prize != "" {
			fmt.Fprintf(&b, "- **Prize:** %s\n", p.Prize)
		}
		if p.LeanName != "" {
			fmt.Fprintf(&b, "- **Lean statement:** `%s`\n", p.LeanName)
		}
		if p.Scores != nil {
			fmt.Fprintf(&b, "- **Scores:** score %.2f · fame %.2f · momentum %.2f · centrality %.2f · tractability %.2f\n",
				p.Scores["problem_score"], p.Scores["fame"], p.Scores["momentum"], p.Scores["centrality"], p.Scores["tractability"])
		}
		if st := strings.TrimSpace(p.Statement); st != "" {
			fmt.Fprintf(&b, "\n### Statement\n\n%s\n", st)
		}
		if len(p.Neighbours) > 0 {
			b.WriteString("\n### Related problems\n\n")
			for _, n := range p.Neighbours {
				fmt.Fprintf(&b, "- %s (`%s`, %s, %s/%s %.2f)\n", n.Title, n.ID, n.Status, n.Type, n.Origin, n.Weight)
			}
		}
		if len(p.RecentPapers) > 0 {
			b.WriteString("\n### Recent linked papers and developments\n\n")
			for _, m := range p.RecentPapers {
				date := ""
				if t := m.Date; t != nil {
					date = t.Format("2006-01-02") + " · "
				}
				fmt.Fprintf(&b, "- **%s** (%s%s, %s/%s %.2f) %s\n", m.Title, date, m.Kind, m.Type, m.Origin, m.Weight, m.URL)
				if sum := strings.TrimSpace(m.Summary); sum != "" {
					fmt.Fprintf(&b, "  %s\n", oneLine(sum, 300))
				}
			}
		}
		if len(p.Notes) > 0 {
			b.WriteString("\n### My notes\n\n")
			for _, n := range p.Notes {
				date := ""
				if n.UpdatedAt != nil {
					date = n.UpdatedAt.Format("2006-01-02")
				}
				fmt.Fprintf(&b, "**%s**\n\n%s\n\n", date, strings.TrimSpace(n.Body))
			}
		}
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "–"
	}
	return s
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
