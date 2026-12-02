package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

const problemCols = `id, title, statement, fields, tags, status, source, source_url, license, attribution, prize, prize_usd,
	difficulty, lean_name, meta, updated_at`

func scanProblem(sc interface{ Scan(...any) error }) (model.Problem, error) {
	var p model.Problem
	var fields, tags, status, license, meta string
	var upd int64
	if err := sc.Scan(&p.ID, &p.Title, &p.Statement, &fields, &tags, &status, &p.Source, &p.SourceURL, &license,
		&p.Attribution, &p.Prize, &p.PrizeUSD, &p.Difficulty, &p.LeanName, &meta, &upd); err != nil {
		return p, err
	}
	p.Status = model.ProblemStatus(status)
	p.License = model.License(license)
	p.UpdatedAt = fromUnix(upd)
	_ = json.Unmarshal([]byte(fields), &p.Fields)
	_ = json.Unmarshal([]byte(tags), &p.Tags)
	if meta != "" && meta != "{}" {
		_ = json.Unmarshal([]byte(meta), &p.Meta)
	}
	return p, nil
}

// LoadProblemRecords returns the stored raw catalog records (all sources), ordered by record id.
func LoadProblemRecords(ctx context.Context, q Querier) ([]model.Problem, error) {
	rows, err := q.QueryContext(ctx, `SELECT record_id, data FROM problem_records ORDER BY record_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Problem
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		var p model.Problem
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			return nil, fmt.Errorf("problem record %s: %w", id, err)
		}
		p.ID = id
		out = append(out, p)
	}
	return out, rows.Err()
}

// SaveProblemRecords upserts raw catalog records. When replaceSource is non-empty,
// records of that source that are not in recs are deleted first (full-snapshot sources).
func SaveProblemRecords(ctx context.Context, q Querier, replaceSource string, recs []model.Problem, now time.Time) (deleted int, err error) {
	if replaceSource != "" {
		keep := make(map[string]bool, len(recs))
		for _, r := range recs {
			keep[r.ID] = true
		}
		rows, err := q.QueryContext(ctx, `SELECT record_id FROM problem_records WHERE source = ?`, replaceSource)
		if err != nil {
			return 0, err
		}
		var stale []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return 0, err
			}
			if !keep[id] {
				stale = append(stale, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, id := range stale {
			if _, err := q.ExecContext(ctx, `DELETE FROM problem_records WHERE record_id = ?`, id); err != nil {
				return 0, err
			}
		}
		deleted = len(stale)
	}
	for _, r := range recs {
		if r.ID == "" || r.Source == "" {
			return deleted, fmt.Errorf("store: problem record without id/source: %q", r.Title)
		}
		data, err := json.Marshal(r)
		if err != nil {
			return deleted, err
		}
		if _, err := q.ExecContext(ctx, `
INSERT INTO problem_records(record_id, source, url, license, attribution, data, seen_at) VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(record_id) DO UPDATE SET source = excluded.source, url = excluded.url, license = excluded.license,
	attribution = excluded.attribution, data = excluded.data, seen_at = excluded.seen_at`,
			r.ID, r.Source, r.SourceURL, string(r.License), r.Attribution, string(data), now.Unix()); err != nil {
			return deleted, err
		}
	}
	return deleted, nil
}

// ProblemWriteStats reports what SaveProblems changed.
type ProblemWriteStats struct {
	New       int `json:"new"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Removed   int `json:"removed"`
}

// SaveProblems replaces the problem catalog with ps (canonical, merged problems):
// rows are upserted (unchanged rows are left alone so FTS is not rewritten), rows no
// longer present are deleted, problem_aliases is rebuilt from each problem's Aliases
// (plus previously canonical ids that now merge into another problem), and
// problem_records.problem_id points every record at its canonical problem.
func SaveProblems(ctx context.Context, q Querier, ps []model.Problem, now time.Time) (ProblemWriteStats, error) {
	var st ProblemWriteStats
	existing := map[string]bool{}
	rows, err := q.QueryContext(ctx, `SELECT id FROM problems`)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return st, err
		}
		existing[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}
	keep := make(map[string]bool, len(ps))
	aliasOf := map[string]string{}
	for _, p := range ps {
		if p.ID == "" {
			return st, fmt.Errorf("store: problem without id: %q", p.Title)
		}
		keep[p.ID] = true
		fields, tags := p.Fields, p.Tags
		if fields == nil {
			fields = []model.Field{}
		}
		if tags == nil {
			tags = []string{}
		}
		meta := "{}"
		if len(p.Meta) > 0 {
			b, err := json.Marshal(p.Meta)
			if err != nil {
				return st, fmt.Errorf("problem %s meta: %w", p.ID, err)
			}
			meta = string(b)
		}
		res, err := q.ExecContext(ctx, `
INSERT INTO problems(id, title, statement, fields, tags, status, source, source_url, license, attribution, prize, prize_usd,
	difficulty, lean_name, meta, created_at, updated_at)
VALUES(?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15, ?16, ?16)
ON CONFLICT(id) DO UPDATE SET title = excluded.title, statement = excluded.statement, fields = excluded.fields,
	tags = excluded.tags, status = excluded.status, source = excluded.source, source_url = excluded.source_url,
	license = excluded.license, attribution = excluded.attribution, prize = excluded.prize, prize_usd = excluded.prize_usd,
	difficulty = excluded.difficulty, lean_name = excluded.lean_name, meta = excluded.meta, updated_at = excluded.updated_at
WHERE problems.title IS NOT excluded.title OR problems.statement IS NOT excluded.statement
	OR problems.fields IS NOT excluded.fields OR problems.tags IS NOT excluded.tags OR problems.status IS NOT excluded.status
	OR problems.source IS NOT excluded.source OR problems.source_url IS NOT excluded.source_url
	OR problems.license IS NOT excluded.license OR problems.attribution IS NOT excluded.attribution
	OR problems.prize IS NOT excluded.prize OR problems.prize_usd IS NOT excluded.prize_usd
	OR problems.difficulty IS NOT excluded.difficulty OR problems.lean_name IS NOT excluded.lean_name
	OR problems.meta IS NOT excluded.meta`,
			p.ID, p.Title, p.Statement, mustJSON(fields), mustJSON(tags), string(p.Status), p.Source, p.SourceURL,
			string(p.License), p.Attribution, p.Prize, p.PrizeUSD, p.Difficulty, p.LeanName, meta, now.Unix())
		if err != nil {
			return st, fmt.Errorf("save problem %s: %w", p.ID, err)
		}
		n, _ := res.RowsAffected()
		switch {
		case !existing[p.ID]:
			st.New++
		case n > 0:
			st.Updated++
		default:
			st.Unchanged++
		}
		for _, a := range p.Aliases {
			if a != "" && a != p.ID {
				aliasOf[a] = p.ID
			}
		}
		for _, r := range p.Refs {
			if r.ID != "" && r.ID != p.ID {
				aliasOf[r.ID] = p.ID
			}
		}
	}
	var stale []string
	for id := range existing {
		if !keep[id] {
			stale = append(stale, id)
		}
	}
	sort.Strings(stale)
	for _, id := range stale {
		if _, err := q.ExecContext(ctx, `DELETE FROM problems WHERE id = ?`, id); err != nil {
			return st, err
		}
		st.Removed++
	}
	// Keep old aliases that still resolve (an id that used to be canonical and is now
	// merged elsewhere is already in aliasOf via the records); drop the rest.
	if _, err := q.ExecContext(ctx, `DELETE FROM problem_aliases`); err != nil {
		return st, err
	}
	aliases := make([]string, 0, len(aliasOf))
	for a := range aliasOf {
		if !keep[a] {
			aliases = append(aliases, a)
		}
	}
	sort.Strings(aliases)
	for _, a := range aliases {
		if _, err := q.ExecContext(ctx, `INSERT INTO problem_aliases(alias, problem_id) VALUES(?, ?)`, a, aliasOf[a]); err != nil {
			return st, err
		}
	}
	for _, p := range ps {
		for _, r := range p.Refs {
			if _, err := q.ExecContext(ctx, `UPDATE problem_records SET problem_id = ? WHERE record_id = ? AND problem_id IS NOT ?`,
				p.ID, r.ID, p.ID); err != nil {
				return st, err
			}
		}
	}
	return st, nil
}

