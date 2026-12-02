# Lacuna – Architecture

Lacuna is a local-first, serverless information tool for independent researchers and AI agents in **AI, mathematics and physics**:
a ranked feed of new developments plus a catalog of open problems, linked to each other. Everyone who installs it gets the same data,
built daily by GitHub Actions in the public repo and published as a release asset. There is no Lacuna server.

UI and docs are in English (global audience). Code license Apache-2.0; data keeps its source license (see DATA_SOURCES.md).

## Big picture

```
GitHub Actions (daily, public repo = free)
  lacuna update     → previous release snapshot (the pipeline is incremental from it)
  lacuna crawl      → feed items + problems into SQLite (incremental)
  lacuna crawl --catalog --sources paper-questions --extractor llm
                    → open questions from ≤ 40 new AI/physics papers (Ollama + qwen3:1.7b on the runner, docs/llm.md)
  lacuna contrib import → accepted community contributions (contrib/) into the catalog/graph
  lacuna link --embed-only → Go embeddings for new rows (potion-science-32M, int8; the query space)
  specter_link.py   → SPECTER2 vectors for new/changed rows (Python, CPU; Actions cache, never in the
                      snapshot) → kNN file: paper→problem by SPECTER2, problem↔problem by the
                      potion+SPECTER2 ensemble (pipeline/embed/, docs/embeddings.md §4)
  lacuna link --knn → paper↔problem and problem↔problem edges from the kNN file (measured
                      thresholds), exact/source edges, PageRank, momentum (docs/embeddings.md)
  lacuna rank       → feature extraction + LightGBM inference (Go) + problem ranking
  lacuna contrib votes → issue reactions → `votes` scores
  lacuna snapshot build → lacuna.db.zst + manifest.json (+ daily delta) → release "data-latest" (docs/snapshot.md)

User machine
  lacuna update     → download manifest, fetch full snapshot or deltas, verify sha256
  lacuna serve      → web UI on http://127.0.0.1:<port>, opens browser
  lacuna llm set …  → optional LLM backend (Ollama, OpenAI-compatible, opencode CLI) for idea expansion
  lacuna mcp        → stdio MCP server for agents (Claude Code, opencode, Claude Desktop …)
  lacuna crawl      → optional: build data locally without the release
  Lacuna desktop (Wails) → same UI in a native window, in-process (separate module desktop/, CGO on macOS/Linux)
```

## Repo layout

```
cmd/lacuna/          CLI entry: serve, mcp, crawl, link, rank, update, snapshot, version
internal/model/      domain types (Item, Problem, Edge, Signal, Source, License)
internal/store/      SQLite via modernc.org/sqlite (CGO-free), migrations, FTS5 search, queries
internal/httpx/      shared HTTP client: User-Agent "lacuna/<version> (+https://github.com/tobiasbarthold/lacuna)",
                     per-host rate limit, retries with backoff, robots.txt respect, on-disk response cache
internal/feed/       feed Source interface + one file per source + dedupe/merge
internal/catalog/    open-problem sources + dedupe/merge
internal/embed/      pure-Go encoder for docs and queries (static/model2vec-style; SPECTER2 only on the runner for edges; docs/embeddings.md),
                     vector storage (float16/int8 blobs), brute-force cosine top-k
internal/link/       linking + graph + PageRank + "movement" (new papers per problem)
internal/rank/       features, baselines, LightGBM inference (github.com/dmitryikh/leaves), problem ranking
internal/llm/        Backend interface: ollama, openai-compatible, opencode CLI; llm_cache, prefs/env config; idea expander (docs/llm.md)
internal/paperq/     open questions from new AI/physics papers: arXiv HTML sections + LLM → paper:<arxiv>#q<n> (daily on Actions)
internal/snapshot/   build/verify/download, full + delta, zstd (klauspost/compress)
internal/server/     JSON API + embedded static UI (web/)
internal/idea/       idea → problems: hybrid FTS5 + embedding search (RRF), optional Expander (LLM sub-queries), weak hits (cos < 0.5) labelled
internal/mcpserver/  MCP tools via github.com/modelcontextprotocol/go-sdk over the server's JSON API, in-process (docs/mcp.md)
internal/contrib/    issue-form parsing, validation, dedupe, reactions→votes, GitHub device flow
web/                 UI: no build step (vanilla ES modules + CSS), embedded with go:embed
desktop/             Wails v2 app wrapping the same server/UI (own go.mod with replace ../; CGO allowed here only)
pipeline/            Python: embeddings, backtest, LightGBM training, decision-model eval (requirements.txt pinned)
contrib/             accepted community contributions as JSON files (problems, links, corrections)
.github/             workflows (ci, release, snapshot, contrib-bot), ISSUE_TEMPLATE forms
scripts/ci.sh        local CI: go vet, go test, go test -race, cross builds, pipeline tests
```

