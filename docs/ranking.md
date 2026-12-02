# Ranking: backtest, model and decisions

Status: package D1 (2026-12-02). All numbers come from `pipeline/results/*.json`, produced by
`pipeline/retrain.py` (see `pipeline/README.md`). Go inference: `internal/rank/model` (LightGBM text
model read by github.com/dmitryikh/leaves; parity test against Python scores passes to 1e-9).

## 1. Question and protocol

Goal: rank new items of a day/week by predicted impact without user votes, using only what the
crawler can see within the first 7 days.

- **Papers.** Population = arXiv papers whose categories are in Lacuna's live RSS groups
  (AI: cs.AI/LG/CL/CV/RO, stat.ML; math: math.*, math-ph; physics: hep-th/ph, gr-qc, quant-ph, cond-mat*,
  astro-ph*, physics.*), biology excluded exactly as in `internal/feed` (q-bio/bio-ph/med-ph primaries, bio keywords in titles).
- **Label.** OpenAlex citations in the first ~12 months after the arXiv v1 date:
  `c12 = counts_by_year[y] + counts_by_year[y+1] * (m-1)/12` (y, m = v1 year/month). OpenAlex only has yearly
  counts, so citations of the following year are pro-rated linearly (documented approximation; it slightly
  over-counts for papers whose citations accelerate). Lookup by the arXiv DataCite DOI; OpenAlex resolves it also for
  works merged with their journal version, so journal citations count. → mid-rank **percentile within
  (primary field, v1 month)** → relevance grade 0..4 at percentile edges 0.5 / 0.8 / 0.95 / 0.99, gain `2^grade - 1`.
- **Queries** = (primary field, ISO week of v1). **Metric** = NDCG@50 per query, averaged over queries;
  **95 % CI** = paired bootstrap over queries, 2000 resamples (same resampled queries for every method).
- **Splits** (time-held-out): train v1 2022-01..2023-08, validation 2023-09..2023-12, **test 2024**.
  Every choice (hyper-parameters, PCA dims, baseline weights, decision-model stacker) is made on validation;
  the test model is retrained on train+validation with the chosen setting; the test year is evaluated once.
  The shipped model is then retrained on 2022-2024 with the same setting.
- Known leakage-free-ness limits: training labels of late-2023 papers use 2024 citations (counts of other papers,
  never of test papers); HN points and HF upvotes are today's values used as the 7-day value (Algolia/HF have no
  point-in-time history; HN stories get almost all points within ~48 h, HF daily-paper votes within the listing
  days), restricted to stories/listings posted within 7 days of v1.

## 2. Dataset

| | AI | Math | Physics | Total |
|---|---|---|---|---|
| Corpus 2021-09..2024-12 (novelty/topic reference, all papers in RSS groups) | | | | 575,731 |
| Labelled sample 2022-2024 (stratified 470 per field-month, 99.0 % found in OpenAlex) | 16,288 | 16,730 | 16,289 | 49,307 |
| Train / validation / test papers | | | | 27,429 / 5,490 / 16,388 |
| Train / validation / test queries | | | | 264 / 54 / 159 |
| Share with 0 citations in 12 months | 16.9 % | 45.1 % | 19.2 % | |
| Mean citations in 12 months | 5.70 | 0.94 | 2.95 | |
| HN story within 7 days | 0.95 % | 0.08 % | 0.11 % | |
| HF Daily Papers within 7 days (from 2023-05) | 2.0 % | – | – | |
| Abstract links GitHub | 11.9 % | 0.1 % | 0.3 % | |

Sources: arXiv metadata snapshot (HF dataset `librarian-bots/arxiv-metadata-snapshot`, CC0; the arXiv API is blocked
from the dev machine), OpenAlex (keyless, ~510 requests), HN Algolia (8,183 arXiv stories 2021-09..2025-01),
HF Daily Papers (5,118 listings 2023-05..2025-01). No author or affiliation data is used anywhere.

## 3. Features (papers)

Exact definitions and constants: `internal/rank/model/features.json` (ordered; Go must follow it).
Signals: `hn_points`, `hn_comments`, `hf_upvotes` (log1p / log1p(p99 of train), NaN before HF Daily Papers existed),
`cross_sources`, `has_code`. Structure: `n_categories` (cross-lists), `n_fields`, `field_id`, `license_code`,
`cat_rate` (smoothed train percentile of the primary category). Text: `title_words`, `abstract_words`,
`title_colon`, `abstract_numbers`. Embedding (model2vec `minishlab/potion-science-32M`, doc = title + ". " + abstract):
`novelty` = 1 − max cosine to same-field papers of the previous 90 days; `cluster_rate` (64 spherical k-means
centroids); `topic_growth` = log growth of the paper's cluster over the last 30 days vs. the 60 days before, minus
the field's growth; `topic_share`; `emb_pc1..16` (PCA, selected on validation).
Age normalisation for live items younger than 7 days: value / min(1, age/T) with T_hn = 1 d, T_hf = 2 d
(prior, no history available to fit it; daily snapshots will provide it).

## 4. Results (test year 2024, NDCG@50, mean [95 % CI])