// SaveProblemSignals appends observed values (e.g. wiki_pageviews_90d) to the signals
// time series under the problem id.
func SaveProblemSignals(ctx context.Context, q Querier, id string, observed map[string]float64, now time.Time) error {
	for name, v := range observed {
		if _, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO signals(item_id, name, value, observed_at) VALUES(?, ?, ?, ?)`,
			id, name, v, now.Unix()); err != nil {
			return err
		}
	}
	return nil
}

// ResolveProblem maps a problem id or alias to the canonical problem id.
func ResolveProblem(ctx context.Context, q Querier, key string) (string, bool, error) {
	var id string
	err := q.QueryRowContext(ctx, "SELECT id FROM problems WHERE id = ?", key).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	err = q.QueryRowContext(ctx, "SELECT problem_id FROM problem_aliases WHERE alias = ?", key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

// GetProblem loads a problem by id or alias, with its source references and aliases.
func (s *Store) GetProblem(ctx context.Context, key string) (model.Problem, bool, error) {
	id, ok, err := ResolveProblem(ctx, s.DB, key)
	if err != nil || !ok {
		return model.Problem{}, false, err
	}
	p, err := scanProblem(s.DB.QueryRowContext(ctx, "SELECT "+problemCols+" FROM problems WHERE id = ?", id))
	if err != nil {
		return p, false, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT record_id, source, url, license, attribution FROM problem_records
		WHERE problem_id = ? ORDER BY source, record_id`, id)
	if err != nil {
		return p, false, err
	}
	for rows.Next() {
		var r model.ProblemRef
		var lic string
		if err := rows.Scan(&r.ID, &r.Source, &r.URL, &lic, &r.Attribution); err != nil {
			rows.Close()
			return p, false, err
		}
		r.License = model.License(lic)
		p.Refs = append(p.Refs, r)
	}
	rows.Close()
	rows, err = s.DB.QueryContext(ctx, "SELECT alias FROM problem_aliases WHERE problem_id = ? ORDER BY alias", id)
	if err != nil {
		return p, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return p, false, err
		}
		p.Aliases = append(p.Aliases, a)
	}
	return p, true, rows.Err()
}

