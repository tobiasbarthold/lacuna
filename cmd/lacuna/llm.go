package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/catalog"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/idea"
	"github.com/tobiasbarthold/lacuna/internal/llm"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/paperq"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func init() {
	register("llm", "optional LLM backend: status, set, test, expand (Ollama, OpenAI-compatible, opencode CLI)", runLLM)
	newExpander = func(dataDir string) (idea.Expander, error) {
		b, err := openLLM(context.Background(), dataDir, llmFlags{})
		if err != nil || b == nil {
			return nil, err
		}
		return &llmExpander{b}, nil
	}
	newPaperQuestions = paperQuestionsLLM
}

// llmFlags are the LLM flags shared by commands that can use a backend.
type llmFlags struct {
	spec, url string
	timeout   time.Duration
}

func addLLMFlags(fs *flag.FlagSet) *llmFlags {
	f := &llmFlags{}
	fs.StringVar(&f.spec, "llm", "", "LLM backend: ollama[:model], openai[:model], opencode[:model] or none (default: $LACUNA_LLM, then the saved choice)")
	fs.StringVar(&f.url, "llm-url", "", "LLM base URL (default: $LACUNA_LLM_URL; ollama http://127.0.0.1:11434, openai http://127.0.0.1:8080/v1)")
	fs.DurationVar(&f.timeout, "llm-timeout", 0, "per-request LLM timeout (default 2m)")
	return f
}

// llmConfig resolves the backend: saved prefs (user DB), then environment, then flags.
func llmConfig(ctx context.Context, dataDir string, f llmFlags) (llm.Config, error) {
	var c llm.Config
	if dataDir != "" {
		if _, err := os.Stat(paths.UserDB(dataDir)); err == nil {
			if st, err := store.Open(ctx, paths.UserDB(dataDir)); err == nil {
				c, err = llm.FromPrefs(ctx, st.DB)
				st.Close()
				if err != nil {
					return c, err
				}
			}
		}
	}
	c, err := llm.FromEnv(c, nil)
	if err != nil {
		return c, err
	}
	if f.spec != "" {
		p, err := llm.ParseSpec(f.spec)
		if err != nil {
			return c, err
		}
		if p.Kind != c.Kind {
			c.URL = ""
		}
		c.Kind, c.Model = p.Kind, p.Model
	}
	if f.url != "" {
		c.URL = f.url
	}
	if f.timeout > 0 {
		c.Timeout = f.timeout
	}
	return c, nil
}

// openLLM returns the configured backend wrapped with the user DB's llm_cache, or nil when
// no backend is configured.
func openLLM(ctx context.Context, dataDir string, f llmFlags) (llm.Backend, error) {
	c, err := llmConfig(ctx, dataDir, f)
	if err != nil || !c.Enabled() {
		return nil, err
	}
	b, err := llm.New(c)
	if err != nil {
		return nil, err
	}
	if dataDir == "" {
		return b, nil
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return b, nil
	}
	st, err := store.Open(ctx, paths.UserDB(dataDir))
	if err != nil {
		return b, nil // caching is optional
	}
	return &llm.Cached{Backend: b, DB: st.DB}, nil // kept open for the process lifetime
}

