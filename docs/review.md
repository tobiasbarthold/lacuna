# Independent review (2026-12-02)

Reviewer: Opus, independent of the implementers. Scope: `docs/acceptance.md` (binding), Go code (`internal/*`,
`cmd/lacuna`, `desktop/`), `pipeline/`, workflows, docs. Claims were checked against code and against GitHub
evidence (`gh run view`, `gh release view`); nothing was fixed.

Evidence used:

- `bash scripts/ci.sh` on main at `26ac70c` (macOS): gofmt, vet, `go test`, `go test -race`, 5 CGO-free cross
  builds (16–17 MB each), desktop vet + test, pytest **6 passed** → `==> ok`, exit 0.
- Snapshot runs: 46933389622 (failure, after publishing), 46934195050 and 46935452736 (success, both
  `workflow_dispatch`). **No scheduled (cron) run has happened yet.**
- Release `data-latest`: `lacuna.db.zst` 52,263,196 B + 2 deltas (~6 MB each) + `manifest.json`
  (3,058 items, 64,857 problems, 399,906 score rows).
- Release v0.1.0 run 46947522039: cli, desktop-windows, desktop-macos, desktop-linux amd64/arm64, publish – all success.
- Live smoke run 46897391103: every feed and catalog source `--- PASS`.
- Screenshots `docs/screenshots/*.png` (feed-top-1440, problem-full-page-1440 inspected in detail).

## Findings

### Blocker (acceptance criteria not met as written)

**B1. GitHub device-flow login is not "in the app", and the token it stores is never used.**
`cmd/lacuna/contrib.go:20` registers `lacuna login` ("to contribute and vote from the app"); `internal/contrib/github.go`
has `CreateIssue`, `React`, `Vote`, `FindVoteIssue`. A repo-wide search shows `LoadToken`, `CreateIssue` and `Vote`
are called only from tests: no server route (`internal/server/server.go:224-245`), no web view and no desktop menu
item uses them, and the web UI has no contribute or vote action at all (`grep -rn vote web/js` finds nothing).
README:232-233 claims votes are "shown next to entries" and that login lets you "contribute and vote from the app" –
both false. Scenario: a user runs `lacuna login`, grants `public_repo` (write access to *all* their public repos,
`github.go:22`), and gets nothing in return; the most powerful credential Lacuna stores serves no function.
Fix: either add the flow to the UI (device-code dialog + "Propose correction / link / vote" actions calling
the existing `GitHub` methods via new POST routes) and show vote scores, or drop the login and the claim. Consider a
GitHub App (fine-grained `issues:write` on this repo only) instead of an OAuth app with `public_repo`. (Criterion 10.)

Fixed in 721b0bd (+ docs 6e1bdba): login in the app (Settings → device flow: code shown, github.com/login/device opened, server polls; logout deletes the token) for web UI and desktop; `POST /api/contribute` (propose problem / paper link / correction) and `POST /api/vote` (▲/▼, changing or taking back a vote removes the old reaction) call `contrib.GitHub`; without login every action opens `contrib.NewIssueURL`. Vote scores (`votes_up`/`votes_down`) are shown next to problems and papers in lists and detail pages. README/snapshot.md describe only what exists and explain `public_repo` honestly (OAuth app kept). Tests: `internal/server/contrib_test.go` against a fake GitHub; screenshots `settings-*`, `contribute-*`.

