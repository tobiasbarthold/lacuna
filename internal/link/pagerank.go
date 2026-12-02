package link

import (
	"math"
	"sort"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// PageRank computes weighted PageRank over nodes (damping d, uniform teleport, dangling
// mass spread uniformly). Edges whose endpoints are not in nodes are ignored. related
// (and other undirected) edges count in both directions; "A depends_on B" is the arc A->B
// and "A implies B" the arc B->A, so problems that many others need, or whose solution
// would settle many others, gain rank. Deterministic: nodes are sorted,
// iteration order is fixed, it stops after maxIter or when the L1 change < tol.
// Scores are scaled so that their mean is 1.
func PageRank(nodes []string, edges []model.Edge, d float64, maxIter int, tol float64) map[string]float64 {
	ids := append([]string(nil), nodes...)
	sort.Strings(ids)
	n := len(ids)
	if n == 0 {
		return map[string]float64{}
	}
	idx := make(map[string]int, n)
	for i, id := range ids {
		idx[id] = i
	}
	type arc struct {
		to int
		w  float64
	}
	out := make([][]arc, n)
	add := func(a, b int, w float64) {
		if a != b && w > 0 {
			out[a] = append(out[a], arc{b, w})
		}
	}
	for _, e := range edges {
		a, okA := idx[e.Src]
		b, okB := idx[e.Dst]
		if !okA || !okB {
			continue
		}
		w := e.Weight
		if w <= 0 || math.IsNaN(w) {
			continue
		}
		switch e.Type {
		case model.EdgeDependsOn:
			add(a, b, w)
		case model.EdgeImplies:
			add(b, a, w)
		default:
			add(a, b, w)
			add(b, a, w)
		}
	}
	wsum := make([]float64, n)
	for i := range out {
		sort.Slice(out[i], func(x, y int) bool { return out[i][x].to < out[i][y].to })
		for _, a := range out[i] {
			wsum[i] += a.w
		}
	}
	pr := make([]float64, n)
	next := make([]float64, n)
	for i := range pr {
		pr[i] = 1 / float64(n)
	}
	for it := 0; it < maxIter; it++ {
		dangling := 0.0
		for i := range pr {
			if wsum[i] == 0 {
				dangling += pr[i]
			}
		}
		base := (1-d)/float64(n) + d*dangling/float64(n)
		for i := range next {
			next[i] = base
		}
		for i, as := range out {
			if wsum[i] == 0 {
				continue
			}
			f := d * pr[i] / wsum[i]
			for _, a := range as {
				next[a.to] += f * a.w
			}
		}
		diff := 0.0
		for i := range pr {
			diff += math.Abs(next[i] - pr[i])
		}
		pr, next = next, pr
		if diff < tol {
			break
		}
	}
	res := make(map[string]float64, n)
	for i, id := range ids {
		res[id] = pr[i] * float64(n)
	}
	return res
}
