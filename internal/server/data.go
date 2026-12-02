package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/rank"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// Problem scorers, in the order of probEntry.scores (docs/ranking.md §9).
var problemScorers = []string{"problem_score", "fame", "momentum", "centrality", "tractability", "pageviews_30d", "momentum_90d", "pagerank", "momentum_30d"}

const (
	psScore = iota
	psFame
	psMomentum
	psCentrality
	psTractability
	psViews
	psMomentum90
	psPageRank
	psMomentum30
	nProblemScores
)

const day = int64(24 * 3600)

// itemEntry is the in-memory feed index row of an item (details are read from SQLite per page).
type itemEntry struct {
	id     string
	kind   model.Kind
	field  model.Field // primary field
	date   int64       // feed date (unix)
	seen   int64       // first_seen_at
	top    float32
	impact float32
	tags   []int32 // interned visible tags
}

// probEntry is the in-memory index row of a problem.
type probEntry struct {
	id      string
	fields  uint8 // bit per model.AllFields
	source  string
	status  model.ProblemStatus
	created int64
	prize   float64
	lean    bool
	scores  [nProblemScores]float32
}

// snapshot is an opened read-only snapshot DB plus its in-memory indexes.
type snapshot struct {
	st    *store.Store
	path  string
	mtime time.Time
	sig   fileState // main file + WAL state at open: a change triggers a (debounced) reload

	items    []itemEntry // feed date desc
	itemByID map[string]int
	tags     []string
	tagIDs   map[string]int32
	problems []probEntry
	probByID map[string]int
	votes    map[string]*votesJSON // "<kind>:<id>" → community votes
	ref      int64                 // reference time: latest crawl sighting
	builtAt  string
	counts   map[string]map[string]int // problem facets: field/source/status

	vecOnce sync.Once
	itemIx  *embed.Index
	probIx  *embed.Index
	itemPos map[string]int
	probPos map[string]int
	vecErr  error
}

func fieldBit(f model.Field) uint8 {
	for i, x := range model.AllFields {
		if x == f {
			return 1 << i
		}
	}
	return 0
}