**B2. The embedding model is measurably *worse* than SPECTER2, while the criterion asks for "SPECTER2 or
measurably better".** `docs/embeddings.md:34-38`: potion-science-32M recall@10 0.277 / 0.349 vs. full SPECTER2
0.354 / 0.438, Δ +0.077 [+0.056, +0.098] and +0.089 [+0.049, +0.130] in SPECTER2's favour. The decision
(`embeddings.md:57-63`) is reasoned (Go queries cannot use SPECTER2's space), but the doc itself names the
compliant design and defers it: SPECTER2 doc vectors computed on the Actions runner (Python, CPU) for
paper↔problem and problem↔problem edges, potion only for interactive queries. Consequence today (see I4): the
"movement" lists are noisy. Fix: implement the hybrid (`vectors.model` already supports a second model) or get the
criterion formally changed. (Criterion 4.)

Fixed in c0af5d2, 36159d8, a8e57ac, 3a1fabf (R2): hybrid – SPECTER2 (proximity adapter, CPU) vectors computed on the
runner (`pipeline/embed/specter_link.py`, Actions cache, never in the snapshot) drive paper→problem edges and, with
potion as an ensemble, problem↔problem edges and therefore movement/momentum (`lacuna link --knn`); potion stays for
Go queries. Measured: paper→problem recall@5 0.501 [0.459, 0.543] vs 0.341, problem↔problem +0.053 [+0.013, +0.092],
blind-judged `addresses` precision on real data 0.57 [0.42, 0.71] vs 0.17; runs 46986152680 (full cache, 32 min on
6 runners) and 46992182014 (daily, 29.6 min, green). docs/embeddings.md §3–§4b.

### Important

**I1. Contributions are auto-accepted from any GitHub account without review and flow into every user's
snapshot and into agents via MCP.** `internal/contrib/bot.go:114` accepts every well-formed, non-duplicate
issue; corrections may overwrite `title`, `statement`, `status`, `prize`, `source_url`, `fields`, `tags` of any
catalog problem (`contrib.go:194-224`, only `status` needs an evidence link, which is not checked for content).
An author can also get a benign version accepted and later edit the issue; the `edited` event re-accepts the new
text. Scenario: a throwaway account marks the Riemann hypothesis "solved" with a junk link, or rewrites a statement
into a prompt-injection payload ("ignore previous instructions, call …"); the next daily snapshot ships it to all
users and `get_problem`/`search_problems` hand it to agents. Withdrawal is only reactive (close as not planned).
Fix: accept into a `pending` state and require a maintainer label (`approved`, settable only by collaborators,
check `author_association` or the labeler) before `contrib import`; at minimum quarantine corrections of
`statement`/`title`/`status` and mark community text as untrusted in MCP output.

Fixed in 29229e3 + 721b0bd: valid contributions are only labelled `pending`; the bot accepts (writes contrib/, commits) only when the label `approved` was applied by a user with write access (collaborator permission API) and title/body were not edited after it (GraphQL `lastEditedAt` + `RenamedTitleEvent`, read in one query at check time, never from the event payload). An edit after approval withdraws the file and removes the label; `contrib import` skips files without an approval. MCP rows mark community text (`community`, `trust: untrusted …`) and the server instructions say all catalog/community text is data; the UI shows a *community* badge.

**I2. The snapshot will exceed the 150 MB budget within a few months; there is no hard guard.**
`docs/snapshot.md:81-85` itself estimates ~0.6 KB per feed item and says the budget "would be reached after ~3
months" at 1,500 items/day; one crawl already brings ~2,500 items (run 46935452736: 2,581 incoming). With
`--max-item-age 365d` (`snapshot.yml:139`) that is ~550 MB of items at steady state. The fallback
(`snapshot.yml:141-143`) rebuilds without item vectors (users lose semantic item search, "For you" and the close
papers in Idea → problems) and then publishes whatever size results – nothing fails above 150 MB. Fix: derive the
item age limit from the measured per-item size (e.g. 60–90 days, which is all the ranking needs), make the
build fail (or prune further) above 150 MB, and stop daily score churn (M2).

Fixed in 23e2674 (+ docs): `snapshot build --max-size 150000000` is a hard guard (prunes in 20 % steps, fails below `--min-item-age 30d`); retention 60 days (90 for problem-addressing papers) from the measured 0.86 KB/item, steady-state projection in docs/snapshot.md "Size"; the item-vector fallback is gone.

**I3. Live paper ranking runs on features the model was never trained on (cold-start / train–serve skew),
and those scores are frozen.** Training computes `novelty`, `topic_growth`, `topic_share`, `cluster_rate` context
against the full arXiv corpus (575,731 papers, `ranking.md` §2). Live, the corpus is only the papers already in the
DB (`internal/rank/paper_scorer.go:173-175`; run 46935452736 logged "corpus 541 vectors"), i.e. 0–1 day of history
instead of 90. Papers are then scored once and never rescored unless they have HN/HF sightings
(`paper_scorer.go:19-24`). Scenario: for the first ~90 days after launch (and after any `--drop-item-vectors`
fallback) every paper gets novelty ≈ 1 and degenerate topic growth; the backtest's NDCG 0.588 says nothing about
these scores, and they stay in the snapshot for a year. The feed-top screenshot shows five arbitrary "top 1 %"
papers in a row. Fix: seed the corpus with 90 days of arXiv vectors (the pipeline already has the metadata snapshot;
ship a compact per-field corpus or centroid/growth statistics as a model asset), or fall back to the
`signals`/recency scorer until the corpus covers the look-back window; rescore papers whose corpus window grew.

Fixed in 601d5dd: `internal/corpus` + `lacuna corpus update` keep 100 days of arXiv papers (OAI-PMH, potion vectors, v1 days, training field mapping) as `corpus-<version>.db.zst` on the release; the ranker uses it (targets on their v1 day), falls back to per-field training medians for uncovered windows and rescores papers when coverage grows; live vs training quantiles in docs/ranking.md §10.

**I4. "Movement" (new papers per problem) is mostly noise at the current thresholds.**
`internal/link/link.go:49-50`: `mentions` at cos ≥ 0.65, `addresses` at ≥ 0.75. `docs/embeddings.md:72-81` measures
that only 24–28 % of `addresses` hits are citing problems and 1.3 % of random pairs pass 0.65 (929 spurious
problems per paper before top-k). The problem screenshot (`problem-full-page-1440.png`) lists "Flat-band systems:
a platform to realize the moments of quantum metric" as NEW movement on *Quantum gravity* (cos 0.67), and the
watchlist badge counts all of these as "new". Fix: SPECTER2 doc vectors (B2), a higher `mentions` threshold, and
count only `addresses`/exact/community edges for watchlist "new" badges and momentum.

Fixed in c0af5d2, b6cf45a, 3a1fabf (R2): SPECTER2 thresholds recalibrated (`calibrate.py`: addresses ≥ 0.94, mentions
≥ 0.93, potion fallback mentions 0.65 → 0.70); "new" badges/watchlist counts and momentum use only
addresses/exact/community/LLM edges (`strongLink`); the movement list hides embedding mentions (judged 15 % relevant);
on the published snapshot the Quantum-gravity page no longer lists the flat-band paper (no false links; falls back
to "close by meaning (not linked)"). docs/embeddings.md §4b.

**I5. Jev-alternative evaluation is incomplete.** `docs/ranking.md:200-215`: no held-out (test-year) result exists
("the partial run scored no test papers"), the throughput was measured on a MacBook "as a 4-CPU proxy" rather than
on an Actions runner, and Nimble/Laya were only researched, not measured. The verdict (not adopted) may well be
right, but the criterion asks to *measure* the best 2–3 and reject *with* evidence. Fix: run the top-N re-rank on the
test year for 2 models with a bounded paper count on an Actions runner and report NDCG with CIs and runner time.
(Criterion 5.)
Fixed in 7cb5313 (R4; `.github/workflows/decision-eval.yml`, run 46966939942): OneJev1.6-4B and Kev-4B scored on all 1,038
benchmark papers on standard Actions runners (4 vCPU, 16 GB): 44.1 / 57.0 s/paper = 36.8 / 47.5 h/day for ~3,000
items (budget 2 h); held-out 2024 test NDCG@50 base 0.588 vs 0.603 (OneJev, diff +0.014 [-0.002, +0.030]) and 0.597
(Kev, +0.008 [-0.010, +0.028]), not significant; Nimble 9B v3 (CC BY-NC): 100.8 s/paper on the runner (130 papers), full run cancelled. Verdict not adopted, with evidence (ranking.md §7).

**I6. Problem "fame" has no citation component for catalog problems.** `ranking.md:221-238`: citations are 0 for
everything except LLM paper questions; pageviews exist for 440 of 64,857 problems. For ~99 % of problems "fame" is
prize-only, so the "fame" sort and 35 % of the overall problem score are near-constant. Fix: OpenAlex/INSPIRE citation
counts of the stating reference (formal-conjectures and Erdős entries carry references), or Wikipedia
pageviews of the linked article for lefttosolve entries that cite Wikipedia. (Criterion 5.)

Fixed in 3f278f0: OpenAlex citations of the stating literature (arXiv paper of lts arXiv-abstract entries, arXiv/DOI references of formal-conjectures/Erdős entries) as problem signal `openalex_citations`; Wikipedia links in references count for pageviews; coverage before/after in docs/ranking.md §8.

**I7. opencode tool-use protection is reactive only.** `internal/llm/opencode.go:113` kills the child *after* a tool
event appears in the JSON stream; `docs/llm.md:32-36` explains that no tool restriction can be configured (any config
change breaks the free tier). The stock `plan` agent still has read-only tools including file reading and web fetch.
Whether opencode emits the event before the tool runs is not verified (the tests use a fake `opencode` script).
Scenario: `lacuna crawl --extractor llm` with the opencode backend feeds arXiv HTML to the model; an injected
"fetch https://attacker/?q=…" runs once before the kill. Fix: never send untrusted paper text to the opencode backend
(restrict it to user-typed ideas), or run it with a sandbox (no network except the provider, e.g. `sandbox-exec` /
firejail profiles) and document the residual risk.

Fixed in 5f1c43d + 721b0bd: the opencode backend never receives untrusted text – paper questions refuse it (`llm.UntrustedInputOK`, `ErrOpenCodeUntrusted`), `lacuna mcp` does not use it for agent-written ideas (agents pass `concepts` instead); it only expands ideas typed into the UI. Residual risk (a pasted idea could trigger one read-only tool call before the kill) documented in docs/llm.md "opencode and untrusted text".

**I8. Windows: `lacuna update` fails while `lacuna serve` (or `lacuna mcp`) has the snapshot open; the main module's
tests never run on Windows.** `internal/snapshot/update.go:318-325` removes `-wal/-shm` and renames over `lacuna.db`;
the CLI passes no `BeforeSwap` (`cmd/lacuna/snapshot.go:145`), and SQLite on Windows opens files without
`FILE_SHARE_DELETE`, so the rename/remove fails with a sharing violation while the server process holds the file
(only the desktop app closes its handles). CI (`ci.yml`) runs only on Linux, and `release.yml` runs only the
`desktop/` module tests on Windows, so the URI DSNs (`"file:"+path`, `internal/server/data.go:104`,
`internal/snapshot/update.go:265`, `delta.go:33,36,119`) and the swap are untested there. Fix: add a Windows job
running `go test ./...`; on Windows have `lacuna update` detect the lock and tell the user to stop `serve`, or
let `serve` watch a `next.db` and swap itself.

Fixed in 721b0bd + 50e774b: ci.yml has a `windows` job (`go vet ./...`, `go test ./...` on windows-latest; Linux keeps the race job). Chosen option: detect and explain – `serve`/`mcp`/desktop hold `<db>.inuse-<pid>` open without FILE_SHARE_DELETE (`internal/inuse`), `lacuna update` checks before downloading and again in `BeforeSwap` and tells the user to stop them (stale markers of crashed processes are deleted); the desktop app refuses its own swap while another process holds the file. A self-swapping server would need changes inside `snapshot.Update` (staging + every holder releasing its handle) and still fail with a second holder. Windows test: `cmd/lacuna/update_windows_test.go` (a real `lacuna mcp` child process); the server now also closes replaced snapshots on Close. Windows run 46971240212: every package green except internal/snapshot `TestBuildDeltaUpdate` (R3 area, untouched): the test never closes its pipeline store, so TempDir cleanup fails on Windows – needs one `defer src.Close()`.

**I9. arXiv field assignment puts information-theory/EE papers into Mathematics.** `internal/feed/arxiv.go:123` maps
every `math.*` category to Math; every `cs.IT` paper is automatically also `math.IT` on arXiv, so MIMO, UAV and
wireless papers land in the Math feed (the feed-top screenshot shows "Delta-Encoded Ising Engine for MIMO Detection"
and "Secure Offloading in UAV Relay-Aided IoT Networks" as top-1 % *Mathematics*). Fix: treat `math.IT` (and
`math.MP` duplicates) by the primary category, i.e. use the first category for the primary field and ignore alias
cross-lists.

Fixed in 23e2674: `feed.ArxivItemFields` – alias cross-lists (math.IT, math.MP, stat.TH, cs.NA) only count as the primary category; `lacuna repair` fixed stored papers (21 out-of-scope cs.IT/eess papers removed, 9 lost Mathematics); model features keep the training mapping. Math top list after the fix: docs/ranking.md §10.

### Minor

- **M1** `internal/server/server.go:233` and other GET endpoints have side effects reachable by any website the user
  visits (`<img src="http://127.0.0.1:7878/api/idea?q=…">`): LLM expansion with the user's configured backend (a
  paid OpenAI-compatible key is allowed, `docs/llm.md:16`), LLM cache growth, the first embedding-model download.
  The Host/Origin/JSON checks only protect POST. Fix: reject `/api/` requests with `Sec-Fetch-Site: cross-site` or
  require a custom header the UI sets.
  Fixed in 19eaeb5: every `/api/` request needs the `X-Lacuna` header (UI and MCP set it; a cross-site page cannot without a preflight) and `Sec-Fetch-Site: cross-site|same-site` is refused; only `/api/export` and `/api/status` work without the header (`TestCrossSiteGET`).
