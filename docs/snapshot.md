# Data snapshot, daily pipeline and contributions

Lacuna has no server. GitHub Actions builds the shared data once a day in the public repo and publishes it as
assets of the release [`data-latest`](https://github.com/tobiasbarthold/lacuna/releases/tag/data-latest);
`lacuna update` installs it. Everyone gets the same data (same snapshot → same ranking).

## Snapshot format (`internal/snapshot`)

| asset | content |
|---|---|
| `manifest.json` | format, version (`20261202T042300Z`, UTC build time), store schema, build time, `content_hash`, full file (size, sha256 compressed + raw), deltas, rows per table, pruned rows, model versions (embedding model + sha, paper ranker sha), build seconds |
| `lacuna.db.zst` | the pipeline SQLite database (`VACUUM INTO`) without local-only rows (`watchlist`, `notes`, `prefs`, `feedback`, `llm_cache` are emptied, the tables stay so the schema is identical), journal mode DELETE, zstd (klauspost/compress, best level) |
| `delta-<from>-<to>.db.zst` | one per day for the last 7 days: a small SQLite file with `up_<table>` (new or changed rows) and `del_<table>` (primary keys of removed rows) per shipped table, plus `delta_meta` (versions, content hashes, schema, table list) |

*Shipped tables* are all ordinary tables except SQLite internals, FTS5 virtual tables and their shadow tables (kept
in sync by the triggers when rows are applied) and the local-only tables.

*Content hash*: sha256 over every shipped row (tables by name, rows by primary key, each value with its SQLite
storage class). It does not depend on page layout, so a database updated by deltas can be checked against the
manifest. The build applies each new delta to a copy of the previous snapshot and refuses to publish if the hash
differs (self-check), and `lacuna snapshot verify` replays the chain again.

*Retention*: feed items first seen and published more than 365 days ago are dropped (`--max-item-age 365d`), except
papers with community links. If the compressed snapshot ever exceeds 140 MB, the workflow rebuilds it without
item vectors (`--drop-item-vectors`; they are recomputable with `lacuna link` from the same model).

### `lacuna update`

1. Download `manifest.json` (GitHub REST API: `api.github.com/repos/…/releases/tags/data-latest` → asset API URL with
   `Accept: application/octet-stream`; `github.com/*/*/releases/download/*` is disallowed by GitHub's robots.txt).
   `--from` takes another API URL, an http(s) base URL or a local directory (tests, mirrors, offline installs).
2. Same version → nothing to do.
3. Delta path when the local database has a `snapshot.version`, a delta chain from it to the latest version exists,
   the schema is unchanged and the deltas are smaller than the full file: copy the database, check its content
   hash equals the chain's `from_hash` (a locally crawled or modified database falls back to the full download),
   download each delta (sha256 of compressed and raw bytes), apply it in one transaction (changed rows are deleted
   and re-inserted so FTS triggers fire), compare the final content hash with the manifest.
4. Otherwise (or if anything in 3 fails) download `lacuna.db.zst`, verify both sha256, and copy the user's
   local-only rows from the old database (if any) into the new one.
5. Swap atomically: checkpoint the old WAL, remove `-wal`/`-shm`, `rename(next, lacuna.db)`.
   `snapshot.UpdateOptions.BeforeSwap/AfterSwap` let a running server close and reopen its handle.

`lacuna serve` works on either data source: the snapshot from `lacuna update`, or a database the user builds with
`lacuna crawl` + `lacuna link` + `lacuna rank` (same file `<data-dir>/data/lacuna.db`, same schema). A later
`lacuna update` replaces a locally crawled database with the full snapshot.

## Daily workflow (`.github/workflows/snapshot.yml`)

Cron 04:23 UTC + manual (`full_catalog`, `bootstrap`). Steps, each timed into the job summary:

1. `lacuna update` from the release (the previous snapshot; kept as `prev/lacuna.db` for the delta). The very
   first run bootstraps from the latest `crawl-db` artifact of the link workflow (or crawls from scratch).
2. `lacuna crawl` (feed) and `lacuna crawl --catalog` (formal-conjectures, erdosproblems and paper questions daily;
   every source incl. lefttosolve and Wikipedia on Sundays or with `full_catalog`).
3. `lacuna contrib import` (accepted contributions in `contrib/`; before linking so contributed problems get
   embedded and linked the same day).
4. `lacuna link`, `lacuna rank` (incremental).
5. `lacuna contrib votes` (issue reactions → `votes` scores).
6. `lacuna snapshot build --prev … --prev-manifest … --max-item-age 365d`, `lacuna snapshot verify --base prev`.
7. Upload data files, then `manifest.json` last (clients never see a manifest whose files are missing), delete
   assets no longer referenced.
8. Install the published snapshot like a user: full into an empty dir, and from yesterday's snapshot (delta).

`link.yml` stays as a manual debug workflow (cold/incremental/full link timings, idea queries).

### Measurements

Runs on GitHub (ubuntu-latest, 4 CPU / 16 GB), all green except the first (a `null` deltas list broke a `jq` call
after publishing; fixed in `Build` and the workflow):

| run | start | link | rank | build | full snapshot | delta | user update |
|---|---|---|---|---|---|---|---|
| [46933389622](https://github.com/tobiasbarthold/lacuna/actions/runs/46933389622) | bootstrap from `crawl-db` artifact | 8m33s (cold: embeds 64,769 problems, problem↔problem 7m58s) | 2m01s (Wikipedia pageviews 1m51s) | 13 s | 52.1 MB (245 MB raw) | – (first) | – |
| [46934195050](https://github.com/tobiasbarthold/lacuna/actions/runs/46934195050) | `lacuna update` of the release, 9 s | 4m40s (2,540 items, 1 problem changed → problem↔problem rerun 4m21s) | 1m56s | 17 s | 52.0 MB (248 MB raw) | 6.0 MB, 475,926 upserts | full 52.0 MB in 5.8 s; delta 6.0 MB in 8.7 s |
| [46935452736](https://github.com/tobiasbarthold/lacuna/actions/runs/46935452736) | update, 5 s | 7m28s (92 problems changed) | 1m59s | 28 s | 52.3 MB (249 MB raw) | 6.1 MB, 477,209 upserts, 219 deletes (chain of 2 in the manifest) | full 4.7 s; delta 6.1 MB in 11.1 s |

The third run includes package F's LLM paper-questions step (16 min). Without it a daily run takes ~10 min
(crawl ~35 s, link 5–8 min, rank 2 min, build + verify + publish + install check ~1 min); a Sunday run adds the
full catalog crawl (~18 min). Every run stays far below the 2 h/day budget.

Size: 52 MB compressed of the 150 MB budget with 3,049 feed items and 64,769 problems. The catalog part
(problems, records, aliases, problem vectors and scores, FTS) is ~50 MB and grows slowly; a feed item costs about
0.6 KB compressed (row, FTS, vector, 3 scores, edges, signals). At ~1,500 new items a day the budget would be
reached after ~3 months, which is why `--max-item-age` is set (365 d) and the build falls back to dropping item
vectors above 140 MB; if the feed volume turns out higher, lower `--max-item-age` (the ranking looks back 90 days).

Deltas are ~6 MB/day because `lacuna rank` rewrites every score row with a new `computed_at` (400k rows); the
content of the feed itself changes by a few thousand rows. Local end-to-end (crawl DB of run 46917852785 via
`gh run download`, offline `link --model-file`, `rank --offline`, bot `contrib check` on fixture events, import,
votes from a JSON fixture, build b1 → user full install → build b2 + delta → `verify --base` → user delta update →
up-to-date): all steps pass, delta 3.9 MB / 464,755 upserts applied in 5.5 s, the user's watchlist row survives,
`PRAGMA integrity_check` ok.

## Contributions

Issue forms (`.github/ISSUE_TEMPLATE/`): **New open problem**, **Paper ↔ problem link**, **Correction**, and
**Vote issue** (opened by the app). The bot (`.github/workflows/contrib-bot.yml`, on issues opened / edited /
reopened / closed) runs `lacuna contrib check` against the latest snapshot and `contrib/`:

- parses the form (labels, a hidden `<!-- lacuna:form=… -->` marker for API-created issues, or the title prefix),
- validates required fields, dropdown values, URLs, the CC BY 4.0 license box, evidence for status changes,
- dedupes: new problems against catalog titles (`catalog.SameTitle` + equal significant words via FTS candidates)
  and source URLs, and against earlier contributions; links against existing contributed links; corrections
  against the current value and earlier corrections; vote issues against the existing vote issue of the target,
- writes accepted contributions to `contrib/<problems|links|corrections|votes>/<issue>.json` and commits them
  (GITHUB_TOKEN, `contents: write`), labels the issue (`accepted` / `needs-fix` / `duplicate`) and comments,
- withdraws a contribution when an edit breaks it or the issue is closed as *not planned*.

Issue text is only read from the event file by the Go binary; nothing from the issue is interpolated into shell.
`gh workflow run contrib-bot.yml -f issue=<n>` re-checks an existing issue (same steps; the event is rebuilt from the
REST API). On 2026-12-02 GitHub delivered no `issues` events to Actions for hours (pushes were also missing
for a while, see handoff H), so the four test issues were checked this way. Runs use one concurrency group per
issue: GitHub keeps only one pending run per group and would otherwise drop events when several issues arrive.
Issues labelled `test` are validated and stored with `"test": true` but never imported.

Import (daily, idempotent): new problems become `problem_records` of source `community` (id `community:<issue>`,
license CC BY 4.0, attribution `@user via GitHub issue #n`) and are merged into the catalog like any source; links
become `edges` with origin `community` (a stub paper item is created when the feed does not know the paper);
corrections overwrite one attribute and record the issue in `problems.meta.corrected_by` (re-applied after every
catalog crawl).

Votes are reactions: 👍 ❤️ 🎉 🚀 count up, 👎 down. The daily run lists all issues labelled `contribution` (100 per
API request) and writes scores `votes` (up − down), `votes_up`, `votes_down` for the target problem / item (vote
issues and contributed problems) or `contribution` / `issue:<n>` (links, corrections). The global ranking does not
use votes (criterion: ranking without upvotes); the UI shows them next to the ranking.

### In the app (`internal/contrib`)

- `lacuna login`: GitHub OAuth device flow with the public client id `Ov23liMWD6DgDZr6lV8d` (scope `public_repo`),
  token in `<data-dir>/github-token.json` (mode 0600); `lacuna logout` deletes it.
- Go API for the UI: `DeviceFlow.Start/Poll`, `SaveToken/LoadToken/DeleteToken`, `GitHub.CreateIssue(Draft)` (body
  rendered exactly like the web form, so the bot treats both the same), `GitHub.React/Unreact`,
  `GitHub.Vote(target, label, up)` (finds or opens the target's vote issue and reacts), and `NewIssueURL` (prefilled
  web form, no login needed).
