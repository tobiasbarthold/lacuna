package contrib

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/catalog"
	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// CommunitySource is the problem_records source of contributed problems.
const CommunitySource = "community"

// ImportStats reports what Import changed.
type ImportStats struct {
	Problems    int      `json:"problems"`        // community problem records
	Rebuilt     bool     `json:"catalog_rebuilt"` // problems re-merged because community records changed
	Links       int      `json:"links"`           // community edges
	StubItems   int      `json:"stub_items"`      // papers created for links to unknown papers
	Corrections int      `json:"corrections"`     // corrections that changed a row
	Votes       int      `json:"vote_targets"`
	Test        int      `json:"test_skipped"`
	Unapproved  int      `json:"unapproved_skipped"`
	Unresolved  []string `json:"unresolved,omitempty"`
}

// Import applies accepted (maintainer-approved) contributions to the pipeline database
// idempotently; files without an approval are skipped. Contributed
// problems become problem_records of source "community" (merged into the catalog like any
// source), links become community edges (with a stub paper item when the paper is not in
// the feed), corrections overwrite one problem attribute. Contributions marked Test are
// skipped. Run it after `lacuna crawl` (a catalog crawl re-merges the records and resets
// corrected attributes, which Import re-applies).
func Import(ctx context.Context, st *store.Store, cs []Contribution, now time.Time) (ImportStats, error) {
	var stats ImportStats
	var live []Contribution
	for _, c := range cs {
		if c.Test {
			stats.Test++
			continue
		}
		if c.Kind != KindVote && (c.Approval == nil || c.Approval.By == "") {
			stats.Unapproved++ // defence in depth: the bot only writes approved files
			continue
		}
		live = append(live, c)
	}
	tx, err := st.DB.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()
	if err := importProblems(ctx, tx, live, now, &stats); err != nil {
		return stats, fmt.Errorf("problems: %w", err)
	}
	if err := importLinks(ctx, tx, live, &stats); err != nil {
		return stats, fmt.Errorf("links: %w", err)
	}
	if err := importCorrections(ctx, tx, live, now, &stats); err != nil {
		return stats, fmt.Errorf("corrections: %w", err)
	}
	return stats, tx.Commit()
}

// ProblemRecord is the catalog record of a contributed problem.
func ProblemRecord(c Contribution) model.Problem {
	p := c.Problem
	var fields []model.Field
	for _, f := range p.Fields {
		fields = append(fields, model.Field(f))
	}
	r := model.Problem{
		ID: communityID(c.Issue), Title: p.Title, Statement: p.Statement, Fields: model.NormalizeFields(fields), Tags: p.Tags,
		Status: model.ProblemStatus(p.Status), Source: CommunitySource, SourceURL: c.URL, License: model.LicenseCCBY,
		Attribution: fmt.Sprintf("@%s via GitHub issue #%d (CC BY 4.0)", c.Author, c.Issue),
		Prize:       p.Prize, UpdatedAt: c.CreatedAt,
	}
	r.SetMeta("issue", c.Issue)
	if p.Source != "" {
		r.SetMeta("reference_url", p.Source)
	}
	return r
}

func importProblems(ctx context.Context, tx *sql.Tx, cs []Contribution, now time.Time, stats *ImportStats) error {
	want := map[string]string{}
	var recs []model.Problem
	for _, c := range cs {
		if c.Kind != KindProblem || c.Problem == nil {
			continue
		}
		r := ProblemRecord(c)
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		want[r.ID] = string(b)
		recs = append(recs, r)
	}
	stats.Problems = len(recs)
	have := map[string]string{}
	rows, err := tx.QueryContext(ctx, `SELECT record_id, data FROM problem_records WHERE source = ?`, CommunitySource)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			rows.Close()
			return err
		}
		have[id] = data
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if mapsEqual(want, have) {
		return nil
	}
	for _, r := range recs {
		// seen_at = contribution time keeps the row stable across daily imports.
		if _, err := store.SaveProblemRecords(ctx, tx, "", []model.Problem{r}, r.UpdatedAt); err != nil {
			return err
		}
	}
	for id := range have {
		if _, ok := want[id]; !ok {
			if _, err := tx.ExecContext(ctx, `DELETE FROM problem_records WHERE record_id = ?`, id); err != nil {
				return err
			}
		}
	}
	all, err := store.LoadProblemRecords(ctx, tx)
	if err != nil {
		return err
	}
	merged, _ := catalog.Merge(all)
	if _, err := store.SaveProblems(ctx, tx, merged, now); err != nil {
		return err
	}
	stats.Rebuilt = true
	return nil
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

type edgeKey struct{ src, dst, typ string }