func runLLM(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	sub := "status"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := newFlagSet("llm "+sub, stderr, "status|set SPEC|test PROMPT|expand IDEA [flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna)")
	lf := addLLMFlags(fs)
	noCache := fs.Bool("no-cache", false, "bypass the llm_cache table")
	if err := fs.Parse(args); err != nil {
		return errUsage
	}
	dir, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	rest := strings.TrimSpace(strings.Join(fs.Args(), " "))
	switch sub {
	case "status":
		c, err := llmConfig(ctx, dir, *lf)
		if err != nil {
			return err
		}
		if !c.Enabled() {
			fmt.Fprintln(stdout, "LLM backend: none (Lacuna works fully without one). Choose one with: lacuna llm set ollama:qwen3:4b")
			return nil
		}
		fmt.Fprintf(stdout, "LLM backend: %s", c.Spec())
		if c.URL != "" {
			fmt.Fprintf(stdout, " at %s", c.URL)
		}
		fmt.Fprintln(stdout)
		b, err := llm.New(c)
		if err != nil {
			return err
		}
		type lister interface {
			Models(context.Context) ([]string, error)
		}
		if l, ok := b.(lister); ok {
			ms, err := l.Models(ctx)
			if err != nil {
				return fmt.Errorf("backend not reachable: %w", err)
			}
			fmt.Fprintf(stdout, "models: %s\n", strings.Join(ms, ", "))
		}
		return nil
	case "set":
		c, err := llm.ParseSpec(rest)
		if err != nil {
			return err
		}
		c.URL = lf.url
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		st, err := store.Open(ctx, paths.UserDB(dir))
		if err != nil {
			return err
		}
		defer st.Close()
		if err := llm.SavePrefs(ctx, st.DB, c); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "saved LLM backend: %s\n", c.Spec())
		return nil
	case "test", "expand":
		if rest == "" {
			fs.Usage()
			return errUsage
		}
		var b llm.Backend
		if *noCache {
			c, err := llmConfig(ctx, dir, *lf)
			if err != nil {
				return err
			}
			if b, err = llm.New(c); err != nil {
				return err
			}
		} else if b, err = openLLM(ctx, dir, *lf); err != nil {
			return err
		}
		if b == nil {
			return llm.ErrNoBackend
		}
		start := time.Now()
		if sub == "test" {
			out, err := b.Complete(ctx, llm.Request{Prompt: rest})
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, out)
		} else {
			qs, err := (&llm.Expander{B: b}).Expand(ctx, rest)
			if err != nil {
				return err
			}
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			enc.Encode(map[string]any{"idea": rest, "backend": b.Name(), "queries": qs})
		}
		fmt.Fprintf(stderr, "%s in %v\n", b.Name(), time.Since(start).Round(time.Millisecond))
		return nil
	}
	fs.Usage()
	return errUsage
}

// paperQuestionsLLM builds the LLM paper-question source for `crawl --catalog --extractor llm`.
func paperQuestionsLLM(ctx context.Context, st *store.Store, a catalogCrawlArgs, client *httpx.Client) (catalog.Source, error) {
	b, err := openLLM(ctx, a.dataDir, a.llm)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, fmt.Errorf("--extractor llm: %w", llm.ErrNoBackend)
	}
	done, err := processedPapers(ctx, st)
	if err != nil {
		return nil, err
	}
	papers := catalog.StorePapers(st, time.Now().UTC())
	items := func(ctx context.Context) ([]model.Item, error) {
		its, err := papers(ctx)
		if err != nil {
			return nil, err
		}
		out := its[:0]
		for _, it := range its {
			if !done[it.ID] {
				out = append(out, it)
			}
		}
		return out, nil
	}
	src := paperq.New(items, paperq.Options{
		LLM: b, HTTP: client, MaxLLM: a.maxLLM, Budget: a.llmBudget, Logf: a.logf,
		Existing: func(ctx context.Context) ([]string, error) { return problemTitles(ctx, st) },
	})
	return src, nil
}

// processedPapers returns the papers that already have LLM-extracted questions.
func processedPapers(ctx context.Context, st *store.Store) (map[string]bool, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT DISTINCT json_extract(meta, '$.paper_id') FROM problems
		WHERE source = ? AND json_extract(meta, '$.extractor') != 'heuristic'`, catalog.PaperQuestionsName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id *string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != nil {
			out[*id] = true
		}
	}
	return out, rows.Err()
}

// problemTitles returns the titles of all catalog problems except paper questions (dedupe).
func problemTitles(ctx context.Context, st *store.Store) ([]string, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT title FROM problems WHERE source != ?`, catalog.PaperQuestionsName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// llmExpander is the idea expander of serve and mcp.
type llmExpander struct{ b llm.Backend }

func (x *llmExpander) Name() string { return x.b.Name() }
func (x *llmExpander) Expand(ctx context.Context, idea string) ([]string, error) {
	return (&llm.Expander{B: x.b}).Expand(ctx, idea)
}
