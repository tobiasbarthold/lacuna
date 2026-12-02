package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const itemCols = `id, kind, title, summary, url, published_at, fields, tags, authors, license, signals`

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0).UTC()
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only plain slices/maps are marshalled here
	}
	return string(b)
}

func scanItem(sc interface{ Scan(...any) error }) (model.Item, error) {
	var it model.Item
	var kind, fields, tags, authors, license, signals string
	var pub int64
	if err := sc.Scan(&it.ID, &kind, &it.Title, &it.Summary, &it.URL, &pub, &fields, &tags, &authors, &license, &signals); err != nil {
		return it, err
	}
	it.Kind = model.Kind(kind)
	it.License = model.License(license)
	it.PublishedAt = fromUnix(pub)
	_ = json.Unmarshal([]byte(fields), &it.Fields)
	_ = json.Unmarshal([]byte(tags), &it.Tags)
	_ = json.Unmarshal([]byte(authors), &it.Authors)
	_ = json.Unmarshal([]byte(signals), &it.Signals)
	return it, nil
}

// GetItem loads an item with its sources and aliases. ok is false if it does not exist.
func GetItem(ctx context.Context, q Querier, id string) (it model.Item, ok bool, err error) {
	it, err = scanItem(q.QueryRowContext(ctx, "SELECT "+itemCols+" FROM items WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return it, false, nil
	}
	if err != nil {
		return it, false, err
	}
	rows, err := q.QueryContext(ctx, "SELECT source, source_ref, seen_at FROM item_sources WHERE item_id = ? ORDER BY source, source_ref", id)
	if err != nil {
		return it, false, err
	}
	for rows.Next() {
		var r model.SourceRef
		var seen int64
		if err := rows.Scan(&r.Source, &r.Ref, &seen); err != nil {
			rows.Close()
			return it, false, err
		}
		r.SeenAt = fromUnix(seen)
		it.Sources = append(it.Sources, r)
	}
	rows.Close()
	rows, err = q.QueryContext(ctx, "SELECT alias FROM item_aliases WHERE item_id = ? ORDER BY alias", id)
	if err != nil {
		return it, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return it, false, err
		}
		it.Aliases = append(it.Aliases, a)
	}
	return it, true, rows.Err()
}

// GetItem is a convenience wrapper on the store's DB.
func (s *Store) GetItem(ctx context.Context, id string) (model.Item, bool, error) {
	return GetItem(ctx, s.DB, id)
}