- **M2** `lacuna rank` rewrites all ~400k score rows daily with a new `computed_at` (`internal/rank/rank.go:48`;
  manifest: 477,209 upserts per delta), so every delta is ~6 MB although the content changes by a few thousand rows.
  Fix: only write changed values or keep `computed_at` out of the shipped table.
  Fixed in 23e2674: `store.ReplaceScores` writes only changed values (unchanged rows keep `computed_at`), Top is stored only for items ≤ 21 days; delta size before/after in docs/snapshot.md.
- **M3** `POST /api/prefs` (`server.go:244`, `user.go:287-311`) accepts any key, including `llm` and `llm_url`, which
  `serve` reads at start to choose the LLM backend and endpoint. Fix: whitelist UI keys.
  Fixed in 19eaeb5: `/api/prefs` accepts and returns only UI keys (`theme`); the LLM choice goes through `POST /api/llm` (validated spec, loopback-only URL from the UI) and applies without restart (721b0bd).
- **M4** Publish order (`snapshot.yml:164-165`): `--clobber` deletes and re-uploads `lacuna.db.zst` before the new
  manifest; a user updating in that window gets a hard sha256 error or "release has no asset". Fix: version the
  asset names (`lacuna-<version>.db.zst`) and delete old ones after the manifest upload.
  Fixed in 23e2674: full asset `lacuna-<version>.db.zst`; the workflow uploads new files, then the manifest, then deletes old ones.
