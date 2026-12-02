# Lacuna ranking pipeline (Python)

Training and evaluation of the feed ranker. Inference runs in Go (`internal/rank`, model files in
`internal/rank/model`, read with github.com/dmitryikh/leaves). Results and numbers: `docs/ranking.md`.

## Setup

```bash
/usr/bin/python3 -m venv pipeline/.venv           # Python 3.9+ (CI uses 3.9)
pipeline/.venv/bin/pip install -r pipeline/requirements-data.txt   # training + data deps
# tests only: pipeline/requirements.txt (numpy, lightgbm, pytest)
```

## Retrain (one command)

```bash
pipeline/.venv/bin/python pipeline/retrain.py            # fetch (cached) -> embed -> backtest -> export
pipeline/.venv/bin/python pipeline/retrain.py --skip-fetch --encoder model2vec:minishlab/potion-base-32M
```

Writes `internal/rank/model/{ranker.txt,features.json,testvectors.json}` (+ `kinds/repo/` with the same
three files when the repo model passes its gate) and `pipeline/results/*.json`.
Then run `go test ./internal/rank/...` (Go/Python parity on `testvectors.json`).

All downloads are cached under `pipeline/data/` (gitignored, ~1.2 GB incl. corpus and embeddings);
models under `pipeline/models/` (gitignored). Network use is polite: identifying User-Agent,
per-host spacing, retries with backoff, no API keys.

| Step | Script | Source | Requests |
|---|---|---|---|
| arXiv corpus 2021-09..2024-12 | `fetch_arxiv.py` | HF dataset `librarian-bots/arxiv-metadata-snapshot` (CC0), 11 parquet shards streamed one at a time | 12 |
| HN + HF day-1 signals | `fetch_signals.py` | `hn.algolia.com` (weekly windows), `huggingface.co/api/daily_papers?date=` | ~180 + ~620 |
| Citation labels | `fetch_openalex.py` | OpenAlex works by arXiv DOI, 100 per request | ~510 (keyless budget ~1000/day) |
| Repo star histories | `gharchive.py` on Actions (`gh workflow run gharchive.yml -f blocks='["2024a"]'`) | GH Archive hourly dumps, streamed once per block (curl, gzip -dc, grep), never stored | 674 files (~88 GB streamed) per 3-week block |
| Repo metadata + label | `fetch_repo_meta.py` (after `gh run download <id> -D pipeline/data/gharchive`, files flattened) | GitHub GraphQL `nodes(ids:)`, 100 repos per request, `gh` CLI auth | ~1 per 100 repos |
| Embeddings | `embed.py` | model2vec `minishlab/potion-science-32M` (downloaded once, offline) | 3 files |

## Files

- `common.py` – HTTP (cache, rate limit), arXiv category → field mapping (mirror of `internal/feed/arxiv.go`)
- `features.py` – feature definitions (spec in `features.json`), labels, novelty, topic growth
- `backtest.py` – splits, baselines, LightGBM lambdarank, bootstrap CIs, export
- `gharchive.py` – GH Archive extraction per block of creation weeks (stdlib only, runs on Actions)
- `fetch_repo_meta.py` – today's GitHub metadata (label = stars now, description, topics, language)
- `repos.py` – repo backtest (population = live GitHub source at age 7 d, label = stars now per creation cohort)
- `decision.py` – decision-model ("Jev-like") features via llama.cpp `llama-server` / Ollama, stacking benchmark
- `problems.py` – reference implementation of the open-problem score (spec for the Go port)
- `metrics.py` – NDCG@k, paired bootstrap
- `tests/` – fixture end-to-end test (< 10 s), run by `scripts/ci.sh`

## Swapping the embedding model

Encoders are named `<backend>:<hf repo>` (`embed.py`, `ENCODERS`). Any model2vec repo works as is;
other backends need a class with `encode(texts) -> float32[n, d]`. The Go query/doc encoder must use
the same model (features.json records `encoder`), so switch both together and retrain.
