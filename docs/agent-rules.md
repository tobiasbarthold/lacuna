# Rules for every agent working on Lacuna (copied verbatim into each brief)

Permission popups must never appear – they block unattended runs even in bypass mode:
- `rm`/`mv` only with literal absolute paths; no relative paths, globs, `$VAR`, `$(...)`, backticks, `cd x && rm`, `find -delete`, `xargs rm`, `rm -rf $VAR`. Prefer overwriting temp files or fresh subfolders.
- No `cd` in compound commands; use absolute paths, `git -C /Users/tobiasbarthold/IdeaProjects/lacuna`, `go -C <dir>` or tool flags.
- No writes outside /Users/tobiasbarthold/IdeaProjects/lacuna, your scratchpad and Go/Python caches; no eval, no built `sh -c` strings, no sudo, no destructive git (no reset --hard, no force push, no branch -D).
- Wait for long jobs via background-task notifications, never `until ! pgrep -f <pattern>` loops.
- No zsh-special or nested parameter expansions (`${=var}`, `${${x##*=}:-y}`) or loops building env args from strings; put such loops into a script file with literal commands and run `bash <abs path>`.
- If a command is refused or behaves oddly, stop and report instead of trying variants.

Project rules:
- No new costs: no paid APIs/services, no API keys with billing. Free, keyless public endpoints only (GITHUB_TOKEN in Actions is fine).
- Polite crawling (do not get banned): all HTTP goes through internal/httpx (User-Agent `lacuna/<version> (+https://github.com/tobiasbarthold/lacuna)`, per-host rate limit, backoff on 429/5xx, robots.txt, cache). Live smoke tests hit each endpoint at most a few times.
- arXiv: `export.arxiv.org/api` returns 403 from this machine – use `rss.arxiv.org/atom/<cat>` (and OAI-PMH if needed); history via OpenAlex.
- Never commit secrets. Biology is out of scope.
- Disk: check `df -h /` before big downloads; never let free space drop below 10 GB; delete models/caches you downloaded when done.
- Before loading any local model ≥ 1 GB: check `memory_pressure` and running heavy processes (other builds, Docker); if pressure is not normal, wait or skip and report.
- Keep tool output small (pipe test/build output through `tail`/`grep`).
- Commit in small logical steps on `main` with message trailer `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` and `git push` after each green step. Run `bash /Users/tobiasbarthold/IdeaProjects/lacuna/scripts/ci.sh` before pushing once it exists.
- Read docs/architecture.md and docs/acceptance.md first; stay inside your package scope; if you must change shared code (store schema, model types), keep it backward compatible and mention it in your report.
- Hard stop: after ~200 turns, commit, write `docs/handoff/<package>.md` (done / remaining / gotchas) and stop.
- Final report (≤ 250 words): what is done with evidence (test output lines, commands), what remains, shared-code changes.

Local network (measured 2026-12-02): the LuLu firewall on this Mac holds connections of unknown binaries (every fresh Go test/build binary) until Tobias answers an alert → Go programs time out locally; curl and /usr/bin/python3 work. Therefore:
- Never run network-using Go binaries/tests locally (each one pops a LuLu alert on Tobias' screen). Live Go tests run on GitHub Actions (`gh workflow run live-smoke` / existing workflows) and you read the result with `gh run view`.
- Python (pipeline/) may use the network locally (python3 is allowed).
- Offline Go tests (fixtures, httptest servers on localhost) are fine locally.
- Python: the venv is created with `/usr/bin/python3 -m venv pipeline/.venv` (Python 3.9, Apple-signed interpreter → network allowed). Never use uv-managed or other Pythons (LuLu blocks them). Pin versions that work on 3.9 and 3.12.
- Measured 2026-12-02: a 4B llama-server + a SPECTER2 torch eval in parallel pushed swap to 5 GB and the disk briefly to full (Docker crashed). Only ONE memory-heavy job (local model, torch, big training) on this Mac at a time across all agents; check `sysctl vm.swapusage` and `memory_pressure` first; prefer running heavy jobs on GitHub Actions.