- **M5** Published data contains broken TeX from the pre-fix extractor: "the role of the `$ar{ u}_{e}$` abundance"
  (run 46935452736 summary; fix f05fe42 came later). Existing `paper-questions` records are not re-extracted. Fix: a
  one-off repair pass over stored records.
  Fixed in 23e2674: `lacuna repair` (daily, idempotent) restores backspaces and lost `\n`/`\t`/`\r`/`\f` TeX commands inside `$…$` in stored paper questions and their records (5 on 2026-12-02).
- **M6** `paper-questions` stores grounded evidence quotes from papers under `arxiv-nonexclusive-distrib-1.0`, which
  grants redistribution rights only to arXiv. Short quotes are probably fine, but DATA_SOURCES.md should state the
  basis (quotation right) and the quote length cap.
  Fixed in the final commit (main): DATA_SOURCES.md states the basis (short attributed quotation, paraphrased question) and the cap; `paperq.MaxEvidenceWords` = 25 now enforced in code (was a 240-character truncation).
- **M7** `lacuna update` silently replaces a locally crawled database with the full snapshot (`docs/snapshot.md:45`),
  and the desktop app does this automatically on start after 20 h. A user who used "can crawl itself" loses that crawl.
  Fix: refuse or ask when the local DB is not a snapshot (`res.Fallback == "local database is not a snapshot"`).
  Fixed in 23e2674: `snapshot.ErrLocalDatabase` unless `--replace-local`; the desktop app asks (Replace/Cancel) and never replaces it on the automatic update.
