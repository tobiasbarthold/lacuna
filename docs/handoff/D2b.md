# Handoff D2b – repo backtest on GH Archive

## Done
- `pipeline/gharchive.py` + `.github/workflows/gharchive.yml`: one Actions job per block of 3 consecutive
  creation weeks streams every GH Archive hour of the block once (curl | gzip -dc | grep, nothing stored),
  keeps first star / fork per user for repos whose numeric id lies in the block's creation id range, and
  uploads a small artifact `repos-<block>` (repos with >= 2 stargazers + stats).
- `pipeline/fetch_repo_meta.py`: today's metadata via GraphQL `nodes(ids:)` (100 repos per request, ids
  derived from the numeric id), resumable cache `pipeline/data/gharchive/meta.jsonl`.
- `pipeline/repos.py`: population = live GitHub source at age 7 d, label = stars today as percentile within
  (field, ISO creation week), queries (field, week), validation selection, test once, gate, export.
- `pipeline/tests/test_repos.py`: fixture end-to-end, keyword sync with `internal/feed/classify.go`, node ids.
- `pipeline/common.py`: `FIELD_KEYWORDS` + `classify()` (mirror of `feed.Classify`, additive).
- `pipeline/fetch_github.py` removed (stargazer timestamps are gone; replaced by GH Archive).

## Result (details: docs/ranking.md §5)
- 7 blocks (2023a/c, 2024a train; 2024c validation; 2025a/b/c test), 4,704 GH Archive hours (~0.55 TB streamed,
  3.2 runner-hours), runs 46925161259, 46932321210, 46935226744 (2024c + repairs of 9 hours).
- Population 15,781 repos (≥ 2 stars at 7 d, field by live topics/keywords); test 8,148 repos / 27 queries.
- Test NDCG@50: recency 0.411 [0.326, 0.495], signals-only (live formula) 0.855 [0.818, 0.889], stars_7d only
  0.853, LightGBM (signals + n_tags, chosen on validation) 0.852 [0.821, 0.883]; paired diff vs best baseline
  [−0.016, +0.009]. **Gate not passed → no repo model exported**; `internal/rank/model/kinds/repo/` stays empty
  and repos keep the signals-only formula (which the backtest supports as the best measured ranker).

## Go spec (only needed if a future rerun passes the gate)
`repos.py` would write `internal/rank/model/kinds/repo/{features.json,ranker.txt,testvectors.json}` in D2a's
`KindSpec` format. Features of the "signals" / "signals+tags" variants are all expressible with D2a's existing
KindModel: `stars_1d/3d/7d` = signal `gh_stars` at_days 1/3/7, `forks_7d` = `gh_forks` at_days 7 (log1p, NaN when no
observation ≤ at_days – the training data uses NaN when stars were below the live query minimum then), builtins
`n_fields`, `field_id` (first field), `n_tags`. The text variant would need new builtins (not implemented in Go):
`summary_words`, `mentions_paper` ('arxiv' or 'paper' in the lower-cased description), `lang_code` (index in
constants.langs, other = len, none = len+1), `has_license`, `cluster_rate` (argmax over constants.centroids of the
potion-science-32M embedding of "full name with -_/ as spaces. description"), `emb_pc` (index k: (doc − pca_mean) ·
pca_components[k]). Add a parity test on testvectors.json like internal/rank/model/model_test.go when shipping.

## Rerun
```bash
gh workflow run gharchive.yml -f blocks='["2023a","2023c","2024a","2024c","2025a","2025b","2025c"]'
# hours listed as "missing" in a block's stats: -f repair='{"2023c":"2023-10-14-6,..."}' (artifact repair-<block>)
gh run download <run id> -D /tmp/x     # one folder per artifact; copy the files flat into pipeline/data/gharchive/
pipeline/.venv/bin/python pipeline/fetch_repo_meta.py
pipeline/.venv/bin/python pipeline/repos.py            # writes pipeline/results/backtest_repos.json (+ model on gate)
```

## Gotchas
- GH Archive event payloads changed in late 2025: `ForkEvent.repo` is the new fork (no parent), no
  repository `CreateEvent`s (checked 2025-11-03). Blocks therefore end before 2025-09.
- GitHub ids grow with creation time; the id range per block comes from the 1st/99th percentile of
  repository CreateEvent ids in the first and last creation hour ± 40,000. Cohort membership itself uses
  the GraphQL `createdAt` (repos created private and published later are included like the live search).
- Topics, language, license and (when the repo had none at creation) the description are today's values:
  they can leak success (popular repos add topics later). Topics only define the population (as the live
  topic queries do); whether `n_tags` may be a feature is decided on validation.
- Artifacts are 2–5.5 MB per block (no egress problems seen), retention 30 days.
- ~24 % of the created-public repos that may reach 2 stars in their first week are deleted/private today (GraphQL
  null; 35,699 vs. 112,938 alive) and are excluded.
- The metadata fetch uses the local `gh` CLI auth (free, 5,000 GraphQL points/h); ~3 s per 100-repo request.

## Remaining
- Nothing required for D2b. Possible follow-up: retrain on the daily snapshot's signal series (exact live
  semantics) once months of snapshots exist; label then = stars after N months.
