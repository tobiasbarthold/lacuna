package link

import (
	"context"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func TestRefs(t *testing.T) {
	s := "See arXiv:2301.00001v2, https://arxiv.org/abs/math/0601001 and doi.org/10.1007/BF01234567. " +
		"Also 10.48550/arXiv.2612.00059 and https://mathoverflow.net/questions/12345/foo."
	if got := ArxivIDs(s); !reflect.DeepEqual(got, []string{"2301.00001", "2612.00059", "math/0601001"}) {
		t.Errorf("ArxivIDs = %v", got)
	}
	if got := DOIs(s); !reflect.DeepEqual(got, []string{"10.1007/bf01234567"}) {
		t.Errorf("DOIs = %v", got)
	}
	if got := MathOverflowIDs(s); !reflect.DeepEqual(got, []string{"12345"}) {
		t.Errorf("MO = %v", got)
	}
	e := "We resolve Erdős Problem #123 and Erdos problem 7; cf. erdosproblems.com/45 and Erdős's 1957 paper."
	if got := ErdosNumbers(e); !reflect.DeepEqual(got, []int{7, 45, 123}) {
		t.Errorf("ErdosNumbers = %v", got)
	}
}

func TestPageRankToy(t *testing.T) {
	// a<->b, a<->c (related); d isolated (dangling); e depends_on a.
	nodes := []string{"e", "d", "c", "b", "a"}
	edges := []model.Edge{
		{Src: "a", Dst: "b", Type: model.EdgeRelated, Weight: 1},
		{Src: "c", Dst: "a", Type: model.EdgeRelated, Weight: 1},
		{Src: "e", Dst: "a", Type: model.EdgeDependsOn, Weight: 1},
		{Src: "a", Dst: "zz", Type: model.EdgeRelated, Weight: 1}, // unknown node: ignored
	}
	pr := PageRank(nodes, edges, 0.85, 500, 1e-14)
	sum := 0.0
	for _, v := range pr {
		sum += v
	}
	if math.Abs(sum-5) > 1e-9 {
		t.Fatalf("scores must average 1, sum %v", sum)
	}
	if !(pr["a"] > pr["b"] && pr["b"] == pr["c"] && pr["b"] > pr["e"] && math.Abs(pr["d"]-pr["e"]) < 1e-12) {
		t.Fatalf("unexpected order: %v", pr)
	}
	// Power-iteration fixed point check: r = (1-d)/n + d*(dangling/n + inflow).
	d, n := 0.85, 5.0
	r := map[string]float64{}
	for k, v := range pr {
		r[k] = v / n
	}
	dang := r["d"]
	wantA := (1-d)/n + d*(dang/n+r["b"]+r["c"]+r["e"])
	if math.Abs(wantA-r["a"]) > 1e-9 {
		t.Fatalf("a = %v, fixed point %v", r["a"], wantA)
	}
	// deterministic regardless of input order
	pr2 := PageRank([]string{"a", "b", "c", "d", "e"}, []model.Edge{edges[2], edges[1], edges[0]}, 0.85, 500, 1e-14)
	for k := range pr {
		if math.Abs(pr[k]-pr2[k]) > 1e-12 {
			t.Fatalf("not deterministic: %v vs %v", pr, pr2)
		}
	}
	// weights matter
	w := PageRank([]string{"x", "y", "z"}, []model.Edge{
		{Src: "x", Dst: "y", Type: model.EdgeDependsOn, Weight: 3},
		{Src: "x", Dst: "z", Type: model.EdgeDependsOn, Weight: 1},
	}, 0.85, 500, 1e-14)
	if !(w["y"] > w["z"]) {
		t.Fatalf("weighted: %v", w)
	}
}

// kwEncoder embeds by keyword counts (one dimension per keyword) – a stand-in for the model.
type kwEncoder []string

func (k kwEncoder) Encode(text string) []float32 {
	v := make([]float32, len(k))
	text = strings.ToLower(text)
	var n float64
	for i, w := range k {
		v[i] = float32(strings.Count(text, w))
		n += float64(v[i] * v[i])
	}
	if n > 0 {
		for i := range v {
			v[i] /= float32(math.Sqrt(n))
		}
	}
	return v
}

// seedGraph stores the problems and items shared by the link tests.
func seedGraph(t *testing.T) (*store.Store, time.Time, []model.Item, []model.Problem) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	probs := []model.Problem{
		{ID: "wiki:warp", Title: "Warp drive", Statement: "Is a warp drive physically possible?", Source: "wikipedia",
			Meta: map[string]any{"references": []any{"https://arxiv.org/abs/2611.00001"}}},
		{ID: "wiki:warp~2", Title: "Warp drive energy", Statement: "warp drive warp", Source: "wikipedia", Meta: map[string]any{"parent": "wiki:warp"}},
		{ID: "fc:Twin.twin", Title: "Twin primes", Statement: "Prime gap prime gap: are there infinitely many?", LeanName: "Twin.twin", Source: "formal-conjectures"},
		{ID: "fc:Twin.twin.variants.k", Title: "Bounded gaps", Statement: "prime gap bounded prime", LeanName: "Twin.twin.variants.k", Source: "formal-conjectures"},
		{ID: "fc:Twin.twin.parts.i", Title: "Part i", Statement: "prime", LeanName: "Twin.twin.parts.i", Source: "formal-conjectures"},
		{ID: "erdos:7", Title: "Erdős Problem 7", Statement: "graph color graph", Source: "erdosproblems", Aliases: []string{"erdos:7"}},
		{ID: "lts:spin", Title: "Spin glass", Statement: "spin glass ground state", Source: "lefttosolve",
			Meta: map[string]any{"upstream_url": "https://mathoverflow.net/questions/999"}},
	}
	if _, err := store.SaveProblems(ctx, st.DB, probs, now); err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	items := []model.Item{
		{ID: "arxiv:2611.00001", Kind: model.KindPaper, Title: "Warp drive solutions", Summary: "warp drive warp drive", PublishedAt: now.Add(-2 * day)},
		{ID: "arxiv:2611.00002", Kind: model.KindPaper, Title: "On prime gaps", Summary: "prime gap results", PublishedAt: now.Add(-20 * day)},
		{ID: "arxiv:2611.00003", Kind: model.KindPaper, Title: "A coloring result", Summary: "We settle Erdős Problem #7 on spin.", PublishedAt: now.Add(-3 * day)},
		{ID: "arxiv:2611.00004", Kind: model.KindPaper, Title: "Unrelated", Summary: "nothing in common", PublishedAt: now.Add(-1 * day)},
		{ID: "mo:999", Kind: model.KindQuestion, Title: "Spin glass question", Summary: "spin glass", PublishedAt: now.Add(-1 * day)},
		{ID: "arxiv:2501.00009", Kind: model.KindPaper, Title: "Old warp", Summary: "warp drive", PublishedAt: now.Add(-60 * day)},
	}
	for _, it := range items {
		it.Fields = []model.Field{model.FieldMath}
		if err := store.SaveItem(ctx, st.DB, it, "", nil, now); err != nil {
			t.Fatal(err)
		}
	}
	return st, now, items, probs
}

