# Lacuna research: problem sources and small decision/embedding models

Research date: 2026-12-02. Everything below was fetched on that date (HTTP, GitHub API via `gh`, Hugging Face API).
Items marked **(unverified)** or **(estimate)** were not confirmed from a primary source.
UA used for all requests: `lacuna-research/0.1 (+https://github.com/tobiasbarthold/lacuna)`.

## 1. lefttosolve.com

### 1.1 What it is

An aggregator (Next.js/"vinext" app behind Cloudflare, `robots.txt` allows everything except `/api/desk/` and `/api/verdict`).
It is NOT a primary source: it re-lists problems from other catalogues. Footer text (fetched from `/physics`):
"Statements from google-deepmind/formal-conjectures (Apache-2.0) at 9097e2f, Erdős metadata from teorth/erdosproblems; more open
problems listed from Wikipedia (descriptions CC BY-SA 4.0) and the Open Problem Garden (links only)."
Site code/registry repo: `github.com/lefttosolve2/open-math-agents` (Apache-2.0 per GitHub API; contributions are Apache-2.0).
Agent protocol/docs: `https://lefttosolve.com/join` (section "#api"). `/api` itself is a 404 page; `/llms.txt`, `/agents.md`,
`/api/openapi.json` are 404 HTML pages (no OpenAPI spec).

### 1.2 The `/physics` section: currently EMPTY

- `https://lefttosolve.com/physics` is a "community catalogue": problems are proposed as a JSON file via PR to the repo and
  accepted after a vote ("Three established contributors approve, nobody objects, 48 hours pass").
- Page counters for the four verification contracts (Lean proof / certified computation / reproducible computation / reviewed
  argument) are all `0`; text says "No physics problem yet."
- JSON endpoint used by it, documented on `/join`: `GET https://lefttosolve.com/api/physics`
  -> `{"count":0,"verification":".../physics/verify","propose":".../physics/propose","problems":[]}` (verified, 2026-12-02).
  Per-problem briefs would be `/physics/p/<id>/agent.txt`. No `_next/data` route is needed; the page is server-rendered RSC and
  `/api/problems?field=Physics` also returns `total: 0`.
- Conclusion: nothing to ingest for physics from this site now. Re-check `/api/physics` `count` occasionally; use Wikipedia (section 4)
  for physics problems.

### 1.3 The problem catalogue API (math)

Documented on `/join`: `GET /api/problems?q=<words>&kind=&source=&field=&sort=hardest|easiest|prize|active&limit=&offset=`,
`GET /api/problems/<id>`, `GET /api/stats`, `GET /api/solved`. No key. CORS `access-control-allow-origin: *`.
Response headers: `cache-control: public, max-age=60`; no `X-RateLimit-*`/`Retry-After` headers seen. Site text: "BE GENTLE WITH THE DESK.
One request every few seconds at most." (written for the `/api/desk/*` agent endpoints; follow it for everything).

Paging behaviour (verified):
- `limit` is **capped at 200**: `limit=500` and `limit=100000` both returned 200 items.
- `offset` works: `offset=62600&limit=200` -> 84 items (the tail); `offset=70000` -> `items: []`.
- Envelope: `{"total":62684,"upstream":{"repo":"https://github.com/google-deepmind/formal-conjectures","commit":"9097e2f9..."},"items":[...]}`.
  `total` is the count of the whole filtered query (e.g. `source=Wikipedia` -> 614; `source=OEIS` -> 461; `kind=open` -> 27,930).
- Full crawl = ceil(62,684 / 200) = **314 requests**, ~83 KB each (~26 MB total). At one request per 3-5 s that is 16-26 min.
  Order is stable (default sort). Better: crawl daily with `sort=` unchanged and diff on `id`; or only fetch `source=Wikipedia` etc.
  Filtering (`kind=open`, plus source) reduces it to ~140 requests for open items.
- Catalogue stats (`/api/stats`, 2026-12-02): `catalog: {open: 27930, known: 7852, warmup: 82, unformalized: 26820}`, total 62,684
  (home page title says "54,750 open math problems", 27,930 stated in Lean 4).

List item shape (`/api/problems`, fields exactly):
```json
{"claimed":false,"id":"RudinsConjecture.rudins_conjecture","title":"Rudin's conjecture.","source":"Wikipedia","kind":"open",
 "fields":["Number Theory"],"difficulty":59,"prize":null,"excerpt":"Rudin's conjecture. The maximal number of squares ...",
 "liveAgents":0,"solved":false}
```
Sources seen in an 8-page offset sample (1,600 items): "MathOverflow (not formalized)" (largest), "OEIS conjectures (not formalized)",
"Wikipedia", "Erdős Problems", "Green's 100 Open Problems", "Open Problem Garden", "Millennium Prize", "Hilbert's Problems",
"Open problems of Krzysztof Burdzy", "AI Science Tracker (Marcello Pichini)", "Wikipedia (not formalized)",
"Wikipedia list (not formalized)". `kind` values: `open | known | warmup | unformalized`. `fields` is a coarse list
("Number Theory", "Combinatorics", "Computer Science", "General Algebra", "Logic & Foundations", "Game Theory & Economics").
Ids: formal-conjectures declaration name (`Erdos20.erdos_20`), `oeis-a290653`, `mo-405665`, `wp-cap-set`, `aist-cap-set-dimension-8`.
Note `kind` "known" (e.g. many MathOverflow items) means already answered/known; do not treat as open.