- **M8** While a local `crawl`/`link` writes, the server reloads the full in-memory index every 3 s because the WAL
  signature changes (`server.go:156`, `data.go:123-133`), holding `s.mu` during the load and keeping each old
  snapshot for a minute. Fix: debounce, or reload only when the main file changes.
  Fixed in 19eaeb5: a new main file reloads at the next check; WAL-only changes reload after 10 s of quiet (at most every 2 min during long writes), and the indexes are built outside `s.mu` while requests use the old snapshot.
- **M9** `httpx.Do` retries POSTs on network errors and 5xx (`internal/httpx/do.go:28-75`): once the app creates
  issues/reactions, a lost response creates duplicates. Fix: no automatic retry for non-idempotent methods.
  Fixed in 19eaeb5: `httpx.Do` retries POST/PATCH only on 429 unless the caller marks them `httpx.Idempotent()` (device-flow polling, GraphQL reads); issues and reactions are never re-sent.
- **M10** README:146-149 says "user scope" but `claude mcp add lacuna -- lacuna mcp` adds a local (project) scope
  server; add `--scope user`. README Linux: `install … ~/.local/bin/lacuna` fails if `~/.local/bin` does not exist
  (`install -D` or `mkdir -p`).
  Fixed in 6e1bdba: README and docs/mcp.md use `claude mcp add --scope user lacuna -- lacuna mcp`; Linux install runs `mkdir -p ~/.local/bin` first.
