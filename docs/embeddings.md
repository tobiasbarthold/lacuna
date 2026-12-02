# Embeddings and linking (package C)

Lacuna links papers to open problems and problems to each other with text embeddings, ranks
problems by graph centrality (PageRank) and shows "movement" (newly linked papers per problem).
Everything here is measured; the scripts live in `pipeline/embed/`, the Go code in
`internal/embed` and `internal/link`, the command is `lacuna link`.

## 1. Constraint

The app embeds user text ("Idee → Probleme", e.g. *Alcubierre warp drive*) in **pure Go, CGO-free**,
in the same vector space as the stored document vectors. A static (model2vec-style) model meets this:
per-token embedding table + mean pooling + L2 norm, no transformer at query time. A transformer doc
encoder (full SPECTER2) could only be used if a static model shares its space and the measured gain
justifies a Python step in the daily pipeline.

## 2. Eval sets (`pipeline/embed/fetch_eval.py`, cached, ~70 OpenAlex requests)

- **(a) paper→paper**: 297 arXiv papers from 2023–2024 (D1's corpus, ≈100 each AI / math / physics,
  seeded). Relevant = their OpenAlex `referenced_works` that have an abstract (≤ 15 sampled per paper,
  ≥ 3 required): 3,128 relevant papers.
- **(b) problem→paper**: google-deepmind/formal-conjectures files whose module doc or problem
  docstring cites papers (arXiv ids / DOIs): query = file heading + first research-problem docstring
  (as `lacuna crawl --catalog` stores it), relevant = the cited papers with title + abstract
  (OpenAlex, arXiv corpus fallback): 477 problems, 526 papers.
- **Distractors** (both sets): 20,000 random corpus papers (seeded). Pool sizes 23,128 and 20,526.
- Metrics per query: recall@10 = |relevant ∩ top 10| / min(10, |relevant|); MRR = 1/rank of the first
  relevant. 95 % CIs from 2,000 bootstrap resamples of queries; Δ = paired difference to
  potion-science-32M on the same resamples.

## 3. Results (`pipeline/embed/eval.py`)

| model (query / docs) | (a) paper→paper recall@10 | MRR | Δ recall@10 | (b) problem→paper recall@10 | MRR | Δ recall@10 |
|---|---|---|---|---|---|---|
| **potion-science-32M** (256-d, static) | **0.277** [0.252, 0.303] | 0.629 [0.585, 0.676] | – | **0.349** [0.309, 0.389] | 0.316 [0.278, 0.354] | – |
| potion-base-8M (256-d, static) | 0.241 [0.217, 0.265] | 0.582 [0.533, 0.631] | −0.036 [−0.050, −0.022] | 0.329 [0.290, 0.370] | 0.283 [0.247, 0.319] | −0.019 [−0.039, −0.001] |
| specter2-static, PCA 256 (distilled) | 0.176 [0.157, 0.196] | 0.470 [0.426, 0.519] | −0.101 [−0.119, −0.084] | 0.159 [0.130, 0.192] | 0.130 [0.105, 0.156] | −0.190 [−0.225, −0.155] |
| specter2-static-768 (distilled, no PCA) | 0.145 [0.129, 0.163] | 0.433 [0.388, 0.481] | −0.132 [−0.151, −0.112] | 0.147 [0.118, 0.178] | 0.124 [0.099, 0.151] | −0.202 [−0.239, −0.166] |
| SPECTER2 full (base + proximity adapter, CLS) – upper bound | 0.354 [0.329, 0.379] | 0.753 [0.713, 0.796] | +0.077 [+0.056, +0.098] | 0.438 [0.393, 0.481] | 0.371 [0.331, 0.411] | +0.089 [+0.049, +0.130] |
| cross: specter2-static-768 query / SPECTER2 docs | 0.004 [0.001, 0.007] | 0.017 [0.010, 0.027] | −0.273 [−0.299, −0.248] | 0.004 [0.000, 0.010] | 0.004 [0.003, 0.005] | −0.345 [−0.385, −0.306] |

95 % bootstrap CIs in brackets; Δ is paired against potion-science-32M. SPECTER2 full embeddings are
cached as float16 (cosine std 0.039, float16 error ~1e-3); all static rows are float32.