## Data model (SQLite)

- `items` – feed entries: id (canonical key, e.g. `arxiv:2612.00059`, `gh:owner/repo`, `hf:model/id`, `url:<sha1>`),
  kind (paper|repo|model|post|article|question), title, summary, url, published_at, fields (ai|math|physics, multi),
  tags, source_ids (all sources that reported it), license, raw signals JSON.
- `item_sources` – (item_id, source, source_ref, seen_at) – one row per source occurrence (cross-source count is a feature).
- `signals` – time series: (item_id, name, value, observed_at), e.g. hn_points, gh_stars, hf_likes, hf_downloads, hf_upvotes, citations.
- `problems` – id (`lts:<id>`, `fc:<lean name>`, `erdos:<n>`, `wiki:<page>#<anchor>`, `paper:<arxiv>#q<n>`), title, statement,
  field(s), status (open|solved|partial|unknown), source, source_url, license, attribution, prize, difficulty, lean_name, meta JSON.
- `problem_aliases` – merged duplicates → canonical id.
- `edges` – (src, dst, type: related|depends_on|implies|mentions|addresses, weight, origin: embed|llm|citation|community|source).
- `vectors` – (owner_kind, owner_id, model, dim, blob).
- `scores` – (owner_kind, owner_id, scorer, value, computed_at) – global ranking outputs shipped in the snapshot.
  Items (`lacuna rank`): `raw` (kind-specific: LightGBM score for papers, signals formula otherwise), `impact`
  (comparable percentile in (0, 1) within kind × field, trailing 30 days), `top` (Top view). Problems: `problem_score`,
  `fame`, `momentum`, `centrality`, `tractability`, `momentum_90d`, `pageviews_30d` (`lacuna rank`), `pagerank`,
  `momentum_7d`, `momentum_30d` (`lacuna link`). New = `items.published_at` (feed date). Details: docs/ranking.md §9.
- local-only tables (never in snapshot): `watchlist`, `notes`, `prefs`, `feedback` (star/hide), `llm_cache`.
- `meta` – snapshot version, build time, model versions.

Snapshot DB = everything except local-only tables; the user DB attaches the snapshot read-only and keeps local tables separately
(`~/.lacuna/user.db`, snapshot in `~/.lacuna/data/`; respect XDG / %APPDATA%). In the snapshot file the local-only tables
exist but are empty (identical schema for downloaded and locally crawled databases). Format, deltas, content hash,
the daily workflow and the contribution bot: docs/snapshot.md.

## Ranking

Goal: predict future impact without user votes. Labels from history (OpenAlex citations after 12 months as within-field percentile;
GitHub stars after 6 months; HF downloads). Day-1 features: source signals (normalized per source and age), cross-source count,
doc embedding, novelty (distance to nearest prior work), topic-cluster growth, has-code, category. No author-fame features.
Baselines: recency-only, signals-only. Model: LightGBM (lambdarank) trained in Python, exported as text model, inferred in Go via leaves.
Gate: NDCG@50 on a time-held-out year beats both baselines with non-overlapping 95 % bootstrap CIs. Open decision models
(Jev-like, e.g. Nimble 9B) are evaluated as extra features and only kept if they significantly improve NDCG and fit < 2 h/day on a
4-CPU/16 GB runner. Views: Top = predicted impact × time decay; New = recency; For you = local re-rank (embeddings + star/hide).
Problems: fame (Wikipedia pageviews, citations, prize), momentum (new linked papers), centrality (PageRank), tractability
(partial results, Lean statement, difficulty). Results and numbers: docs/ranking.md.
`lacuna rank` (internal/rank) runs after `lacuna link`: paper features from the store exactly as pipeline/features.py
(parity-tested), leaves inference, a per-kind scorer registry (signals-only formula, or a drop-in LightGBM model in
internal/rank/model/kinds/<kind>/), impact percentiles, Top = −ln(1 − impact) · 2^(−age/3 d), Wikipedia pageviews
(the only network access, `--offline` skips it) and the problem score. All time dependence uses the DB's reference
time (latest crawl sighting), so the same DB gives the same scores.

## Desktop app (`desktop/`)

A separate Go module (`github.com/tobiasbarthold/lacuna/desktop`, `replace … => ../`) so the CLI stays CGO-free; Go's
`internal/` rule allows the import because the module path lies under the root module's path. Wails v2.17.1:

