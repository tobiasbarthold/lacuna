# Lacuna – Architecture

Lacuna is a local-first, serverless information tool for independent researchers and AI agents in **AI, mathematics and physics**:
a ranked feed of new developments plus a catalog of open problems, linked to each other. Everyone who installs it gets the same data,
built daily by GitHub Actions in the public repo and published as a release asset. There is no Lacuna server.

UI and docs are in English (global audience). Code license Apache-2.0; data keeps its source license (see DATA_SOURCES.md).

## Big picture

```
GitHub Actions (daily, public repo = free)
  lacuna crawl      → feed items + problems into SQLite (incremental, starts from previous snapshot)
  lacuna link       → Go embeddings for new rows (potion-science-32M, int8), paper↔problem and
                      problem↔problem edges, PageRank, momentum (docs/embeddings.md)
  lacuna rank       → feature extraction + LightGBM inference (Go) + problem ranking
  lacuna snapshot build → lacuna.db.zst + manifest.json (+ daily delta) → release "data-latest"

User machine
  lacuna update     → download manifest, fetch full snapshot or deltas, verify sha256
  lacuna serve      → web UI on http://127.0.0.1:<port>, opens browser
  lacuna mcp        → stdio MCP server for agents (Claude Code, opencode, Claude Desktop …)
  lacuna crawl      → optional: build data locally without the release
  Lacuna.app (Wails) → same UI in a native window (separate module, CGO on macOS only)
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
internal/embed/      pure-Go encoder for docs and queries (static/model2vec-style, one vector space; docs/embeddings.md),
                     vector storage (float16/int8 blobs), brute-force cosine top-k
internal/link/       linking + graph + PageRank + "movement" (new papers per problem)
internal/rank/       features, baselines, LightGBM inference (github.com/dmitryikh/leaves), problem ranking
internal/llm/        Backend interface: ollama, openai-compatible, opencode CLI; prompts; optional decision features
internal/snapshot/   build/verify/download, full + delta, zstd (klauspost/compress)
internal/server/     JSON API + embedded static UI (web/)
internal/mcpserver/  MCP tools via github.com/modelcontextprotocol/go-sdk
internal/contrib/    issue-form parsing, validation, dedupe, reactions→votes, GitHub device flow
web/                 UI: no build step (vanilla ES modules + CSS), embedded with go:embed
desktop/             Wails v2 app wrapping the same server/UI (own go.mod; CGO allowed here only)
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
- local-only tables (never in snapshot): `watchlist`, `notes`, `prefs`, `feedback` (star/hide), `llm_cache`.
- `meta` – snapshot version, build time, model versions.

Snapshot DB = everything except local-only tables; the user DB attaches the snapshot read-only and keeps local tables separately
(`~/.lacuna/user.db`, snapshot in `~/.lacuna/data/`; respect XDG / %APPDATA%).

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

## Principles

- Core works with zero LLM and zero network after `update`. LLM backends only add features (idea→problems quality, paper question extraction, decision features).
- Determinism: same snapshot → same global ranking for everyone. Personal views are local.
- Polite crawling: identify via User-Agent, respect robots.txt and rate limits, cache, incremental fetches only.
- No secrets in the repo. Workflows use only GITHUB_TOKEN.
- Biology out of scope.
