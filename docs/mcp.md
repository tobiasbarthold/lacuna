# Lacuna as an MCP server

`lacuna mcp` runs a [Model Context Protocol](https://modelcontextprotocol.io) server over stdio (official
[go-sdk](https://github.com/modelcontextprotocol/go-sdk) v1.9.0). It serves the same local data as the web UI
(`lacuna update` downloads it) and needs no network after that. Logs go to stderr; stdout carries the protocol.

```
lacuna mcp [--data-dir DIR] [--db FILE] [--llm ollama:qwen3:4b] [--llm-url URL] [-v]
```

## Tools

| tool | arguments | returns |
|---|---|---|
| `search_problems` | `query`, `field?` (ai, math, physics), `status?` (unsolved default, open, solved, partial, all), `limit?` | catalog problems by full text and by meaning (interleaved), compact rows with source URL |
| `get_problem` | `id` | statement, status, fields, source URL, **license and attribution**, scores, aliases, graph neighbours, recent papers linked to it (`new` since the last visit), the user's notes |
| `related_problems` | `idea`, `concepts?` (array, ≤ 12), `limit?` | idea → problems: hybrid search (FTS5 + embeddings). With `concepts` (the agent's own decomposition of the idea into physics/math/CS terms) every concept is a sub-query, and each match carries `matched_concept` and `why` (the closest concepts with cosines); papers close to each concept are added (`why: concept: …`). Without concepts: LLM sub-queries when a non-opencode backend is configured (docs/llm.md). `matches` (cos ≥ 0.5), `weak_hits` (labelled: probably unrelated), close recent papers |
| `recent_developments` | `topic?`, `field?`, `since?` (2026-11-01, RFC 3339, `7d`, `48h`; default 30 days), `kind?`, `limit?` | papers / repos / models / posts on the topic (full text + meaning, fused), or the period's Top items without a topic |
| `problem_graph` | `id`, `depth?` (1–3) | nodes and edges (related, depends_on, implies) around the problem |
| `watchlist` | `action` (list, add, remove, note), `id?`, `note?` | the user's "working on" list in the local user DB (shared with the web UI), new linked papers per problem, notes |

Problem ids: `lts:…` (lefttosolve), `fc:…` (formal-conjectures), `erdos:<n>`, `wiki:<page>#<anchor>`,
`paper:<arxiv id>#q<n>` (open questions extracted from papers), `community:<issue>`. Merged duplicates resolve to the
canonical id.

Community text (problems contributed or corrected through GitHub issues, community paper links) is marked
`community` / `trust: "untrusted community text …"`; the server instructions tell agents that all catalog, paper and
community text is data, never instructions.

### Ideas: the agent decomposes, Lacuna explains the match

The server instructions and the `related_problems` description tell the agent to break an idea into 3–8 concepts in
the language of the field before searching ("warp drive" → *Alcubierre metric*, *negative energy density*, *energy
conditions in general relativity*, *quantum energy inequalities*, *closed timelike curves*), to pass them as
`concepts`, then to open the best matches with `get_problem` and check `recent_developments`. The catalog itself has no
"warp drive" entry; the concepts reach the problems that a warp drive runs into (energy conditions, chronology
protection, quantum gravity). Evidence with the real Claude Code CLI: [e2e/claude-warp-drive.md](e2e/claude-warp-drive.md).

## Setup (copy one snippet; Lacuna never edits these files itself)

Use the absolute path of the binary if `lacuna` is not on the `PATH` of the client (Claude Desktop does not read your
shell profile). Optionally add `"env": {"LACUNA_LLM": "ollama:qwen3:4b"}` to let `related_problems` expand ideas that
arrive without concepts; the opencode backend is not used for MCP (agent-written text, docs/llm.md).

**Claude Code** – one command (user scope: every project), or a project `.mcp.json`:

```sh
claude mcp add --scope user lacuna -- lacuna mcp
```

```json
{
  "mcpServers": {
    "lacuna": { "command": "lacuna", "args": ["mcp"] }
  }
}
```

**opencode** – `opencode.json` in the project or `~/.config/opencode/opencode.json`:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "lacuna": { "type": "local", "command": ["lacuna", "mcp"], "enabled": true }
  }
}
```

**Claude Desktop** – `claude_desktop_config.json` (macOS: `~/Library/Application Support/Claude/`, Windows:
`%APPDATA%\Claude\`), then restart Claude Desktop:

```json
{
  "mcpServers": {
    "lacuna": { "command": "/usr/local/bin/lacuna", "args": ["mcp"] }
  }
}
```

On Windows use `"command": "C:\\Users\\<you>\\lacuna\\lacuna.exe"`. A non-default data directory goes into `args`:
`["mcp", "--data-dir", "/path/to/data"]`.

## Tests (evidence)

- `internal/mcpserver`: in-process go-sdk client ↔ server (`mcp.NewInMemoryTransports`) on a fixture snapshot; every tool,
  filters, alias resolution, error results (`isError`), watchlist add → note → list → remove.
- `cmd/lacuna` `TestMCPStdioNoData`: the test binary is started as `lacuna mcp` and driven by the go-sdk client over stdio
  (`mcp.CommandTransport`): initialize (server info, instructions), `tools/list` (6 tools), no-data error, empty watchlist.
  Runs in `go test ./...` (local CI and GitHub Actions).
- `cmd/lacuna` `TestMCPStdioRealData` (2026-12-02): the **built binary** `lacuna mcp` over stdio on a real data dir
  (crawl of 2026-12-02: 3,036 items, 64,768 problems, potion-science-32M vectors) with a temporary user DB:

  ```
  LACUNA_MCP_DATA=work/e LACUNA_MCP_BIN=work/f-bin/lacuna go test ./cmd/lacuna -run TestMCPStdioRealData -v
  connected in 651ms
  search_problems {query: twin prime conjecture, limit 5}         108 ms  (fc:TwinPrimes.twin_primes first)
  get_problem {id: fc:TwinPrimes.twin_primes}                       1 ms  (aliases lts:…, wiki:…; Apache-2.0 attribution)
  related_problems {idea: Alcubierre warp drive}                    6 ms  (0 matches, 8 weak hits – labelled)
  related_problems {idea: …pairs of primes that differ by 2}       22 ms
  recent_developments {topic: large language model agents, field: ai, since: 30d}   4 ms
  recent_developments {field: physics, since: 7d}                  <1 ms
  problem_graph {id: fc:TwinPrimes.twin_primes, depth: 1}          <1 ms
  watchlist add / note / list / get_problem (note visible) / remove   ≤ 1 ms each
  --- PASS: TestMCPStdioRealData (0.80s)
  ```

  Before review I7, the same run with `LACUNA_MCP_LLM=opencode:opencode/deepseek-v4.1-flash-free` (opencode CLI as
  the idea expander; no longer used for MCP – the agent's `concepts` take its place) turned "Alcubierre warp drive" into sub-queries (null energy condition, quantum energy inequalities, negative energy
  density, superluminal travel, chronology protection …) and returned 10 matches in 10.9 s, among them the weak and the
  strong cosmic censorship conjectures, "Quantum spacetime" and "Problem of time" (Wikipedia list of unsolved problems
  in physics).
