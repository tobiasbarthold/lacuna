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

var kw = kwEncoder{"warp", "drive", "prime", "gap", "graph", "color", "spin", "glass"}

func TestRunEndToEnd(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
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