- **No port, same server.** `server.New` runs in-process and is the webview's `AssetServer.Handler`; the webview
  (WKWebView on macOS, WebView2 on Windows, WebKitGTK 4.1 on Linux) loads `wails://wails/` (`http://wails.localhost/`
  on Windows). The wrapper (`desktop/app.go`) sets `Host: wails.localhost` so the server's loopback/DNS-rebinding check
  passes (nothing outside the process can reach the handler); POSTs carry the webview origin, which the server's
  same-origin check accepts. Wails injects its runtime into `index.html`; the wrapper adds `/desktop.js`.
- **`desktop.js`** (desktop only, the shared UI is unchanged): external links and `window.open` → system browser
  (`runtime.BrowserOpenURL`); export links (`<a download>` to `/api/export`) → `POST /desktop/save` → native save
  dialog (webviews do not download); an *Update data* button in the sidebar → `POST /desktop/update`.
- **Data dir** = the CLI's (`paths.DataDir`: `--data-dir`, `$LACUNA_DATA_DIR`, XDG, `%APPDATA%`, `~/.lacuna`).
  The LLM idea expander is configured exactly like `lacuna serve` (saved prefs, then environment).
- **Updates:** first start without data → dialog → `snapshot.Update` + embedding model; later, *Update on start*
  (default on, `<data-dir>/desktop.json`) when the snapshot file is older than 20 h; menu *Data → Update data now*.
  `BeforeSwap` closes the server (Windows cannot rename open files), `AfterSwap` reopens it; requests in between get
  a 503 page. `--offline` disables all downloads (used for local screenshots).
- Menu: app/edit/window menus on macOS, File → Quit elsewhere; Data (update, update on start, open data folder),
  View (reload, full screen), Help (repo, DATA_SOURCES.md, MCP docs, issue forms). Single-instance lock, log in
  `<data-dir>/desktop.log`.
- Build: `bash desktop/build.sh [-platform …] [-tags webkit2_41]` → `wails build -skipbindings -trimpath` with the
  version ldflag; icon `desktop/build/appicon.png` (Wails derives `.icns`/`.ico`), `desktop/build/darwin/Info.plist`
  (bundle id `io.github.tobiasbarthold.lacuna`, macOS 13+), Linux `.desktop` entry + `install.sh`.
- Tests: `desktop/app_test.go` drives the handler without a webview (host rewrite, injection, CSP kept, save/update
  endpoints, 503 during a swap, settings). `scripts/ci.sh` runs them on macOS and on Linux with WebKitGTK headers.

## Releases (`.github/workflows/release.yml`)

On a `v*` tag (or `workflow_dispatch` with a tag → pre-release at that commit), all on free standard runners:

| job | runner | output |
|---|---|---|
| `cli` | ubuntu-latest | `go test`, then `lacuna_<os>_<arch>.tar.gz` / `.zip` for darwin arm64+amd64, linux amd64+arm64, windows amd64 (CGO_ENABLED=0, `-trimpath -s -w`, version + commit ldflags; with LICENSE, README, DATA_SOURCES) |
| `desktop-macos` | macos-latest | tests, `wails build -platform darwin/universal` → `lacuna-desktop_macos_universal.zip` (ad-hoc signed by Wails, not notarised) |
| `desktop-windows` | windows-latest | tests, `-nsis -webview2 embed` → portable `lacuna-desktop_windows_amd64.exe` + NSIS `…_setup.exe` |
| `desktop-linux` | ubuntu-24.04, ubuntu-24.04-arm | GTK 3 + WebKitGTK 4.1, `-tags webkit2_41` → `lacuna-desktop_linux_<arch>.tar.gz` (binary, icon, `.desktop`, `install.sh`) |
| `publish` | ubuntu-latest | `SHA256SUMS` over all files, `gh release create` (tag: `--latest`; dispatch: `--prerelease`) |

Asset names carry no version, so `releases/latest/download/<name>` links stay valid. Nothing is code-signed (no
budget); README → Install explains Gatekeeper and SmartScreen. Data releases (`data-latest`, `models`) are separate
and never marked latest.

## Principles

- Core works with zero LLM and zero network after `update`. LLM backends only add features (idea→problems quality, paper question extraction, decision features).
- Determinism: same snapshot → same global ranking for everyone. Personal views are local.
- Polite crawling: identify via User-Agent, respect robots.txt and rate limits, cache, incremental fetches only.
- No secrets in the repo. Workflows use only GITHUB_TOKEN.
- Biology out of scope.
