package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMain lets tests start this test binary as `lacuna mcp` (a real stdio MCP server process).
func TestMain(m *testing.M) {
	if os.Getenv("LACUNA_TEST_RUN_MAIN") == "1" {
		os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// mcpClient starts `lacuna mcp` as a child process (the test binary itself, or $LACUNA_MCP_BIN)
// and connects the go-sdk client over stdio (CommandTransport).
func mcpClient(t *testing.T, bin string, args ...string) *mcp.ClientSession {
	t.Helper()
	var cmd *exec.Cmd
	llmEnv := "LACUNA_LLM=none"
	if spec := os.Getenv("LACUNA_MCP_LLM"); spec != "" { // e.g. opencode:opencode/deepseek-v4.1-flash-free
		llmEnv = "LACUNA_LLM=" + spec
	}
	if bin == "" {
		cmd = exec.Command(os.Args[0], append([]string{"mcp"}, args...)...)
		cmd.Env = append(os.Environ(), "LACUNA_TEST_RUN_MAIN=1", llmEnv)
	} else {
		cmd = exec.Command(bin, append([]string{"mcp"}, args...)...)
		cmd.Env = append(os.Environ(), llmEnv)
	}
	cmd.Stderr = os.Stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "lacuna-test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func callText(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String(), res.IsError
}

func TestMCPStdioNoData(t *testing.T) {
	cs := mcpClient(t, "", "--data-dir", t.TempDir())
	ctx := context.Background()
	if r := cs.InitializeResult(); r.ServerInfo.Name != "lacuna" || !strings.Contains(r.Instructions, "related_problems") {
		t.Fatalf("initialize: %+v", r.ServerInfo)
	}
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	sort.Strings(names)
	want := "get_problem,problem_graph,recent_developments,related_problems,search_problems,watchlist"
	if strings.Join(names, ",") != want {
		t.Fatalf("tools %v", names)
	}
	text, isErr := callText(t, cs, "search_problems", map[string]any{"query": "twin primes"})
	if !isErr || !strings.Contains(text, "lacuna update") {
		t.Fatalf("no-data search: %v %q", isErr, text)
	}
	text, isErr = callText(t, cs, "watchlist", nil)
	if isErr || !strings.Contains(text, `"watchlist"`) {
		t.Fatalf("empty watchlist: %v %q", isErr, text)
	}
}

// TestMCPStdioRealData runs every tool against a real data dir (snapshot + embedding model):
//
//	LACUNA_MCP_DATA=<data dir> [LACUNA_MCP_BIN=<built lacuna>] go test ./cmd/lacuna -run TestMCPStdioRealData -v
//
// The watchlist is exercised in a copy-free way: a temporary user DB is used (--data-dir points at
// a temp dir that links the snapshot and the model).
func TestMCPStdioRealData(t *testing.T) {
	src := os.Getenv("LACUNA_MCP_DATA")
	if src == "" {
		t.Skip("set LACUNA_MCP_DATA=<data dir with data/lacuna.db and models/>")
	}
	dir := t.TempDir()
	for _, sub := range []string{"data", "models"} {
		if err := os.Symlink(filepath.Join(src, sub), filepath.Join(dir, sub)); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	cs := mcpClient(t, os.Getenv("LACUNA_MCP_BIN"), "--data-dir", dir)
	t.Logf("connected in %v", time.Since(start).Round(time.Millisecond))
	check := func(name string, args map[string]any, wants ...string) string {
		t.Helper()
		start := time.Now()
		text, isErr := callText(t, cs, name, args)
		if isErr {
			t.Fatalf("%s: tool error %q", name, text)
		}
		for _, w := range wants {
			if !strings.Contains(text, w) {
				t.Fatalf("%s: %q missing in %.600s", name, w, text)
			}
		}
		t.Logf("%s %v (%v, %d bytes): %.400s", name, args, time.Since(start).Round(time.Millisecond), len(text), text)
		return text
	}
	check("search_problems", map[string]any{"query": "twin prime conjecture", "limit": 5}, "fc:TwinPrimes.twin_primes")
	check("get_problem", map[string]any{"id": "fc:TwinPrimes.twin_primes"}, `"statement"`, `"license"`, `"neighbours"`)
	rel := check("related_problems", map[string]any{"idea": "Alcubierre warp drive"}, `"idea": "Alcubierre warp drive"`)
	var r map[string]any
	_ = json.Unmarshal([]byte(rel), &r)
	t.Logf("related_problems: expander %v, queries %v, %d matches, %d weak", r["expander"], r["queries"], len(asList(r["matches"])), len(asList(r["weak_hits"])))
	for _, m := range asList(r["matches"]) {
		mm, _ := m.(map[string]any)
		t.Logf("  match %v %.2f %v", mm["id"], mm["similarity"], mm["title"])
	}
	check("related_problems", map[string]any{"idea": "are there infinitely many pairs of primes that differ by 2", "limit": 5}, `"matches"`)
	check("recent_developments", map[string]any{"topic": "large language model agents", "field": "ai", "since": "30d", "limit": 5}, `"items"`, `"kind"`)
	check("recent_developments", map[string]any{"field": "physics", "since": "7d", "limit": 3}, `"items"`)
	check("problem_graph", map[string]any{"id": "fc:TwinPrimes.twin_primes", "depth": 1}, `"nodes"`, `"edges"`)
	check("watchlist", map[string]any{"action": "add", "id": "fc:TwinPrimes.twin_primes"}, `"watched": true`)
	check("watchlist", map[string]any{"action": "note", "id": "fc:TwinPrimes.twin_primes", "note": "try the Maynard sieve"}, `"ok"`)
	check("watchlist", map[string]any{"action": "list"}, "fc:TwinPrimes.twin_primes", `"notes": 1`)
	check("get_problem", map[string]any{"id": "fc:TwinPrimes.twin_primes"}, "try the Maynard sieve")
	check("watchlist", map[string]any{"action": "remove", "id": "fc:TwinPrimes.twin_primes"}, `"watched": false`)
	if text, isErr := callText(t, cs, "get_problem", map[string]any{"id": "nope:1"}); !isErr {
		t.Fatalf("unknown id: %q", text)
	}
}

func asList(v any) []any { a, _ := v.([]any); return a }
