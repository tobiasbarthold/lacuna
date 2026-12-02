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

Planned: GitHub repos created 2024-01..06 with the live source's topics (machine-learning, mathematics, lean4,
physics, quantum-computing); features = stars within 1/7 days from stargazer timestamps, label = stars after
182 days (`pipeline/fetch_github.py`, `pipeline/repos.py`, binary search over stargazer pages).

Result: **technically impossible with public data as of 2026-12-02.** The repo search worked (3,339 candidates,
2,400 sampled), but GitHub no longer lists the stargazers of other users' repositories: REST
`GET /repos/{o}/{r}/stargazers` (also with `Accept: application/vnd.github.star+json`) returns 404 with an
authenticated token and 401 anonymously, and GraphQL `stargazers { starredAt }` returns empty edges – checked on
every sampled repo and on ggml-org/llama.cpp. Without star timestamps neither the 7-day features nor the 6-month
label exist for past repos (GH Archive WatchEvents would work but means ~400 GB of hourly dumps, or paid BigQuery).
Consequence: repos are ranked signals-only (gh_stars, gh_star_velocity, cross-source count, normalised per source
and age), and the daily snapshot's `signals` time series (gh_stars with observed_at) becomes the training data:
after ≥ 6 months of snapshots `repos.py` can train on them (`fetch_github.py` detects the missing access and skips).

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

Throughput (measured, Q4_K_M, llama.cpp, CPU only `-ngl 0 -t 4` on the M-series MacBook as a 4-CPU proxy, other
jobs running): **OneJev1.6-4B 64 s/paper** (4 questions, ~1,640 prompt tokens incl. re-read question suffixes,
26.9 prefill tokens/s; 10 papers), **Kev-4B 42.7 s/paper** (one `/v1/systemone` call; 5 papers). On Metal: ~3 s/paper.
Daily volume ~3,000 items → 53 h (OneJev) / 36 h (Kev) of CPU per day on such a runner; GitHub's 4-vCPU runners are
slower per core than Apple P-cores. The 2 h/day budget allows at most ~110 (OneJev) / ~170 (Kev) papers per day even
in the best case, i.e. only a prefiltered top-N.

Quality (validation, partial, correlation with the relevance grade inside the base model's top-12 per query):
OneJev (254 papers) significance 0.36, novelty 0.25, open problem 0.16, concrete −0.01 (base score 0.27);
Kev (151 papers) significance 0.31, novelty 0.19, open problem 0.08, concrete −0.09 (base 0.23).
So the significance/novelty answers carry signal beyond the base ranking among the top candidates.

Partial stacking run (OneJev, `decision.py evaluate` on the 600 scored papers, `pipeline/results/decision_onejev4b_partial.json`):
mean 4.94 s/paper on Metal; validation correlations significance 0.305, novelty 0.182, open problem 0.123,
concrete −0.038; on validation the LightGBM stacker beats the base order (NDCG@50 0.937 vs 0.754, in-sample, chosen).
The 600 papers cover only validation candidates, so no test paper was re-ranked: test NDCG@50 base 0.588
[0.553, 0.627] = with decision features (diff 0.000, 39 queries). There is no held-out evidence of a gain yet.

**Verdict: not adopted for the shipped daily ranking.** The CPU cost for the daily volume exceeds the 2 h/day budget
by > 15×; only a top-~100/day re-rank would fit, and its held-out NDCG effect is unmeasured (the partial run scored no test papers). Decision features stay available as an optional local LLM feature (`internal/llm`, Ollama/llama.cpp
backends) for users who re-rank their own top candidates; revisit when the pending test result shows a significant gain
and a prefiltered top-N job is measured on a real Actions runner.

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
latest stored value, else the catalog crawl's 90-day sum / 3. Citations = INSPIRE citations of the stating paper for
paper questions (0 otherwise: no other source gives a citation count yet). Momentum counts papers published in the 90
days before the reference time that address the problem (best embedding hit ≥ threshold) or are linked by an
exact/community/LLM edge – the same rule as `lacuna link`'s momentum_7d/30d. Centrality = percentile of `pagerank`.
Partial results = status partial (no other source marks partial progress yet).