// CountProblems returns the number of canonical problems.
func (s *Store) CountProblems(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM problems").Scan(&n)
	return n, err
}

// CountProblemsBy returns problem counts grouped by "field" (a problem counts once per field),
// "status" or "source".
func (s *Store) CountProblemsBy(ctx context.Context, by string) (map[string]int, error) {
	var query string
	switch by {
	case "field":
		query = `SELECT j.value, COUNT(*) FROM problems p, json_each(p.fields) j GROUP BY j.value`
	case "status":
		query = `SELECT status, COUNT(*) FROM problems GROUP BY status`
	case "source":
		query = `SELECT source, COUNT(*) FROM problems GROUP BY source`
	default:
		return nil, fmt.Errorf("store: cannot count problems by %q", by)
	}
	rows, err := s.DB.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// SearchProblems runs an FTS5 query over problem titles and statements, best match first.
func (s *Store) SearchProblems(ctx context.Context, query string, limit int) ([]model.Problem, error) {
	match := FTSQuery(query)
	if match == "" {
		return nil, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+prefixCols("p.", problemCols)+` FROM problems_fts f JOIN problems p ON p.rowid = f.rowid
		WHERE problems_fts MATCH ? ORDER BY bm25(problems_fts, 3.0, 1.0) LIMIT ?`, match, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Problem
	for rows.Next() {
		p, err := scanProblem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PapersSince returns paper items first seen at or after since (newest first, at most limit).
func (s *Store) PapersSince(ctx context.Context, since time.Time, limit int) ([]model.Item, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+itemCols+` FROM items WHERE kind = 'paper' AND first_seen_at >= ?
		ORDER BY first_seen_at DESC, id LIMIT ?`, since.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// CountProblemRecords returns the stored catalog records per source.
func (s *Store) CountProblemRecords(ctx context.Context) (map[string]int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT source, COUNT(*) FROM problem_records GROUP BY source`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}
