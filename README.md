# Lacuna

**The gaps in knowledge, ranked.** A local-first feed of new developments and a catalog of open problems in
**AI, mathematics and physics** – for independent researchers and for AI agents.

- **Feed** – new arXiv papers, Hugging Face papers and models, GitHub repositories, Hacker News, MathOverflow,
  INSPIRE-HEP, Quanta and AI-lab blogs, merged across sources and ranked by *predicted* impact (no upvotes).
- **Open problems** – ~65,000 problems from lefttosolve, DeepMind's formal-conjectures (Lean), Erdős problems,
  Wikipedia's lists of unsolved problems, plus open questions extracted from new papers – deduplicated, each with its
  source and licence.
- **Linked** – papers ↔ problems and problems ↔ problems by embeddings; a problem graph with PageRank; "movement"
  shows new papers per problem.
- **For you and your agents** – a "Working on" watchlist with notes and context packs, "Idea → problems"
  (e.g. *Alcubierre warp drive* → the energy conditions it violates), local "For you" re-ranking, and an MCP server.

There is no Lacuna server. GitHub Actions in this public repo crawl and rank once a day and publish the result as the
release [`data-latest`](https://github.com/tobiasbarthold/lacuna/releases/tag/data-latest); the app downloads it
(incrementally) and everything else runs on your machine.

![Lacuna desktop app on macOS](docs/screenshots/desktop-macos.png)

| Open problem with graph, linked papers and notes | Idea → problems |
|---|---|
| ![Problem page](docs/screenshots/problem-full-page-1440.png) | ![Idea to problems](docs/screenshots/idea-matches-1440.png) |

## Install

Download from the [latest release](https://github.com/tobiasbarthold/lacuna/releases/latest):

| file | what |
|---|---|
| `lacuna_darwin_arm64.tar.gz`, `lacuna_darwin_amd64.tar.gz` | command-line tool, macOS (Apple silicon / Intel) |
| `lacuna_linux_amd64.tar.gz`, `lacuna_linux_arm64.tar.gz` | command-line tool, Linux |
| `lacuna_windows_amd64.zip` | command-line tool, Windows |
| `lacuna-desktop_macos_universal.zip` | desktop app, macOS 13+ (Apple silicon and Intel) |
| `lacuna-desktop_windows_amd64_setup.exe` / `lacuna-desktop_windows_amd64.exe` | desktop app, Windows 10/11 (installer / portable) |
| `lacuna-desktop_linux_amd64.tar.gz`, `lacuna-desktop_linux_arm64.tar.gz` | desktop app, Linux (GTK 3 + WebKitGTK 4.1) |
| `SHA256SUMS` | checksums: `sha256sum -c SHA256SUMS --ignore-missing` (macOS: `shasum -a 256 -c …`) |

The command-line tool `lacuna` is one static binary (web UI, MCP server, updater, crawler). The desktop app shows the
same UI in a native window. Both use the same data directory, so you can mix them.

**Lacuna is not code-signed** (signing certificates cost money; the project has no budget). Your OS will warn you
once. The builds come from the [release workflow](.github/workflows/release.yml) of this repo; the release notes
link the exact run.

### macOS

Desktop app: unzip, move `Lacuna.app` to *Applications*, then open it once in one of these ways:

- **Right-click (or Control-click) `Lacuna.app` → Open → Open.** (macOS 13/14)
- macOS 15 and later: double-click once (it is blocked), then **System Settings → Privacy & Security**, scroll down to
  *"Lacuna" was blocked…* → **Open Anyway** → confirm with your password.
- Or in Terminal: `xattr -dr com.apple.quarantine /Applications/Lacuna.app` (also fixes *"Lacuna is damaged and
  can't be opened"*, which is how Gatekeeper sometimes reports unsigned downloads).

Command-line tool:

```sh
curl -fsSLO https://github.com/tobiasbarthold/lacuna/releases/latest/download/lacuna_darwin_arm64.tar.gz  # Intel: _amd64
tar -xzf lacuna_darwin_arm64.tar.gz
sudo install -m 0755 lacuna_darwin_arm64/lacuna /usr/local/bin/lacuna     # or any directory on your PATH
lacuna version
```

Files fetched with `curl` are not quarantined. If you downloaded the archive with a browser and macOS says *"lacuna"
cannot be opened because the developer cannot be verified*, run `xattr -d com.apple.quarantine /usr/local/bin/lacuna`
(or allow it under Privacy & Security → Open Anyway).

### Windows

Desktop app: run `lacuna-desktop_windows_amd64_setup.exe` (installer with Start-menu entry and uninstaller) or the
portable `lacuna-desktop_windows_amd64.exe`. **SmartScreen** shows *"Windows protected your PC"*: click **More info →
Run anyway**. The app uses the WebView2 runtime that ships with Windows 10/11 (the installer adds it if missing).

Command-line tool: unzip `lacuna_windows_amd64.zip`, put `lacuna.exe` into a folder on your `PATH`
(e.g. `%USERPROFILE%\bin`), and if Windows blocks it: right-click → *Properties* → tick **Unblock**, or in PowerShell
`Unblock-File .\lacuna.exe`.

### Linux

```sh
curl -fsSLO https://github.com/tobiasbarthold/lacuna/releases/latest/download/lacuna_linux_amd64.tar.gz  # arm64: _arm64
tar -xzf lacuna_linux_amd64.tar.gz
install -m 0755 lacuna_linux_amd64/lacuna ~/.local/bin/lacuna
```

Desktop app: it needs WebKitGTK 4.1 (`sudo apt install libwebkit2gtk-4.1-0` on Debian/Ubuntu 22.04+,
`sudo dnf install webkit2gtk4.1` on Fedora, `sudo pacman -S webkit2gtk-4.1` on Arch).

```sh
tar -xzf lacuna-desktop_linux_amd64.tar.gz
cd lacuna-desktop_linux_amd64
chmod +x lacuna-desktop install.sh   # already set in the archive; needed if your tool dropped the bit
./lacuna-desktop                     # run it directly, or
./install.sh                         # install to ~/.local/bin with a menu entry and icon
```

### From source

Go ≥ 1.27, no C compiler needed for the CLI:

```sh
go install github.com/tobiasbarthold/lacuna/cmd/lacuna@latest
```

Desktop app: install the [Wails CLI](https://wails.io/docs/gettingstarted/installation)
(`go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1`) and the platform webview toolchain, then
`bash desktop/build.sh` (macOS) or `bash desktop/build.sh -tags webkit2_41` (Linux) → `desktop/build/bin/`.

## Quick start

```sh
lacuna update     # download the daily snapshot (first time: one compressed file, later only small daily deltas)
lacuna serve      # web UI on http://127.0.0.1:7878 – opens your browser
```

Or start the desktop app: on first start it offers to download the data; afterwards it updates on start when the data
is older than 20 hours (*Data → Update on start*), and *Data → Update data now* / the *Update data* button refresh it
any time.

In the UI: **1** Feed (Top / New, field, period, kind, tags) · **2** For you · **3** Open problems (8 sorts, filters)
· **4** Idea → problems · **5** Working on · **/** search · **?** all keys. Star (**s**) or hide (**h**) entries to
train *For you*; watch (**w**) a problem to be told about new papers on it and to export a context pack for an agent.

Data directory (shared by the CLI and the desktop app): `--data-dir`, else `$LACUNA_DATA_DIR`, else
`$XDG_DATA_HOME/lacuna`, else `%APPDATA%\lacuna` (Windows), else `~/.lacuna`. It holds the snapshot
(`data/lacuna.db`), the embedding model (`models/`) and your local data (`user.db`: watchlist, notes, stars, LLM
cache) – the latter never leaves your machine. The desktop app started from Finder, the Start menu or a launcher
does not see variables from your shell profile; if you moved the data directory, start it with
`--data-dir /path` (macOS: `open -a Lacuna --args --data-dir /path`).

Other commands: `lacuna mcp` (below), `lacuna llm …` (optional LLM backend), `lacuna login` (GitHub, for
contributing from the app), `lacuna crawl && lacuna link && lacuna rank` (build the data yourself instead of
downloading it – slow, uses the network politely), `lacuna help`.

## Use it from AI agents (MCP)

`lacuna mcp` is a stdio [MCP](https://modelcontextprotocol.io) server with six tools: `search_problems`,
`get_problem`, `related_problems(idea)`, `recent_developments(topic, field, since)`, `problem_graph(id, depth)` and
`watchlist` (shared with the UI). Run `lacuna update` first. Full reference: [docs/mcp.md](docs/mcp.md).

Use the absolute path of `lacuna` if it is not on the client's `PATH` (Claude Desktop does not read your shell
profile). Lacuna never edits these files itself.

**Claude Code** (user scope):

```sh
claude mcp add lacuna -- lacuna mcp
```

or a project `.mcp.json`:

```json
{
  "mcpServers": {
    "lacuna": { "command": "lacuna", "args": ["mcp"] }
  }
}
```

**opencode** – `opencode.json` in the project or `~/.config/opencode/opencode.json`:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "lacuna": { "type": "local", "command": ["lacuna", "mcp"], "enabled": true }
  }
}
```

**Claude Desktop** – `claude_desktop_config.json` (macOS `~/Library/Application Support/Claude/`, Windows
`%APPDATA%\Claude\`), then restart Claude Desktop:

```json
{
  "mcpServers": {
    "lacuna": { "command": "/usr/local/bin/lacuna", "args": ["mcp"] }
  }
}
```

On Windows: `"command": "C:\\Users\\<you>\\bin\\lacuna.exe"`. A different data directory goes into `args`:
`["mcp", "--data-dir", "/path/to/data"]`. To let `related_problems` expand ideas with an LLM add
`"env": {"LACUNA_LLM": "ollama:qwen3:4b"}`.

## Optional LLM backends

Everything works without an LLM. With one, *Idea → problems* (UI and MCP) first translates your idea into the
vocabulary of the field. Backends: **Ollama**, any **OpenAI-compatible** server (llama-server, LM Studio, vLLM …)
and the **opencode CLI** with its free models – all free; Lacuna never pays for or calls a paid API by itself.

```sh
lacuna llm set ollama:qwen3:4b     # or openai:<model> --llm-url http://127.0.0.1:8080/v1, or opencode
lacuna llm status
lacuna llm expand "Alcubierre warp drive"
```

The daily pipeline also uses a small CPU model on the GitHub runner to extract open questions from new AI and physics
papers ("limitations / future work"), so everyone gets them in the snapshot. Details: [docs/llm.md](docs/llm.md).

## How ranking works without upvotes

Lacuna has no votes and no accounts to rank by. Instead it **predicts** what will matter, from what is observable on
day one, and checks that prediction against history:

- **Labels from the past:** OpenAlex citations after 12 months (percentile within field and month) for papers, later
  GitHub stars for repositories, downloads for models.
- **Day-one features:** source signals normalised per source and age (Hacker News points, Hugging Face upvotes, stars
  per day …), how many sources reported it, topic-cluster growth, novelty (embedding distance to prior work), category,
  has-code. **No author fame.**
- **Model:** LightGBM (lambdarank) trained in Python, run in Go (`lacuna rank`). On the held-out year 2024 it reaches
  NDCG@50 **0.588** [0.568, 0.608] versus 0.414 for the best signals-only baseline and 0.326 for recency
  (95 % bootstrap CIs, no overlap – in AI, math and physics separately too).
- **Top** = impact percentile × a 3-day half-life; **New** = date; **For you** = a local re-rank from your stars and
  hides (embeddings), never uploaded.
- **Problems** are ranked by fame (Wikipedia pageviews, citations, prize money), momentum (new linked papers),
  centrality (PageRank in the problem graph) and tractability (Lean statement, partial results, difficulty).

All numbers, the protocol, rejected ideas (e.g. open "decision" LLMs as features) and their reasons:
[docs/ranking.md](docs/ranking.md).

## Contributing

- **Data:** use the issue forms – [new open problem](https://github.com/tobiasbarthold/lacuna/issues/new?template=new-problem.yml),
  [paper ↔ problem link](https://github.com/tobiasbarthold/lacuna/issues/new?template=paper-link.yml),
  [correction](https://github.com/tobiasbarthold/lacuna/issues/new?template=correction.yml). A bot checks the format
  and duplicates, labels the issue and commits accepted contributions to `contrib/`; they are in the next daily
  snapshot. Contributions are CC BY 4.0.
- **Votes** are 👍 / 👎 reactions on those issues (and on *vote* issues for existing problems). They are shipped in
  the snapshot and shown next to entries, but never change the global ranking. `lacuna login` connects Lacuna to your
  GitHub account (device flow, scope `public_repo`) to contribute and vote from the app.
- **Code:** issues and pull requests welcome. `bash scripts/ci.sh` runs gofmt, vet, tests, race tests, the cross
  builds, the desktop tests (where a webview toolchain exists) and the Python pipeline tests.

## Data and licences

Code: [Apache-2.0](LICENSE). Data keeps the licence of its source, stored per entry and shown on every problem page
(source, licence, attribution). Feed entries are titles, short snippets, links and public signals; problem statements
are copied only where the licence allows it (Apache-2.0, CC0, CC BY, CC BY-SA with attribution), otherwise linked.
Every source with its licence, terms and attribution: [DATA_SOURCES.md](DATA_SOURCES.md).

Lacuna crawls politely: it identifies itself (`lacuna/<version> (+https://github.com/tobiasbarthold/lacuna)`),
respects robots.txt and rate limits, and fetches incrementally with a cache.

## Documentation

- [docs/architecture.md](docs/architecture.md) – components, data model, pipeline, desktop app and releases
- [docs/snapshot.md](docs/snapshot.md) – snapshot format, daily workflow, contribution bot
- [docs/ranking.md](docs/ranking.md) – backtest, model, numbers
- [docs/embeddings.md](docs/embeddings.md) – embedding model choice and linking
- [docs/llm.md](docs/llm.md) – optional LLM backends
- [docs/mcp.md](docs/mcp.md) – MCP tools and client setup
