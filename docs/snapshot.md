# Data snapshot, daily pipeline and contributions

Lacuna has no server. GitHub Actions builds the shared data once a day in the public repo and publishes it as
assets of the release [`data-latest`](https://github.com/tobiasbarthold/lacuna/releases/tag/data-latest);
`lacuna update` installs it. Everyone gets the same data (same snapshot → same ranking).

## Snapshot format (`internal/snapshot`)

| asset | content |
|---|---|
| `manifest.json` | format, version (`20261202T042300Z`, UTC build time), store schema, build time, `content_hash`, full file (size, sha256 compressed + raw), deltas, rows per table, pruned rows, model versions (embedding model + sha, paper ranker sha), build seconds |
| `lacuna-<version>.db.zst` | the pipeline SQLite database (`VACUUM INTO`) without local-only rows (`watchlist`, `notes`, `prefs`, `feedback`, `llm_cache` are emptied, the tables stay so the schema is identical), journal mode DELETE, zstd (klauspost/compress, best level) |
| `delta-<from>-<to>.db.zst` | one per day for the last 7 days: a small SQLite file with `up_<table>` (new or changed rows) and `del_<table>` (primary keys of removed rows) per shipped table, plus `delta_meta` (versions, content hashes, schema, table list) |
| `corpus-<version>.db.zst` | pipeline only, not in the manifest: the arXiv reference corpus of the paper ranker (`<data-dir>/data/corpus.db`, docs/ranking.md §10); users download it only if they rank a self-crawled database (`lacuna corpus update` builds it too) |

Every asset name carries its version (format 1 builds before 2026-12-03 used the fixed name `lacuna.db.zst`; clients
take the name from the manifest, so both work), so publishing never overwrites a file a published manifest names.

*Shipped tables* are all ordinary tables except SQLite internals, FTS5 virtual tables and their shadow tables (kept
in sync by the triggers when rows are applied) and the local-only tables.

*Content hash*: sha256 over every shipped row (tables by name, rows by primary key, each value with its SQLite
storage class). It does not depend on page layout, so a database updated by deltas can be checked against the
manifest. The build applies each new delta to a copy of the previous snapshot and refuses to publish if the hash
differs (self-check), and `lacuna snapshot verify` replays the chain again.

*Retention and size guard* (derived from the measured item size, see "Size" below): feed items first seen and
published more than 60 days ago are dropped (`--max-item-age 60d`); items that address a problem (edge type
`addresses`, or a citation / LLM / exact / community link) are kept for 90 days (`--linked-item-age 90d`: problem
momentum counts them over 90 days), community-linked ones always. `--max-size 150000000` is a hard limit: above it
the build lowers the retention in 20 % steps and fails (no publish) if even `--min-item-age 30d` is too big; the
manifest records the retention used (`item_age_days`) and the job summary warns when it is below 60 days. The
ranking itself needs no more items: the paper model's 90-day reference window comes from the separate arXiv corpus,
impact percentiles look back 30 days, Top 21 days.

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
4. Otherwise (or if anything in 3 fails) download the full file (`lacuna-<version>.db.zst`), verify both sha256, and copy the user's
   local-only rows from the old database (if any) into the new one.
5. Swap atomically: checkpoint the old WAL, remove `-wal`/`-shm`, `rename(next, lacuna.db)`.
   `snapshot.UpdateOptions.BeforeSwap/AfterSwap` let a running server close and reopen its handle.

`lacuna serve` works on either data source: the snapshot from `lacuna update`, or a database the user builds with
`lacuna crawl` + `lacuna link` + `lacuna rank` (same file `<data-dir>/data/lacuna.db`, same schema). `lacuna update`
refuses to replace a locally crawled database (no `snapshot.version`, but items or problems) with
`snapshot.ErrLocalDatabase`; `--replace-local` replaces it, the desktop app asks first (Replace / Cancel) and never
replaces it on its automatic update at start. An empty database is replaced without asking.

## Daily workflow (`.github/workflows/snapshot.yml`)

Cron 04:23 UTC with fallbacks at 08:17, 10:41 and 17:41 UTC (GitHub may delay or drop scheduled events; the `gate` job skips a fallback when a snapshot was already built that day after 04:00 UTC – the first scheduled 04:23 run on 2026-12-03 never fired) + manual (`full_catalog`, `bootstrap`). Steps, each timed into the job summary:

1. `lacuna update` from the release (the previous snapshot; kept as `prev/lacuna.db` for the delta). The very
   first run bootstraps from the latest `crawl-db` artifact of the link workflow (or crawls from scratch).
   `lacuna repair` then fixes rows written by older versions (idempotent, a no-op once clean): arXiv paper fields
   with the alias-aware mapping (review I9: 21 cs.IT/eess papers only cross-listed as math.IT removed, 9 lost
   Mathematics on 2026-12-02), broken TeX in stored paper questions (review M5: 5 questions/records, e.g.
   `$\bar{\nu}_{e}$`).
2. `lacuna crawl` (feed) and `lacuna crawl --catalog` (formal-conjectures, erdosproblems and paper questions daily;
   every source incl. lefttosolve and Wikipedia on Sundays or with `full_catalog`).
   Then `lacuna corpus update` (arXiv reference corpus from the previous `corpus-*.db.zst` asset + OAI-PMH
   datestamps since the last run; first run: full 100-day harvest within a 60-minute budget, resumed next day).
3. `lacuna contrib import` (accepted contributions in `contrib/`; before linking so contributed problems get
   embedded and linked the same day).
4. `lacuna link`, `lacuna rank` (incremental).
5. `lacuna contrib votes` (issue reactions → `votes` scores).
6. `lacuna snapshot build --prev … --prev-manifest … --max-item-age 60d --linked-item-age 90d --max-size 150000000`,
   `lacuna snapshot verify --base prev`.
7. Upload the new versioned files (full, delta, corpus), then `manifest.json`, then delete assets no longer
   referenced (review M4: a client reading the old manifest still finds its files during the upload).
8. Install the published snapshot like a user: full into an empty dir, and from yesterday's snapshot (delta).
9. Keepalive: `PUT /repos/…/actions/workflows/snapshot.yml/enable` (needs `actions: write`).

**Schedule and the 60-day rule (review M13).** GitHub disables scheduled workflows of a public repository after 60
days without repository activity; commits made with `GITHUB_TOKEN` (contrib bot) may not count. The workflow
therefore calls the *enable* endpoint at the end of every run (the approach of the common keepalive actions; GitHub
does not document whether it resets the inactivity counter, so the check stays necessary). Check: `gh workflow list --all` shows
`snapshot active`; GitHub also mails the owner before disabling. If it was disabled anyway: `gh workflow enable
snapshot.yml` (or the Actions tab) and `gh workflow run snapshot.yml` – the next run catches up (crawl, corpus and
deltas are incremental).

**When GitHub does not fire `schedule` events.** For this repository GitHub fired no `schedule` event at all on
2026-12-03: not the 04:23 slot, not the fallbacks, not even a `*/5 * * * *` probe workflow – while `workflow_dispatch`
starts instantly (workflow active, default branch, disable/enable tried; billing shows 0 USD billed). Many 2026
community reports show the same pattern; only GitHub can fix it.

**Replacement without any machine of ours: `daily-timer.yml`.** A job on the environment `daily-timer` waits for the
environment's wait timer (120 min; no runner minutes while waiting; set with
`gh api -X PUT repos/OWNER/REPO/environments/daily-timer -F wait_timer=120`), then the run dispatches the next
`daily-timer` run (first, so a later failure never breaks the chain) and runs `scripts/trigger-snapshot.sh` when it is
past 04:00 UTC. Runs dispatched with `GITHUB_TOKEN` may start `workflow_dispatch` runs (GitHub's documented exception),
so the chain keeps itself going; every snapshot run also restarts the chain if no `daily-timer` run is pending.
Verified 2026-12-03 with a 1-minute timer: runs 47106467920 → 47106673464 → 47106883069 dispatched one another, and the
check correctly skipped because that day's snapshot existed. First autonomous daily snapshot: run
[47268156342](https://github.com/tobiasbarthold/lacuna/actions/runs/47268156342) on 2026-12-04, dispatched at 04:39 UTC by
`github-actions[bot]` from the chain (after 8 two-hour cycles), gate + snapshot green in 31 min, `lacuna-20261204T050940Z`
55.5 MB plus delta. Restart by hand: `gh workflow run daily-timer.yml`.

Last resort, `scripts/trigger-snapshot.sh` on any machine that is on daily: it starts `snapshot.yml` unless today's snapshot exists or
a run is already queued/running. launchd (macOS) catches up after sleep:

```xml
<!-- ~/Library/LaunchAgents/dev.lacuna.trigger-snapshot.plist, then: launchctl load -w <that file> -->
<plist version="1.0"><dict>
  <key>Label</key><string>dev.lacuna.trigger-snapshot</string>
  <key>ProgramArguments</key><array><string>/bin/bash</string><string>-lc</string>
    <string>~/IdeaProjects/lacuna/scripts/trigger-snapshot.sh >> ~/Library/Logs/lacuna-trigger.log 2>&1</string></array>
  <key>StartCalendarInterval</key><dict><key>Hour</key><integer>6</integer><key>Minute</key><integer>30</integer></dict>
</dict></plist>
```

`link.yml` stays as a manual debug workflow (cold/incremental/full link timings, idea queries).

### Measurements

Runs on GitHub (ubuntu-latest, 4 CPU / 16 GB), all green except the first (a `null` deltas list broke a `jq` call
after publishing; fixed in `Build` and the workflow):

| run | start | link | rank | build | full snapshot | delta | user update |
|---|---|---|---|---|---|---|---|
| [46933389622](https://github.com/tobiasbarthold/lacuna/actions/runs/46933389622) | bootstrap from `crawl-db` artifact | 8m33s (cold: embeds 64,769 problems, problem↔problem 7m58s) | 2m01s (Wikipedia pageviews 1m51s) | 13 s | 52.1 MB (245 MB raw) | – (first) | – |
| [46934195050](https://github.com/tobiasbarthold/lacuna/actions/runs/46934195050) | `lacuna update` of the release, 9 s | 4m40s (2,540 items, 1 problem changed → problem↔problem rerun 4m21s) | 1m56s | 17 s | 52.0 MB (248 MB raw) | 6.0 MB, 475,926 upserts | full 52.0 MB in 5.8 s; delta 6.0 MB in 8.7 s |
| [46935452736](https://github.com/tobiasbarthold/lacuna/actions/runs/46935452736) | update, 5 s | 7m28s (92 problems changed) | 1m59s | 28 s | 52.3 MB (249 MB raw) | 6.1 MB, 477,209 upserts, 219 deletes (chain of 2 in the manifest) | full 4.7 s; delta 6.1 MB in 11.1 s |
| [46968277693](https://github.com/tobiasbarthold/lacuna/actions/runs/46968277693) (R3: size guard, repair, M2) | update, 6 s; repair 0 s | 8m37s | 1m37s | 27 s | 53.0 MB (252 MB raw), `lacuna-20261202T212603Z.db.zst`, retention 60 d (0 items pruned) | 5.2 MB, 270,177 upserts, 275 deletes – first run of the new code: all papers rescored once (no `rank.corpus_cover` yet), pagerank 64,922 / centrality 64,889 / problem_score 53,026 rows changed by the old link's edge rewrite (65,766 edges); unchanged scores no longer written | ok (34 min total, 21 min of it the LLM step) |
| [46973432817](https://github.com/tobiasbarthold/lacuna/actions/runs/46973432817) (R3: corpus seed, citations) | corpus step 14 min (first harvest) | – | – | – | still running when R3 stopped | – | – |

The third run includes package F's LLM paper-questions step (16 min). Without it a daily run takes ~10 min
(crawl ~35 s, link 5–8 min, rank 2 min, build + verify + publish + install check ~1 min); a Sunday run adds the
full catalog crawl (~18 min). Every run stays far below the 2 h/day budget.

Size (measured 2026-12-02 on the published snapshot, local `snapshot build` with and without its 3,058 items):
the catalog part (problems, records, aliases, problem vectors and scores, FTS) is **49.6 MB** compressed and grows
slowly; feed items cost **0.86 KB each** compressed (2.62 MB for 3,058 items: row incl. abstract, FTS, potion vector
0.24 KB, 3 scores, edges, signals). Volume: ~1,980 arXiv papers per announcement day (5 per week) ≈ 1,410/day plus
~150 other items ≈ **1,550 items/day**. Steady state with 60-day retention: 49.6 + 60 × 1,550 × 0.86 KB ≈ 130 MB, plus
problem-addressing papers of days 60–90 (~13 % of papers on 2026-12-02 ≈ 5 MB) ≈ **135 MB** of 150 MB; 90 days
for all items would be ≈ 170 MB, which is why the retention is 60 days. The size guard prunes further if the
volume grows (SPECTER2 vectors stay outside the snapshot, in the Actions cache). The arXiv corpus is a separate
pipeline asset (not counted).

Deltas were ~6 MB/day because `lacuna rank` rewrote every score row with a new `computed_at` (≈ 477k upserts). Since R3
(review M2) `store.ReplaceScores` writes only changed values and Top scores exist only for items ≤ 21 days old: a
rerank of an unchanged DB (2026-12-02 snapshot, `rank --offline` twice) gives a delta of 2.5 KB with 3 upserts
(meta rows) instead of 6 MB; the daily delta now carries the day's new rows (see the R3 runs below).

Local end-to-end (crawl DB of run 46917852785 via
`gh run download`, offline `link --model-file`, `rank --offline`, bot `contrib check` on fixture events, import,
votes from a JSON fixture, build b1 → user full install → build b2 + delta → `verify --base` → user delta update →
up-to-date): all steps pass, delta 3.9 MB / 464,755 upserts applied in 5.5 s, the user's watchlist row survives,
`PRAGMA integrity_check` ok.

## Contributions

Issue forms (`.github/ISSUE_TEMPLATE/`): **New open problem**, **Paper ↔ problem link**, **Correction**, and
**Vote issue** (opened by the app). The bot (`.github/workflows/contrib-bot.yml`, on issues opened / edited /
reopened / closed, and when the `approved` label is added or removed) runs `lacuna contrib check --issue N`, which
reads the issue, its labels and its review state from the API in **one GraphQL query at check time** (never from the
event payload, so a delayed run cannot approve newer text), then checks it against the latest snapshot and `contrib/`:

- parses the form (labels, a hidden `<!-- lacuna:form=… -->` marker for API-created issues, or the title prefix),
- validates required fields, dropdown values, URLs, the CC BY 4.0 license box, evidence for status changes,
- dedupes: new problems against catalog titles (`catalog.SameTitle` + equal significant words via FTS candidates)
  and source URLs, and against earlier contributions; links against existing contributed links; corrections
  against the current value and earlier corrections; vote issues against the existing vote issue of the target,
- **review gate (review I1):** a valid contribution is labelled `pending` and *not* written anywhere. It is accepted
  only when the issue carries the label `approved`, the user who applied it last has write access
  (`GET /repos/…/collaborators/<login>/permission` → admin/write/maintain; GitHub lets only triage+ users label other
  people's issues, the bot checks write on top), and neither body (`lastEditedAt`) nor title (`RenamedTitleEvent`)
  changed after that label. Then it is written to `contrib/<problems|links|corrections>/<issue>.json` with
  `"approval": {"by", "at"}` and committed (GITHUB_TOKEN, `contents: write`). An edit after approval withdraws the
  file, removes the `approved` label and asks for a new review. Vote issues carry no catalog text and need no
  approval. Pending issues cause no commit, so a spam wave produces no commits on `main`,
- **rate limit (M11):** an author with more than 10 issues in the 24 hours up to the issue (search API) is skipped
  (`rate-limited`), unless the author is the owner, an org member or a collaborator (`authorAssociation`),
- labels the issue (`pending` / `accepted` / `needs-fix` / `duplicate` / `rate-limited`) and comments once per state,
- withdraws a contribution when an edit breaks it or the issue is closed as *not planned*.

`lacuna contrib import` imports only files with an approval (and votes); anything else is counted as
`unapproved_skipped`. Issue text is only read by the Go binary; nothing from the issue is interpolated into shell.
All actions in the workflows except snapshot.yml are pinned by commit SHA. `gh workflow run contrib-bot.yml -f
issue=<n>` re-checks an existing issue (same steps). On 2026-12-02 GitHub delivered no `issues` events to Actions for
hours (pushes were also missing for a while, see handoff H), so the four test issues were checked this way. Runs use
one concurrency group per issue: GitHub keeps only one pending run per group and would otherwise drop events when
several issues arrive. Issues labelled `test` are validated and stored with `"test": true` but never imported.

Agents see community text marked: MCP rows of contributed or corrected problems carry `community` and `trust:
"untrusted community text …"`, community paper links carry a `trust` note, and the UI shows a dashed *community*
badge.

Import (daily, idempotent): new problems become `problem_records` of source `community` (id `community:<issue>`,
license CC BY 4.0, attribution `@user via GitHub issue #n`) and are merged into the catalog like any source; links
become `edges` with origin `community` (a stub paper item is created when the feed does not know the paper);
corrections overwrite one attribute and record the issue in `problems.meta.corrected_by` (re-applied after every
catalog crawl).

Votes are reactions: 👍 ❤️ 🎉 🚀 count up, 👎 down. The daily run lists all issues labelled `contribution` (100 per
API request) and writes scores `votes` (up − down), `votes_up`, `votes_down` for the target problem / item (vote
issues and contributed problems) or `contribution` / `issue:<n>` (links, corrections). The global ranking does not
use votes (criterion: ranking without upvotes); the UI shows them next to the ranking.

### In the app (`internal/server/github.go`, `web/js/contrib.js`)

- *Settings → Log in with GitHub*: `POST /api/github/login` starts the OAuth device flow (public client id
  `Ov23liMWD6DgDZr6lV8d`, scope `public_repo`), the page shows the user code and opens github.com/login/device, the
  server polls GitHub in the background and stores the token in `<data-dir>/github-token.json` (mode 0600);
  `GET /api/github` reports the state, `POST /api/github/logout` deletes the token. `lacuna login|logout` do the same
  in a terminal.
- `POST /api/contribute {kind, values, consent}` (new problem, paper link, correction): logged in, the issue is
  created under the user's account (`GitHub.CreateIssue`, body rendered exactly like the web form so the bot treats
  both the same; the CC BY 4.0 box is ticked only after the user agreed in the dialog); logged out, the response is
  GitHub's prefilled form URL (`NewIssueURL`), which the UI opens in the browser.
- `POST /api/vote {kind, id, vote: up|down|""}`: finds or opens the target's vote issue and adds 👍/👎
  (`GitHub.CastVote`); a changed or withdrawn vote first removes the earlier reaction (its id is kept locally in
  the user DB prefs). Logged out: the prefilled vote-issue form. `my_vote` comes with the problem/item detail.
- Snapshot vote scores (`votes_up`, `votes_down`) appear as ▲/▼ next to problems and papers (lists and detail pages).
- POSTs to GitHub are not retried automatically (a lost response could duplicate an issue or reaction, review M9).
- Scope, honestly: OAuth apps have no narrower scope than `public_repo` that can open issues and reactions, and it
  permits writing to all of the user's public repositories. Lacuna only calls the issues/reactions API of
  `tobiasbarthold/lacuna` and `GET /user`. A GitHub App with `issues:write`, installed only on this repo, would be
  narrower (its device-flow user tokens only reach repos where it is installed) – a possible later switch that needs a
  new app registration; the existing OAuth app is kept for now. Logged-out contributions through the prefilled forms
  need no token at all.
