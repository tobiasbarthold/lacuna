# Handoff D2a – Go ranking (`lacuna rank`)

## Done
- internal/rank: paper features from the store exactly per internal/rank/model/features.json (parity with
  pipeline/features.py: 72 papers × 34 features, max diff 6.4e-7, scores equal), leaves inference, incremental
  rescoring, per-kind scorer registry (signals-only formula; drop-in LightGBM models in
  internal/rank/model/kinds/<kind>/ with rank.KindSpec features.json), impact percentiles, Top, problem score
  (Go port of pipeline/problems.py, parity on 40 rows), 30-day Wikipedia pageviews via internal/httpx.
- `lacuna rank [--full] [--offline] [--pageviews-limit N] [--top N] [--json]`; link.yml runs it after `lacuna link`.
- Fixtures: pipeline/rank_fixture.py → internal/rank/testdata (paper/problem/kind parity).
- Docs: docs/ranking.md §4 note, §8 inputs, §9 Go inference (scorer names, formulas, run evidence);
  docs/architecture.md scorer names.

## Shared-code changes (backward compatible)
- internal/feed/arxiv.go: arXiv items get a `primary:<category>` tag (merging sorts tags, the primary category is a
  ranking feature). UI/MCP should hide tags with the `primary:` prefix (paper-question problems copy item tags too).
- internal/rank/model/model.go: `KindsFS` (embeds `kinds/`, currently only `.keep`).
- pipeline/features.py: `Featurizer.index()` (extracted from fit, unchanged behaviour) and `Featurizer.from_spec()`.
- pipeline/problems.py: numeric difficulty (lefttosolve 0..100, higher = harder) → 1 − x/100 (was 0.5 = unknown).
- cmd/lacuna: `rank` removed from the stubs.

## Notes for other packages
- UI/MCP: Top = ORDER BY scores(item, 'top') DESC; with a period filter ORDER BY 'impact' inside the period;
  New = items.published_at. Problems: 'problem_score' plus each component ('fame', 'momentum', 'centrality',
  'tractability', and the raw counts 'momentum_90d', 'pageviews_30d', 'pagerank').
- Snapshot: 3 item score rows per item + 7 per problem (~450k rows for 65k problems); drop nothing needed by the UI.
- Daily pipeline order: crawl → link → rank → snapshot. rank needs no model download; only the pageview fetch uses
  the network (`--offline` skips it).

## Remaining / ideas
- Feature history: novelty/topic growth look 90 days back; the DB only covers the days crawled so far. A one-off
  backfill of 90 days of arXiv metadata (OAI-PMH or the HF arXiv snapshot) + `lacuna link` would remove the warm-up.
- D2b's repo model: drop ranker.txt + features.json (KindSpec) into internal/rank/model/kinds/repo/.
- `--full` on a year of papers is ~2 h CPU (7.7 ms/paper vs a 90k-paper window, BenchmarkPaperFeatures); the
  default incremental run only scores new papers and recent ones with HN/HF sightings.

## Gotchas
- `timeout` does not exist on macOS: `timeout 590 gh run watch …` returns at once (use a background watcher).
- link.yml with reuse=true now also re-crawls the feed (~20 s) on the reused DB, so arXiv items get the primary tag
  and today's signals; the catalog (~18 min, lefttosolve) is only crawled with reuse=false.
