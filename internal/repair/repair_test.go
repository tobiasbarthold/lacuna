package repair

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func TestFixStoredTeX(t *testing.T) {
	for in, want := range map[string]string{
		"What is the role of the $\bar{ u}_{e}$ abundance?":     `What is the role of the $\bar{\nu}_{e}$ abundance?`,
		"the RG angle $\boldsymbol{ heta}_{*}$ lies":            `the RG angle $\boldsymbol{\theta}_{*}$ lies`,
		"a map $f: X o Y$ and $ z = z_{\bullet} > 0 $":          `a map $f: X \to Y$ and $ z = z_{\bullet} > 0 $`,
		"$ rac{1}{2}$ of u and o outside math stay":             `$\frac{1}{2}$ of u and o outside math stay`,
		`clean $\Lambda$CDM and $4 \le q \le 7$ are left alone`: `clean $\Lambda$CDM and $4 \le q \le 7$ are left alone`,
		"$a u b$ and $u_1$ and $x_{out}$":                       "$a \\nu b$ and $u_1$ and $x_{out}$",
	} {
		if got := FixStoredTeX(in); got != want {
			t.Errorf("FixStoredTeX(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRepairs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Unix(1_790_000_000, 0)
	paper := func(id string, cats []string, fields ...model.Field) {
		tags := append(append([]string{}, cats...), "primary:"+cats[0])
		it := model.Item{ID: id, Kind: model.KindPaper, Title: id, URL: "https://arxiv.org/abs/" + id, PublishedAt: now,
			Fields: fields, Tags: tags, Sources: []model.SourceRef{{Source: "arxiv", Ref: id, SeenAt: now}}}
		if err := store.SaveItem(ctx, st.DB, it, it.URL, nil, now); err != nil {
			t.Fatal(err)
		}
	}
	paper("arxiv:1", []string{"cs.IT", "math.IT"}, model.FieldMath)                                 // MIMO paper: out of scope
	paper("arxiv:2", []string{"quant-ph", "cs.IT", "math.IT"}, model.FieldMath, model.FieldPhysics) // physics only
	paper("arxiv:3", []string{"math.CO", "cs.DM"}, model.FieldMath)                                 // unchanged
	if err := store.ReplaceScores(ctx, st.DB, "item", "raw", map[string]float64{"arxiv:1": 1, "arxiv:3": 2}, now); err != nil {
		t.Fatal(err)
	}
	q := model.Problem{ID: "paper:1#q1", Title: "Role of $\bar{ u}$?", Statement: "What is the role of $\bar{ u}$?",
		Fields: []model.Field{model.FieldPhysics}, Status: model.StatusOpen, Source: "paper-questions", License: "CC-BY-4.0", UpdatedAt: now}
	if _, err := store.SaveProblemRecords(ctx, st.DB, "", []model.Problem{q}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveProblems(ctx, st.DB, []model.Problem{q}, now); err != nil {
		t.Fatal(err)
	}
	got, err := All(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	want := Stats{PaperFieldsChanged: 1, PapersRemoved: 1, TeXProblems: 1, TeXRecords: 1}
	if got != want {
		t.Fatalf("stats %+v, want %+v", got, want)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM items WHERE id = 'arxiv:1'`).Scan(&n)
	var n2 int
	st.DB.QueryRow(`SELECT COUNT(*) FROM scores WHERE owner_id = 'arxiv:1'`).Scan(&n2)
	var f2, stmt, data string
	st.DB.QueryRow(`SELECT fields FROM items WHERE id = 'arxiv:2'`).Scan(&f2)
	st.DB.QueryRow(`SELECT statement FROM problems WHERE id = 'paper:1#q1'`).Scan(&stmt)
	st.DB.QueryRow(`SELECT data FROM problem_records WHERE record_id = 'paper:1#q1'`).Scan(&data)
	if n != 0 || n2 != 0 || f2 != `["physics"]` || stmt != `What is the role of $\bar{\nu}$?` {
		t.Fatalf("items %d scores %d fields %s statement %q", n, n2, f2, stmt)
	}
	if again, err := All(ctx, st.DB); err != nil || again != (Stats{}) {
		t.Fatalf("second run %+v %v (want no-op)", again, err)
	}
	t.Logf("record: %s", data)
}
