# Handoff E – web UI and `lacuna serve`

## Done
- `lacuna serve [--port 7878] [--no-browser] [--data-dir D] [--db F] [--web-dir DIR] [-v]`: 127.0.0.1 only (busy port →
  free port), opens the browser, graceful shutdown. Snapshot = `paths.SnapshotDB` (`<data-dir>/data/lacuna.db`) opened
  read-only (`mode=ro`, no migrations) and reloaded when the file or its WAL changes (atomic swap by `lacuna update`,
  or a local crawl); local-only data in `<data-dir>/user.db` (store schema: watchlist, notes, prefs, feedback).
- internal/server: JSON API (`/api/status, feed, item, problems, problem, graph, search, idea, foryou, feedback,
  watchlist, watchlist/seen, notes, notes/delete, export, prefs`), in-memory feed/problem indexes (3k items + 65k
  problems + scores load in ~1 s; list queries 1–10 ms), primary field via `rank.ArxivCats/PaperDoc.PrimaryField`,
  feed date like rank, `primary:`/`cross-list` tags hidden. Host check (DNS rebinding), JSON-only + same-origin writes,
  CSP. Embedding model loaded lazily (`embed.LoadDefault`; downloads only if missing).
- internal/idea: `Expander` interface (package F implements it; wire it via `newExpander` in cmd/lacuna/serve.go),
  `Searcher` merges sub-query hits, labels strong ≥ 0.65 / match ≥ 0.5 / weak, returns weak hits instead of an empty page.
  MCP (`related_problems(idea)`) can reuse it.
- web/ (vanilla ES modules, no build): Feed (Top/New, field, period, kind, tags, load more), item detail with linked
  problems, Problems (8 sorts, field/source/status/Lean filters), Problem page (statement, scores, source + license +
  attribution, SVG graph depth 2, neighbours, movement with “new since last visit”, embedding suggestions, notes,
  context pack), Search (FTS + by meaning), Idea → problems, Working on (watchlist, export .md/.json), For you
  (star/hide/watch profile re-rank), designed states (no data, offline, API error, not found, empty views),
  dark/light, keyboard (1–5, /, j/k, Enter, s, h, w, m, t, ?, Esc), tex-lite for inline TeX.
- Tests: internal/server (temp snapshot + user DB, fake encoder), internal/idea, cmd/lacuna serve smoke test.
  `scripts/ui-check.sh DATA_DIR`: headless-Chrome interaction harness (web/test/harness.js, 20 checks) + 26 screenshots
  per width (1440, 1920) into docs/screenshots/.

## Remaining / ideas
- Desktop (Wails) can mount `server.New(...)` as its asset handler; `localHost` already accepts `wails.localhost`.
- Full LaTeX would need a vendored KaTeX (~1 MB); tex-lite covers sub/sup, Greek, relations, \mathbb, \frac.
- Feed index is in memory (≈100 B per item); fine for a year of items, revisit if snapshots grow past ~1M items.

## Gotchas
- `--web-dir web` serves the UI from disk (no rebuild while editing); web/test/ is not embedded.
- `?simulate=offline|error` renders the failure states (screenshot tests); `?theme=light|dark` forces a theme.
- Real data for local runs: `gh run download <link run> -n crawl-db`, `gh release download models` into
  `<data-dir>/models/`, then `lacuna link --model-file … && lacuna rank --offline` (no network from Go).