var kw = kwEncoder{"warp", "drive", "prime", "gap", "graph", "color", "spin", "glass"}

func TestRunEndToEnd(t *testing.T) {
	ctx := context.Background()
	st, now, items, probs := seedGraph(t)
	day := 24 * time.Hour
	opt := Options{Model: "kw", Dim: len(kw), Now: now, MinMention: 0.5, MinAddress: 0.9, MinRelated: 0.6, TopKItem: 3, TopKRelated: 2}
	stats, err := Run(ctx, st, kw, opt)
	if err != nil {
		t.Fatal(err)
	}
	if stats.EmbeddedItems != len(items) || stats.EmbeddedProblems != len(probs) {
		t.Fatalf("embedded %d/%d", stats.EmbeddedItems, stats.EmbeddedProblems)
	}
	has := func(src, dst string, typ model.EdgeType, origin model.EdgeOrigin) bool {
		es, err := st.EdgesOf(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			if e.Src == src && e.Dst == dst && e.Type == typ && e.Origin == origin {
				return true
			}
		}
		return false
	}
	checks := []struct {
		src, dst string
		typ      model.EdgeType
		origin   model.EdgeOrigin
		want     bool
	}{
		{"arxiv:2611.00001", "wiki:warp", model.EdgeAddresses, model.OriginEmbed, true},               // cos 1 >= 0.9
		{"arxiv:2611.00001", "wiki:warp", model.EdgeMentions, model.OriginCitation, true},             // problem cites the paper
		{"arxiv:2611.00002", "fc:Twin.twin.variants.k", model.EdgeAddresses, model.OriginEmbed, true}, // best hit, cos 1
		{"arxiv:2611.00002", "fc:Twin.twin", model.EdgeMentions, model.OriginEmbed, true},             // cos 0.98 but 2nd: mention
		{"arxiv:2611.00002", "fc:Twin.twin.parts.i", model.EdgeMentions, model.OriginEmbed, true},     // cos 0.71: mention only
		{"arxiv:2611.00003", "erdos:7", model.EdgeAddresses, model.OriginCitation, true},              // names Erdős Problem #7
		{"arxiv:2611.00004", "wiki:warp", model.EdgeMentions, model.OriginEmbed, false},               // no similarity
		{"mo:999", "lts:spin", model.EdgeMentions, model.OriginCitation, true},                        // upstream MathOverflow
		{"fc:Twin.twin", "fc:Twin.twin.variants.k", model.EdgeRelated, model.OriginSource, true},
		{"fc:Twin.twin", "fc:Twin.twin.parts.i", model.EdgeDependsOn, model.OriginSource, true},
		{"wiki:warp", "wiki:warp~2", model.EdgeRelated, model.OriginSource, true},
		{"fc:Twin.twin", "fc:Twin.twin.variants.k", model.EdgeRelated, model.OriginEmbed, true},
		{"erdos:7", "wiki:warp", model.EdgeRelated, model.OriginEmbed, false},
	}
	for _, c := range checks {
		if got := has(c.src, c.dst, c.typ, c.origin); got != c.want {
			t.Errorf("edge %s -> %s %s/%s: got %v want %v", c.src, c.dst, c.typ, c.origin, got, c.want)
		}
	}
	if v, ok, _ := st.Score(ctx, model.OwnerProblem, "fc:Twin.twin", ScorerPageRank); !ok || v <= 0 {
		t.Errorf("pagerank missing: %v %v", v, ok)
	}
	// momentum: warp has the 2-day-old paper (7d and 30d); the 60-day-old one counts nowhere.
	if v, _, _ := st.Score(ctx, model.OwnerProblem, "wiki:warp", ScorerMomentum7); v != 1 {
		t.Errorf("momentum_7d(wiki:warp) = %v", v)
	}
	if v, _, _ := st.Score(ctx, model.OwnerProblem, "fc:Twin.twin.variants.k", ScorerMomentum30); v != 1 {
		t.Errorf("momentum_30d(variants.k) = %v", v)
	}
	if _, ok, _ := st.Score(ctx, model.OwnerProblem, "fc:Twin.twin", ScorerMomentum30); ok {
		t.Error("a plain embedding mention must not count as momentum")
	}
	if _, ok, _ := st.Score(ctx, model.OwnerProblem, "fc:Twin.twin.variants.k", ScorerMomentum7); ok {
		t.Error("20-day-old paper must not count for 7d")
	}
	mv, err := st.ProblemMovement(ctx, "wiki:warp", now.Add(-30*day))
	if err != nil || len(mv) != 1 || mv[0].ItemID != "arxiv:2611.00001" || mv[0].Origin != model.OriginCitation {
		t.Fatalf("movement: %+v %v", mv, err)
	}
	// second run: nothing new to embed, edges stable
	before, _ := st.CountEdges(ctx)
	stats, err = Run(ctx, st, kw, Options{Model: "kw", Dim: len(kw), Now: now.Add(time.Hour), MinMention: 0.5, MinAddress: 0.9, MinRelated: 0.6, TopKItem: 3, TopKRelated: 2})
	if err != nil {
		t.Fatal(err)
	}
	if stats.EmbeddedItems != 0 || stats.EmbeddedProblems != 0 || stats.RelatedProblems != 0 {
		t.Fatalf("incremental run re-embedded: %+v", stats)
	}
	after, _ := st.CountEdges(ctx)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("edges changed: %v -> %v", before, after)
	}
	// idea search
	s, err := NewSearch(ctx, st, kw, "kw", len(kw))
	if err != nil {
		t.Fatal(err)
	}
	if h := s.Problems("Alcubierre warp drive", 1); len(h) != 1 || !strings.HasPrefix(h[0].ID, "wiki:warp") {
		t.Fatalf("idea search: %+v", h)
	}
}

