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

**Decision: `minishlab/potion-science-32M` for documents and queries** (MIT; also D1's ranking
encoder, so the stored vectors serve ranking features too). Full SPECTER2 is significantly better as a
doc↔doc encoder (+0.08 / +0.09 recall@10, CIs exclude 0), but no static model shares its space, so
it cannot serve the Go query side; it would also need a BERT-base pass in the daily pipeline (here
≈ 40 min on CPU for 23k abstracts, and ~70k problems on a full rebuild). Rejected for now; the
`vectors.model` column allows adding SPECTER2 doc vectors later purely for paper↔problem edges
(hybrid: SPECTER2 for linking, potion for queries) if link quality becomes the bottleneck.

## 4. Linking thresholds (`pipeline/embed/thresholds.py`, `paper2problem.py`)

Static cosines are compressed (random scientific pairs have median 0.28–0.40), so global thresholds
alone separate poorly; Lacuna uses **top-k + threshold**:

| | value | evidence |
|---|---|---|
| item→problem `mentions` | top 5 per item, cos ≥ 0.65 | paper→problem retrieval over all 1,603 formal-conjectures problems: recall@5 0.341; hits below 0.65 are 19 % of top-5 hits but only 11 % of the true ones |
| item→problem `addresses` | the item's best problem, cos ≥ 0.75 | best hits ≥ 0.75 are a citing problem in 24–28 % of cases vs 5–8 % below 0.65 (lower bound: related but uncited problems count as false) |
| problem↔problem `related` | top 5 per problem, cos ≥ 0.70, stored once per pair (max cos) | median cosine of citing paper pairs 0.685; random pairs exceed 0.70 with rate 1.2 % |

Threshold table (problem→cited paper vs random paper, 70k problems per paper):

| t | recall of true pairs | random pairs ≥ t | spurious problems per paper before top-k |
|---|---|---|---|
| 0.60 | 0.696 | 2.7 % | 1,879 |
| 0.65 | 0.597 | 1.3 % | 929 |
| 0.70 | 0.438 | 0.54 % | 374 |
| 0.75 | 0.267 | 0.15 % | 105 |
| 0.80 | 0.145 | 0.023 % | 16 |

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
- `momentum_7d` / `momentum_30d`: distinct linked papers (any edge type/origin) published in the last
  7 / 30 days, per problem (only non-zero rows are stored). `store.ProblemMovement(id, since)` lists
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
  (Apple M-series, `TestSearchLatency`); ACTIONS_LATENCY.

## 7. Actions evidence

ACTIONS_EVIDENCE