| Method | Overall | AI | Math | Physics |
|---|---|---|---|---|
| Recency only | 0.326 [0.312, 0.340] | 0.338 [0.317, 0.362] | 0.316 [0.296, 0.336] | 0.322 [0.297, 0.350] |
| Signals only (HN-style gravity) | 0.390 [0.369, 0.412] | 0.517 [0.486, 0.549] | 0.321 [0.300, 0.342] | 0.332 [0.305, 0.362] |
| Signals only (no gravity) | 0.414 [0.392, 0.439] | 0.561 [0.524, 0.597] | 0.323 [0.302, 0.347] | 0.358 [0.330, 0.388] |
| **LightGBM lambdarank** | **0.588 [0.568, 0.608]** | **0.652 [0.623, 0.680]** | **0.578 [0.543, 0.613]** | **0.534 [0.507, 0.565]** |

Paired bootstrap of LightGBM minus the best baseline per resample: +0.152..+0.196 (95 % CI).
**Gate: passed** – LightGBM's CI does not overlap any baseline's CI, overall and in every field.
Selected on validation: 15 leaves, min_data_in_leaf 50, 16 PCA dims, 412 rounds, learning rate 0.05
(validation NDCG@50 0.578; baselines on validation: recency 0.316, signals 0.397, signals without gravity 0.411).
Most important features (gain): cluster_rate, cat_rate, novelty, cross_sources, embedding PCs, abstract length.

Reading: day-1 social signals cover < 1 % of math/physics papers, so "signals only" is close to recency there;
the learned model gains mostly from what every paper has (category, topic cluster, novelty, text form).

The shipped model runs in Go (`lacuna rank`, §9): features computed from the store match `pipeline/features.py`
on a fixture corpus to 6.4e-7 and the leaves scores equal the Python LightGBM scores (`internal/rank/parity_test.go`).

## 5. Repositories

Status: package D2b (2026-12-02). Numbers from `pipeline/results/backtest_repos.json` (`pipeline/repos.py`).