// openSnapshot opens path read-only and builds the indexes.
func openSnapshot(ctx context.Context, path string) (*snapshot, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	sig := fileSig(path)
	dsn := store.FileURI(path, "mode=ro&_pragma=busy_timeout(10000)&_pragma=query_only(1)")
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	sn := &snapshot{st: &store.Store{DB: db}, path: path, mtime: fi.ModTime(), sig: sig}
	if err := sn.load(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return sn, nil
}

func (sn *snapshot) close() { sn.st.DB.Close() }

// fileState identifies the state of a SQLite file (main) and its WAL. A replaced snapshot
// (lacuna update) changes the main file; a local crawl writing into the DB while the UI runs
// changes the WAL (and the main file at checkpoints).
type fileState struct {
	main, wal string // "" = missing
}

func fileSig(path string) fileState {
	var fs fileState
	fi, err := os.Stat(path)
	if err != nil {
		return fs
	}
	fs.main = fmt.Sprintf("%d/%d", fi.ModTime().UnixNano(), fi.Size())
	if wi, err := os.Stat(path + "-wal"); err == nil {
		fs.wal = fmt.Sprintf("%d/%d", wi.ModTime().UnixNano(), wi.Size())
	}
	return fs
}

func (sn *snapshot) internTag(t string) int32 {
	if id, ok := sn.tagIDs[t]; ok {
		return id
	}
	id := int32(len(sn.tags))
	sn.tags = append(sn.tags, t)
	sn.tagIDs[t] = id
	return id
}

// visibleTag hides ranking-internal tags (primary:<cat>, cross-list markers).
func visibleTag(t string) bool {
	return t != "" && !strings.HasPrefix(t, rank.PrimaryTag) && t != "cross-list"
}

// primaryField mirrors rank's PrimaryField: the primary arXiv category's field for papers, else
// the first of the item's fields.
func primaryField(kind model.Kind, fields []model.Field, tags []string) model.Field {
	if kind == model.KindPaper {
		p := rank.PaperDoc{Cats: rank.ArxivCats(tags), Fields: fields}
		return p.PrimaryField()
	}
	if len(fields) > 0 {
		return fields[0]
	}
	return ""
}

// feedDate mirrors rank's feed date: published_at, or first_seen_at when published_at is unknown
// or (non-papers) more than 30 days older than the first sighting.
func feedDate(kind model.Kind, pub, seen int64) int64 {
	if pub <= 0 || kind != model.KindPaper && seen > 0 && pub < seen-30*day {
		if seen > 0 {
			return seen
		}
	}
	return pub
}

func (sn *snapshot) load(ctx context.Context) error {
	db := sn.st.DB
	sn.itemByID = map[string]int{}
	sn.tagIDs = map[string]int32{}
	rows, err := db.QueryContext(ctx, `SELECT i.id, i.kind, i.published_at, i.first_seen_at, i.fields, i.tags,
		COALESCE((SELECT value FROM scores s WHERE s.owner_kind = 'item' AND s.owner_id = i.id AND s.scorer = 'top'), 0),
		COALESCE((SELECT value FROM scores s WHERE s.owner_kind = 'item' AND s.owner_id = i.id AND s.scorer = 'impact'), 0)
		FROM items i`)
	if err != nil {
		return fmt.Errorf("read items: %w", err)
	}
	for rows.Next() {
		var e itemEntry
		var kind, fields, tags string
		var pub int64
		var top, impact float64
		if err := rows.Scan(&e.id, &kind, &pub, &e.seen, &fields, &tags, &top, &impact); err != nil {
			rows.Close()
			return err
		}
		var fs []model.Field
		var ts []string
		_ = json.Unmarshal([]byte(fields), &fs)
		_ = json.Unmarshal([]byte(tags), &ts)
		e.kind = model.Kind(kind)
		e.field = primaryField(e.kind, fs, ts)
		e.date = feedDate(e.kind, pub, e.seen)
		e.top, e.impact = float32(top), float32(impact)
		for _, t := range ts {
			if visibleTag(t) {
				e.tags = append(e.tags, sn.internTag(t))
			}
		}
		if e.seen > sn.ref {
			sn.ref = e.seen
		}
		sn.items = append(sn.items, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	sort.Slice(sn.items, func(i, j int) bool {
		a, b := &sn.items[i], &sn.items[j]
		if a.date != b.date {
			return a.date > b.date
		}
		return a.id < b.id
	})
	for i := range sn.items {
		sn.itemByID[sn.items[i].id] = i
	}
	var ref int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seen_at), 0) FROM item_sources`).Scan(&ref); err == nil && ref > sn.ref {
		sn.ref = ref
	}

	sn.probByID = map[string]int{}
	sn.counts = map[string]map[string]int{"field": {}, "source": {}, "status": {}}
	rows, err = db.QueryContext(ctx, `SELECT id, fields, source, status, created_at, prize_usd, lean_name != '' FROM problems ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read problems: %w", err)
	}
	for rows.Next() {
		var p probEntry
		var fields, status string
		if err := rows.Scan(&p.id, &fields, &p.source, &status, &p.created, &p.prize, &p.lean); err != nil {
			rows.Close()
			return err
		}
		var fs []model.Field
		_ = json.Unmarshal([]byte(fields), &fs)
		for _, f := range fs {
			p.fields |= fieldBit(f)
			sn.counts["field"][string(f)]++
		}
		p.status = model.ProblemStatus(status)
		sn.counts["source"][p.source]++
		sn.counts["status"][status]++
		sn.probByID[p.id] = len(sn.problems)
		sn.problems = append(sn.problems, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	scorerIdx := map[string]int{}
	for i, s := range problemScorers {
		scorerIdx[s] = i
	}
	rows, err = db.QueryContext(ctx, `SELECT owner_id, scorer, value FROM scores WHERE owner_kind = 'problem'`)
	if err != nil {
		return fmt.Errorf("read scores: %w", err)
	}
	for rows.Next() {
		var id, scorer string
		var v float64
		if err := rows.Scan(&id, &scorer, &v); err != nil {
			rows.Close()
			return err
		}
		si, ok := scorerIdx[scorer]
		if !ok {
			continue
		}
		if pi, ok := sn.probByID[id]; ok {
			sn.problems[pi].scores[si] = float32(v)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	sn.builtAt, _ = sn.st.GetMeta(ctx, "snapshot.built_at")
	return sn.loadVotes(ctx)
}

// loadVotes reads the vote scores (contrib.ScorerVotesUp/Down, a few rows) for problems and items.
func (sn *snapshot) loadVotes(ctx context.Context) error {
	sn.votes = map[string]*votesJSON{}
	rows, err := sn.st.DB.QueryContext(ctx, `SELECT owner_kind, owner_id, scorer, value FROM scores
		WHERE scorer IN ('votes_up', 'votes_down') AND owner_kind IN ('problem', 'item')`)
	if err != nil {
		return fmt.Errorf("read votes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id, scorer string
		var v float64
		if err := rows.Scan(&kind, &id, &scorer, &v); err != nil {
			return err
		}
		k := kind + ":" + id
		vj := sn.votes[k]
		if vj == nil {
			vj = &votesJSON{}
			sn.votes[k] = vj
		}
		if scorer == "votes_up" {
			vj.Up = int(v)
		} else {
			vj.Down = int(v)
		}
	}
	return rows.Err()
}

// votesOf returns the votes of a problem or item (nil when nobody voted).
func (sn *snapshot) votesOf(kind, id string) *votesJSON {
	if v := sn.votes[kind+":"+id]; v != nil && v.Up+v.Down > 0 {
		return v
	}
	return nil
}

// communityOf classifies problem text from GitHub contributions (see problemJSON.Community).
func communityOf(source, correctedBy string) string {
	if source == "community" {
		return "contributed"
	}
	if correctedBy != "" && correctedBy != "[]" {
		return "corrected"
	}
	return ""
}

// vectors loads the item and problem vector indexes once (lazily: only semantic views need them).
func (sn *snapshot) vectors(ctx context.Context) error {
	sn.vecOnce.Do(func() {
		sn.itemIx, sn.probIx = embed.NewIndex(vecDim), embed.NewIndex(vecDim)
		if err := sn.st.EachVector(ctx, model.OwnerItem, embed.DefaultModel, sn.itemIx.AddBlob); err != nil {
			sn.vecErr = err
			return
		}
		if err := sn.st.EachVector(ctx, model.OwnerProblem, embed.DefaultModel, sn.probIx.AddBlob); err != nil {
			sn.vecErr = err
			return
		}
		sn.itemPos = make(map[string]int, sn.itemIx.Len())
		for i, id := range sn.itemIx.IDs {
			sn.itemPos[id] = i
		}
		sn.probPos = make(map[string]int, sn.probIx.Len())
		for i, id := range sn.probIx.IDs {
			sn.probPos[id] = i
		}
	})
	return sn.vecErr
}

const vecDim = 256

// itemRows loads display rows for item ids, preserving order.
func (sn *snapshot) itemRows(ctx context.Context, ids []string) ([]itemJSON, error) {
	if len(ids) == 0 {
		return []itemJSON{}, nil
	}
	q := `SELECT id, kind, title, summary, url, published_at, first_seen_at, fields, tags, authors, source_ids, license, signals
		FROM items WHERE id IN (` + placeholders(len(ids)) + `)`
	rows, err := sn.st.DB.QueryContext(ctx, q, anySlice(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]itemJSON{}
	for rows.Next() {
		var it itemJSON
		var fields, tags, authors, sources, signals string
		var pub, seen int64
		if err := rows.Scan(&it.ID, &it.Kind, &it.Title, &it.Summary, &it.URL, &pub, &seen, &fields, &tags, &authors,
			&sources, &it.License, &signals); err != nil {
			return nil, err
		}
		var ts []string
		_ = json.Unmarshal([]byte(fields), &it.Fields)
		_ = json.Unmarshal([]byte(tags), &ts)
		_ = json.Unmarshal([]byte(authors), &it.Authors)
		_ = json.Unmarshal([]byte(sources), &it.Sources)
		_ = json.Unmarshal([]byte(signals), &it.Signals)
		it.Tags = []string{}
		for _, t := range ts {
			if visibleTag(t) {
				it.Tags = append(it.Tags, t)
			}
		}
		it.Votes = sn.votesOf(model.OwnerItem, it.ID)
		if i, ok := sn.itemByID[it.ID]; ok {
			e := sn.items[i]
			it.Field, it.Date, it.Top, it.Impact = e.field, unixTime(e.date), e.top, e.impact
		} else {
			it.Date = unixTime(feedDate(model.Kind(it.Kind), pub, seen))
		}
		if len(it.Authors) > 6 {
			it.MoreAuthors = len(it.Authors) - 6
			it.Authors = it.Authors[:6]
		}
		byID[it.ID] = it
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]itemJSON, 0, len(ids))
	for _, id := range ids {
		if it, ok := byID[id]; ok {
			out = append(out, it)
		}
	}
	return out, nil
}

// problemRows loads list rows for problem ids, preserving order.
func (sn *snapshot) problemRows(ctx context.Context, ids []string) ([]problemJSON, error) {
	if len(ids) == 0 {
		return []problemJSON{}, nil
	}
	q := `SELECT id, title, substr(statement, 1, 600), fields, status, source, source_url, prize, prize_usd, difficulty, lean_name,
		COALESCE(json_extract(meta, '$.corrected_by'), '')
		FROM problems WHERE id IN (` + placeholders(len(ids)) + `)`
	rows, err := sn.st.DB.QueryContext(ctx, q, anySlice(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]problemJSON{}
	for rows.Next() {
		var p problemJSON
		var fields, corrected string
		if err := rows.Scan(&p.ID, &p.Title, &p.Statement, &fields, &p.Status, &p.Source, &p.SourceURL, &p.Prize, &p.PrizeUSD,
			&p.Difficulty, &p.LeanName, &corrected); err != nil {
			return nil, err
		}
		p.Community = communityOf(p.Source, corrected)
		p.Votes = sn.votesOf(model.OwnerProblem, p.ID)
		_ = json.Unmarshal([]byte(fields), &p.Fields)
		p.Scores = sn.problemScores(p.ID)
		byID[p.ID] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]problemJSON, 0, len(ids))
	for _, id := range ids {
		if p, ok := byID[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func (sn *snapshot) problemScores(id string) map[string]float32 {
	pi, ok := sn.probByID[id]
	if !ok {
		return nil
	}
	m := make(map[string]float32, nProblemScores)
	for i, s := range problemScorers {
		m[s] = sn.problems[pi].scores[i]
	}
	return m
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func anySlice(ids []string) []any {
	out := make([]any, len(ids))
	for i, s := range ids {
		out[i] = s
	}
	return out
}

func unixTime(v int64) *time.Time {
	if v <= 0 {
		return nil
	}
	t := time.Unix(v, 0).UTC()
	return &t
}

var errNoSnapshot = errors.New("no data yet")