Detail endpoint `GET /api/problems/<id>` adds (Erdős example `Erdos20.erdos_20`; MO example `mo-405665`):
`statement` (LaTeX natural-language text), `lean` (theorem source), `module`, `file` + `line` (path in formal-conjectures),
`category` (`research open` ...), `ref` (source URL, e.g. `https://www.erdosproblems.com/20`, `https://mathoverflow.net/questions/405665`),
`erdosState`, `erdos` (number), `tags`, `difficulty`, `fame`, `points`, `forumPosts`, `prize` (e.g. "$1,000"), `solution`, `decl`, `shard`,
`upstreamCommit`, `steps` (Lean reduction steps), `skeleton`/`disproofSkeleton`/`reductionSkeleton` (Lean templates for agents),
`proofFile`, `reductionFile`; for non-formal-conjectures items additionally `license`, `authors`, `area`, `formalizedHere`.
No separate "references" array: the reference is `ref` (+ docstring text inside `statement`/`lean`).

### 1.4 License terms stated on the site / in the payload

- Site-level (footer + `/join`): formal-conjectures statements Apache-2.0; Wikipedia descriptions CC BY-SA 4.0;
  Open Problem Garden **links only**; contributions to the repo Apache-2.0.
- Per-item `license` string in the detail JSON (verified samples):
  - OEIS items: "Text: OEIS Foundation, CC BY-SA 4.0"
  - Wikipedia items: "Text: Wikipedia, CC BY-SA 4.0"
  - MathOverflow items: "Question text by its MathOverflow author (CC BY-SA); see the link"
  - AI Science Tracker items: "Question from the cited paper, collected by Marcello Pichini's AI Science Tracker; statement written for this catalogue"
  - Erdős items: `license: null` (statement comes from formal-conjectures Apache-2.0 docstring)
- No terms-of-service/data-license page for the aggregated JSON itself was found. Recommendation: do not mirror their JSON; use it as
  an index and fetch/derive from the primary sources (sections 2-5), keeping per-item license strings.

## 2. google-deepmind/formal-conjectures

- Repo: `https://github.com/google-deepmind/formal-conjectures`, license **Apache-2.0** (GitHub API), 1,447 stars, default branch `main`,
  pushed 2026-12-02. Lean 4 + mathlib (`lakefile.toml`, `lean-toolchain`, `lake-manifest.json`). Each .lean file has an Apache header
  "Copyright 2025 The Formal Conjectures Authors". arXiv:2605.13171.
- Top-level: `FormalConjectures/` (problems), `FormalConjecturesUtil/` (attributes, linters, `Metadata`), `FormalConjecturesForMathlib/`,
  `FormalConjecturesTest/`, `scripts/` (`extract_names.lean`, `generate_fc_subsets.py`, `check_erdos_status.py`, ...), `site/` (docs site),
  `docbuild/`, `STATEMENTS.md`, `PROOFS.md`, `AGENTS.md`, `CONTRIBUTING.md`.
- `FormalConjectures/` subdirs and `.lean` file counts (git tree API, `main`, not truncated): ErdosProblems 1027, OEIS 365,
  Wikipedia 215, GreensOpenProblems 79, WrittenOnTheWallII 65, Paper 55, Arxiv 51, Mathoverflow 16, Books 13, Other 10, Kourovka 8,
  Millennium 5, OptimizationConstants 5, OpenQuantumProblems 4, Subsets 4, HilbertProblems 2, LittProblems 1.
  (A file may hold several statements, including `solved` variants and `test`/`API` lemmas, so statements != files.)
- Statement metadata is in Lean attributes (defined in `FormalConjecturesUtil/Attributes/Basic.lean`):
  - `@[category research open]` | `@[category research solved]` | `@[category textbook]` | `@[category test]` | `@[category API]`
  - `@[AMS 11]` (AMS MSC2020 two-digit class; multiple allowed, e.g. `AMS 5 11`)
  - `@[question]` / `@[question value]`: the source poses the statement as a question
  - `@[formal_proof using lean4 at "url"]`, `using formal_conjectures`, `using other_system`; `conditional ... assuming grh`
- Typical file (`ErdosProblems/20.lean`): license header; `module`; `/-! # Erdős Problem 20  *References:* * [erdosproblems.com/20](...) * [Wikipedia](...) * [ErRa60] ... -/`;
  then docstring `/-- Is it true that $f(n,k) < c_k^n$ ... -/` directly followed by
  `@[category research open, question, AMS 5] theorem erdos_20 : ... := by sorry`. Solved variants are named
  `erdos_20.variants.<name>` with `@[category research solved, AMS 5, formal_proof using lean4 at "..."]`.
- How to extract the problem list:
  1. **Cheap, no Lean toolchain (recommended for CI)**: shallow-clone (or fetch tarball) and parse `.lean` with a regex/small parser:
     find attribute blocks `@\[(category [^\],]+(?:[ ,]*[^\]]*)?)\]` followed by `theorem|lemma|def <name>`; take the preceding `/-- ... -/`
     docstring as the statement text, the file-level `/-! ... -/` block for `*References:*` URLs, and `AMS n` numbers. Keep only
     `category research open` (and `research solved` if you want solved context). Namespace + theorem name = stable id
     (e.g. `Erdos20.erdos_20`), identical to lefttosolve's `id`.
  2. Official: `lake exe extract_names [dir|file] [--exclude=..] [--no-docstrings]` (`scripts/extract_names.lean`) reads compiled `.olean`
     and emits names, statements, categories, subjects (AMS), formal-proof links and the question flag. Requires `lake build` of mathlib
     (heavy; large download, many minutes) - not suitable for a 4-core CI job unless cached.
  3. `lefttosolve.com/api/problems?source=...` already carries this extraction (with `upstreamCommit`), see section 1.

