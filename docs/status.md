# Acceptance status (2026-12-03)

Per criterion of `docs/acceptance.md`, with the evidence. Independent review and its resolution: `docs/review.md`
(2 blockers, 9 important, 13 minor – every finding has a "Fixed in …" line).

| # | Criterion | Evidence |
|---|---|---|
| 1 | Go binary (serve/mcp/crawl/update), CGO-free, 5 targets; Wails on macOS; release green | `scripts/ci.sh` builds darwin arm64/amd64, linux amd64/arm64, windows amd64 with `CGO_ENABLED=0`; Wails app built and started on macOS (`docs/screenshots/desktop-macos.png`); release [v0.2.0](https://github.com/tobiasbarthold/lacuna/releases/tag/v0.2.0), run [46999443983](https://github.com/tobiasbarthold/lacuna/actions/runs/46999443983): cli, desktop macOS/Windows/Linux amd64+arm64, publish – all green, 11 assets + SHA256SUMS |
| 2 | Feed sources with fixture + live tests, dedupe | fixtures in `internal/feed/*_test.go`; live smoke run [47003750310](https://github.com/tobiasbarthold/lacuna/actions/runs/47003750310) on the final code: all 10 sources + 11 lab feeds + catalog PASS (the run before, 47000396050, caught an HN link without field – fixed in b996b2a with a fixture test); merge by arXiv id / DOI / URL / title similarity |
| 3 | Catalog incl. paper questions via LLM, source + licence per entry | snapshot 2026-12-02T23:52Z: lefttosolve 58,638 · formal-conjectures 4,259 · erdosproblems 1,221 · Wikipedia 527 (CC BY-SA, revision-linked attribution) · paper questions 336 (Ollama qwen3:1.7b on the runner + heuristic, `docs/llm.md`); Open Problem Garden as link only; `DATA_SOURCES.md` |
| 4 | Embedding links paper↔problem, problem↔problem, PageRank, movement | SPECTER2 (Actions, CPU) for edges + potion for local queries: paper→problem recall@5 0.501 [0.459, 0.543] vs 0.341; `addresses` precision 0.57 vs 0.17 (`docs/embeddings.md`); 63,779 related + 1,623 source edges, PageRank, momentum; runs [46986152680](https://github.com/tobiasbarthold/lacuna/actions/runs/46986152680), [46997165535](https://github.com/tobiasbarthold/lacuna/actions/runs/46997165535) |
| 5 | Ranking without upvotes | papers, test year 2024 NDCG@50: LightGBM 0.588 [0.568, 0.608] vs signals 0.414 [0.392, 0.439] vs recency 0.326 [0.312, 0.340]; Go inference = Python (parity test); repos (GH Archive, 15,781 repos): LightGBM 0.852 ≈ signals 0.855 → signals formula kept; Jev alternatives on Actions runners: OneJev 44 s/paper +0.014 [−0.002, +0.030], Kev 57 s/paper +0.008 [−0.010, +0.028], Nimble 9B 101 s/paper → not adopted; problem ranking (fame incl. citations + pageviews, momentum, centrality, tractability) – all in `docs/ranking.md` |
| 6 | UI incl. watchlist, notes, context export, For you, Idea → problems; screenshots 1440/1920; empty/error states | `scripts/ui-check.sh`: 24 interaction checks PASS, 61 screenshots in `docs/screenshots/` (fresh data, incl. no-data, offline, API error, not found, empty states, settings/login) |
| 7 | MCP tools tested with a real client | `internal/mcpserver` + stdio tests (go-sdk CommandTransport against the built binary); Claude Code CLI end-to-end with a temporary config (`docs/e2e/claude-warp-drive.md`), Tobias' config untouched |
| 8 | Swappable LLM backend, each tested, core without LLM | Ollama + OpenAI-compatible (qwen3) and opencode CLI (free model) tested live (`docs/llm.md`); idea → problems hit rate: embeddings 0.56, hybrid 0.59, + opencode free model 0.96 |
| 9 | Daily snapshot `data-latest` < 150 MB, runtime, app loads it or crawls | `lacuna-20261202T235207Z.db.zst` 53.0 MB + deltas, hard 150 MB guard; runs 10–47 min (`docs/snapshot.md`); local install of the release: full 53 MB in 248 ms, delta updates verified in every run; cron 04:23 UTC daily, fallbacks 08:17, 10:41, 17:41 UTC |
| 10 | Issue forms + bot, votes = reactions, device flow, fixtures | `.github/ISSUE_TEMPLATE/*`, `contrib-bot.yml` (test issues #1–#5: accepted/pending/withdrawn, maintainer gate `approved`), reactions → `votes` scores; device flow login in app and CLI (fixture-tested) |
| 11 | README, DATA_SOURCES.md, architecture.md | present; README covers unsigned install per OS and MCP setup for Claude Code / opencode / Claude Desktop |
| 12 | `scripts/ci.sh` green; independent review worked off | `ci.sh` → `==> ok` (43 Go packages incl. race, 5 cross builds, desktop, 9 Python tests); GitHub CI [47003750477](https://github.com/tobiasbarthold/lacuna/actions/runs/47003750477) Linux + Windows green; `docs/review.md` |

Needs Tobias (cannot be done without him): a real GitHub login in the app (device code), and the `approved` label on
the first real contribution.

Known limits: without an LLM, ideas whose topic is missing from the catalog (e.g. warp drives) only get weak matches –
with an agent via MCP or an LLM backend they map to the right concepts; broad problems (e.g. quantum gravity) get few
strong links; Hugging Face models have no public history (signals only); binaries are unsigned by design.