// ResolveKey maps an id or alias to the canonical item id.
func ResolveKey(ctx context.Context, q Querier, key string) (string, bool, error) {
	var id string
	err := q.QueryRowContext(ctx, "SELECT id FROM items WHERE id = ?", key).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	err = q.QueryRowContext(ctx, "SELECT item_id FROM item_aliases WHERE alias = ?", key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

// SaveItem writes the full item row (overwriting), its aliases and source
// occurrences, and appends the given observed signal values to the time series.
// canonURL is the normalized URL used for dedupe lookups.
func SaveItem(ctx context.Context, q Querier, it model.Item, canonURL string, observed map[string]float64, now time.Time) error {
	if it.ID == "" || it.Kind == "" {
		return fmt.Errorf("store: item without id/kind: %q", it.Title)
	}
	fields := it.Fields
	if fields == nil {
		fields = []model.Field{}
	}
	tags := it.Tags
	if tags == nil {
		tags = []string{}
	}
	authors := it.Authors
	if authors == nil {
		authors = []string{}
	}
	sigs := it.Signals
	if sigs == nil {
		sigs = map[string]float64{}
	}
	srcNames := it.SourceNames()
	if srcNames == nil {
		srcNames = []string{}
	}
	_, err := q.ExecContext(ctx, `
INSERT INTO items(id, kind, title, summary, url, canon_url, published_at, fields, tags, authors, source_ids, license, signals, first_seen_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	kind = excluded.kind, title = excluded.title, summary = excluded.summary, url = excluded.url,
	canon_url = excluded.canon_url, published_at = excluded.published_at, fields = excluded.fields,
	tags = excluded.tags, authors = excluded.authors, source_ids = excluded.source_ids,
	license = excluded.license, signals = excluded.signals, updated_at = excluded.updated_at`,
		it.ID, string(it.Kind), it.Title, it.Summary, it.URL, canonURL, unix(it.PublishedAt),
		mustJSON(fields), mustJSON(tags), mustJSON(authors), mustJSON(srcNames), string(it.License), mustJSON(sigs),
		now.Unix(), now.Unix())
	if err != nil {
		return err
	}
	for _, a := range it.Aliases {
		if a == "" || a == it.ID {
			continue
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO item_aliases(alias, item_id) VALUES(?, ?)
			ON CONFLICT(alias) DO UPDATE SET item_id = excluded.item_id`, a, it.ID); err != nil {
			return err
		}
	}
	for _, s := range it.Sources {
		seen := s.SeenAt
		if seen.IsZero() {
			seen = now
		}
		if _, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO item_sources(item_id, source, source_ref, seen_at) VALUES(?, ?, ?, ?)`,
			it.ID, s.Source, s.Ref, seen.Unix()); err != nil {
			return err
		}
	}
	for name, v := range observed {
		if _, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO signals(item_id, name, value, observed_at) VALUES(?, ?, ?, ?)`,
			it.ID, name, v, now.Unix()); err != nil {
			return err
		}
	}
	return nil
}

// RenameItem re-keys item oldID to newID in every table that references items,
// leaving oldID as an alias. The caller must save the merged item under newID
// afterwards (the old items row is deleted here).
func RenameItem(ctx context.Context, q Querier, oldID, newID string) error {
	if oldID == newID {
		return nil
	}
	stmts := []string{
		`UPDATE OR IGNORE item_sources SET item_id = ?2 WHERE item_id = ?1`,
		`DELETE FROM item_sources WHERE item_id = ?1`,
		`UPDATE OR IGNORE signals SET item_id = ?2 WHERE item_id = ?1`,
		`DELETE FROM signals WHERE item_id = ?1`,
		`UPDATE item_aliases SET item_id = ?2 WHERE item_id = ?1`,
		`UPDATE OR IGNORE vectors SET owner_id = ?2 WHERE owner_kind = 'item' AND owner_id = ?1`,
		`DELETE FROM vectors WHERE owner_kind = 'item' AND owner_id = ?1`,
		`UPDATE OR IGNORE scores SET owner_id = ?2 WHERE owner_kind = 'item' AND owner_id = ?1`,
		`DELETE FROM scores WHERE owner_kind = 'item' AND owner_id = ?1`,
		`UPDATE OR IGNORE watchlist SET owner_id = ?2 WHERE owner_kind = 'item' AND owner_id = ?1`,
		`DELETE FROM watchlist WHERE owner_kind = 'item' AND owner_id = ?1`,
		`UPDATE OR IGNORE feedback SET owner_id = ?2 WHERE owner_kind = 'item' AND owner_id = ?1`,
		`DELETE FROM feedback WHERE owner_kind = 'item' AND owner_id = ?1`,
		`UPDATE notes SET owner_id = ?2 WHERE owner_kind = 'item' AND owner_id = ?1`,
		`UPDATE OR IGNORE edges SET src = ?2 WHERE src = ?1`,
		`DELETE FROM edges WHERE src = ?1`,
		`UPDATE OR IGNORE edges SET dst = ?2 WHERE dst = ?1`,
		`DELETE FROM edges WHERE dst = ?1`,
		`DELETE FROM items WHERE id = ?1`,
		`INSERT INTO item_aliases(alias, item_id) VALUES(?1, ?2) ON CONFLICT(alias) DO UPDATE SET item_id = excluded.item_id`,
		`DELETE FROM item_aliases WHERE alias = ?2`,
	}
	for _, s := range stmts {
		if _, err := q.ExecContext(ctx, s, oldID, newID); err != nil {
			return fmt.Errorf("rename %s -> %s: %w", oldID, newID, err)
		}
	}
	return nil
}

// TitleRow is a minimal item projection for title-similarity dedupe.
type TitleRow struct {
	ID    string
	Title string
}

// RecentTitles returns ids and titles of items published or first seen at/after since.
func (s *Store) RecentTitles(ctx context.Context, since time.Time) ([]TitleRow, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, title FROM items WHERE published_at >= ?1 OR first_seen_at >= ?1`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TitleRow
	for rows.Next() {
		var r TitleRow
		if err := rows.Scan(&r.ID, &r.Title); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountItems returns the number of items.
func (s *Store) CountItems(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&n)
	return n, err
}

// CountMultiSource returns the number of items reported by more than one source.
func (s *Store) CountMultiSource(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM items WHERE json_array_length(source_ids) > 1").Scan(&n)
	return n, err
}

// SearchItems runs an FTS5 query over item titles and summaries, best match first.
// The query is treated as plain words (each quoted), so user input cannot break FTS syntax.
func (s *Store) SearchItems(ctx context.Context, query string, limit int) ([]model.Item, error) {
	match := FTSQuery(query)
	if match == "" {
		return nil, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+prefixCols("i.", itemCols)+` FROM items_fts f JOIN items i ON i.rowid = f.rowid
		WHERE items_fts MATCH ? ORDER BY bm25(items_fts, 3.0, 1.0) LIMIT ?`, match, limit)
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

// FTSQuery turns free text into a safe FTS5 query: every token quoted, AND-ed.
func FTSQuery(q string) string {
	var parts []string
	for _, tok := range strings.FieldsFunc(q, func(r rune) bool {
		return !(r == '_' || r == '-' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r > 127)
	}) {
		parts = append(parts, `"`+strings.ReplaceAll(tok, `"`, `""`)+`"`)
	}
	return strings.Join(parts, " ")
}

func prefixCols(prefix, cols string) string {
	ps := strings.Split(cols, ",")
	for i, p := range ps {
		ps[i] = prefix + strings.TrimSpace(p)
	}
	return strings.Join(ps, ", ")
}