## 3. teorth/erdosproblems

- Repo `https://github.com/teorth/erdosproblems` ("A community database for the problems on the erdosproblems.com site"),
  license **Apache-2.0** (GitHub API), pushed 2026-12-01. It holds metadata only (no problem statements); statements are on
  `https://www.erdosproblems.com/<n>`; the site's FAQ page states no content license (no license text found; treat statements as
  all-rights-reserved and link instead; the Lean docstrings in formal-conjectures are the Apache-licensed alternative).
- Data file: **`data/problems.yaml`** (497 KB, one YAML list, **1,221 problems**, numbers 1..1221).
  Also `data/statistics_history.csv`, `schema/problems.schema.json` (JSON Schema), `scripts/`, README table (generated).
  Raw fetch: `gh api -H 'Accept: application/vnd.github.raw' repos/teorth/erdosproblems/contents/data/problems.yaml`.
- Record shape (verbatim from the file):
```yaml
- number: "3"
  prize: "$5000"                 # "no" or "$<amount>"; 109 problems have a dollar prize (14 distinct values; "$500" x32, "$100" x31, "$250" x20)
  informal_status: {state: "open", last_update: "2025-08-31"}
  formal_status: {state: "Lean", last_update: "2026-10-16", url: "https://github.com/openai/math/blob/.../Conclusio...", note: "..."}
  status: {state: "open (Lean)", last_update: "2026-10-16"}   # combined display status
  oeis: ["A003002", "A003003"]   # key present on 1,220 of 1,221 entries (list of A-numbers; may be "N/A"-style placeholders - check)
  formalized: {state: "yes", last_update: "2025-08-31"}
  forum: {posts: 2, proof_claims: 4, proof_claim_posts: 6}    # present on 953 entries
  tags: ["number theory", "additive combinatorics"]
  comments: "..."                # 70 entries
```
- `informal_status.state` counts: open 570, proved 339, disproved 144, solved 104, falsifiable 29, verifiable 9, not disprovable 9,
  decidable 8, not provable 5, independent 4. Combined `status.state` examples: "open", "open (Lean)", "proved (Lean)", "disproved (Lean)",
  "solved (Lean)", "proved", "solved", "disproved".
- Top tags: number theory 576, graph theory 277, ramsey theory 122, geometry 108, additive combinatorics 103, analysis 81, primes 62,
  chromatic number 61, distances 55, unit fractions 49.
- Caveat: README says (2026-10-06) erdosproblems.com no longer displays statuses or solved counts; the repo data stays active but
  the website no longer shows status. Do not link status claims to the website.
- Join key to formal-conjectures: `number` <-> `FormalConjectures/ErdosProblems/<number>.lean` <-> `https://www.erdosproblems.com/<number>`.

## 4. Wikipedia lists

Both lists are CC BY-SA 4.0 text (plus GFDL on older text); attribution requirements: name "Wikipedia", link to the article (or
the revision permalink), indicate the license (CC BY-SA 4.0) with a link, indicate changes, and share derivative text under the same
license. Safest for Lacuna: store only title + short factual one-liner + link + revision id, and keep that text field under
CC BY-SA 4.0 in DATA_SOURCES.md. Do not strip the `{{cite}}` references silently; link to the article instead.

- API (no key): `https://en.wikipedia.org/w/api.php?action=parse&page=<Title>&prop=sections|wikitext&format=json&formatversion=2`.
  Verified for both titles (`List_of_unsolved_problems_in_mathematics`, `List_of_unsolved_problems_in_physics`).
  Use `action=query&prop=revisions&rvprop=ids|timestamp` for the revision id (physics list: revid 1387943544, 2026-11-26).
  Single section: `action=parse&page=..&section=<index>&prop=wikitext`. Rendered HTML: `prop=text`.
- Structure (wikitext): `==`/`===` headings, then bullet lists; one problem per `* ` line (sub-bullets `**` exist),
  first `[[wikilink]]` is usually the problem's own article, text up to `<ref>` is the description. `{{Main|...}}`/`{{see also}}` hatnotes appear.
- **Mathematics**: wikitext 189,646 bytes, 63 sections. Top-level sections: Notable lists, **Unsolved problems** (sections 4-43),
  Problems solved since 2015, See also, Notes, References. Subsections under Unsolved problems: Millennium Prize Problems, Notebooks,
  then per field (Algebra, Analysis, Combinatorics, Dynamical systems, Games and puzzles, Geometry, Graph theory, Model theory and
  formal languages, Probability theory, Number theory, Set theory, Topology) and a second group (Algebra ... Theoretical computer science, Topology).
  Bullets: 619 in the whole page; **492 inside the "Unsolved problems" part** (the entry count to expect, ~500; fewer than the section
  index suggests because many sections are paragraphs). 15 `===` headings for fields in the page.
