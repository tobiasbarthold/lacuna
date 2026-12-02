# Handoff G – snapshots, daily pipeline, contributions

## Done
- internal/snapshot: `Build` (VACUUM INTO, local-only rows emptied, item retention, optional item-vector drop,
  journal DELETE, content hash, zstd, delta vs previous snapshot with self-check, 7-delta chain in the manifest),
  `Verify` (sha256, quick_check, content hash, row counts, optional delta replay from a base), `Update` (manifest,
  delta chain when the local content hash matches, else full; sha256 of compressed + raw bytes; local-only rows
  carried over; WAL checkpoint + atomic rename), sources: GitHub release API, http base URL, local dir.
- CLI: `lacuna snapshot build|verify`, `lacuna update [--from] [--full]`, `lacuna contrib check|import|votes`,
  `lacuna login|logout`.
- internal/httpx: `Do` (POST/PUT/DELETE API calls, retries, robots) and `DownloadFile` (streamed, no size cap,
  no whole-request timeout); `StatusError.Method`.
- internal/contrib: forms (labels/ids shared with .github/ISSUE_TEMPLATE, sync test), parse, validate, dedupe,
  bot `Check`, contrib/ JSON files, `Import`, `ApplyVotes`, `FetchIssues`, device flow, token file (0600),
  `GitHub.CreateIssue/React/Unreact/Vote/FindVoteIssue/User`, `NewIssueURL`.
- Workflows: snapshot.yml (daily), contrib-bot.yml (issues + dispatch re-check). docs/snapshot.md (format,
  measurements, contributions).
- Evidence: snapshot runs 46934195050 and 46935452736 green (52 MB compressed, 6 MB delta, user full + delta install
  checked in the run); bot runs 46962646464, 46962665740, 46962781844, 46962789486 accepted test issues #1–#4 (one per
  form, label `test`, commits 846fcc4, 5b2e14b, 53d1bae, 9f5dac9), then closed as not planned → withdrawn.

## Notes for other packages
- Server (E): call `snapshot.Update(ctx, snapshot.UpdateOptions{DB: paths.SnapshotDB(dir), Source: src,
  BeforeSwap: closeSnapshot, AfterSwap: reload})` for an in-app update button (Windows cannot rename over an open file).
  `src, _ := snapshot.NewSource("", httpx.New(httpx.Options{}), "")`.
- UI contribution buttons: without login `contrib.NewIssueURL(contrib.DefaultRepo, kind, title, values)`; with login
  `tok, _ := contrib.LoadToken(dir)`, `gh := &contrib.GitHub{Token: tok.AccessToken}`, then `gh.CreateIssue(Draft)`,
  `gh.Vote(contrib.VoteTarget{Kind: "problem", ID: id}, title, up)`. Device flow for a UI login:
  `f := &contrib.DeviceFlow{}; dc, _ := f.Start(ctx)` (show `dc.UserCode`, open `dc.VerificationURI`),
  `tok, _ := f.Poll(ctx, dc)`, `contrib.SaveToken(dir, tok)`.
- Votes are scores `votes`, `votes_up`, `votes_down` (owner kinds problem / item / contribution); not part of the ranking.
- Community problems: id `community:<issue>`, source `community`; community edges: origin `community`;
  corrections: `problems.meta.corrected_by` (issue numbers).

## Remaining / ideas
- rank rewrites every score row with a new `computed_at` daily, so each delta carries the whole scores table
  (~400k rows, ~4 MB compressed). Keeping `computed_at` when the value is unchanged would shrink deltas further.
- Interactive `lacuna login` with Tobias (device flow is only tested with httptest fixtures).

## Gotchas
- 2026-12-02: GitHub created no Actions runs for `issues` events (test issues #1–#4, an edit 3 h later); the bot was
  proven via its `workflow_dispatch` re-check. Check later whether issue events trigger it again.
- klauspost/compress was added through a local GOPROXY=file:// (curl from proxy.golang.org, hashes match sum.golang.org)
  because a local `go get` would open a network connection from the go binary.
- GITHUB_TOKEN pushes (bot commits to contrib/) do not trigger other workflows (ci does not run on them).
