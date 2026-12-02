# Handoff F – LLM backends, idea → problems, paper open questions, MCP

## Done
- internal/llm: `Backend` (Complete with system/prompt/JSON/schema/max tokens, per-request timeout + context),
  Ollama (`/api/chat`, think off, JSON schema), OpenAI-compatible (`/v1/chat/completions`, optional key from
  `$LACUNA_LLM_API_KEY`, model auto-detect), opencode CLI (child process, `--agent plan`, empty temp dir, killed on the
  first tool event), `Cached` (user DB `llm_cache`), config prefs → env → flags, `Expander` (idea → sub-queries),
  `TextLLM` adapter for catalog.LLM. Fixture tests for all three + live tests (`LACUNA_LLM_LIVE=<spec>`).
- `lacuna llm status|set|test|expand`; `--llm/--llm-url/--llm-timeout` on `crawl` and `mcp`; `serve` and `mcp` use the
  saved/env backend as idea expander.
- internal/idea: hybrid retrieval (FTS5 OR-query BM25 + embeddings, RRF, cosine for text-only hits), `idea.Index`,
  `idea.FTS`; eval set (27 ideas) + cached expansions; numbers in docs/llm.md (hit@10 0.56 → 0.59 hybrid → 0.96
  hybrid + opencode free model).
- internal/paperq: open questions from arXiv HTML sections + abstract via LLM, grounded evidence quote, paper license,
  dedupe vs catalog, bounded papers/budget, heuristic fallback. `crawl --catalog --extractor llm --llm-max-papers N
  --llm-budget D`. Daily step in snapshot.yml via scripts/paper-questions.sh (Ollama + qwen3:1.7b on the runner);
  first real run https://github.com/tobiasbarthold/lacuna/actions/runs/46935452736 (green, 40 papers via LLM in
  15 min 17 s, 92 LLM + 122 heuristic questions, +88 catalog problems).
- internal/mcpserver + `lacuna mcp` (go-sdk v1.9.0, stdio): 6 tools over the server's JSON API in-process; in-process
  tests, stdio test with the test binary (always), stdio test with the built binary on real data (env-gated). docs/mcp.md.
- internal/server: `GET /api/developments` (topic/field/since/kind; FTS + embeddings fused); idea handler uses hybrid.

## Shared-code changes (backward compatible)
- go.mod: github.com/modelcontextprotocol/go-sdk v1.9.0 (+ jsonschema-go, uritemplate, segmentio/encoding, x/oauth2,
  x/time) – added through a local file GOPROXY; every new go.sum line was checked against sum.golang.org.
- internal/idea/idea.go: `Searcher.Lexical`, `Rank`; without Lexical the old behaviour is unchanged.
- internal/server: search.go (hybrid idea search), data.go (unused `problemSearch` removed), server.go (route),
  developments.go (new).
- cmd/lacuna: catalog.go (`newPaperQuestions` hook, args), crawl.go (LLM flags), simple.go (mcp stub removed),
  main_test.go (stub check removed), llm.go/mcp.go (new).
- .github/workflows/snapshot.yml: catalog crawl no longer runs paper-questions; new step "paper open questions"
  (continue-on-error) + `llm_papers` input; job summary includes the questions.
- docs/architecture.md: pipeline step, package lines.

## Remaining / ideas
- README: MCP setup section should link/copy docs/mcp.md (README is owned by the docs package).
- The UI could offer the LLM choice (prefs `llm`, `llm_url` are already read by serve at start; a restart applies them).
- Paper questions: if the HTML has no matching sections, only the abstract is used; PDF parsing is not attempted.

## Gotchas
- opencode free models refuse any modified config (custom agent or permissions → `FreeUsageLimitError`): use stock agents.
- qwen3:0.6b copies the prompt's worked example; use ≥ 4B for idea expansion.
- Loopback from fresh Go binaries to Ollama (127.0.0.1:11434) is not blocked by LuLu (tested); outbound internet is.
- go-sdk validates required tool arguments before the handler runs (error text "missing properties").