- **Physics**: wikitext 121,484 bytes, 26 sections. Top-level: Historical problems and lists, **List by topic** (sections 3-16),
  Problems solved in the past 30 years (17-23), See also, References, External links. Topic subsections: General physics, Quantum gravity,
  Quantum physics, Cosmology and general relativity, High-energy/particle physics, Astronomy and astrophysics, Nuclear physics, Fluid
  dynamics, Condensed matter physics, Quantum computing and quantum information, Plasma physics, Biophysics, Foundations of physics.
  Bullets: 138 in the page; **104 in the "List by topic" part**. Exclude the "Problems solved in the past 30 years" and
  "Rapidly solved problems" subsections (they are solved).
- Related category pages for extra entries: `Category:Unsolved_problems_in_mathematics` (`categoryinfo`: 84 members: 78 pages + 6 subcats),
  `Category:Unsolved_problems_in_physics` (67 members: 60 pages + 7 subcats). Template `{{Unsolved}}` transclusion list via
  `list=embeddedin&eititle=Template:Unsolved&einamespace=0` (paged by `eicontinue`); useful for a larger candidate set.
- **Popularity (Wikimedia Pageviews REST API, no key)**:
  `GET https://wikimedia.org/api/rest_v1/metrics/pageviews/per-article/en.wikipedia/all-access/user/<Article_Title>/monthly/<YYYYMMDD>/<YYYYMMDD>`
  Verified: `Riemann_hypothesis` monthly user views 40,661 (2025-11), 39,510 (2025-12), 32,208 (2026-01). Response items:
  `{project, article, granularity, timestamp, access, agent, views}`. Use titles with underscores, URL-encoded, for the article each bullet links to;
  one request per article (~600 articles = 600 requests; add 1 s delay; WMF asks for a descriptive UA). Use `daily` with a 30/90-day sum
  or `monthly` for the trailing 12 months, `agent=user`.

## 5. Open Problem Garden (link-only)

- Site: `https://www.openproblemgarden.org` (Drupal 6-era, nginx 1.10; created 2006-07 by Matt DeVos and Robert Samal; hosted by
  Charles University CS Institute). **No license stated** on the home/about/problem pages (no CC text found) -> link-only, store
  title + URL + subject + importance, no description copy.
- `robots.txt` (dated 2012): `User-agent: *`, **`Crawl-Delay: 10`**, disallows `/*/feed$`, `/*/revisions$`, `/?q=search` etc.; `/op/` and
  `/category/` are allowed. Honour the 10 s delay.
- URL patterns (verified): problem page `https://www.openproblemgarden.org/op/<slug>`
  (e.g. `/op/reconstruction_conjecture`); category index `https://www.openproblemgarden.org/category/<slug>` with paging
  `?page=<n>` (0-based) and sort params `?sort=asc&order=Title`. Category slugs on home: `algebra, analysis, combinatorics, geometry,
  graph_theory, group_theory, logic, number_theory_0, pdes, probability, theoretical_computer_science, topology, unsorted`.
- Category pages are tables with columns Title (link to `/op/<slug>`), Author(s), Imp.¹ (importance stars), Rec.² (recommended for
  undergrads), ~50 problems per page (graph_theory page 0: 55 `/op/` links incl. navigation; pager shows pages 1-4 -> ~230 rows).
- Per-category counts from `/about` sidebar: Algebra 297, Analysis 5, Combinatorics 35, Geometry 29, Graph Theory 228, Group Theory 5,
  Logic 10, Number Theory 49, PDEs 0, Probability 1, Theoretical Comp. Sci. 13, Topology 40, Unsorted 1 -> **713 total**
  (some of the "Algebra" count may be spam, see below).
- Problem page fields: title, `Importance: Outstanding ✭✭✭✭`, `Author(s)`, `Subject`, `Keywords`, `Recomm. for undergrads`, posted-by/date,
  statement, bibliography. Contributions are by anonymous registered users.
- **Spam warning**: the home page "Recent Activity" and `/op/` slugs currently contain SEO spam
  (`/op/dragon_ball_legends_free_chrono_crystals_...`). Filter by importance/subject sanity and a denylist; prefer enumerating via the
  `category/*` pages and drop slugs containing obviously off-topic words, or cross-check against lefttosolve's 12 sampled OPG entries.
- Cost: ~25 index requests at 10 s = ~4 min; titles + links come from index pages only.

## 6. Open "decision models" (typed probabilistic outputs)

### 6.1 Background (what the API looks like)

TypeSafe's **Jev** (released 2026-09-14, closed, hosted) defines the "System One" API:
`POST /v1/systemone` with `{model, state, questions:{<id>:{type, instructions, criteria}}}`, `type` in `choice` (<=255 options),
`noul` (yes/no; answer = probability of true), `score` (ordinal levels; answer = probability-weighted expected level).
Response: `{model, answers:{<id>:{type, choice, confidence, probabilities:{option:p}}}, usage:{input_tokens, output_tokens}}`
(source: `https://docs.typesafe.ai/primitives/choice`). Models read the prompt once (one forward pass, no generation) and read the
logits of the allowed answer tokens (or a small head). So "logprobs over answer tokens" is the mechanism, but the supported
interface is the `/v1/systemone` JSON above, not raw logprobs.

