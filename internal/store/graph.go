package store

import (
	"context"
	"database/sql"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// Graph, vector and score helpers (package link writes, UI/MCP read).

// TextRow is an item or problem text to embed.
type TextRow struct {
	ID        string
	Text      string // title + ". " + summary/statement
	UpdatedAt int64
}

// EmbedTexts returns rows of kind (model.OwnerItem / model.OwnerProblem) that have no
// vector for vecModel or were updated after since (unix seconds; 0 = only missing).
func (s *Store) EmbedTexts(ctx context.Context, kind, vecModel string, since int64) ([]TextRow, error) {
	table, body := "items", "summary"
	if kind == model.OwnerProblem {
		table, body = "problems", "statement"
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT t.id, t.title, t.`+body+`, t.updated_at FROM `+table+` t
		LEFT JOIN vectors v ON v.owner_kind = ? AND v.owner_id = t.id AND v.model = ?
		WHERE v.owner_id IS NULL OR t.updated_at > ? ORDER BY t.id`, kind, vecModel, sinceOrMax(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TextRow
	for rows.Next() {
		var r TextRow
		var title, b string
		if err := rows.Scan(&r.ID, &title, &b, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Text = EmbedText(title, b)
		out = append(out, r)
	}
	return out, rows.Err()
}

func sinceOrMax(since int64) int64 {
	if since <= 0 {
		return 1 << 62
	}
	return since
}

// EmbedText is the document text the encoder sees (same convention as the ranking pipeline).
func EmbedText(title, body string) string {
	title, body = strings.TrimSpace(title), strings.TrimSpace(body)
	if body == "" {
		return title
	}
	return title + ". " + body
}

// SaveVector upserts one vector blob.
func SaveVector(ctx context.Context, q Querier, kind, id, vecModel string, dim int, blob []byte) error {
	_, err := q.ExecContext(ctx, `INSERT INTO vectors(owner_kind, owner_id, model, dim, blob) VALUES(?,?,?,?,?)
		ON CONFLICT(owner_kind, owner_id, model) DO UPDATE SET dim = excluded.dim, blob = excluded.blob`,
		kind, id, vecModel, dim, blob)
	return err
}

// DeleteOrphanVectors removes vectors whose item/problem no longer exists.
func (s *Store) DeleteOrphanVectors(ctx context.Context) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM vectors WHERE
		(owner_kind = 'item' AND owner_id NOT IN (SELECT id FROM items)) OR
		(owner_kind = 'problem' AND owner_id NOT IN (SELECT id FROM problems))`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// EachVector calls fn for every vector of kind and vecModel in id order.
func (s *Store) EachVector(ctx context.Context, kind, vecModel string, fn func(id string, blob []byte) error) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT owner_id, blob FROM vectors WHERE owner_kind = ? AND model = ? ORDER BY owner_id`, kind, vecModel)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var b []byte
		if err := rows.Scan(&id, &b); err != nil {
			return err
		}
		if err := fn(id, b); err != nil {
			return err
		}
	}
	return rows.Err()
}

// GetVector returns the blob of one vector (nil if absent).
func (s *Store) GetVector(ctx context.Context, kind, id, vecModel string) ([]byte, error) {
	var b []byte
	err := s.DB.QueryRowContext(ctx, `SELECT blob FROM vectors WHERE owner_kind = ? AND owner_id = ? AND model = ?`, kind, id, vecModel).Scan(&b)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return b, err
}

// SaveEdge upserts an edge.
func SaveEdge(ctx context.Context, q Querier, e model.Edge, now time.Time) error {
	_, err := q.ExecContext(ctx, `INSERT INTO edges(src, dst, type, weight, origin, created_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(src, dst, type, origin) DO UPDATE SET weight = excluded.weight`,
		e.Src, e.Dst, string(e.Type), e.Weight, string(e.Origin), unix(now))
	return err
}

// DeleteEdgesFrom removes the edges of origin whose src is id (all types).
func DeleteEdgesFrom(ctx context.Context, q Querier, src string, origin model.EdgeOrigin) error {
	_, err := q.ExecContext(ctx, `DELETE FROM edges WHERE src = ? AND origin = ?`, src, string(origin))
	return err
}

// DeleteEdges removes edges of origin and types whose src is a row of srcTable
// ("items", "problems" or "" for any) – used before a full recompute.
func DeleteEdges(ctx context.Context, q Querier, origin model.EdgeOrigin, types []model.EdgeType, srcTable string) (int64, error) {
	var ph []string
	args := []any{string(origin)}
	for _, t := range types {
		ph = append(ph, "?")
		args = append(args, string(t))
	}
	query := `DELETE FROM edges WHERE origin = ? AND type IN (` + strings.Join(ph, ",") + `)`
	if srcTable != "" {
		query += ` AND src IN (SELECT id FROM ` + srcTable + `)`
	}
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteDanglingEdges removes edges whose endpoints no longer exist as item or problem.
func (s *Store) DeleteDanglingEdges(ctx context.Context) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM edges WHERE
		(src NOT IN (SELECT id FROM items) AND src NOT IN (SELECT id FROM problems)) OR
		(dst NOT IN (SELECT id FROM items) AND dst NOT IN (SELECT id FROM problems))`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ProblemEdges returns all edges whose src and dst are both problems.
func (s *Store) ProblemEdges(ctx context.Context) ([]model.Edge, error) {
	return s.queryEdges(ctx, `SELECT e.src, e.dst, e.type, e.weight, e.origin FROM edges e
		JOIN problems a ON a.id = e.src JOIN problems b ON b.id = e.dst ORDER BY e.src, e.dst, e.type, e.origin`)
}

// EdgesOf returns the edges touching id (either direction), strongest first.
func (s *Store) EdgesOf(ctx context.Context, id string) ([]model.Edge, error) {
	return s.queryEdges(ctx, `SELECT src, dst, type, weight, origin FROM edges WHERE src = ?
		UNION ALL SELECT src, dst, type, weight, origin FROM edges WHERE dst = ? AND src != ?
		ORDER BY 4 DESC, 1, 2`, id, id, id)
}

func (s *Store) queryEdges(ctx context.Context, query string, args ...any) ([]model.Edge, error) {
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Edge
	for rows.Next() {
		var e model.Edge
		var t, o string
		if err := rows.Scan(&e.Src, &e.Dst, &t, &e.Weight, &o); err != nil {
			return nil, err
		}
		e.Type, e.Origin = model.EdgeType(t), model.EdgeOrigin(o)
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountEdges returns edge counts keyed by "type/origin".
func (s *Store) CountEdges(ctx context.Context) (map[string]int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT type, origin, COUNT(*) FROM edges GROUP BY type, origin`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var t, o string
		var n int
		if err := rows.Scan(&t, &o, &n); err != nil {
			return nil, err
		}
		out[t+"/"+o] = n
	}
	return out, rows.Err()
}

// ReplaceScores replaces all scores of scorer for kind with values. Only rows whose value
// changed are written (with computed_at = now); unchanged rows keep their computed_at, and
// rows absent from values are deleted. A daily rerun with mostly equal scores therefore
// leaves the table (and a snapshot delta) almost untouched.
func ReplaceScores(ctx context.Context, q Querier, kind, scorer string, values map[string]float64, now time.Time) error {
	rows, err := q.QueryContext(ctx, `SELECT owner_id, value FROM scores WHERE owner_kind = ? AND scorer = ?`, kind, scorer)
	if err != nil {
		return err
	}
	old := map[string]float64{}
	for rows.Next() {
		var id string
		var v float64
		if err := rows.Scan(&id, &v); err != nil {
			rows.Close()
			return err
		}
		old[id] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	ids := make([]string, 0, len(old))
	for id := range old {
		if _, keep := values[id]; !keep {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, err := q.ExecContext(ctx, `DELETE FROM scores WHERE owner_kind = ? AND owner_id = ? AND scorer = ?`, kind, id, scorer); err != nil {
			return err
		}
	}
	ids = ids[:0]
	for id, v := range values {
		if o, ok := old[id]; !ok || o != v && !(math.IsNaN(o) && math.IsNaN(v)) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, err := q.ExecContext(ctx, `INSERT INTO scores(owner_kind, owner_id, scorer, value, computed_at) VALUES(?,?,?,?,?)
			ON CONFLICT(owner_kind, owner_id, scorer) DO UPDATE SET value = excluded.value, computed_at = excluded.computed_at`,
			kind, id, scorer, values[id], unix(now)); err != nil {
			return err
		}
	}
	return nil
}

// Score returns one score (ok=false if absent).
func (s *Store) Score(ctx context.Context, kind, id, scorer string) (float64, bool, error) {
	var v float64
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM scores WHERE owner_kind = ? AND owner_id = ? AND scorer = ?`, kind, id, scorer).Scan(&v)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	return v, err == nil, err
}

// Movement is a feed item linked to a problem.
type Movement struct {
	ItemID      string           `json:"item_id"`
	Kind        model.Kind       `json:"kind"`
	Title       string           `json:"title"`
	URL         string           `json:"url"`
	PublishedAt time.Time        `json:"published_at"`
	Type        model.EdgeType   `json:"type"`
	Origin      model.EdgeOrigin `json:"origin"`
	Weight      float64          `json:"weight"`
}

// ProblemMovement returns the items linked to problem id (any alias) published at or
// after since, newest first; one row per item (its strongest edge).
func (s *Store) ProblemMovement(ctx context.Context, id string, since time.Time) ([]Movement, error) {
	if c, ok, err := ResolveProblem(ctx, s.DB, id); err != nil {
		return nil, err
	} else if ok {
		id = c
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT i.id, i.kind, i.title, i.url, i.published_at, e.type, e.origin, e.weight
		FROM edges e JOIN items i ON i.id = e.src
		WHERE e.dst = ? AND i.published_at >= ?
		ORDER BY i.published_at DESC, i.id, (e.origin = 'embed'), e.weight DESC`, id, unix(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Movement
	seen := map[string]bool{}
	for rows.Next() {
		var m Movement
		var kind, t, o string
		var pub int64
		if err := rows.Scan(&m.ItemID, &kind, &m.Title, &m.URL, &pub, &t, &o, &m.Weight); err != nil {
			return nil, err
		}
		if seen[m.ItemID] {
			continue
		}
		seen[m.ItemID] = true
		m.Kind, m.Type, m.Origin, m.PublishedAt = model.Kind(kind), model.EdgeType(t), model.EdgeOrigin(o), fromUnix(pub)
		out = append(out, m)
	}
	return out, rows.Err()
}
