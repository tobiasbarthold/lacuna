package idea

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/llm"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// The idea → problems eval runs on a real data dir (snapshot + embedding model):
//
//	LACUNA_IDEA_EVAL=/path/to/data-dir go test ./internal/idea -run TestIdeaEval -v
//
// LLM-expanded modes use the sub-queries cached in testdata/expansions.json. To (re)fill the
// cache for a backend, add LACUNA_IDEA_EVAL_EXPAND=<spec> (e.g. opencode:opencode/deepseek-v4.1-flash-free
// or ollama:qwen3:0.6b); missing ideas are expanded with that backend and written back.

type evalSet struct {
	Ideas []struct {
		Field    string   `json:"field"`
		Idea     string   `json:"idea"`
		Relevant []string `json:"relevant"`
	} `json:"ideas"`
}

// fixedExpander replays cached expansions.
type fixedExpander struct {
	name string
	subs map[string][]string
}

func (f fixedExpander) Name() string { return f.name }
func (f fixedExpander) Expand(_ context.Context, idea string) ([]string, error) {
	s, ok := f.subs[idea]
	if !ok {
		return nil, fmt.Errorf("no cached expansion for %q", idea)
	}
	return s, nil
}

type evalScore struct {
	hit, recall, mrr float64
	perIdea          []string
}

func TestIdeaEval(t *testing.T) {
	dir := os.Getenv("LACUNA_IDEA_EVAL")
	if dir == "" {
		t.Skip("set LACUNA_IDEA_EVAL=<data dir> to run the idea → problems eval")
	}
	ctx := context.Background()
	var set evalSet
	readJSON(t, "testdata/eval.json", &set)
	expPath := "testdata/expansions.json"
	expansions := map[string]map[string][]string{}
	if _, err := os.Stat(expPath); err == nil {
		readJSON(t, expPath, &expansions)
	}
	if spec := os.Getenv("LACUNA_IDEA_EVAL_EXPAND"); spec != "" {
		fillExpansions(t, spec, set, expansions)
		data, _ := json.MarshalIndent(expansions, "", "  ")
		if err := os.WriteFile(expPath, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "data", "lacuna.db")+"?mode=ro&_pragma=query_only(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	enc, err := embed.Load(filepath.Join(dir, "models", "model-"+embed.DefaultModel))
	if err != nil {
		t.Fatal(err)
	}
	ix := embed.NewIndex(256)
	st := &store.Store{DB: db}
	if err := st.EachVector(ctx, model.OwnerProblem, embed.DefaultModel, ix.AddBlob); err != nil {
		t.Fatal(err)
	}
	t.Logf("problems indexed: %d", ix.Len())
	index := NewIndex(enc, ix)
	// canonical ids (merged duplicates resolve to their canonical problem)
	resolve := func(id string) string {
		if c, ok, err := store.ResolveProblem(ctx, db, id); err == nil && ok {
			return c
		}
		return id
	}
	for i := range set.Ideas {
		for j, id := range set.Ideas[i].Relevant {
			set.Ideas[i].Relevant[j] = resolve(id)
		}
	}

	run := func(s *Searcher) evalScore {
		var sc evalScore
		for _, it := range set.Ideas {
			start := time.Now()
			hits, _ := s.Rank(ctx, it.Idea, 10)
			_ = start
			rel := map[string]bool{}
			for _, id := range it.Relevant {
				rel[id] = true
			}
			found, first := 0, 0
			for r, h := range hits {
				if r == 10 {
					break
				}
				if rel[h.ID] {
					found++
					if first == 0 {
						first = r + 1
					}
				}
			}
			if found > 0 {
				sc.hit++
				sc.mrr += 1 / float64(first)
			}
			sc.recall += float64(found) / float64(len(it.Relevant))
			top := ""
			if len(hits) > 0 {
				top = fmt.Sprintf("%s (%.2f)", hits[0].ID, hits[0].Score)
			}
			sc.perIdea = append(sc.perIdea, fmt.Sprintf("%-8s %d/%d first=%d top=%s | %s", it.Field, found, len(it.Relevant), first, top, it.Idea))
		}
		n := float64(len(set.Ideas))
		sc.hit, sc.recall, sc.mrr = sc.hit/n, sc.recall/n, sc.mrr/n
		return sc
	}
	type mode struct {
		name string
		s    *Searcher
	}
	modes := []mode{
		{"embeddings only", &Searcher{Problems: index}},
		{"hybrid (FTS5 + embeddings, RRF)", &Searcher{Problems: index, Lexical: FTS{DB: db}}},
	}
	var backends []string
	for b := range expansions {
		backends = append(backends, b)
	}
	sort.Strings(backends)
	for _, b := range backends {
		x := fixedExpander{name: b, subs: expansions[b]}
		modes = append(modes,
			mode{"embeddings + LLM " + b, &Searcher{Problems: index, Expander: x}},
			mode{"hybrid + LLM " + b, &Searcher{Problems: index, Lexical: FTS{DB: db}, Expander: x}})
	}
	var table strings.Builder
	table.WriteString("| mode | hit@10 | recall@10 | MRR@10 |\n|---|---:|---:|---:|\n")
	for _, m := range modes {
		start := time.Now()
		sc := run(m.s)
		fmt.Fprintf(&table, "| %s | %.2f | %.2f | %.2f |\n", m.name, sc.hit, sc.recall, sc.mrr)
		t.Logf("%s (%v):\n  %s", m.name, time.Since(start).Round(time.Millisecond), strings.Join(sc.perIdea, "\n  "))
	}
	t.Logf("%d ideas\n%s", len(set.Ideas), table.String())
}

func fillExpansions(t *testing.T, spec string, set evalSet, expansions map[string]map[string][]string) {
	c, err := llm.ParseSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	c, _ = llm.FromEnv(c, func(k string) string {
		if k == llm.EnvBackend {
			return ""
		}
		return os.Getenv(k)
	})
	b, err := llm.New(c)
	if err != nil {
		t.Fatal(err)
	}
	x := &llm.Expander{B: b}
	name := b.Name()
	if expansions[name] == nil {
		expansions[name] = map[string][]string{}
	}
	for _, it := range set.Ideas {
		if _, ok := expansions[name][it.Idea]; ok {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		start := time.Now()
		subs, err := x.Expand(ctx, it.Idea)
		cancel()
		if err != nil {
			t.Logf("expand %q with %s: %v", it.Idea, name, err)
			continue
		}
		t.Logf("%s %v: %q -> %q", name, time.Since(start).Round(time.Millisecond), it.Idea, subs)
		expansions[name][it.Idea] = subs
	}
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}
