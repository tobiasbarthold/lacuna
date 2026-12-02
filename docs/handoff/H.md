# Handoff H – desktop app, release workflow, user docs

## Done
- `desktop/` (own module, Wails v2.17.1, `replace … => ../`): `server.New` in-process as the webview's asset handler
  (no port), same data dir as the CLI (`paths.DataDir`, `--data-dir`), LLM expander like `lacuna serve`, menu
  (Data: update now / update on start / open data folder; View; Help), first-run download dialog, update on start
  when the snapshot is > 20 h old, `BeforeSwap`/`AfterSwap` close/reopen the server, `--offline`, single instance,
  log `<data-dir>/desktop.log`. `desktop.js` (injected only in the app): external links → system browser, export
  links → native save dialog (`POST /desktop/save`), sidebar *Update data* button. App icon `desktop/build/appicon.png`
  (rendered by a numpy script, ring with a gap = the UI's brand mark), Info.plist (bundle id
  `io.github.tobiasbarthold.lacuna`, macOS 13+), Linux `.desktop` + `install.sh` + README.
- Local evidence: `bash desktop/build.sh` → `desktop/build/bin/Lacuna.app`, started with
  `open -n desktop/build/bin/Lacuna.app --args --data-dir work/h --offline` (work/h = APFS clone of work/e: crawl of
  2026-12-02, 3,036 items, 64,768 problems; log "snapshot loaded … in 685ms"), window captured with
  `screencapture -l <id>` (id via CGWindowListCopyWindowInfo) → `docs/screenshots/desktop-macos.png`, then quit.
- `desktop/app_test.go`: handler without webview (host rewrite for `wails`/`wails.localhost`, script injection, CSP
  kept, save/update endpoints, POST from `wails://wails` allowed, 503 during a swap, settings). In `scripts/ci.sh`
  (macOS, or Linux with WebKitGTK 4.1 headers) and in every release job.
- `.github/workflows/release.yml`: tag `v*` → release; `workflow_dispatch(tag, prerelease)` → pre-release. Jobs: cli
  (5 CGO-free targets, tar.gz/zip), desktop-macos (universal .app zip, ad-hoc signed), desktop-windows (.exe + NSIS
  setup, WebView2 bootstrapper embedded), desktop-linux (ubuntu-24.04 + ubuntu-24.04-arm, webkit2_41), publish
  (SHA256SUMS, `gh release create`). Asset names without version (stable `releases/latest/download/…` links).
- README.md (install per OS incl. Gatekeeper / SmartScreen, quick start, MCP setup consistent with docs/mcp.md, LLM,
  ranking, contributing, licences), DATA_SOURCES.md, docs/architecture.md (Desktop app, Releases).
- Shared changes: `scripts/ci.sh` (gofmt also desktop/, desktop vet+test step, `git describe --match "v*"` because
  the `data-latest` tag made versions look like `data-latest-9-g…`), `.gitignore` (`desktop/wailsjs/`).

## Release runs
- v0.1.0-rc.1 (run 46942875126): all desktop jobs green; cli failed only because DATA_SOURCES.md did not exist yet.
  Artifact check: `lipo -archs` → `x86_64 arm64`, `codesign --verify --deep` ok (adhoc), CFBundleShortVersionString 0.1.0.
- v0.1.0-rc.2 (run https://github.com/tobiasbarthold/lacuna/actions/runs/46943706945): all 6 jobs green, pre-release
  with 11 assets; downloaded `lacuna_darwin_arm64.tar.gz` matches SHA256SUMS, `lacuna version` →
  `lacuna v0.1.0-rc.2 (aac9b31d4a3e) darwin/arm64 go1.27.1`; Linux binaries link libwebkit2gtk-4.1 / libgtk-3 (ldd).
- ci on main 5142d8d: https://github.com/tobiasbarthold/lacuna/actions/runs/46944430753 (green).
- v0.1.0 (tag on 5142d8d): https://github.com/tobiasbarthold/lacuna/actions/runs/46944716234 →
  https://github.com/tobiasbarthold/lacuna/releases/tag/v0.1.0

## Remaining / ideas
- No AppImage (tar.gz + install.sh instead; AppImage needs linuxdeploy-plugin-gtk and bundling WebKitGTK).
- Not notarised / not code-signed by design (no costs).
- Actions in all workflows use Node-20 majors (checkout@v4, setup-go@v5, upload/download-artifact@v4): GitHub forces
  them onto Node 24 with a warning; bump when convenient.
- The UI's "No data yet – run lacuna update" texts are CLI-centric; in the desktop app the first-run dialog and the
  *Update data* button cover it.

## Gotchas
- Wails on macOS serves `wails://wails/` with Host `wails`, which the server's loopback check rejects → the wrapper
  rewrites Host to `wails.localhost`. Do not mount `server.Server` directly as the handler.
- `wails build` needs `-skipbindings` (no bound Go methods; bindings generation would run main()).
- The local build prints `ld: warning: … built for newer 'macOS' version (13.0) than being linked (11.0)` – harmless
  (Go 1.27 targets macOS 13; Wails' cgo flags say 11).
- `desktop/go.sum` must follow root dependency changes: release jobs run `go -C desktop mod tidy`; locally ci.sh fails
  on a stale go.sum → run the same command.
- 2026-12-02 ~18:40–19:05 UTC: pushes to main and the `v0.1.0` tag push created **no** push-triggered Actions runs
  (only dispatches ran). Therefore ci.yml got `workflow_dispatch`, and v0.1.0 was published with
  `gh workflow run release.yml --ref v0.1.0 -f tag=v0.1.0 -f prerelease=false` (same jobs as the tag trigger).
- Never start the desktop app locally without `--offline` on a stale data dir: it would download (LuLu alert).