func importLinks(ctx context.Context, tx *sql.Tx, cs []Contribution, stats *ImportStats) error {
	want := map[edgeKey]int64{}
	for _, c := range cs {
		if c.Kind != KindLink || c.Link == nil {
			continue
		}
		l := c.Link
		pid, ok, err := store.ResolveProblem(ctx, tx, l.Problem)
		if err != nil {
			return err
		}
		if !ok {
			stats.Unresolved = append(stats.Unresolved, fmt.Sprintf("#%d: problem %s", c.Issue, l.Problem))
			continue
		}
		item, ok, err := store.ResolveKey(ctx, tx, l.Paper)
		if err != nil {
			return err
		}
		if !ok {
			if err := stubItem(ctx, tx, c, pid); err != nil {
				return err
			}
			item = l.Paper
			stats.StubItems++
		}
		k := edgeKey{item, pid, l.Relation}
		if _, dup := want[k]; !dup {
			want[k] = c.CreatedAt.Unix()
		}
	}
	stats.Links = len(want)
	have := map[edgeKey]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT src, dst, type FROM edges WHERE origin = ?`, string(model.OriginCommunity))
	if err != nil {
		return err
	}
	for rows.Next() {
		var k edgeKey
		if err := rows.Scan(&k.src, &k.dst, &k.typ); err != nil {
			rows.Close()
			return err
		}
		have[k] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for k := range have {
		if _, ok := want[k]; !ok {
			if _, err := tx.ExecContext(ctx, `DELETE FROM edges WHERE src = ? AND dst = ? AND type = ? AND origin = ?`,
				k.src, k.dst, k.typ, string(model.OriginCommunity)); err != nil {
				return err
			}
		}
	}
	for k, created := range want {
		if have[k] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO edges(src, dst, type, weight, origin, created_at) VALUES(?, ?, ?, 1, ?, ?)
			ON CONFLICT(src, dst, type, origin) DO NOTHING`, k.src, k.dst, k.typ, string(model.OriginCommunity), created); err != nil {
			return err
		}
	}
	return nil
}

// stubItem creates a minimal paper item for a contributed link to a paper the feed has
// not seen (title and URL from the issue, fields from the problem, no publication date so
// it does not surface in "New").
func stubItem(ctx context.Context, tx *sql.Tx, c Contribution, problemID string) error {
	l := c.Link
	var fields string
	if err := tx.QueryRowContext(ctx, `SELECT fields FROM problems WHERE id = ?`, problemID).Scan(&fields); err != nil {
		return err
	}
	title := l.PaperTitle
	if title == "" {
		title = l.PaperURL
	}
	kind := model.KindPaper
	t := c.CreatedAt.Unix()
	if _, err := tx.ExecContext(ctx, `INSERT INTO items(id, kind, title, url, canon_url, fields, tags, source_ids, license, first_seen_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, '["community"]', '["community"]', ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		l.Paper, string(kind), title, l.PaperURL, feed.CanonicalURL(l.PaperURL), fields, string(model.LicenseMetadataOnly), t, t); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO item_sources(item_id, source, source_ref, seen_at) VALUES(?, ?, ?, ?)
		ON CONFLICT DO NOTHING`, l.Paper, CommunitySource, fmt.Sprintf("issue:%d", c.Issue), t)
	return err
}

func importCorrections(ctx context.Context, tx *sql.Tx, cs []Contribution, now time.Time, stats *ImportStats) error {
	sorted := append([]Contribution(nil), cs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Issue < sorted[j].Issue })
	for _, c := range sorted {
		if c.Kind != KindCorrection || c.Correction == nil {
			continue
		}
		co := c.Correction
		id, ok, err := store.ResolveProblem(ctx, tx, co.Problem)
		if err != nil {
			return err
		}
		col, okCol := correctionColumn[co.Field]
		if !ok || !okCol {
			stats.Unresolved = append(stats.Unresolved, fmt.Sprintf("#%d: problem %s field %s", c.Issue, co.Problem, co.Field))
			continue
		}
		v := co.Value
		if co.Field == "fields" || co.Field == "tags" {
			xs := splitList(v)
			if co.Field == "fields" {
				var fs []model.Field
				for _, x := range xs {
					fs = append(fs, model.Field(x))
				}
				xs = nil
				for _, f := range model.NormalizeFields(fs) {
					xs = append(xs, string(f))
				}
			}
			if xs == nil {
				xs = []string{}
			}
			b, _ := json.Marshal(xs)
			v = string(b)
		}
		res, err := tx.ExecContext(ctx, `UPDATE problems SET `+col+` = ?, updated_at = ?,
			meta = json_set(meta, '$.corrected_by', json_insert(COALESCE(json_extract(meta, '$.corrected_by'), json('[]')), '$[#]', ?))
			WHERE id = ? AND `+col+` IS NOT ?`, v, now.Unix(), c.Issue, id, v)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			stats.Corrections++
		}
	}
	return nil
}