func TestReadKNN(t *testing.T) {
	in := "#lacuna-knn\tv1\tmodel=specter2\tdim=768\titems=2\tproblems=3\tfloor=0.9000\trelated=ensemble\trelated_floor=5.0000\n" +
		"X\ta\nI\ta\tp1\t0.9100\nI\ta\tp2\t0.9500\nX\tb\n" +
		"P\tp1\tp2\t7.5\t0.96\nP\tp2\tp1\t7.5\t0.96\nP\tp1\tp3\t6.1\nN\tp4\n"
	k, err := ReadKNN(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if k.Model != "specter2" || k.Floor != 0.9 || k.RelatedFloor != 5 || k.Problems != 3 || !reflect.DeepEqual(k.Items, []string{"a", "b"}) || !k.MissingProblems["p4"] {
		t.Fatalf("header/items: %+v", k)
	}
	if h := k.ItemHits["a"]; len(h) != 2 || h[0].ID != "p2" || h[0].Weight != h[0].Score {
		t.Fatalf("item hits not sorted: %+v", h)
	}
	if h := k.ProblemHits["p1"]; len(h) != 2 || h[0].ID != "p2" || h[0].Score != 7.5 || h[0].Weight != 0.96 || h[1].Weight != 6.1 {
		t.Fatalf("problem hits: %+v", h)
	}
	for _, bad := range []string{"", "X\ta\n", "#lacuna-knn\tv2\tmodel=x\n", "#lacuna-knn\tv1\n", "#lacuna-knn\tv1\tmodel=x\nI\ta\tb\n",
		"#lacuna-knn\tv1\tmodel=x\nI\ta\tb\t0.9\t0.9\n", "#lacuna-knn\tv1\tmodel=x\nQ\ta\n", "#lacuna-knn\tv1\tmodel=x\tfloor=abc\n"} {
		if _, err := ReadKNN(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRunKNN(t *testing.T) {
	ctx := context.Background()
	st, now, _, _ := seedGraph(t)
	base := Options{Model: "kw", Dim: len(kw), Now: now, MinMention: 0.5, MinAddress: 0.9, MinRelated: 0.6, TopKItem: 3, TopKRelated: 2}
	if _, err := Run(ctx, st, kw, base); err != nil { // potion-style graph first, as in an old snapshot
		t.Fatal(err)
	}
	edges := func() map[string]float64 {
		rows, err := st.DB.Query(`SELECT src || '>' || dst || ':' || type, weight FROM edges WHERE origin = 'embed'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]float64{}
		for rows.Next() {
			var k string
			var w float64
			if err := rows.Scan(&k, &w); err != nil {
				t.Fatal(err)
			}
			out[k] = w
		}
		return out
	}
	if e := edges(); e["arxiv:2611.00002>fc:Twin.twin:mentions"] == 0 {
		t.Fatalf("setup: kw graph lacks a mention: %v", e)
	}
	knn := "#lacuna-knn\tv1\tmodel=specter2\tdim=768\titems=3\tproblems=6\tfloor=0.9000\trelated=ensemble\trelated_floor=5.0000\n" +
		// best hit >= 0.94 -> addresses; 2nd >= 0.93 -> mentions; < 0.93 dropped
		"X\tarxiv:2611.00001\nI\tarxiv:2611.00001\twiki:warp\t0.9500\nI\tarxiv:2611.00001\twiki:warp~2\t0.9310\nI\tarxiv:2611.00001\tlts:spin\t0.9200\n" +
		// best hit below Address -> only a mention
		"X\tarxiv:2611.00002\nI\tarxiv:2611.00002\tfc:Twin.twin.variants.k\t0.9350\n" +
		"X\tarxiv:2611.00004\n" + // covered, nothing close: its old edges go
		// mutual pair (related), one-sided below Duplicate (dropped), one-sided >= Duplicate (kept)
		"P\tfc:Twin.twin\tfc:Twin.twin.variants.k\t7.0\t0.9600\nP\tfc:Twin.twin.variants.k\tfc:Twin.twin\t7.0\t0.9600\n" +
		"P\terdos:7\tlts:spin\t6.5\t0.9400\n" +
		"P\twiki:warp\twiki:warp~2\t9.0\t0.9900\n"
	// An incomplete kNN file (problems without SPECTER2 vector) must not switch the graph.
	partial, err := ReadKNN(strings.NewReader(knn + "N\tfc:Twin.twin\n"))
	if err != nil {
		t.Fatal(err)
	}
	before := edges()
	popt := base
	popt.Now, popt.KNN = now.Add(time.Minute), partial
	if st2, err := Run(ctx, st, kw, popt); err != nil || st2.EdgeModel != "kw" || !reflect.DeepEqual(edges(), before) {
		t.Fatalf("partial kNN switched the graph: %v %+v", err, st2)
	}
	k, err := ReadKNN(strings.NewReader(knn))
	if err != nil {
		t.Fatal(err)
	}
	opt := base
	opt.Now = now.Add(time.Hour)
	opt.KNN = k
	stats, err := Run(ctx, st, kw, opt)
	if err != nil {
		t.Fatal(err)
	}
	if stats.EdgeModel != ModelSpecter2 || stats.LinkedItems != 3 {
		t.Fatalf("stats: %+v", stats)
	}
	if m, _ := st.GetMeta(ctx, MetaEdgeModel); m != ModelSpecter2 {
		t.Fatalf("meta edge model %q", m)
	}
	want := map[string]float64{
		"arxiv:2611.00001>wiki:warp:addresses":              0.95,
		"arxiv:2611.00001>wiki:warp~2:mentions":             0.931,
		"arxiv:2611.00002>fc:Twin.twin.variants.k:mentions": 0.935,
		"fc:Twin.twin>fc:Twin.twin.variants.k:related":      0.96,
		"wiki:warp>wiki:warp~2:related":                     0.99,
	}
	if got := edges(); !reflect.DeepEqual(got, want) {
		t.Fatalf("switch to specter2 must replace every embedding edge:\n got %v\nwant %v", got, want)
	}
	var created int64
	if err := st.DB.QueryRow(`SELECT created_at FROM edges WHERE src = 'arxiv:2611.00001' AND dst = 'wiki:warp' AND origin = 'embed'`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	// Exact edges and scores still come from Go.
	if v, _, _ := st.Score(ctx, model.OwnerProblem, "wiki:warp", ScorerMomentum7); v != 1 {
		t.Errorf("momentum_7d(wiki:warp) = %v", v)
	}
	if _, ok, _ := st.Score(ctx, model.OwnerProblem, "fc:Twin.twin.variants.k", ScorerMomentum30); ok {
		t.Error("a SPECTER2 mention must not count as momentum")
	}

	// Next day: an uncovered item keeps its edges, unchanged edges keep created_at, a pair with
	// a problem that has no vector yet keeps its related edge.
	if err := store.SaveEdge(ctx, st.DB, model.Edge{Src: "arxiv:2501.00009", Dst: "wiki:warp", Type: model.EdgeMentions, Weight: 0.94, Origin: model.OriginEmbed}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveEdge(ctx, st.DB, model.Edge{Src: "fc:Twin.twin", Dst: "fc:Twin.twin.parts.i", Type: model.EdgeRelated, Weight: 0.95, Origin: model.OriginEmbed}, now); err != nil {
		t.Fatal(err)
	}
	k2, err := ReadKNN(strings.NewReader(strings.Replace(knn, "I\tarxiv:2611.00002\tfc:Twin.twin.variants.k\t0.9350\n", "", 1) + "N\tfc:Twin.twin.parts.i\n"))
	if err != nil {
		t.Fatal(err)
	}
	opt.Now, opt.KNN = now.Add(25*time.Hour), k2
	if _, err := Run(ctx, st, kw, opt); err != nil {
		t.Fatal(err)
	}
	got := edges()
	if _, ok := got["arxiv:2611.00002>fc:Twin.twin.variants.k:mentions"]; ok {
		t.Error("covered item kept a dropped neighbour")
	}
	if got["arxiv:2501.00009>wiki:warp:mentions"] != 0.94 || got["fc:Twin.twin>fc:Twin.twin.parts.i:related"] != 0.95 {
		t.Errorf("edges outside the kNN coverage were removed: %v", got)
	}
	var created2 int64
	if err := st.DB.QueryRow(`SELECT created_at FROM edges WHERE src = 'arxiv:2611.00001' AND dst = 'wiki:warp' AND origin = 'embed'`).Scan(&created2); err != nil || created2 != created {
		t.Errorf("unchanged edge rewritten: created_at %d -> %d (%v)", created, created2, err)
	}

	// Without a kNN file the SPECTER2 edges stay; only new items are linked with the query model.
	if err := store.SaveItem(ctx, st.DB, model.Item{ID: "arxiv:2611.00009", Kind: model.KindPaper, Title: "Prime gap news", Summary: "prime gap",
		PublishedAt: now, Fields: []model.Field{model.FieldMath}}, "", nil, now.Add(26*time.Hour)); err != nil {
		t.Fatal(err)
	}
	opt.Now, opt.KNN = now.Add(26*time.Hour), nil
	stats, err = Run(ctx, st, kw, opt)
	if err != nil {
		t.Fatal(err)
	}
	got2 := edges()
	if stats.EdgeModel != ModelSpecter2 || got2["arxiv:2611.00001>wiki:warp:addresses"] != 0.95 || got2["fc:Twin.twin>fc:Twin.twin.variants.k:related"] != 0.96 {
		t.Fatalf("fallback run replaced SPECTER2 edges: %v (%s)", got2, stats.EdgeModel)
	}
	if got2["arxiv:2611.00009>fc:Twin.twin.variants.k:addresses"] == 0 {
		t.Fatalf("fallback run did not link the new item: %v", got2)
	}
	// --full switches back to the query model.
	opt.Full = true
	if stats, err = Run(ctx, st, kw, opt); err != nil || stats.EdgeModel != "kw" {
		t.Fatalf("full run: %v %+v", err, stats)
	}
	if got3 := edges(); got3["arxiv:2611.00001>wiki:warp:addresses"] != 1 {
		t.Fatalf("full run kept SPECTER2 weights: %v", got3)
	}

	// Floors above the thresholds are refused.
	bad, _ := ReadKNN(strings.NewReader("#lacuna-knn\tv1\tmodel=specter2\tfloor=0.95\trelated_floor=5\n"))
	opt.KNN, opt.Full = bad, false
	if _, err := Run(ctx, st, kw, opt); err == nil {
		t.Fatal("floor above the mention threshold accepted")
	}
}

func TestEmbedOnly(t *testing.T) {
	ctx := context.Background()
	st, now, items, probs := seedGraph(t)
	stats, err := Run(ctx, st, kw, Options{Model: "kw", Dim: len(kw), Now: now, EmbedOnly: true})
	if err != nil || stats.EmbeddedItems != len(items) || stats.EmbeddedProblems != len(probs) {
		t.Fatalf("embed-only: %v %+v", err, stats)
	}
	if n, _ := st.CountEdges(ctx); len(n) != 0 {
		t.Fatalf("embed-only wrote edges: %v", n)
	}
	if v, _ := st.GetMeta(ctx, metaLastRun+"kw"); v != "" {
		t.Fatalf("embed-only set the run mark %q", v)
	}
}
