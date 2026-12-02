# Handoff C – embeddings, linking, graph

## Done
- Model choice by measurement (docs/embeddings.md): potion-science-32M for docs **and** queries.
  Eval sets + scripts in pipeline/embed/ (fetch_eval.py, eval.py, thresholds.py, paper2problem.py);
  pins in requirements.txt (export) and requirements-eval.txt (eval: torch, transformers, adapters).
- internal/embed: pure-Go model2vec inference (BertNormalizer + BertPreTokenizer + WordPiece, added
  tokens, model2vec truncation, weights/mapping support), int8 model file, release download with sha256
  (`embed.Ensure`, `embed.LoadDefault`), vector blobs (int8 0x01 / float16 0x02), brute-force int8 top-k
  `Index` (+ `SearchParallel`). Parity test vs Python: min cosine 0.99994 on 100 strings, token ids exact.
- Release asset https://github.com/tobiasbarthold/lacuna/releases/download/models/model-potion-science-32M
  (scripts/publish-model.sh; sha256 pinned in internal/embed/download.go).
- internal/link + `lacuna link [--full] [--query TEXT] [--model-file F]`: embeds missing/updated rows,
  item→problem (`mentions`/`addresses`, embed + citation), problem↔problem (`related` embed; source
  structure `related`/`depends_on`), PageRank (`pagerank`), `momentum_7d`/`momentum_30d`;
  `link.NewSearch` for idea→problems; `store.ProblemMovement(id, since)`.
- .github/workflows/link.yml: crawl (or reuse the last `crawl-db` artifact), cold/incremental/full link
  runs with timings, idea queries, sample edges.

## Shared-code changes (backward compatible)
- internal/model: `OriginSource EdgeOrigin = "source"`.
- internal/store/graph.go (new file): vector/edge/score helpers, `ProblemMovement`, `EdgesOf`, `CountEdges`.
- cmd/lacuna: `link` removed from the not-implemented stubs (simple.go, main_test.go).
- docs/architecture.md: embeddings are computed in Go by `lacuna link` (no pipeline/embed.py step).

## Notes for other packages
- Vectors: `vectors(owner_kind, owner_id, model="potion-science-32M", dim=256, blob=int8)`; decode with
  `embed.DecodeVector`. Same encoder as D1's features (doc text = title + ". " + summary), Go int8 vs
  Python float32 cosine ≥ 0.9999. Items and problems are both embedded.
- UI/MCP: idea→problems fallback = `link.NewSearch(ctx, st, model, embed.DefaultModel, 256)` then
  `.Problems(text, k)`; model via `embed.LoadDefault(ctx, nil, dataDir, "")` (downloads 33.5 MB once).
- Snapshot: vectors cost 261 bytes per row; drop item vectors from the snapshot if size gets tight
  (they can be recomputed locally in seconds with the same model).

## Remaining / ideas
- problem↔problem is a full 64,768² brute force (4 min 20 s on 4 CPUs); it only reruns when problem
  vectors change. If the catalog changes daily, restrict it to changed problems + their neighbours.
- Full SPECTER2 is +0.08–0.09 recall@10 better for doc↔doc linking; a hybrid (SPECTER2 vectors for
  edges, potion for queries) is possible via `vectors.model` but needs a Python step (not done).
- Idea search: treat cos < 0.5 as "no match" in UI/MCP (see docs/embeddings.md §7).

## Gotchas
- github.com/<o>/<r>/releases/download/* is disallowed by github.com/robots.txt; models are fetched via
  the releases REST API (embed.ReleaseAPI). `lacuna update` (snapshot) will hit the same rule.
- Artifact downloads in Actions can fail with "503 Egress is over the account limit".
- SPECTER2's proximity adapter: `load_adapter(set_active=True)` plus `set_active_adapters` – the
  "adapters available but none are activated" warning is printed at load time anyway.
- torch 2.8 MPS ran out of memory next to other jobs; eval.py uses CPU (LACUNA_TORCH_DEVICE=mps to override).
- The un-PCA'd static distillation (768-d) is degenerate (cos 0.9965 ± 0.0015): never cache such
  embeddings in float16 (eval.py caches float32).
- OpenAlex keyless budget ~1000 requests/day per IP (shared with D1); fetch_eval.py needs ~70, cached.
