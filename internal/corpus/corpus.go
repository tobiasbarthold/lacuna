// Package corpus keeps the arXiv reference corpus of the paper ranker: v1 day, fields and
// potion-science-32M vector of every arXiv paper in Lacuna's categories of the last ~100 days.
//
// The LightGBM paper model was trained with novelty / topic-growth features computed against
// the full arXiv corpus of the 90 days before each paper (docs/ranking.md §1–3). The feed only
// sees papers from the day Lacuna started crawling, so the ranker reads this corpus as well
// (review I3). It is harvested from arXiv's OAI-PMH interface (metadata only, arXivRaw format),
// embedded in Go with the same encoder as the training data and stored in its own SQLite file
// next to the snapshot database (<data-dir>/data/corpus.db). The daily workflow keeps it in the
// data-latest release as corpus-<version>.db.zst; it is not part of the user snapshot (users
// only need it to rank a locally crawled database: lacuna corpus update).
package corpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // driver "sqlite"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

const day = 86400

// Meta keys.
const (
	MetaCoveredFrom    = "covered_from_day" // v1 days >= this are complete (unix day)
	MetaHarvestedUntil = "harvested_until"  // last OAI datestamp harvested completely (YYYY-MM-DD)
	MetaModel          = "model"            // vector model
)

// AnnounceLagDays: a paper submitted on day d is announced (and gets an OAI datestamp) at
// most this many days later in practice (weekends, holidays), so v1 days up to
// harvested_until - AnnounceLagDays count as complete.
const AnnounceLagDays = 4

// DB is an open corpus file.
type DB struct {
	DB   *sql.DB
	Path string
}

const schema = `
CREATE TABLE IF NOT EXISTS papers (
	id     TEXT PRIMARY KEY, -- arxiv:<id> (same as feed item ids)
	day    INTEGER NOT NULL, -- unix day of the v1 submission (UTC)
	fields TEXT NOT NULL,    -- JSON fields of all categories (training mapping, feed.ArxivFields)
	model  TEXT NOT NULL,
	blob   BLOB NOT NULL     -- int8 vector (embed.EncodeInt8) of title + ". " + abstract
);
CREATE INDEX IF NOT EXISTS papers_day ON papers(day);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
`

// Open opens (and creates) a corpus file.
func Open(ctx context.Context, path string) (*DB, error) {
	u := &url.URL{Scheme: "file", Opaque: path, RawQuery: "_pragma=busy_timeout(10000)&_pragma=journal_mode(DELETE)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("corpus %s: %w", path, err)
	}
	return &DB{DB: db, Path: path}, nil
}

// Close closes the file.
func (c *DB) Close() error { return c.DB.Close() }

// Meta returns a meta value ("" if unset).
func (c *DB) Meta(ctx context.Context, k string) (string, error) {
	var v string
	err := c.DB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func setMeta(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, k, v string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, v)
	return err
}

// Coverage is the range of v1 days the corpus holds completely: [From, Through].
type Coverage struct {
	From, Through int64 // unix days; From > Through = nothing covered
}

// Covers reports whether every day of [a, b) is covered.
func (c Coverage) Covers(a, b int64) bool { return c.From <= a && b-1 <= c.Through }

// CoversMostly is Covers except for the last AnnounceLagDays days of the window, which may
// still miss papers that are not yet announced (a few % of a 90-day window: the ranker uses
// such windows and rescores the paper once they are complete).
func (c Coverage) CoversMostly(a, b int64) bool {
	return c.From <= a && b-1-AnnounceLagDays <= c.Through
}

// Coverage reads the covered range.
func (c *DB) Coverage(ctx context.Context) (Coverage, error) {
	from, err := c.Meta(ctx, MetaCoveredFrom)
	if err != nil {
		return Coverage{}, err
	}
	until, err := c.Meta(ctx, MetaHarvestedUntil)
	if err != nil {
		return Coverage{}, err
	}
	f, err1 := strconv.ParseInt(from, 10, 64)
	t, err2 := time.Parse("2006-01-02", until)
	if from == "" || until == "" || err1 != nil || err2 != nil {
		return Coverage{From: 1, Through: 0}, nil
	}
	return Coverage{From: f, Through: t.Unix()/day - AnnounceLagDays}, nil
}

// Paper is one corpus row.
type Paper struct {
	ID     string // arxiv:<id>
	Day    int64
	Fields []model.Field
	Blob   []byte
}

// Range calls fn for every paper with lo <= day <= hi of vector model m, ordered by id.
func (c *DB) Range(ctx context.Context, m string, lo, hi int64, fn func(Paper) error) error {
	rows, err := c.DB.QueryContext(ctx, `SELECT id, day, fields, blob FROM papers WHERE model = ? AND day BETWEEN ? AND ? ORDER BY id`, m, lo, hi)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p Paper
		var fs string
		if err := rows.Scan(&p.ID, &p.Day, &fs, &p.Blob); err != nil {
			return err
		}
		_ = json.Unmarshal([]byte(fs), &p.Fields)
		if err := fn(p); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Count returns the number of papers.
func (c *DB) Count(ctx context.Context) (int64, error) {
	var n int64
	err := c.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM papers`).Scan(&n)
	return n, err
}

// DocText is the encoder input of a paper, as in pipeline/embed.py doc_text: title + ". " +
// abstract, whitespace collapsed.
func DocText(title, abstract string) string {
	return strings.Join(strings.Fields(title), " ") + ". " + strings.Join(strings.Fields(abstract), " ")
}
