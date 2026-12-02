package mcpserver

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/server"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

type hashEncoder struct{}

func (hashEncoder) Encode(text string) []float32 {
	v := make([]float32, 256)
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:()?")
		if len(w) < 3 {
			continue
		}
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%256]++
	}
	var n float64
	for _, x := range v {
		n += float64(x * x)
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(n) + 1e-9)
	}
	return v
}

type fakeExpander struct{}

func (fakeExpander) Name() string { return "fake:llm" }
func (fakeExpander) Expand(context.Context, string) ([]string, error) {
	return []string{"energy condition violations", "chronology protection"}, nil
}

var ref = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func fixture(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "data", "lacuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	enc := hashEncoder{}
	items := []model.Item{
		{ID: "arxiv:1", Kind: model.KindPaper, Title: "Warp drive energy condition violations revisited", Summary: "Negative energy in warp bubbles.",
			URL: "https://arxiv.org/abs/1", Fields: []model.Field{model.FieldPhysics}, PublishedAt: ref.Add(-24 * time.Hour)},
		{ID: "arxiv:2", Kind: model.KindPaper, Title: "Agents for long-horizon software tasks", Summary: "LLM agents.",
			URL: "https://arxiv.org/abs/2", Fields: []model.Field{model.FieldAI}, PublishedAt: ref.Add(-2 * 24 * time.Hour)},
		{ID: "arxiv:3", Kind: model.KindPaper, Title: "Old warp drive paper", Summary: "Warp drive.",
			URL: "https://arxiv.org/abs/3", Fields: []model.Field{model.FieldPhysics}, PublishedAt: ref.Add(-90 * 24 * time.Hour)},
	}
	for _, it := range items {
		it.Sources = []model.SourceRef{{Source: "arxiv", Ref: it.ID, SeenAt: ref}}
		if err := store.SaveItem(ctx, st.DB, it, it.URL, nil, ref); err != nil {
			t.Fatal(err)
		}
		store.SaveVector(ctx, st.DB, model.OwnerItem, it.ID, embed.DefaultModel, 256, embed.EncodeInt8(enc.Encode(it.Title+". "+it.Summary)))
	}
	probs := []model.Problem{
		{ID: "wiki:chrono", Title: "Chronology protection conjecture", Statement: "Do the laws of physics forbid closed timelike curves?",
			Fields: []model.Field{model.FieldPhysics}, Status: model.StatusOpen, Source: "wikipedia", SourceURL: "https://en.wikipedia.org/x", License: model.LicenseCCBYSA},
		{ID: "lts:energy", Title: "Energy condition violations in quantum field theory", Statement: "How much negative energy is allowed?",
			Fields: []model.Field{model.FieldPhysics}, Status: model.StatusOpen, Source: "lefttosolve"},
		{ID: "fc:twin", Title: "Twin prime conjecture", Statement: "Infinitely many twin primes.", Fields: []model.Field{model.FieldMath},
			Status: model.StatusOpen, Source: "formal-conjectures", License: model.LicenseApache2},
		{ID: "lts:solved", Title: "A solved twin prime question", Fields: []model.Field{model.FieldMath}, Status: model.StatusSolved, Source: "lefttosolve"},
	}
	if _, err := store.SaveProblems(ctx, st.DB, probs, ref); err != nil {
		t.Fatal(err)
	}
	for _, p := range probs {
		store.SaveVector(ctx, st.DB, model.OwnerProblem, p.ID, embed.DefaultModel, 256, embed.EncodeInt8(enc.Encode(p.Title+". "+p.Statement)))
	}
	for _, e := range []model.Edge{
		{Src: "wiki:chrono", Dst: "lts:energy", Type: model.EdgeRelated, Weight: 0.8, Origin: model.OriginEmbed},
		{Src: "arxiv:1", Dst: "lts:energy", Type: model.EdgeAddresses, Weight: 0.8, Origin: model.OriginEmbed},
	} {
		if err := store.SaveEdge(ctx, st.DB, e, ref); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func session(t *testing.T) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	api, err := server.New(ctx, server.Options{
		DataDir:     fixture(t),
		LoadEncoder: func(context.Context) (server.Encoder, error) { return hashEncoder{}, nil },
		Expander:    fakeExpander{},
		Static:      fstest.MapFS{"index.html": {Data: []byte("x")}},
		Now:         func() time.Time { return ref },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { api.Close() })
	st, ct := mcp.NewInMemoryTransports()
	srv := New(api, "test")
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (map[string]any, string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	var m map[string]any
	_ = json.Unmarshal([]byte(text), &m)
	return m, text, res.IsError
}

func ids(v any) []string {
	var out []string
	for _, x := range list(v) {
		out = append(out, x["id"].(string))
	}
	return out
}

func TestTools(t *testing.T) {
	cs := session(t)
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 6 {
		t.Fatalf("tools: %v %v", tools, err)
	}
	for _, tl := range tools.Tools {
		if tl.Description == "" || tl.InputSchema == nil {
			t.Errorf("tool %s lacks description/schema", tl.Name)
		}
	}

	m, _, isErr := call(t, cs, "search_problems", map[string]any{"query": "twin prime"})
	if isErr || strings.Join(ids(m["problems"]), ",") != "fc:twin" { // solved one filtered by default
		t.Fatalf("search: %v %v", isErr, m)
	}
	m, _, _ = call(t, cs, "search_problems", map[string]any{"query": "twin prime", "status": "all", "field": "math"})
	if len(ids(m["problems"])) != 2 {
		t.Fatalf("search all: %v", m)
	}
	if _, text, isErr := call(t, cs, "search_problems", map[string]any{}); !isErr || !strings.Contains(text, "query") {
		t.Fatalf("missing query: %q", text)
	}

	m, _, isErr = call(t, cs, "get_problem", map[string]any{"id": "lts:energy"})
	if isErr || m["title"] != "Energy condition violations in quantum field theory" || len(list(m["neighbours"])) != 1 || len(list(m["recent_papers"])) != 1 {
		t.Fatalf("get_problem: %v", m)
	}
	if _, _, isErr := call(t, cs, "get_problem", map[string]any{"id": "nope"}); !isErr {
		t.Fatal("unknown problem not an error")
	}

	m, _, isErr = call(t, cs, "related_problems", map[string]any{"idea": "Alcubierre warp drive"})
	if isErr || m["expander"] != "fake:llm" || len(list2(m["queries"])) != 3 {
		t.Fatalf("related_problems: %v", m)
	}
	got := append(ids(m["matches"]), ids(m["weak_hits"])...)
	if !strings.Contains(strings.Join(got, ","), "wiki:chrono") || !strings.Contains(strings.Join(got, ","), "lts:energy") {
		t.Fatalf("related ids %v", got)
	}

	// concepts from the agent replace the LLM expansion; every match names its concept
	m, _, isErr = call(t, cs, "related_problems", map[string]any{"idea": "warp drive",
		"concepts": []string{"chronology protection closed timelike curves", "negative energy density"}})
	if isErr || m["expander"] != "concepts" || len(list2(m["concepts"])) != 2 {
		t.Fatalf("related_problems with concepts: %v", m)
	}
	whyOK := false
	for _, p := range append(list(m["matches"]), list(m["weak_hits"])...) {
		if p["id"] == "wiki:chrono" && p["matched_concept"] == "chronology protection closed timelike curves" && len(list(p["why"])) > 0 {
			whyOK = true
		}
	}
	if !whyOK {
		t.Fatalf("concept explanation missing: %v", m)
	}

	m, _, isErr = call(t, cs, "recent_developments", map[string]any{"topic": "warp drive", "since": "30d"})
	if isErr || strings.Join(ids(m["items"]), ",") != "arxiv:1" {
		t.Fatalf("recent topic: %v", m)
	}
	m, _, _ = call(t, cs, "recent_developments", map[string]any{"field": "ai", "since": "7d"})
	if strings.Join(ids(m["items"]), ",") != "arxiv:2" {
		t.Fatalf("recent field: %v", m)
	}
	if _, _, isErr := call(t, cs, "recent_developments", map[string]any{"since": "yesterday"}); !isErr {
		t.Fatal("bad since accepted")
	}

	m, _, isErr = call(t, cs, "problem_graph", map[string]any{"id": "wiki:chrono", "depth": 1})
	if isErr || len(list(m["nodes"])) != 2 {
		t.Fatalf("graph: %v", m)
	}

	if _, _, isErr := call(t, cs, "watchlist", map[string]any{"action": "add", "id": "nope"}); !isErr {
		t.Fatal("watching an unknown problem")
	}
	call(t, cs, "watchlist", map[string]any{"action": "add", "id": "wiki:chrono"})
	call(t, cs, "watchlist", map[string]any{"action": "note", "id": "wiki:chrono", "note": "read Hawking 1992"})
	m, _, _ = call(t, cs, "watchlist", nil)
	w := list(m["watchlist"])
	if len(w) != 1 || w[0]["id"] != "wiki:chrono" || w[0]["notes"].(float64) != 1 {
		t.Fatalf("watchlist: %v", m)
	}
	m, _, _ = call(t, cs, "get_problem", map[string]any{"id": "wiki:chrono"})
	if !strings.Contains(asJSON(m["notes"]), "Hawking") || m["watched"] != true {
		t.Fatalf("note not visible: %v", m)
	}
	call(t, cs, "watchlist", map[string]any{"action": "remove", "id": "wiki:chrono"})
	m, _, _ = call(t, cs, "watchlist", map[string]any{"action": "list"})
	if len(list(m["watchlist"])) != 0 {
		t.Fatalf("not removed: %v", m)
	}
	if _, _, isErr := call(t, cs, "watchlist", map[string]any{"action": "explode"}); !isErr {
		t.Fatal("unknown action accepted")
	}
}

func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
