// Package repair holds idempotent one-off fixes of stored data whose producer was fixed later
// (`lacuna repair`, run daily by the snapshot workflow; a no-op once the data is clean).
package repair

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/rank"
)

// Stats counts what a repair changed.
type Stats struct {
	PaperFieldsChanged int `json:"paper_fields_changed"`
	PapersRemoved      int `json:"papers_removed"` // no Lacuna field left (e.g. cs.IT papers only cross-listed as math.IT)
	TeXProblems        int `json:"tex_problems"`
	TeXRecords         int `json:"tex_records"`
}

// ArxivFields recomputes the fields of arXiv papers from their stored categories with the
// alias-aware mapping (feed.ArxivItemFields): papers that the old mapping put into
// Mathematics only because of an alias cross-list (math.IT next to cs.IT) lose that field;
// papers left without any field are out of scope and are deleted with their rows.
func ArxivFields(ctx context.Context, db *sql.DB, st *Stats) error {
	rows, err := db.QueryContext(ctx, `SELECT id, fields, tags FROM items WHERE kind = 'paper' AND tags LIKE '%"primary:%' ORDER BY id`)
	if err != nil {
		return err
	}
	type fix struct {
		id     string
		fields []model.Field
	}
	var fixes []fix
	for rows.Next() {
		var id, fs, ts string
		if err := rows.Scan(&id, &fs, &ts); err != nil {
			rows.Close()
			return err
		}
		var fields []model.Field
		var tags []string
		_ = json.Unmarshal([]byte(fs), &fields)
		_ = json.Unmarshal([]byte(ts), &tags)
		cats := rank.ArxivCats(tags)
		if len(cats) == 0 {
			continue
		}
		want := feed.ArxivItemFields(cats)
		if !sameFields(fields, want) {
			fixes = append(fixes, fix{id, want})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(fixes) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, f := range fixes {
		if len(f.fields) == 0 {
			if err := deleteItem(ctx, tx, f.id); err != nil {
				return err
			}
			st.PapersRemoved++
			continue
		}
		js, _ := json.Marshal(f.fields)
		if _, err := tx.ExecContext(ctx, `UPDATE items SET fields = ? WHERE id = ?`, string(js), f.id); err != nil {
			return err
		}
		st.PaperFieldsChanged++
	}
	return tx.Commit()
}

func sameFields(a, b []model.Field) bool {
	a, b = model.NormalizeFields(a), model.NormalizeFields(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// deleteItem removes an item and every row that refers to it (as snapshot pruning does).
func deleteItem(ctx context.Context, tx *sql.Tx, id string) error {
	for _, s := range []string{
		`DELETE FROM item_sources WHERE item_id = ?1`,
		`DELETE FROM signals WHERE item_id = ?1`,
		`DELETE FROM item_aliases WHERE item_id = ?1`,
		`DELETE FROM vectors WHERE owner_kind = 'item' AND owner_id = ?1`,
		`DELETE FROM scores WHERE owner_kind = 'item' AND owner_id = ?1`,
		`DELETE FROM edges WHERE src = ?1 OR dst = ?1`,
		`DELETE FROM items WHERE id = ?1`,
	} {
		if _, err := tx.ExecContext(ctx, s, id); err != nil {
			return err
		}
	}
	return nil
}

// TeX commands whose first letter a small model's single-backslash JSON turned into a control
// character (\b, \f, \n, \t, \r) before internal/paperq's fixTeX existed. strings.Fields then
// made \f, \n, \t, \r a space, so "$\bar{\nu}$" was stored as "$<BS>ar{ u}$".
var texTails = map[string]string{
	"u": "n", "abla": "n", "eq": "n", "ot": "n", "ewline": "n",
	"au": "t", "heta": "t", "imes": "t", "o": "t", "ilde": "t", "ext": "t", "extbf": "t",
	"ho": "r", "ight": "r", "angle": "r",
	"rac": "f", "orall": "f",
}

var (
	reMath    = regexp.MustCompile(`\$[^$]*\$`)
	reLostTeX = regexp.MustCompile(`(^|[^\\])\s(` + tailAlternation() + `)([^A-Za-z]|$)`)
)

func tailAlternation() string {
	ks := make([]string, 0, len(texTails))
	for k := range texTails {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return len(ks[i]) > len(ks[j]) || len(ks[i]) == len(ks[j]) && ks[i] < ks[j] })
	return strings.Join(ks, "|")
}

// FixStoredTeX repairs a question stored before the fix: backspace characters become `\b`,
// and inside $…$ a space followed by the tail of a common TeX command as a separate token
// ("{ u}", "X o Y") becomes the command; text outside math is never touched.
func FixStoredTeX(s string) string {
	s = strings.ReplaceAll(s, "\b", `\b`)
	return reMath.ReplaceAllStringFunc(s, func(m string) string {
		for { // overlapping matches ("{ u} o") need a second pass
			n := reLostTeX.ReplaceAllStringFunc(m, func(x string) string {
				sub := reLostTeX.FindStringSubmatch(x)
				sep := " " // "X \to Y": the space was there before the command
				if sub[1] == "" || strings.ContainsAny(sub[1], "{([_^$") {
					sep = "" // "{\nu}": the space only stands for the lost control character
				}
				return sub[1] + sep + `\` + texTails[sub[2]] + sub[2] + sub[3]
			})
			if n == m {
				return m
			}
			m = n
		}
	})
}

// PaperQuestionTeX applies FixStoredTeX to the stored paper questions (problems and their
// source records).
func PaperQuestionTeX(ctx context.Context, db *sql.DB, st *Stats) error {
	type upd struct{ id, title, statement string }
	var ps []upd
	rows, err := db.QueryContext(ctx, `SELECT id, title, statement FROM problems WHERE source = 'paper-questions' ORDER BY id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var u upd
		if err := rows.Scan(&u.id, &u.title, &u.statement); err != nil {
			rows.Close()
			return err
		}
		t, s := FixStoredTeX(u.title), FixStoredTeX(u.statement)
		if t != u.title || s != u.statement {
			ps = append(ps, upd{u.id, t, s})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	type rec struct{ id, data string }
	var rs []rec
	rows, err = db.QueryContext(ctx, `SELECT record_id, data FROM problem_records WHERE source = 'paper-questions' ORDER BY record_id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r rec
		if err := rows.Scan(&r.id, &r.data); err != nil {
			rows.Close()
			return err
		}
		var p model.Problem
		if json.Unmarshal([]byte(r.data), &p) != nil {
			continue
		}
		t, s := FixStoredTeX(p.Title), FixStoredTeX(p.Statement)
		if t == p.Title && s == p.Statement {
			continue
		}
		var m map[string]json.RawMessage // keep every other key as stored
		if json.Unmarshal([]byte(r.data), &m) != nil {
			continue
		}
		m["title"], _ = json.Marshal(t)
		m["statement"], _ = json.Marshal(s)
		js, err := json.Marshal(m)
		if err != nil {
			return err
		}
		rs = append(rs, rec{r.id, string(js)})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ps) == 0 && len(rs) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, u := range ps {
		if _, err := tx.ExecContext(ctx, `UPDATE problems SET title = ?, statement = ? WHERE id = ?`, u.title, u.statement, u.id); err != nil {
			return err
		}
	}
	for _, r := range rs {
		if _, err := tx.ExecContext(ctx, `UPDATE problem_records SET data = ? WHERE record_id = ?`, r.data, r.id); err != nil {
			return err
		}
	}
	st.TeXProblems, st.TeXRecords = len(ps), len(rs)
	return tx.Commit()
}

// All runs every repair.
func All(ctx context.Context, db *sql.DB) (Stats, error) {
	var st Stats
	if err := ArxivFields(ctx, db, &st); err != nil {
		return st, err
	}
	err := PaperQuestionTeX(ctx, db, &st)
	return st, err
}