Open serving options for that API:
- **llama.cpp** has a native `/v1/systemone` server endpoint (PR #29818, merged): GGUF converters write `{arch}.decision.type` metadata and a
  decision head; officially supported: laya, julia-1, lev, openjev (+vision), kev. Pre-converted: `ggml-org/{OpenJev,lev,Laya,Julia-1,Kev-4B,Bespoke-Nimble-9B-v3}-GGUF`
  (`llama-server -hf <repo>`). PR table: llama.cpp probabilities match the reference implementation to within 8e-4 (laya),
  1.3e-3 (kev-4b), 1.8e-4 (openjev), 5e-3 (lev), 2.2e-2 (julia-1). Parallel shared-prompt-prefix is supported for causal models
  (the state is read once for N questions).
- **Ollama**: `ollama pull nimble` (alias of `nimble:9b`, Apache-2.0, 9.3-9.5 GB, from Bespoke-Nimble-9B-v2 per the Bespoke
  timeline); endpoint `POST http://localhost:11434/v1/systemone`, 1-64 questions per call, 2-26 options per choice/score, request body
  <= 64 KiB, prompt must fit 8,192 tokens; "not in the Ollama CLI or Python/JS libraries yet" (page fetched 2026-12-02).
  A hackernoon roundup claims "no native systemone in Ollama as of mid-October"; the Ollama library page above is newer.
- Model-specific runtimes: Flide (`pip install flide`; OneJev, CUDA/AMD, MLX on Macs since Flide 0.2.1 2026-11-29), `qev serve --gguf`
  (OneJev, wraps llama.cpp), JevK5 runtime (`github.com/allebee/jevk5`), Kev repo (`github.com/jaredpalmer/kev`, MLX auto-selected on
  Apple Silicon), Nimble repo (`github.com/bespokelabsai/nimble`, MLX/CUDA scorers).

### 6.2 Bespoke Nimble: the license conflict resolved

Source: Hugging Face model cards and API `cardData.license` (fetched 2026-12-02).
| Repo | License | Notes |
|---|---|---|
| `bespokelabs/Bespoke-Nimble-9B` (v1, updated 2026-09-24 to "latest checkpoint", 8,192-token context, <=255 choices, T=1.0) | **Apache-2.0** | LoRA adapter ~165 MiB on `Qwen/Qwen3.5-9B` |
| `bespokelabs/Bespoke-Nimble-9B-v2` | **Apache-2.0** | adapter ~173 MB; needs T=2.179 calibration |
| `bespokelabs/Bespoke-Nimble-9B-v3` | **CC BY-NC 4.0** (non-commercial) | base Qwen3.5-9B itself Apache-2.0, adapter is NC |
| `ggml-org/Bespoke-Nimble-9B-v3-GGUF` | CC BY-NC 4.0 | BF16 17.9 GB, Q8_0 9.5 GB, Q4_K_M 6.3 GB |
| `bespokelabs/Bespoke-Nimble-27B-v3`, `bespokelabs/Nimble-v4-max` (27B, Qwen3.8-27B; tag `v4.1`) | CC BY-NC 4.0 | |
So the conflict is per version: **v1 and v2 are Apache-2.0; v3 and the 27B/v4 weights are CC BY-NC 4.0.** Lacuna (Apache-2.0 code,
no commercial use intended but a redistributable tool) should prefer Apache-licensed weights; v3 is usable only as a local, non-commercial,
not-redistributed benchmark.
Nimble v1 card claims 90.1% label agreement with Jev 1.13's labels vs 93.2% for Jev on 324 held-out items (vs 66.4% base model).
Quality on the community board (see 6.4): v3 public 57.19, v2 public 39.9; v1 not listed on the board snapshot.
Running: only via PyTorch/MLX reference scorer (merge adapter into base; the MLX runner needs the merged bf16 weights, no
quantized MLX support; ~18 GB for bf16 9B), Ollama `nimble` (v2), or GGUF (v3 only).

### 6.3 The other models asked about

- **Kev** (Jared Palmer, `github.com/jaredpalmer/kev`): `jaredpalmer/kev-4b` (Apache-2.0, LoRA r16 + pointer head on `Qwen/Qwen3.5-4B-Base`),
  `kev-9b` (Qwen3.5-9B-Base), `kev-27b`, `kev-0.8b`. Official GGUF: `ggml-org/Kev-4B-GGUF` (BF16 8.4 GB, Q8_0 4.5 GB, **Q4_K_M 3.0 GB**), served by llama.cpp
  `/v1/systemone`. Card claims: out-of-domain accuracy 0.838 (656 q), Brier 0.224; best calibration (Kev 27B ECE 0.022).
  MLX (Apple Silicon, M5 32 GB, bf16, 4B): 8,192-token state prefill 6.6 s new / 0.35 s cached; 16k 14.0 s; peak 10.2 GB. (Only local-hardware
  throughput figure found.) Board score for Kev 4B r10 is low (public 37.95; see 6.4), the 27B is strong (56.69).
- **Laya** (`convaiinnovations/laya`, Apache-2.0, 421 M params, non-autoregressive "RLCD" model, multilingual, 73k-token context in v0.5,
  `pip install laya`): `ggml-org/Laya-GGUF` (BF16 0.84 GB, Q8_0 0.45 GB). Claims ~33 ms per question on a T4 GPU; on CPU the card only gives
  learning cost (0.72 s/answer, 8 threads). Board: balanced 9.21, public 6.19 (very low); `laya-typed-decisions` is a fine-tune variant.
  Tiny and fast but weak on the board.
- **JevK5** (`alibiserikbay/JevK5` = 4B Qwen3.5-4B, `JevK5-9B` v0.3.3, `JevK5-2B`, `JevK5-Lite` = 434M DeBERTa-v3-large; all Apache-2.0;
  runtime `github.com/allebee/jevk5`; readout = softmax over answer-letter logits / calibration temperature 1.316, `knockout_temperature` 1.05).
  GGUF: `alibiserikbay/JevK5-GGUF` (4B v0.3 Q4_K_M 2.71 GB, Q5_K_M 3.07, Q8_0 4.48; 9B v0.3.3 Q5_K_M 6.47, Q8_0 9.53; 2B v0.2 Q8_0 2.0).
  Card: GGUF Q8_0 9B agrees with the HF weights on 229/231 items, Q5_K_M 228, Q4_K_M 222 (lost accuracy). ~16 ms per short decision on an H100 (9B), ~13 ms (4B).
  Board: 9B v0.3.3 public 47.62; 4B v0.3 public 41.14.
- **AutoTrust-JEV-27B v1.1** (`autotrust/AutoTrust-JEV-27B-v1.1`, Apache-2.0, 27.4 B, built on `vllm-sr/d3` + Qwen3.8-27B, bidirectional prefix
  attention). The upstream repo returned HTTP 307 (moved/gated) to my fetch; community builds exist: `netprojects/AutoTrust-JEV-27B-v1.1-MLX-4bit`
  (16 GB, "recommended for Macs with 24 to 32 GB", needs `autotrust-jev27b-mlx`, stock mlx-lm gives wrong answers), `-MLX-8bit`, 35B variants.
  Board: balanced 67.95, public 67.32 (top tier). Too big for the 16 GB CPU box; on an M4 Pro 24 GB it would be very tight (16 GB weights).
- **OneJev 1.6** (`OmniJev/OneJev1.6-{0.8B,4B,9B,27B}`, Apache-2.0, full fine-tunes of Qwen3.5, multimodal, GitHub `OmniJev/OneJev`,
  engine Flide; also llama.cpp via `qev serve --gguf mradermacher/OneJev1.6-4B-GGUF:Q8_0`). GGUF (mradermacher): 4B Q4_K_M 2.71 GB / Q8_0 4.48 GB;
  9B Q4_K_M 5.63 GB / Q5_K_M 6.47 GB / Q8_0 9.53 GB; 0.8B also available. Card: 9B is 6th of 172 models on the board's public part (65.31),
  ECE 0.022. Newer: OneJev 1.7g-31B (2026-11-26, Gemma-4 base, GGUF). Not mentioned in the user's list but the best small Apache candidate found.
- **Others on the board**: `interfaze-ai/lev` (4.66B, Apache-2.0, LoRA on Qwen3.5-4B-Base; GGUF Q4_K_M 3.0 GB; public 39.2),
  `SupersonicLabs/Julia-1` (140.9M, Apache-2.0; GGUF 0.17 GB Q8_0; public 4.24, effectively useless),
  `chaoliangUNSW/Jev-Style-{0.8B-v3,2B-v4.2}` (Apache-2.0, GGUF; public 17 / 46.7), `shgao/rsi-jev-v7.0-vl-4b` (Apache-2.0, 4.7B; public 60.61;
  custom scorer files, no GGUF seen), `Elfsong/jev-ettin-{150m,400m}` and `jev-flan-t5-large` (encoder/T5 heads, 150-400 M, no license tag; public 37.3 / 14.1 / 22.0),
  `openjev/openjev` (27B, CC BY-NC 4.0, ggml-org GGUF Q4_K_M 19.4 GB), `vllm-sr/d3-{mini 4.5B, flash 8.4B}` (Apache-2.0, per hackernoon:
  d3-mini 52.61 and d3-flash 55.79 "Full score", IQ4_XS 4.87 GB). TypeSafe's own **Jev** is closed/hosted (Jev 1.13 public 57.96 on the board).
  "Perplexity Decider v1.1 27.8B" (Apache-2.0, GGUF Q4_K_S 15.3 GB, ~6.5 decisions/s on an M5 Max per hackernoon).

### 6.4 Quality numbers (community "Jev Decision Index")

Source: `https://huggingface.co/spaces/multimodalart/jev-decision-index` -> `data/index.json` (fetched; generated 2026-11-21T14:35Z, 345 models,
37-panel benchmarks, 110k requests; board text says 5 equal-weight areas, 0-100, chance-normalised, abstentions score zero).
Field names per model: `scores.{public_skill, balanced_skill, breadth_skill, balanced_raw}`, `calibration.{acc, ece, brier}`, `latency.{median,p95}` (ms, data-center GPU).
(My reading: `public_skill` = the "public part" score quoted in vendor cards; `balanced_skill` = the harder headline "v" score; unverified mapping.)
Other board versions exist (0.2.1, 0.3.2) and vendor-reported numbers do not always match; use only as a shortlist signal.

| Model (size, license) | public | balanced | ECE | median ms (GPU) |
|---|---|---|---|---|
| Jev 1.13 (closed) | 57.96 | 59.22 | | |
| OneJev1.6-27B (Apache) | 69.55 | 61.46 | | 112 |
| OneJev1.6-9B (Apache) | 65.30 | 53.05 | 0.022 | 42 |
| OneJev1.6-4B (Apache) | 61.95 | 48.88 | 0.025 | 27 |
| OneJev1.6-0.8B (Apache) | 48.76 | 29.58 | 0.035 | 13 |
| RSI-Jev v7.0 VL 4B (Apache) | 60.61 | 49.93 | 0.031 | 64 |
| Bespoke Nimble 9B v3 (CC BY-NC) | 57.19 | 51.06 | 0.123 | 74 |
| AutoTrust-JEV-27B v1.1 (Apache) | 67.32 | 67.95 | 0.067 | 80 |
| Kev 27B (Apache) | 56.69 | 59.56 | 0.022 | 135 |
| JevK5 9B v0.3.3 (Apache) | 47.62 | 44.89 | 0.060 | 40 |
| JevK5 4B v0.3 (Apache) | 41.14 | 36.59 | | |
| Bespoke Nimble 9B v2 (Apache) | 39.90 | 42.06 | | 77 |
| Kev 9B v2 (Apache) | 41.54 | 40.91 | 0.045 | 60 |
| Kev 4B r10 (Apache) | 37.95 | 34.93 | 0.032 | 59 |
| lev 4.7B (Apache) | 39.20 | 35.47 | 0.064 | 71 |
| Jev-Style 2B v4.2 (Apache) | 46.74 | 35.13 | 0.123 | 26 |
| Laya 421M (Apache) | 6.19 | 9.21 | 0.140 | 6 |
| Julia 1 141M (Apache) | 4.24 | 4.75 | | |
| Bespoke Nimble v4.1 Max 27B (CC BY-NC) | 72.74 | 70.03 | | 107 |

### 6.5 Recommendation: what to benchmark for Lacuna

Lacuna's use (rank/score/yes-no on short paper/problem texts, run in CI on 4 cores / 16 GB and locally on an M4 Pro 24 GB): short prompts
(abstract + a few questions, 300-1,500 tokens), so cost is prefill-dominated and the state can be shared across questions.
No CPU inference timing is published for any of these models (only GPU/MLX numbers above). My rough estimate, **(estimate, not measured)**:
4B Q4_K_M on 4 CPU cores prefill ~20-50 tokens/s => 6-30 s per 600-token item, 9B 2x slower; on M4 Pro with Metal roughly 300-800 tokens/s
for 4B and 150-400 for 9B (Kev card: M5 4B MLX bf16 ~1,200 tokens/s prefill on a long state). Benchmark to replace these guesses.

1. **OneJev1.6-4B** (`OmniJev/OneJev1.6-4B`, GGUF `mradermacher/OneJev1.6-4B-GGUF` Q4_K_M 2.7 GB / Q8_0 4.5 GB, Apache-2.0).
   Best quality/size among Apache models on the board (public 61.95 vs Jev 1.13's 57.96; balanced 48.88 vs 59.22; ECE 0.025). Fits 16 GB RAM easily;
   candidate CPU model. Verify that `qev serve --gguf` / stock llama.cpp `/v1/systemone` give calibrated probabilities with these third-party GGUFs
   (GGUF needs the decision metadata; the official ggml-org list covers openjev not OneJev) **(unverified)**.
2. **OneJev1.6-9B** (Q4_K_M 5.6 GB / Q5_K_M 6.5 GB, Apache-2.0): public 65.30; for the M4 Pro 24 GB (Metal) and as quality ceiling; on the 4-core CPU only
   for small batches.
3. **Kev-4B via `ggml-org/Kev-4B-GGUF`** (Q4_K_M 3.0 GB, Apache-2.0) as the baseline with first-class llama.cpp `/v1/systemone` support and the best
   calibration claims; board score is lower than OneJev-4B (37.95 for the r10 checkpoint, might be superseded), so only if (1) cannot be served.
Also worth one run as a quality reference only: **Bespoke Nimble v3 9B GGUF** (public 57.19, CC BY-NC, non-commercial local test only) and, on the Mac,
**AutoTrust-JEV-27B 4-bit MLX** (16 GB, public 67.32) as an "upper bound" labeler to create training labels (not for shipping).
Avoid: Laya and Julia-1 (tiny but ~5-6 public score), JevK5 4B/Kev 4B (weaker than OneJev at same size), 27B+ models on the 16 GB box.
Licensing rule: ship only Apache-2.0/MIT weights; keep CC BY-NC models out of release artifacts.

## 7. Small embedding models for scientific text (CPU-only)

### 7.1 SPECTER2 (Allen AI)

- `allenai/specter2_base`: Apache-2.0, BERT-base (12 layers, hidden 768, 512 positions; ~110M params; `BertModel`), 939k downloads;
  files `pytorch_model.bin`, `tokenizer.json`, `vocab.txt` (WordPiece, SciBERT vocab family). Trained on 6M+ citation triplets, then task adapters
  trained on SciRepEval.
- Adapters (separate repos, need the `adapters` library, PEFT-style bottleneck adapters, file `pytorch_adapter.bin`):
  `allenai/specter2` (= the **proximity** adapter, general-purpose embedding/retrieval, renamed Aug 2023), `allenai/specter2_adhoc_query`
  (short search query), `allenai/specter2_classification` (Apache-2.0), regression adapter, plus an `aug2023refresh` variant trained on post-2018 papers.
  Input convention: `title + [SEP] + abstract`, CLS token (768-d) as the embedding.
- CPU cost: BERT-base ~110M params: roughly 15-40 short abstracts/s on a 4-core CPU with ONNX/torch **(estimate)**. Fine for the CI
  doc-encoding step (pipeline/embed.py), too heavy for a pure-Go query encoder.

### 7.2 model2vec / potion static models

Model2Vec (MIT, `github.com/MinishLab/model2vec`) = per-token static embedding table + mean pooling (+ optional weights), no transformer at inference.
All `minishlab/potion-*` models are MIT.
| Model | Params | Dim | Notes |
|---|---|---|---|
| `minishlab/potion-science-32M` | 31.9 M | 256 | tokenlearn-distilled from `baai/bge-base-en-v1.5`, trained on `scientific_papers` (arXiv + PubMed) |
| `minishlab/potion-science-8M` | 7.56 M | 256 | smaller vocab, same recipe |
| `minishlab/potion-base-32M / 8M / 4M / 2M` | 32.3 / 7.56 / 3.78 / 1.89 M | 512 / 256 / 128 / 64 | general English (bge-base-en-v1.5 tokenizer) |
| `minishlab/potion-retrieval-32M` | 32.3 M | 512 | retrieval-tuned |
| `minishlab/potion-multilingual-128M` | 128 M | 256 | multilingual (BAAI/bge-m3 tokenizer) |
- potion-science-32M verified: `model.safetensors` single tensor `embeddings` F32 shape **[124428, 256]** (127 MB; header JSON
  `{"embeddings":{"dtype":"F32","shape":[124428,256],"data_offsets":[0,127414272]}}`), `config.json`:
  `{"model_type":"model2vec","tokenizer_name":"baai/bge-base-en-v1.5","apply_pca":256,"apply_zipf":true,"hidden_dim":256,"seq_length":1000000,"normalize":true}`,
  `modules.json` (sentence-transformers StaticEmbedding + Normalize), also `onnx/model.onnx`. int8/float16 variants exist via the library's `quantize_to`.
  (Some potion models also ship extra tensors such as `weights`/`mapping`; check each model's safetensors header.)
- Can model2vec distill from SPECTER2? **Yes, in principle**: `model2vec.distill.distill_from_model(model, tokenizer, vocabulary=None, device=None,
  pca_dims=256, sif_coefficient=1e-4, token_remove_pattern=r"\[unused\d+\]", quantize_to=Float32, ...)` takes any HF encoder + tokenizer
  (it embeds each vocabulary token once; optional custom vocabulary, e.g. arXiv/physics terms). Merge the proximity adapter into
  `specter2_base` first (adapters lib `merge_adapter`/export) so you distill the adapted model; then optionally refine with Tokenlearn
  (`github.com/MinishLab/tokenlearn`, trains on mean-pooled teacher embeddings of a corpus). Cost: minutes on CPU for distillation; Tokenlearn needs
  a teacher pass over a corpus (CPU: hours for 100k+ abstracts; fine in CI one-off). Expect a quality drop vs SPECTER2 on citation-style tasks
  (static models ignore word order); validate on the Lacuna linking task before committing. **Important for the architecture**: query-side (static, Go) and
  doc-side (pipeline) must be in the same vector space; either use potion-science for both, or distill SPECTER2 -> static for the query side and use
  SPECTER2 for docs only if the distilled table is trained to match (Tokenlearn does exactly that: regress token vectors onto the teacher's mean pooled outputs).
- Pure-Go inference: **straightforward.** Pipeline = (1) WordPiece tokenization with the model's `tokenizer.json`
  (type `WordPiece`, 124,428 vocab, `BertNormalizer` + `BertPreTokenizer` + `TemplateProcessing`; BERT-style lowercase/accent-strip/CJK split,
  `##` continuation, `[UNK]`), (2) look up rows of `embeddings` (safetensors: 8-byte LE header length + JSON header + raw F32/F16/I8 little-endian
  data, ~60 lines of Go), (3) mean (or weighted mean if a `weights` tensor exists), (4) L2-normalize (`normalize: true`). Drop special tokens
  `[CLS]/[SEP]` the way the Python reference does (check `StaticModel.encode`: it skips them via `token_remove` and clips to `max_length`).
  Gotchas: NFD/accent stripping and Chinese-char handling must match BertNormalizer; test with a golden set of 100 sentences against the Python lib.
- Existing Go code: `github.com/townsendmerino/aikit` (MIT, pure Go no-cgo, 6 stars, pushed 2026-12-02): its `embed` package has `embed.Load`/`embed.StaticModel`,
  WordPiece tokenizer, safetensors loader and L2 norm, "microseconds per text" (claims; source not inspected beyond pkg.go.dev/GitHub metadata).
  Could be vendored or used as a reference; no standalone model2vec Go library found. 
- Recommendation: (a) start with `potion-science-32M` (or 8M: 4x smaller, int8-quantizable to ~8 MB) for both sides, evaluate on Lacuna's
  paper-problem linking; (b) in parallel try `distill_from_model(specter2_base+proximity)` + Tokenlearn on arXiv abstracts; (c) keep SPECTER2
  full model as the offline doc encoder only if (b) wins in recall@k.

## 8. Quick facts for DATA_SOURCES.md

| Source | Format | Count | License of the text we would store | Politeness |
|---|---|---|---|---|
| formal-conjectures | Lean docstrings + attributes | ~1,800 files, thousands of statements | Apache-2.0 | git clone, one per day |
| teorth/erdosproblems | `data/problems.yaml` | 1,221 | Apache-2.0 (metadata only; erdosproblems.com text: no license stated, link only) | one file |
| Wikipedia lists | MediaWiki API wikitext | ~492 math + ~104 physics bullets | CC BY-SA 4.0 (attribute) | 4 API calls + ~600 pageview calls |
| Open Problem Garden | HTML index tables | ~713 (spam included) | none stated: link only | Crawl-Delay 10 s |
| lefttosolve.com | `/api/problems` | 62,684 (math), physics 0 | mixed per item (see 1.4) | 200/page, 1 req / 3-5 s, 314 pages; prefer primary sources |