**Why GH Archive.** GitHub no longer lists the stargazers (with `starred_at`) of other users' repositories (REST
404/401, GraphQL empty edges; checked 2026-12-02 on a 2,400-repo sample and ggml-org/llama.cpp), so star histories
come from [GH Archive](https://www.gharchive.org) (one gzipped JSON file per hour, free, meant for bulk download).

**Extraction** (`pipeline/gharchive.py`, `.github/workflows/gharchive.yml`, one Actions job per block). A block =
3 consecutive creation weeks + 1 week tail (every repo gets its first 7 days) = 672 hourly files. Each file is
streamed once (`curl | gzip -dc | grep`, nothing stored, sequential per job); kept are WatchEvent (= star),
ForkEvent and repository CreateEvent of repos whose numeric id is in the id range of repos created in the block
(ids grow with creation time). Output per block: repos with ≥ 2 stargazers (first star / fork per user, creation
description), 2–5.5 MB. A broken transfer is retried from the start of the hour; 9 hours whose transfer had failed in
the first run (2023-10 ×3, 2025-01 ×4, 2025-04 ×2) were re-streamed (`--repair`) and replace the partial data.

| Block (creation weeks) | Split | Run | Job runtime |
|---|---|---|---|
| 2023a (2023-02-27..03-19), 2023c (2023-10-02..22) | train | [46932321210](https://github.com/tobiasbarthold/lacuna/actions/runs/46932321210) | 13.2 / 31.6 min |
| 2024a (2024-02-05..25) | train | [46925161259](https://github.com/tobiasbarthold/lacuna/actions/runs/46925161259) | 30.5 min |
| 2024c (2024-10-07..27) | validation | [46935226744](https://github.com/tobiasbarthold/lacuna/actions/runs/46935226744) | 27.0 min |
| 2025a (2025-01-13..02-02), 2025b (2025-04-07..27), 2025c (2025-07-07..27) | test | [46932321210](https://github.com/tobiasbarthold/lacuna/actions/runs/46932321210) (+ repairs in 46935226744) | 44.0 / 28.8 / 17.7 min |

Volume: 7 blocks × 672 = 4,704 hourly files (+ 14 for the id ranges, 9 repairs), 160 M event lines scanned,
≈ 0.55 TB streamed (hour files are 97–156 MB, sampled), 3.2 runner-hours in total, ~30–45 min wall clock per run
(blocks in parallel, free public-repo minutes). The plan was capped at 7 blocks (≈ 2/3 of a year of hours would have
been 9 blocks) after the first block; all blocks end before 2025-09 because GH Archive payloads changed in late 2025
(ForkEvent.repo = the fork, no repository CreateEvents). Today's metadata (label, topics, language) for the 179,549
repos that could reach 2 stars in 7 days: GraphQL `nodes(ids:)`, 100 per request, 1,797 requests, 43 min
(`pipeline/fetch_repo_meta.py`).

**Population.** Non-fork repos created in the block, ≥ 2 stars at age 7 d, in a Lacuna field by the live source's
rules (`internal/feed/github.go`): a live topic (machine-learning ≥ 3 stars, mathematics / lean4 / physics /
quantum-computing ≥ 2) or a `feed.Classify` keyword in name + description + topics; biology excluded. The live
search itself only returns keyword repos from 15 stars on; that stricter **live population** (2,526 repos) is
evaluated separately. Of the 112,938 repos with ≥ 2 stars in 7 days, a further 35,699 created-public repos are deleted
or private today and cannot be labelled (survivor bias: the label is defined on repos that still exist).

**Label, queries, splits.** Label = stars today (2026-12, i.e. 1.4–3.8 years after creation) → mid-rank percentile
within (field, ISO creation week) → grades as for papers. Queries = (field, creation week); a repo is listed in every
field it belongs to. Train = 2023a, 2023c, 2024a (5,649 repos, 27 queries), validation = 2024c (1,984, 9),
**test = 2025a–c (8,148 repos, 27 queries)**, evaluated once with the setting chosen on validation (model refit on
train + validation). Median stars at 7 d: 3; median stars today: 9–13; corr(log stars_7d, log stars today) = 0.74.

**Features** (age ≤ 7 d only, no owner data): stars at 1 / 3 / 7 d (NaN when the live search could not have returned
the repo yet, i.e. below its query minimum), forks at 7 d, n_fields, field_id; optional groups chosen on validation:
`n_tags` (topics + language; today's topics, possibly leaky) and text (description words, arXiv/paper mention,
language, licence, potion-science-32M cluster rate, 16 embedding PCs). Validation NDCG@50 of the best setting per
group: signals 0.846, +tags **0.873** (selected: 7 leaves, min_data 20, 263 rounds), +text 0.852, +text+PCA 0.854,
+tags+text+PCA 0.859; baselines on validation: live signals formula 0.827, stars only 0.829.

**Baselines.** recency (newest first); signals = the live signals-only formula for repos
(`internal/rank` `DefaultSignalsSpecs[repo]` at age 7 d: 2 · star velocity + stars + 0.5 · forks, each
log1p / log1p(p99); trending and HN terms have no history); stars at 7 d only; stars with HN-style gravity.

**Result (test 2025, NDCG@50, mean [95 % CI], paired bootstrap over queries, 2,000 resamples):**

| Method | Overall | AI | Math | Physics | Live population |
|---|---|---|---|---|---|
| Recency only | 0.411 [0.326, 0.495] | 0.114 [0.083, 0.154] | 0.538 [0.514, 0.561] | 0.581 [0.529, 0.634] | 0.696 [0.622, 0.768] |
| Signals only (live formula) | **0.855 [0.818, 0.889]** | 0.771 [0.714, 0.825] | **0.902 [0.878, 0.927]** | 0.891 [0.836, 0.941] | **0.938 [0.910, 0.964]** |
| Stars at 7 d only | 0.853 [0.815, 0.887] | 0.768 [0.709, 0.827] | 0.896 [0.874, 0.920] | **0.894 [0.835, 0.945]** | 0.930 [0.900, 0.956] |
| Stars with gravity | 0.659 [0.616, 0.697] | 0.540 [0.482, 0.598] | 0.732 [0.698, 0.767] | 0.705 [0.671, 0.735] | 0.814 [0.770, 0.856] |
| LightGBM (signals + tags) | 0.852 [0.821, 0.883] | **0.785 [0.742, 0.829]** | 0.887 [0.857, 0.916] | 0.883 [0.827, 0.934] | 0.933 [0.908, 0.957] |

Paired difference LightGBM − best baseline per resample: [−0.016, +0.009] (95 % CI). **Gate: not passed.** The
learned model beats recency and gravity clearly but is statistically indistinguishable from the signals-only formula
(and from plain stars at 7 d): early stars already explain the long-term rank (gain: stars_7d 1,687 vs. forks_7d 197,
n_fields 187, n_tags 171, stars_3d 147), and neither star dynamics nor description text add measurable ranking
power on held-out time. More blocks would narrow the CIs (~±0.035 now) but cannot create a gain that the point
estimates do not show. Consequence: **no repo model is shipped**; repos stay on the signals-only formula, which this
backtest validates as the best of the measured rankers (0.855 vs. 0.411 for recency). `repos.py` exports
`internal/rank/model/kinds/repo/` automatically if a future rerun (e.g. with the daily snapshot's signal series)
passes the gate.

## 6. Models (Hugging Face)

Hugging Face exposes no historic download or like timeline: `/api/models/<id>` returns `downloads` (last 30 days),
`downloadsAllTime` and `likes` as of now; `/api/models/<id>/likers` lists users without timestamps;
a downloads-history endpoint does not exist (404, checked 2026-12-02). A label "downloads/likes after N months" for
models created in the past therefore cannot be reconstructed – **technically impossible** with keyless public data.
Consequence: models are ranked by the signals-only formula for now (hf_likes, hf_downloads, hf_trending,
cross-source count, normalised per source and age), and the daily snapshot records `signals` rows
(item_id, name, value, observed_at) for every model from day one; after ≥ 6 months of snapshots these series give
day-1 features and 6-month labels to train a model ranker with the same pipeline.

## 7. Decision-model features (Jev-like)

Candidates (Apache-2.0 weights, from `docs/research/sources-and-models.md` §6.5): **OneJev1.6-4B**
(`mradermacher/OneJev1.6-4B-GGUF` Q4_K_M, 2.7 GB) and **Kev-4B** (`ggml-org/Kev-4B-GGUF` Q4_K_M, 3.0 GB).
OneJev1.6-9B was not run: its CPU cost is ~2× the 4B's, which already misses the budget (below).

Serving: Ollama 0.34.2 (the installed version) cannot load these qwen35 GGUFs
(`check_tensor_dims: tensor 'blk.32.attn_norm.weight' not found`), so both run on llama.cpp `llama-server`
(Homebrew build 12774). OneJev has no decision head in the GGUF; it is read the way its Flide plugin reads it
(prompt `onejev-labels-v2`: system turn, `<state>` block, question, lettered options, "Answer with one letter",
chat template with thinking off; probability = softmax over the option-letter logits of the next token, temperature 1).
Kev ships decision metadata and is served by llama.cpp's native `/v1/systemone` (all questions in one call; score
questions limited to 10 levels there, rescaled to 0..10).

Questions per paper (state = title + first 300 words of the abstract): novelty (score 0..10), concrete result
(yes/no), addresses a known open problem (yes/no), significance (score 0..10). Features: expected level / P(yes).

Protocol (`pipeline/decision.py`, no test tuning): the base LightGBM model (§4) supplies candidates. A stacker is fit
on validation (top-12 of each of the 54 validation queries = 648 papers): LightGBM lambdarank (4 leaves) and a linear
blend `z(base) + w · mean z(decision features)` with w on a grid; the better one on validation is used. Test: the
top-10 of each test query in every 4th ISO week of 2024 (40 queries, 390 papers; reduced to bound local LLM time) are
re-ranked by the stacker, everything else keeps the base order; NDCG@50 over the full query lists; paired bootstrap.

Earlier local measurements (MacBook as a 4-CPU proxy with an older llama.cpp, build 12774; superseded by the
Actions numbers below): OneJev 64 s/paper (10 papers), Kev 42.7 s/paper (5 papers); Metal ~3-5 s/paper. A first local
stacking run had scored only validation candidates (600 papers), so it contained no test evidence.

Evaluation on GitHub Actions (review I5, `.github/workflows/decision-eval.yml`, run
[46966939942](https://github.com/tobiasbarthold/lacuna/actions/runs/46966939942)): the 1,038 benchmark papers (648
validation + 390 test) were scored for both models on standard free `ubuntu-latest` runners (4 vCPU = AMD EPYC 9V45,
2 cores x 2 threads, 16 GB, CPU only), llama.cpp b12927 prebuilt CPU binary (`llama-server -c 8192 -np 1 -t 4`),
Q4_K_M GGUFs downloaded from Hugging Face in each job, 40 shards per model, 20 jobs in parallel (one paper at a
time per job). Per-paper results: `pipeline/results/decision_{onejev4b,kev4b}.jsonl.gz`; stacking evaluation
`pipeline/decision.py evaluate` (numbers: `pipeline/results/decision_*.json`).

| Model (Q4_K_M, runner CPU) | s/paper mean / median / p90 | prompt tokens/paper | runner-hours for 1,038 papers |
|---|---|---|---|
| OneJev1.6-4B (4 questions, 4 calls) | **44.1** / 42.3 / 73.6 | 1,763 | 12.7 |
| Kev-4B (one `/v1/systemone` call) | **57.0** / 56.1 / 88.2 | 1,381 | 16.4 |

(Smoke test of 3 papers on an idle runner: OneJev 25 s, Kev 78 s; the mean over 1,038 papers is the number to use. The
MacBook proxy of the earlier text, 64 / 43 s, was in the same range.) Daily volume ~3,000 items: **OneJev 36.8 h/day,
Kev 47.5 h/day** of one 4-vCPU runner, i.e. 18x / 24x the 2 h/day budget; within 2 h a single runner scores only
~160 (OneJev) / ~126 (Kev) papers. Several parallel jobs would be possible on free Actions (20 concurrent), but that is
~19 / 24 jobs of 2 h every day, far beyond "4 CPU, 16 GB, < 2 h/day".

Held-out test result (stacker fit on validation, test = top-10 of every 4th ISO week of 2024, NDCG@50 over the full
query lists, 39 queries, paired bootstrap over queries, 2,000 resamples):

| Model | validation choice (NDCG@50 on the 648 val papers: base / LGB stacker / linear) | test base | test with decision features | difference [95 % CI] |
|---|---|---|---|---|
| OneJev1.6-4B | LGB stacker (0.756 / 0.925 / 0.774, in-sample) | 0.588 [0.553, 0.627] | 0.603 [0.568, 0.639] | +0.014 [-0.002, +0.030] |
| Kev-4B | LGB stacker (0.756 / 0.919 / 0.767, in-sample) | 0.588 [0.553, 0.627] | 0.597 [0.564, 0.632] | +0.008 [-0.010, +0.028] |

Validation correlation of the answers with the relevance grade (top-12 per query, 648 papers): OneJev significance 0.30,
novelty 0.17, open problem 0.09, concrete -0.06; Kev significance 0.28, novelty 0.12, open problem 0.09, concrete -0.10.
The two other validation numbers (stacker 0.92 vs base 0.76) are in-sample and only used to choose the stacker.
Both models give a small positive point estimate on the held-out year, but both confidence intervals contain 0:
no significant NDCG gain (the test set is bounded to 390 re-ranked papers in 39 queries; the interval is wide, so a gain
of up to ~+0.03 cannot be excluded, and an effect of that size at 18-24x the time budget is not worth shipping).

**Verdict: not adopted for the shipped daily ranking** (criterion 5: only what raises NDCG significantly *and* fits the
Actions runner is adopted). Measured on the Actions runner, both models fail the time condition by 18-24x for the full
daily volume, and neither passes the significance condition on the held-out year (OneJev +0.014 [-0.002, +0.030],
Kev +0.008 [-0.010, +0.028]). A top-~150/day prefilter job would fit the 2 h, but would re-rank only the head of the
list, which is exactly the setting measured here (top-10 of each query), with the non-significant gain above.
Decision features stay available as an optional local LLM feature (`internal/llm`, Ollama/llama.cpp backends) for
users who re-rank their own top candidates. Nimble 9B v3 (CC BY-NC, cannot be shipped) was run as a quality reference only:
see below.

Nimble 9B v3 (`ggml-org/Bespoke-Nimble-9B-v3-GGUF` Q4_K_M, CC BY-NC 4.0, same `/v1/systemone` path as Kev; measurement
only, the weights cannot be shipped): only the throughput was measured. 5 completed shards (130 papers) of the
cancelled run [46985427924](https://github.com/tobiasbarthold/lacuna/actions/runs/46985427924) give **100.8 s/paper**
(median 92.9, max 159) = ~84 h/day for 3,000 items, 42x the budget. The full 1,038-paper run was cancelled after 1.5 h
(5 of 40 shards done, ~90 min per shard) because the time condition of criterion 5 is already failed by a wide margin
and the license excludes adoption; no NDCG result exists for it.

Reproduce: `gh workflow run decision-eval.yml -f models='["onejev4b","kev4b"]' -f shards=40`, then
`gh run download <run> -n decision-<model> -D pipeline/data/decision_<model>` and
`pipeline/.venv/bin/python pipeline/decision.py evaluate --out pipeline/data/decision_<model>/<model>.jsonl`
(needs `pipeline/data/base_scores.json` from the local backtest).

## 8. Problem ranking

Reference implementation: `pipeline/problems.py`; Go port `internal/rank/problems.go` (`lacuna rank`, parity test
against `problems.score_all` on 40 fixture rows, max diff ≤ 1e-6).

score = 0.35 · fame + 0.25 · momentum + 0.20 · centrality + 0.20 · tractability, each in [0, 1]:

- fame = 0.5 · sat(Wikipedia pageviews last 30 d, 100k) + 0.3 · sat(citations of the stating source, 1k) + 0.2 · sat(prize USD, 1M), with sat(x, ref) = min(1, log1p(x)/log1p(ref))
- momentum = sat(papers linked in the last 90 days, 20)
- centrality = mid-rank percentile of PageRank in the problem graph
- tractability = 0.4 · [Lean statement] + 0.3 · min(partial results, 3)/3 + 0.3 · difficulty score (easy 1, medium 0.6, hard 0.3, famous/very hard 0.1, unknown 0.5;
  lefttosolve's numeric difficulty x ∈ 0..100, higher = harder, maps to 1 − x/100 – it covers ~62k of the 65k problems)
- solved problems score 0; ties broken by id.

There is no historic label for "a problem worth working on", so the weights are a documented prior, not fitted;
every component is also its own sort order in the UI.

Inputs in Go: pageviews = Wikimedia REST per-article user views summed over the 30 days ending yesterday, fetched by
`lacuna rank` through `internal/httpx` (cached 20 h, `wikimedia.org` 200 ms spacing) for every wiki-backed problem
(meta `wiki_article` of Wikipedia-list entries, `en.wikipedia.org` URLs in meta `wikipedia` of formal-conjectures /
Erdős entries; max over a problem's articles), stored as problem signal `wiki_pageviews_30d`; offline runs use the
latest stored value, else the catalog crawl's 90-day sum / 3. Since R3 the Wikipedia links among the references of
formal-conjectures / Erdős entries count too (wiki-backed problems 440 → 998, 470 distinct articles).
Citations = max of (a) INSPIRE citations of the stating paper for paper questions and (b) OpenAlex `cited_by_count` of
the problem's stating literature (`rank.StatingWorks`): the arXiv paper of a lefttosolve "arXiv abstracts" entry
(`lts:arxiv-<id>`, 3,355 problems) and the arXiv / DOI links among the references of formal-conjectures and Erdős
entries (1,402 problems, 542 distinct works); max over a problem's works. Fetched keyless by `lacuna rank` (100 DOIs
per request, arXiv DataCite DOIs resolve merged journal versions, ≤ 200 requests per run, stored as problem signal
`openalex_citations` and refreshed weekly). Coverage of the fame inputs (64,857 problems): before R3 (snapshot
2026-12-02 18:29) fame > 0 for 768 problems (1.2 %; pageviews 440, prize 269, INSPIRE citations 61; 387 distinct
fame values); after R3 the candidates are 998 wiki-backed problems (pageviews) and 4,757 problems with stating works
(3,355 lts arXiv entries + 1,402 formal-conjectures/Erdős) – the measured after-coverage comes from the first run with
the new code (run 46973432817, handoff R3). The 35.7k MathOverflow- and 18.4k OEIS-derived lefttosolve problems still
have no fame signal except prizes. Momentum counts papers published in the 90
days before the reference time that address the problem (best embedding hit ≥ threshold) or are linked by an
exact/community/LLM edge – the same rule as `lacuna link`'s momentum_7d/30d. Centrality = percentile of `pagerank`.
Partial results = status partial (no other source marks partial progress yet).

## 9. Go inference (`lacuna rank`, package D2a)

`lacuna rank [--full] [--offline] [--top N] [--json]` runs after `lacuna link` (`internal/rank`, workflow `link.yml`).
Everything time-dependent uses the DB's **reference time** = latest crawl sighting (`MAX(item_sources.seen_at)`), never
the wall clock, so the same DB (incl. its previous scores) gives byte-identical scores (`TestDeterministic`: 1 vs 4
workers; `TestRunEndToEnd`: incremental rerun and `--full` give the same scores). Scores are rounded to 1e-9.

**Papers – LightGBM.** Features exactly per `features.json` from the store: text/categories/licence from `items`
(primary category from the `primary:<cat>` tag that the arXiv source now adds, because merging sorts tags; legacy rows
fall back to their first category tag), doc vectors from `vectors` (potion-science-32M int8, the encoder of the
training data), novelty / cluster / topic growth against all DB papers with vectors in the 90 days before the paper's
day (same field, strictly earlier days, as in `features.py`). Day-1 signals: HN counts only if the item was seen on
HN < 8 days after v1, HF only for an hf-papers sighting < 8 days after v1; value = last observation ≤ v1 + 8 d (else
the first later one), divided by min(1, a/T) for observations at age a < T (T_hn = 1 d, T_hf = 2 d; a floored at T/4,
so at most ×4). Papers without categories (HN/HF/INSPIRE-only) get n_categories 1 and cat_rate 0.5; papers without a
vector get NaN for the embedding features (LightGBM's missing branch). Parity (`internal/rank/parity_test.go`,
fixture from `pipeline/rank_fixture.py`, which runs `features.PaperData` + `Featurizer.from_spec` + the Python
LightGBM on a 426-paper corpus stored through the real store): 72 papers × 34 features, max |Go − Python| = 6.4e-7,
scores equal (|diff| 0); `internal/rank/model` checks the 50 `testvectors.json` rows to 1e-9.
Incremental: a paper is rescored when it has no stored score, was published in the last 10 days and has an HN / HF
Daily Papers sighting (the only inputs that change later – all other features look at strictly earlier days), or the
model digest changed (meta `rank.scorer.paper`); `--full` rescores all and gives the same scores (test).

**Other kinds – signals only** (no historic labels, §5/§6), raw = Σ w_s · log1p(v_s)/log1p(p99_s) + w_x · (sources − 1)
with v_s the latest value, age-normalised like the paper signals (maturity T in days), p99_s over all items of the
kind with v_s > 0 (100 if fewer than 10):

| Kind | Terms (weight, T) | w_x |
|---|---|---|
| repo | gh_star_velocity (2, –), gh_stars (1, 7 d), gh_stars_today (1.5, –), gh_forks (0.5, 7 d), hn_points (1, 1 d) | 0.5 |
| model | hf_trending (2, –), hf_likes (1.5, 7 d), hf_downloads (1, 30 d), hn_points (1, 1 d) | 0.5 |
| post | hn_points (2, 1 d), hn_comments (1, 1 d) | 0.5 |
| article | hn_points (2, 1 d), hn_comments (1, 1 d) | 1 |
| question | mo_score (2, 2 d), mo_views (1, 2 d), mo_answers (0.5, 2 d) | 0.5 |

**Per-kind model registry.** `rank.Registry` maps kinds to scorers. A trained model for another kind (e.g. D2b's repo
ranker) is dropped in as `internal/rank/model/kinds/<kind>/ranker.txt` (LightGBM text, `version=v3` header as written
by `backtest.write_model`) + `features.json` (`rank.KindSpec`): features are `{"signal": "gh_stars", "at_days": 7,
"transform": "log1p"}` (value at item age ≤ at_days, age-normalised with T = at_days, NaN if never observed) or
builtins (`age_days`, `cross_sources`, `title_words`, `n_fields`, `field_id`, `has_code`, `n_tags`). It replaces the
signals formula automatically (`TestKindModelDropIn`: tiny Python-trained repo model, Go = Python to 1e-9).

**Comparable impact and views.** Raw scores are only comparable within a kind, so
`impact` = mid-rank percentile of raw among items of the same kind and primary field whose feed date lies in the
trailing 30 days (same-day items included), shrunk to 0.5 by n/(n + 5) for small groups. Feed date = published_at;
for non-papers first_seen_at when published_at is unknown or > 30 days older (an old repo trending now is news now).
**Top** = −ln(1 − impact) · 2^(−age/3 d) (tail-emphasised: a top-1 % item stays above a fresh top-10 % one for ~3 days);
with a period filter the UI sorts by `impact` inside the period. **New** = feed date (no stored score).

**Scores table** (owner_kind / scorer): item `raw`, `impact`, `top`; problem `problem_score`, `fame`, `momentum`,
`centrality`, `tractability`, `momentum_90d` (count), `pageviews_30d` (count; wiki-backed problems only), plus link's
`pagerank`, `momentum_7d`, `momentum_30d`. Meta: `rank.scorer.<kind>`, `rank.ref_time`, `rank.last_summary`.

Novelty and topic growth look at the 90 days before a paper; the DB alone holds only what the crawler has seen, so
`lacuna rank` reads the arXiv reference corpus (§10). A window the corpus does not cover gets the field's training
medians for novelty / topic_growth / topic_share instead of values from a partial window, and such papers are rescored
once the coverage grows (meta `rank.corpus_cover`).

**Run on GitHub Actions** (link workflow, run [46927505811](https://github.com/tobiasbarthold/lacuna/actions/runs/46927505811),
4-CPU runner, reused crawl DB + fresh feed crawl: 3,044 items, 64,768 problems; after `lacuna link`):

| Step | Wall time | Notes |
|---|---|---|
| `lacuna rank` cold (all 2,518 papers scored, pageviews fetched) | 2 min 19 s | pageviews 2 min 11 s (451 articles of 440 wiki-backed problems, 200 ms spacing); paper features + LightGBM 0.24 s; writing 64,768 × 7 problem scores 7.7 s; max RSS 116 MB |
| `lacuna rank --offline` incremental | 10.2 s | 216 papers rescored (recent with HN/HF sightings), paper scoring 37 ms |

Steady-state cost estimate: `BenchmarkPaperFeatures` = 7.7 ms per paper against a 90-day window of 90k same-field
papers (one Apple core), i.e. ~3,000 new papers/day ≈ 25 s CPU; `--full` over a year of papers ≈ 2 h CPU (not needed
daily).

Sanity check – top 10 of that run (`lacuna rank --top 10`, abbreviated titles):

- **Top, AI (all kinds):** post "Objections to 'AI'"; paper Deep Hilbert–Galerkin Methods for Partially Observed
  Stochastic Control; post The Bitter Lesson Ate Your AI Factory; post Amazon Ergo: a fast, cost-effective open-weights
  model; repo obra/superpowers; model Lightricks/LTX-2.5; repo elementalsouls/Claude-BugHunter; paper Sharp Minimax
  Rates for Learning Lipschitz Operators; paper Sharp error asymptotics for batch optimal transport; repo
  cathrynlavery/diagram-design.
- **Papers by model score, AI:** Universal Procedural Boundary Decision Map; VeriScope (verification-ready Verilog);
  TerminalWorld Multimodal; RoMA: VLM as universal robot policy; Manina-4B-HD GUI grounding; Video Models as Generative
  Renderers; OpenEmbed (frontier multimodal embeddings, open data/code/weights); Omni-modal Compression can be
  Surprisingly Simple; Fast 4-bit KV-Cache Decoding on Hopper; ShowNow speculative streaming for world models.
- **Top, math:** Delta-encoded Ising engine for MIMO detection; Spectral Frontiers; Secure offloading in UAV relay IoT
  networks; Slimmable graph condensation; Movable antennas in FDD MIMO; Glueball bound state and mass gap in SU(2)
  lattice gauge theory; Secant acceleration of DC iterations; partitioned BEM-FEM fluid-structure framework; Deep
  Hilbert–Galerkin methods; Pareto-optimal OTFS-ISAC pilot reordering.
- **Top, physics:** Two-loop space-like splitting amplitudes from SCET; Spectral Frontiers; clustering of dynamical
  dark energy; Quarkonium in the quark-gluon plasma; dark-matter admixed neutron stars; Glueball mass gap; KEDFS Euclid
  Deep Field South DR1; BEM-FEM fluid-structure; 21 cm signatures of mass-varying dark matter; hidden supermassive
  black-hole binaries.
- **Problems, math:** Erdős Problem 78; Goldbach's conjecture; Skewes's number; Collatz conjecture; simple zeros of ζ on
  the critical line; abc conjecture; (m,k)-perfect numbers; Wieferich primes; integer factorization in P; MLC
  (Mandelbrot locally connected). **Physics:** quantum gravity; Yang–Mills theory; problem of time; Yang–Mills existence
  and mass gap; holographic principle; dark energy; interpretation of quantum mechanics; emergence of spacetime;
  nuclear astrophysics; cosmic inflation. **AI:** mostly paper questions and MathOverflow questions on gradient
  descent / neural networks (the AI catalog is small: 111 problems).

Reading: titles look sensible – the AI Top mixes the day's most discussed HN posts, trending repos/models and the
model's top papers (each at its kind's percentile); the paper model favours benchmarks/systems/open-model papers in AI
and large surveys/catalogues in astrophysics, consistent with 12-month citations. (This run still put information-theory /
signal-processing papers into "Math" through the automatic math.IT alias of cs.IT; since R3 the item fields come from
the primary category plus genuine cross-lists – aliases math.IT, math.MP, stat.TH, cs.NA only count as primary –, see
§10 for the Math top list afterwards. The model features keep the training mapping.) Pageviews of formal-conjectures problems use the max over all articles a file cites, so several
problems of one file share a generic article's views (e.g. three at 48k); fame is capped at 100k views anyway.

## 10. arXiv reference corpus: live features vs training (review I3)

The paper model's `novelty`, `topic_growth` and `topic_share` compare a paper with the papers of its field in the 90
days before its v1 date; training used the complete arXiv corpus (§2). Live, the DB only holds what the crawler has
seen, so before R3 the first scored papers had a window of 0–1 days. Since R3:

- **Corpus** (`internal/corpus`, `lacuna corpus update`): every arXiv paper of the last 100 days whose categories map
  to a Lacuna field with the training mapping (`feed.ArxivFields`, biology excluded as in `fetch_arxiv.py`), with its
  v1 day and the potion-science-32M int8 vector of `title + ". " + abstract` (= `pipeline/embed.py` doc text).
  Source: arXiv OAI-PMH (`oaipmh.arxiv.org/oai`, metadata format arXivRaw, sets cs/math/physics/stat; records listed
  by datestamp, so the first run harvests the 100-day window and later runs only the days since the last run).
  Stored in `<data-dir>/data/corpus.db`, published by the daily workflow as release asset `corpus-<version>.db.zst`
  and not shipped in the user snapshot (≈ 45k–75k vectors; users only need it to rank a self-crawled DB).
- **Ranker**: corpus papers join the window (deduplicated with DB papers by arXiv id); a target paper is featurised
  on its v1 day from the corpus (as in training, also for the HN/HF observation windows), else its feed date.
- **Fallback**: a window the corpus does not cover (no corpus file, seed not finished, or a DB-only run before the
  first DB paper + 90 days) gets the field's training medians (`internal/rank/model/corpus_fallback.json`, made by
  `pipeline/corpus_stats.py`) for the three corpus features; `cluster_rate` and the PCs need no history. The last 4
  days of a window may still lack not-yet-announced papers (`CoversMostly`).
- **Rescoring**: meta `rank.corpus_cover` records the coverage the scores were computed with; papers whose window was
  not fully covered then are rescored when the coverage grows (e.g. once after the seed, and fresh papers for a few
  days while their last days fill in). Unchanged scores are not rewritten (M2).
- Every run writes the quantiles of the scored papers' corpus features to meta `rank.paper_feature_stats`.

Quantiles (5 / 25 / 50 / 75 / 95 %) of the corpus features: training = labelled 2022–2024 sample
(`pipeline/results/corpus_feature_stats.json`); "before" = the 2,499 papers of the 2026-12-02 snapshot featurised
against the DB alone (the pre-R3 behaviour, reproduced offline with `lacuna rank --full` and a corpus file that
declares everything covered but holds no papers).

| field | feature | training | before (DB only) |
|---|---|---|---|
| AI | novelty | 0.117 / 0.145 / **0.167** / 0.193 / 0.244 | 0.159 / 0.198 / **0.225** / 0.258 / 0.321 |
| AI | topic_growth | −0.336 / −0.126 / **0.009** / 0.148 / 0.387 | −5.09 / −3.30 / **−2.61** / −1.87 / −1.12 |
| AI | topic_share | −4.25 / −3.46 / **−3.12** / −2.89 / −2.55 | −5.50 / −3.71 / **−3.01** / −2.20 / −1.53 |
| Math | novelty | 0.129 / 0.180 / **0.221** / 0.264 / 0.338 | 0.247 / 0.295 / **0.335** / 0.380 / 0.453 |
| Math | topic_growth | −0.195 / −0.069 / **0.001** / 0.067 / 0.179 | −2.79 / −2.79 / **−2.79** / −1.69 / −1.00 |
| Math | topic_share | −4.77 / −3.24 / **−3.00** / −2.83 / −2.56 | −3.89 / −3.89 / **−3.89** / −2.79 / −2.10 |
| Physics | novelty | 0.147 / 0.190 / **0.221** / 0.253 / 0.309 | 0.204 / 0.263 / **0.311** / 0.373 / 0.467 |
| Physics | topic_growth | −0.213 / −0.076 / **−0.001** / 0.077 / 0.212 | −2.52 / −2.52 / **−1.42** / −0.52 / 0.02 |
| Physics | topic_share | −5.11 / −3.62 / **−3.38** / −3.15 / −2.89 | −5.56 / −5.56 / **−4.46** / −2.26 / −1.10 |

Reading "before": with one day of history every paper's cluster looked like it had shrunk (topic_growth ≈ −2.6 instead
of ≈ 0, i.e. far outside the training range) and novelty was biased up by 0.06–0.11; the model's third most important
feature (§4) was out of distribution for every live paper.

**After (corpus):** the first workflow run with the corpus is
[46973432817](https://github.com/tobiasbarthold/lacuna/actions/runs/46973432817) (dispatched 2026-12-02 21:27 UTC; still
running when package R3 stopped). Its quantiles are in the published snapshot's meta `rank.paper_feature_stats`
(`sqlite3 lacuna.db "SELECT value FROM meta WHERE key='rank.paper_feature_stats'"`) and its corpus size in the step
log (`lacuna corpus status`); the column belongs here (handoff R3). By construction the live window now has the training
population (all arXiv papers of the categories, v1 days, same encoder and text); the remaining expected difference is
corpus density: 2026 has ~1.4–2× the papers per 90 days of 2022–2024 (training: AI 16.2k, Math 11.7k, Physics 17.7k
per 90 days), which lowers novelty somewhat (more near neighbours) and leaves topic_growth/topic_share (ratios) about
unchanged.

**Math top list after the field fix (I9)**, 2026-12-02 data (`lacuna repair` + `lacuna rank --offline`, Top view,
papers with field Mathematics): Spectral Frontiers (math.QA); Joint Spaceport Support Network Planning (eess.SY
primary, genuine math.OC cross-list); Deep Hilbert–Galerkin Methods (math.OC); FLEX-E linear feasibility solver
(math.OC); partitioned BEM-FEM fluid–structure (math.NA cross-list); Secant Acceleration of DC Iterations (math.OC);
Sharp error asymptotics for batch optimal transport (math.ST); portfolio fourth moments (math.ST); high excursion
clusters of Gaussian random fields (math.PR); Glueball mass gap in SU(2) lattice gauge theory (math-ph cross-list).
No information-theory/wireless paper is left (before: MIMO detection, UAV offloading, movable antennas, OTFS pilot
reordering in the top 10).