Notes:
- `specter2-static` = `model2vec.distill` of `allenai/specter2_base` with the proximity adapter
  (`allenai/specter2`) active, CLS pooling per token (SPECTER2's own pooling), SIF weighting,
  PCA 256 (or none: 768-d). It is far below potion-science-32M: a static distillation keeps
  SPECTER2's vocabulary but loses the contextual citation signal, while potion-science-32M was
  tokenlearn-trained on scientific text.
- The `cross` row is the only way full SPECTER2 docs could serve Go queries: recall@10 0.004, i.e. the
  static distillation does **not** share SPECTER2's space (its un-PCA'd vectors are nearly degenerate,
  cosine 0.9965 ± 0.0015 between any two texts). Tokenlearn could regress a static table onto
  SPECTER2 outputs, but the query side would then at best match the static rows, which are already
  well below potion-science-32M.
- potion-base-8M (general English) is significantly below potion-science-32M on both sets.

**Decision (updated 2026-12-02, review B2): hybrid.** `minishlab/potion-science-32M` stays the
encoder for everything that embeds text at query time in Go (idea → problems, search, For you; also
D1's ranking features), because no static model shares SPECTER2's space (`cross` row). The **graph** –
paper↔problem and problem↔problem edges, and therefore movement and momentum – is built from **full
SPECTER2** (base + proximity adapter, CLS), computed in Python on the Actions runner
(`pipeline/embed/specter_link.py`, §4a): +0.077 [+0.056, +0.098] recall@10 paper→paper and +0.089
[+0.049, +0.130] problem→paper over potion, and on the linking task itself (paper → 1,603 problems)
recall@5 0.501 [0.459, 0.543] vs 0.341 [0.301, 0.378]. problem↔problem uses the ensemble of both spaces
(§4), which is measurably better than either alone. SPECTER2 vectors never enter the snapshot.

## 4. Linking thresholds (`pipeline/embed/calibrate.py`; `thresholds.py`, `paper2problem.py`)

Lacuna uses **top-k + threshold**. The published graph is built with SPECTER2 (hybrid, §4a); the potion
thresholds apply only to local `lacuna link` runs without a kNN file. All numbers below come from
`calibrate.py` (95 % bootstrap CIs, 2,000 resamples of papers / problems; no model is loaded, it reads
the embeddings cached by `eval.py` and `paper2problem.py`).

| edge | SPECTER2 (published) | potion-science-32M (local fallback) |
|---|---|---|
| item→problem `addresses` | the item's best problem, SPECTER2 cos ≥ **0.94** | best problem, cos ≥ 0.75 |
| item→problem `mentions` | top 5 per item, cos ≥ **0.93** | top 5, cos ≥ **0.70** (was 0.65) |
| problem↔problem `related` | mutual top 5 by the ensemble score ≥ **6.0**, one-sided if ≥ 8.5 (near-duplicates); weight = SPECTER2 cos | mutual top 5, cos ≥ 0.70 (one-sided ≥ 0.90) |

Ensemble score = (cos_potion − 0.2930) / 0.1309 + (cos_specter2 − 0.7977) / 0.0431 (each space
normalised by mean / std of random problem–paper pairs of eval set b); 6.0 ≈ potion 0.70 and SPECTER2
0.925 together.

**Paper → problem** (526 cited papers → all 1,603 formal-conjectures problems; "citing" = the problem
cites the paper, a *lower bound* on precision because related but uncited problems count as false):

| | recall@5 | `addresses`: papers linked | `addresses`: best problem is citing | `mentions` per paper | `mentions` citing | true top-5 hits kept |
|---|---|---|---|---|---|---|
| potion, 0.75 / 0.65 (old) | 0.341 [0.301, 0.378] | 57.4 % | 0.265 [0.213, 0.314] | 4.05 | 0.078 [0.068, 0.088] | 89 % |
| potion, 0.75 / 0.70 (new fallback) | | 57.4 % | 0.265 [0.213, 0.314] | 3.35 | 0.081 [0.070, 0.093] | 77 % |
| **SPECTER2, 0.94 / 0.93** | **0.501 [0.459, 0.543]** | 34.0 % | **0.514 [0.442, 0.587]** | 1.95 | **0.163 [0.141, 0.185]** | 60 % |
| SPECTER2, 0.935 / 0.925 | | 46.8 % | 0.472 [0.413, 0.532] | 2.63 | 0.141 [0.125, 0.157] | 70 % |
| SPECTER2, 0.95 / 0.94 | | 14.4 % | 0.684 [0.579, 0.789] | 0.84 | 0.242 [0.202, 0.287] | 39 % |

At matched recall SPECTER2 halves the noise: potion at 0.75 keeps 55 % of the true top-5 hits at
citing share 0.082, SPECTER2 at 0.935 keeps 49 % at 0.198. The chosen `addresses` cut is the first one
where even the lower bound says *most* best hits are real (0.51). Momentum and "new" badges count only
`addresses` and exact/community/LLM edges (§5).

**Random pairs** (eval set b, problem vs random paper, expected spurious problems per paper among 65k
before top-k):

| potion t | true pairs kept | random ≥ t | spurious / paper | | SPECTER2 t | true pairs kept | random ≥ t | spurious / paper |
|---|---|---|---|---|---|---|---|---|
| 0.65 | 0.597 | 1.3 % | 862 | | 0.92 | 0.492 | 0.12 % | 77 |
| 0.70 | 0.438 | 0.54 % | 347 | | 0.93 | 0.321 | 0.030 % | 19 |
| 0.75 | 0.267 | 0.15 % | 98 | | 0.94 | 0.187 | 0.0046 % | 3 |
| 0.80 | 0.145 | 0.023 % | 15 | | 0.95 | 0.097 | 0.0004 % | 0 |

SPECTER2 cosines are compressed into ~[0.8, 0.97] (random pairs: median 0.79, 99.9th percentile 0.92);
mean-centring spreads them but separates *worse* (more random pairs at equal recall), so raw cosines are used.

**Problem ↔ problem** (truth: two of the 1,603 problems cite a common paper; 129 problems have such a partner):

| space | recall@5 of co-citing problems | Δ vs potion | mutual top-5 edges at the threshold: share co-citing |
|---|---|---|---|
| potion-science-32M | 0.383 [0.307, 0.464] | – | 0.450 [0.349, 0.550] (cos ≥ 0.70) |
| SPECTER2 | 0.375 [0.306, 0.446] | −0.008 [−0.073, +0.054] | 0.388 [0.302, 0.474] (cos ≥ 0.925) |
| **ensemble** | **0.436 [0.358, 0.518]** | **+0.053 [+0.013, +0.092]** | 0.488 [0.400, 0.576] (score ≥ 6.0) |

SPECTER2 alone is no better than potion between short problem statements (it was trained on
title + abstract), so problem↔problem uses the ensemble, the only variant measurably better than potion.
Between formal-conjectures problems most mutual top-5 pairs pass any threshold (the pool is dense);
the threshold matters for isolated problems in the broad 65k catalog.

### 4a. Hybrid on the Actions runner

Daily (`snapshot.yml`, block "SPECTER2 hybrid linking"): `lacuna link --embed-only` (potion vectors) →
`specter_link.py` restores the vector cache from the Actions cache (`specter2-v1-*`, float16, 68,003 rows =
103 MB; HF model cache 782 MB), embeds only rows whose text hash is new (problems + items of the last 60 days;
budget 20 min, checked every 512 rows), saves the cache, writes the kNN file (3.8 MB gzip) → `lacuna link
--knn`. If any of this fails, `lacuna link` runs without `--knn`: the stored SPECTER2 edges stay and only new
items are linked with potion. A kNN file that still lacks problems never switches a potion graph to SPECTER2.

Runner throughput (BERT-base, 4 vCPUs, torch 2.8 CPU): 2.1–2.8 abstracts/s, 6–15 problem statements/s
(depends on the runner CPU). Measurements:

| run | what | time |
|---|---|---|
| [46973432817](https://github.com/tobiasbarthold/lacuna/actions/runs/46973432817) | first daily run without cache: install 0.5 min, 4,096 of 68,003 rows in the 20-min budget (chunks of 2,048 overshot to 25 min; now 512) | step 25.4 min, workflow green |
| [46986152680](https://github.com/tobiasbarthold/lacuna/actions/runs/46986152680) | one-off full embedding (`specter2.yml`): 6 parallel shards × ~10.6k rows, 11.5–28 min each; merge + kNN (problem↔problem 38 s, item→problem 1.7 s) 2 min; `lacuna link --knn` 4.2 s, 306 MB RSS | 32 min wall |
| [46992182014](https://github.com/tobiasbarthold/lacuna/actions/runs/46992182014) | daily run with the full cache: 65 new rows embedded (6 s), kNN 88 s, step 131 s; `lacuna link --knn` 10 s; LLM questions 21 min | workflow 29.6 min, green |

`lacuna link` itself drops from ~7.5 min (Go problem↔problem brute force at 256-d) to seconds. A normal day
brings ~2,500 new items, of which ~2,000 papers/questions are embedded (posts, repos, models and articles
are title-only and get no SPECTER2 edges, see §4b): ~13–16 min at 2.1–2.8 abstracts/s, capped by the
20-min budget, so the daily workflow is estimated at ~45–50 min (< 1 h; measured so far: 29.6 min with 65 new rows, 47 min for the budget-capped first run); a backlog (e.g. a lost cache) is
worked off within the budget each day, or at once with `specter2.yml` (~32 min wall on 6 runners).

### 4b. Real data (snapshot of 2026-12-02: 64,925 problems, 3,078 items)

| | potion (published before) | SPECTER2 hybrid (run 46986152680) |
|---|---|---|
| edges `addresses` / `mentions` / `related` (embed) | 389 / 6,267 / 57,212 | 224 / 1,450 / 63,773 |
| items with an embedding edge | 1,751 | 602 |
| max papers linked to one problem (hub) | 77 | 21 |
| max PageRank / max momentum 30d | 8.35 / 11 | 10.15 / 4 |
| "Quantum gravity" movement | 18 papers incl. "Flat-band systems: … quantum metric" (cos 0.67) | none linked (page falls back to "close by meaning (not linked)") |
| **blind-judged relevant: random `addresses`** | **7/40 = 0.17 [0.09, 0.32]** | **23/40 = 0.57 [0.42, 0.71]** |
| blind-judged relevant: random `mentions` | 1/40 = 0.03 [0.00, 0.13] | 6/40 = 0.15 [0.07, 0.29] |

Judging: 160 random paper→problem pairs (40 per row, from `scripts/specter2-report.sh`), shuffled, model and
cosine hidden, judged by a separate model instance ("same specific topic, a researcher following the problem
would want to see it", unsure = no); 95 % Wilson intervals. Consequences: momentum and *new* badges count only
`addresses` and exact/community/LLM edges, and the problem page's movement list hides embedding `mentions`
(still in the graph for export/MCP neighbours) – at 15 % they are not "mostly real". On the published
snapshot (run 46992182014) title-only items still produced spurious `addresses` (HF model
"lrahimi24/applio-fp8" → "Tic-tac-toe variants", HN titles → generic paper questions), so SPECTER2 links only
`paper` and `question` items (the eval sets and the judged sample are papers). Remaining hubs are
generic LLM/heuristic paper questions ("We ask whether …"); recall for broad problems such as quantum
gravity is lower (a reverse problem→paper top-k would help).

So the embedding edges are *suggestions ranked by similarity*; exact edges carry the certainty:

- `origin=citation`: the problem's source cites the paper (arXiv id / DOI in the statement or the
  formal-conjectures `references`), the problem was extracted from the paper (`paper_id`), the
  lefttosolve upstream is a MathOverflow question (`mo:<n>`) → `mentions`; a paper whose title or
  abstract names "Erdős Problem #n" / erdosproblems.com/n → `addresses`.
- `origin=source`: formal-conjectures `X.variants.Y` → `related` (X→variant), `X.parts.Y` →
  `depends_on` (X needs its part), nested Wikipedia list entries (`meta.parent`) → `related`.
  lefttosolve "reductions" are files on the site without a machine-readable target, so they are not used.
- `origin=community` / `llm`: allowed by the schema; `lacuna link` never deletes them.

## 5. Graph scores

- `pagerank`: weighted PageRank over all problems (damping 0.85, uniform teleport, dangling mass
  spread uniformly, sorted node order, ≤ 200 iterations or L1 change < 1e-10). `related` (and
  community/LLM edges of other types) count both ways, `A depends_on B` is the arc A→B and
  `A implies B` the arc B→A. Stored scaled to mean 1.
- `momentum_7d` / `momentum_30d`: distinct papers published in the last 7 / 30 days that `address` the
  problem or are linked by an exact / community / LLM edge (plain embedding `mentions` do not count),
  per problem (only non-zero rows are stored). The same rule decides which linked papers the app flags
  as *new* (watchlist badges, "n new since your last visit"; `internal/server` `strongLink`): mentions
  are listed on the problem page but never counted (review I4).
- Hubness (measured on the Actions crawl, 64,768 problems / 3,031 items): with one-sided top-5
  `related` edges and all mentions counted, a few generic problems collected most links (max PageRank
  20.1, momentum up to 202 papers in 30 days). Mutual top-k plus the momentum rule above bring this to
  max PageRank 8.3, max `related` degree 50 (mean 2.8, 40,334 problems with ≥ 1 neighbour) and max
  momentum 11. `store.ProblemMovement(id, since)` lists
  them newest first (one row per paper, its strongest edge).

## 6. Go encoder and index

- Model file `model-potion-science-32M` (33.5 MB: int8 rows + float32 row scales + vocab + tokenizer
  spec), built by `scripts/publish-model.sh` (`pipeline/embed/export_model.py`), uploaded to the
  GitHub release `models`, downloaded on first use into `<data dir>/models/` and verified by sha256.
- Tokenizer: BertNormalizer (clean text, CJK padding, NFD accent strip, lowercase) + BertPreTokenizer +
  WordPiece, model2vec's truncation (512 × median token length characters, unknown tokens dropped,
  512 tokens), mean pooling, L2 norm.
- **Parity** (`internal/embed/parity_test.go`, 100 strings incl. LaTeX, CJK, accents, control chars,
  > 512 tokens): token ids identical for all 60 checked strings, min cosine vs Python float32 model2vec
  **0.99994**.
- Vectors: `vectors.blob` = 0x01 + float32 scale + 256 int8 (261 bytes; float16 blobs 0x02 are also read).
- Search: brute-force int8 dot products, top-k heap: **18.6 ms per query over 170,000 × 256 on one core**
  (Apple M-series, `TestSearchLatency`); **13.2–13.9 ms per idea query over the real 64,768 problems on
the Actions runner** (`lacuna link --query`). Encoding one abstract takes 31 µs (`BenchmarkEncode`).

## 7. Actions evidence

Workflow `.github/workflows/link.yml` (ubuntu-latest, 4 CPUs): crawl → `lacuna link` cold,
incremental, `--full`, idea queries, sample edges.

Run [46910045945](https://github.com/tobiasbarthold/lacuna/actions/runs/46910045945) (crawl: 3,031 items,
64,768 problems; code before the hub fix):

| step | time | notes |
|---|---|---|
| model download (releases API) + load | 2.6 s | 33.5 MB, sha256 verified |
| embed 3,031 items + 64,768 problems | 2.4 s | |
| item→problem (3,031 × 64,768) | 19.5 s | 392 `addresses`, 6,359 `mentions` (embed) |
| problem↔problem (64,768²) | 6 min 57 s | one-sided kNN, 208,456 `related` (superseded, see below) |
| exact references + source structure | 2.5 s | 127 citation edges (1 addresses, 126 mentions), 1,623 `related` + 4 `depends_on` (source) |
| PageRank + momentum | 1.5 s | 64,768 PageRank scores |
| total cold / incremental (nothing new) / `--full` | 7 min 26 s / 4.9 s / 7 min 21 s | peak RSS 288 MB |

After the hub fix (mutual top-k, momentum rule; same crawl, run offline locally on the downloaded
`crawl-db` artifact, 12 cores): problem↔problem 36 s, 57,211 `related` (embed) edges, momentum for
325 (7d) / 333 (30d) problems, max PageRank 8.3. Confirmed on Actions in run
[46917852785](https://github.com/tobiasbarthold/lacuna/actions/runs/46917852785) (fresh crawl: 3,036 items,
64,768 problems): cold `lacuna link` **4 min 40 s** (embed 1.8 s, item→problem 12.4 s, problem↔problem
4 min 20 s, exact 1.8 s, scores 0.8 s; peak RSS 274 MB), `--full` 4 min 34 s; edges: 391 `addresses` +
6,355 `mentions` (embed), 127 citation, 57,211 `related` (embed), 1,623 `related` + 4 `depends_on`
(source); PageRank for 64,768 problems; momentum for 325 (7d) / 333 (30d) problems. Reusing the crawl
artifact failed there with "HTTP 503: Egress is over the account limit" (the workflow then crawls).

Idea queries (top hits): "twin prime conjecture bounded gaps" → twin-prime / maximal-prime-gap problems at
cos 0.70–0.78; "spectral gap of random regular graphs" → spectral-gap problems at 0.62–0.76;
"Alcubierre warp drive" → best cos 0.31 (nothing related: the catalog has 325 physics problems and no
warp-drive entry) — callers should treat cos < 0.5 as "no match".