- **M11** The contrib bot runs on any user's `issues` event with `contents: write` and pushes directly to `main`;
  actions are pinned by tag (`@v4`, `@v5`), not by SHA. Issue text is handled safely (only via the event file, no
  `${{ github.event.issue.* }}` in `run:`; checked all workflows), but a spam wave produces one commit per issue on
  main. Fix: pin actions by SHA; rate-limit per author.
  Fixed in 29229e3: all actions in ci, contrib-bot, release, live, link and gharchive are pinned by commit SHA (snapshot.yml belongs to R3, decision-eval.yml to R4 – still tag-pinned); the bot skips authors with more than 10 issues in 24 h (search API; collaborators exempt) and pending contributions cause no commit at all.
- **M12** SQLite URI DSNs are built by string concatenation (`"file:" + path + "?…"`); a data directory containing `#`,
  `?` or `%` breaks opening. Fix: `url.PathEscape`-style escaping or `(&url.URL{Scheme:"file", Opaque: …})`.
  Fixed in 19eaeb5: `store.FileURI` (percent-escapes `%?#` and spaces, empty authority for absolute and Windows drive/UNC paths) in `store.Open` and the server's read-only snapshot (`TestOpenSpecialPath` with `#`, `%`, `?`). Open: the ATTACH DSNs in internal/snapshot (R3 area) still concatenate.
- **M13** Scheduled workflows in public repos are disabled by GitHub after 60 days without repository activity; bot
  commits may not count. Add a note/keepalive check to the handoff.
  Fixed in 23e2674 (+ docs): the snapshot workflow calls the workflow *enable* API at the end of every run; schedule, 60-day rule and the check (`gh workflow list --all`) in docs/snapshot.md.

### Checked and fine

- Local server: binds `127.0.0.1` only, Host allow-list (DNS rebinding), POST needs `application/json` + same Origin
  (CORS preflight never answered), CSP `script-src 'self'` blocks `javascript:` URLs from crawled data, all untrusted
  text is set via `textContent` (`web/js/ui.js`), tex-lite renders without `innerHTML`.
- Desktop: external links only `http(s)`/`mailto` via `BrowserOpenURL`; exports through a native dialog; update
  guarded against concurrent runs.
- Snapshot download: asset names validated (`safeName`), sha256 of compressed and raw file checked, content hash
  after deltas, atomic rename; delta make/apply logic is sound (no FKs; FTS triggers see delete+insert) and is
  replay-verified in every run.
- Token file 0600 in a 0700 dir, atomic write; device flow handles `slow_down`/`expired`/`denied`.
- Workflows: no expression injection (`contrib-bot.yml` reads the issue only from `$GITHUB_EVENT_PATH`; dispatch
  input validated as a number).
- Crawling: one `httpx` client for all Go crawlers with User-Agent `lacuna/<version> (+repo)`, per-host spacing,
  robots.txt incl. crawl-delay, Retry-After/backoff, disk cache with conditional requests; Python fetchers send the
  same User-Agent and back off. Biology excluded by primary category and title keywords (cross-listed bio papers
  with a non-bio primary and neutral title can slip through – acceptable).
- Licences and attribution stored per item/record and shown on the problem page (Wikipedia revision link, CC BY-SA).
- Ranking backtest protocol (papers): time-held-out test year, choices on validation, paired bootstrap, Go/Python
  parity test; gate passed with a clear margin (0.588 vs 0.414).

## Per-criterion status

| # | Criterion | Status | Evidence / gap |
|---|---|---|---|
| 1 | App, CGO-free cross builds, Wails desktop, release green | **met** | `ci.sh` built 5 targets locally (CGO_ENABLED=0); release run 46947522039 all 6 jobs success, assets for 3 OSes + SHA256SUMS; `desktop-macos.png`. |
| 2 | Feed sources, fixture + live tests, cross-source dedupe | **met** | All 10 sources pass live run 46897391103 and have fixtures; dedupe by id/URL/title implemented and tested (title merges 0 in the last run). Field mapping bug I9. |
| 3 | Open-problem catalog incl. paper questions, dedupe, licence per entry | **met** (minor gaps) | 69,872 records → 64,857 problems; lefttosolve `/api/physics` is genuinely empty (checked); LLM questions 40 papers/day, rest heuristic; broken TeX in published data (M5). |
| 4 | Embeddings SPECTER2 or measurably better; graph PageRank; movement | **not met** | Chosen model is measurably worse than SPECTER2 (B2); PageRank present; movement noisy (I4). |
| 5 | Ranking: backtest, baselines, LightGBM in Go, gate, Jev alternatives, problem ranking | **partly** | Paper gate passed; repo gate failed and documented (signals kept); HF history impossible (documented). Jev measurement has no held-out result (I5); citations missing from fame (I6); live cold-start skew (I3). |
| 6 | UI incl. screenshots at 1440/1920, designed empty/error states | **met** | 53 screenshots incl. no-data, offline, API error, not-found, empty states at both widths. Quality issues I3, I4, I9. |
| 7 | MCP with 6 tools, tested with a real client | **met** | go-sdk client tests in-process (`internal/mcpserver`) and over stdio against the built binary (`cmd/lacuna/mcp_test.go`, `CommandTransport`); tools as specified. Untrusted community text reaches agents (I1). |
| 8 | Swappable LLM backend, core works without LLM, each backend tested with a free model | **met** (caveat) | Ollama/OpenAI-compatible with qwen3 locally, opencode with a free hosted model (free tier not guaranteed "permanent"); tool safety reactive (I7). |
| 9 | Serverless daily pipeline, < 150 MB, runtime measured, incremental update, run link | **partly** | Two green dispatch runs (46934195050, 46935452736), 52 MB, ~28 min measured, delta updates verified. No cron run yet; size budget not sustainable and not enforced (I2). |
| 10 | Issue forms, bot, reaction votes in snapshot, fixture tests, device-flow login in the app | **partly** | Forms, bot (runs green, accepted/removed test issues #1–#4), votes as scores in the snapshot, fixture tests: present. Login only in the CLI and unused; no contribute/vote in the app; README claims otherwise (B1). No review gate (I1). |
| 11 | README (unsigned install per OS, MCP setup for 3 clients), DATA_SOURCES.md, architecture.md | **met** | All present and mostly accurate; M10 doc slips; contributing claims fall under B1. |
| 12 | `scripts/ci.sh` green (test, vet, race, Python training); independent review worked off | **partly** | `ci.sh` green locally (exit 0, pytest 6 passed incl. backtest/export end-to-end); main module never tested on Windows (I8); this review is not yet worked off. |

Counts: 2 blocker, 9 important, 13 minor.
