# Optional LLM backends

Lacuna works completely without an LLM. A backend only adds two things:

1. **Idea → problems**: the idea is expanded into sub-queries in the vocabulary of physics, mathematics and AI before the
   (hybrid) search – `lacuna serve` (Idea → problems page), MCP `related_problems`.
2. **Open questions from papers** (`paper:<arxiv>#q<n>`): concrete open questions from the abstract and the
   limitations / future work / open problems / outlook / discussion / conclusion sections of new AI and physics papers –
   run daily on GitHub Actions with a small CPU model, so every user gets them in the snapshot.

## Backends (internal/llm)

| spec | talks to | notes |
|---|---|---|
| `ollama[:model]` | Ollama native API `POST /api/chat` (default `http://127.0.0.1:11434`) | `think: false`, `format: "json"` or a JSON schema (structured outputs); empty model = first installed model |
| `openai[:model]` | any OpenAI-compatible `/v1/chat/completions` (llama-server default `http://127.0.0.1:8080/v1`, Ollama `/v1`, LM Studio, vLLM) | `response_format: json_object` (retried without it if the server rejects it); optional bearer key from `$LACUNA_LLM_API_KEY`; empty model = first of `GET /models` |
| `opencode[:model]` | the opencode CLI as a child process: `opencode run --archived --format json --agent plan -m <model> <prompt>` (default model `opencode/deepseek-v4.1-flash-free`) | runs in a fresh empty temp dir; the JSON event stream is parsed and **the process is killed on the first tool event** (`ErrToolUse`); it only ever receives ideas the user typed (see below) |

Configuration, lowest to highest precedence: saved choice in the user DB (`lacuna llm set ollama:qwen3:4b [--llm-url …]`,
prefs keys `llm`, `llm_url`) → environment (`LACUNA_LLM`, `LACUNA_LLM_URL`, `LACUNA_LLM_API_KEY`, `LACUNA_LLM_TIMEOUT`,
`LACUNA_OPENCODE_BIN`) → flags (`--llm`, `--llm-url`, `--llm-timeout` on `crawl`, `mcp`, `llm`). The opencode binary and
API keys are never read from prefs. The app's *Settings* page changes the saved choice through `GET/POST /api/llm`
and the running server rebuilds its idea expander at once (no restart; `lacuna serve` and the desktop app use
`server.Options.LLM`); the page shows which environment variables override the choice. A URL set from the UI must be
a loopback address (or equal `$LACUNA_LLM_URL`), so a key from `$LACUNA_LLM_API_KEY` is never sent to an endpoint
picked in a browser; `/api/prefs` only accepts UI keys (`theme`). `lacuna llm status` shows the choice and the installed
models; `lacuna llm test "prompt"` and `lacuna llm expand "idea"` try it. Answers are cached in the user DB table
`llm_cache` (key = sha256 of backend, model, prompts and options; failures are not cached; local only, never in the
snapshot). Timeouts: 2 min per request by default, every call takes a context.

Lacuna never pays for anything: Ollama, llama-server and LM Studio run locally; the opencode backend uses opencode's
free models. An OpenAI-compatible endpoint with a paid key is the user's own choice.

### opencode free models: what works

opencode's free tier only answers requests made with opencode's stock agents. Any config change (a custom agent via
`OPENCODE_CONFIG_CONTENT`, even only `"permission": {"*": "deny"}`) is answered with `FreeUsageLimitError` ("Free
models work in OpenCode"), while the same call with the stock config succeeds. Lacuna therefore uses the read-only stock
`plan` agent and enforces "no tools" itself by killing the process on a tool event. Measured 2026-12-02: a typical answer
takes 2–9 s; the agent's system prompt costs ~8k input tokens per call (cost reported by opencode: 0).

### opencode and untrusted text

The stock `plan` agent still has read-only tools (file reading, web fetch). Lacuna kills the process on the first
tool event in the JSON stream, but whether opencode emits that event before or after the tool runs is not something
Lacuna controls, so a prompt injection could make one tool call happen. Therefore the opencode backend **never receives
untrusted text**:

- paper open questions (`crawl --extractor llm`, `internal/paperq`) refuse it with `ErrOpenCodeUntrusted`
  (`llm.UntrustedInputOK`); the daily pipeline uses Ollama on the runner,
- `lacuna mcp` does not use it for `related_problems` (ideas there are written by an agent that may have read web
  pages); the calling agent passes its own `concepts` instead (docs/mcp.md),
- it only expands ideas typed into the app's *Idea → problems* box (and `lacuna llm expand`).

Residual risk: an idea the user pastes from an untrusted source still reaches opencode; the worst case is one
read-only tool call (a file read in the empty temp working directory, or a web fetch) before the kill. Ollama and
OpenAI-compatible backends only return text and have no tools.

## Live tests with free local models (2026-12-02, MacBook M-series)

`LACUNA_LLM_LIVE=<spec> go test ./internal/llm -run Live -v` (JSON answer + idea expansion):

| backend | model | JSON test | expansion of "Alcubierre warp drive" |
|---|---|---|---|
| Ollama native | qwen3:0.6b (522 MB) | Paris, 76 ms | 246 ms – copies the prompt's worked example (useless) |
| OpenAI-compatible (Ollama `/v1`) | qwen3:0.6b | Paris, 513 ms | 1.6 s: "stability of the warp field", "energy required for the warp", … |
| opencode CLI | opencode/deepseek-v4.1-flash-free | Paris, 2.4 s | 8.9 s: "null energy condition violations", "quantum energy inequalities", "superluminal travel in general relativity", "chronology protection conjecture", "ADM formalism Hamiltonian constraint", "semiclassical Einstein field equations" |

Also used: qwen3:4b (2.5 GB, idea eval below) and qwen3:1.7b (1.4 GB, paper questions) through the Ollama backend.
All pulled models were deleted afterwards. Fixture tests (`go test ./internal/llm`) cover every backend with httptest
servers or a fake `opencode` script (tool-use abort, provider errors, empty temp dir), the cache, prefs and env.

## Idea → problems

### Retrieval without an LLM: hybrid

`idea.Searcher` with a `Lexical` searcher (what `serve` and `mcp` use): for the idea and every sub-query, an embedding
ranking (potion-science-32M, top 50) and a full-text ranking (FTS5 over problem titles and statements, porter stemming,
BM25 with titles 3:1, **OR** over the significant words – an idea rarely shares every word with a problem) are merged
by reciprocal rank fusion (k = 60, plus 0.05 × best cosine as a tie-breaker). Problems found only by text get their
cosine against the queries, so the strong / match / weak labels (cos ≥ 0.65 / ≥ 0.5 / below) stay comparable and weak
hits are still shown as "probably unrelated".

### Eval

`internal/idea/testdata/eval.json`: 27 ideas phrased like a non-specialist would ask (11 physics, 11 math, 5 AI), each
with 1–5 relevant problems checked by hand in the 2026-12-02 catalog (64,768 problems). Cached expansions per backend:
`testdata/expansions.json`. `LACUNA_IDEA_EVAL=<data dir> go test ./internal/idea -run TestIdeaEval -v`.
hit@10 = share of ideas with a relevant problem in the top 10; recall@10 = mean share of an idea's relevant problems in
the top 10; MRR@10 = mean reciprocal rank of the first relevant hit.

| mode | hit@10 | recall@10 | MRR@10 |
|---|---:|---:|---:|
| embeddings only (before) | 0.56 | 0.36 | 0.43 |
| hybrid (FTS5 + embeddings, RRF) | 0.59 | 0.41 | 0.43 |
| embeddings + LLM ollama:qwen3:0.6b | 0.56 | 0.37 | 0.37 |
| hybrid + LLM ollama:qwen3:0.6b | 0.44 | 0.31 | 0.17 |
| embeddings + LLM ollama:qwen3:4b | 0.74 | 0.52 | 0.55 |
| hybrid + LLM ollama:qwen3:4b | 0.70 | 0.56 | 0.55 |
| embeddings + LLM opencode/deepseek-v4.1-flash-free | 0.89 | 0.68 | 0.53 |
| **hybrid + LLM opencode/deepseek-v4.1-flash-free** | **0.96** | **0.73** | **0.68** |

Reading: lay phrasing is the main failure of embeddings alone ("the 3n+1 problem" does not reach the Collatz conjecture,
"can every problem whose answer is easy to check also be solved quickly" does not reach P vs NP). Hybrid search helps a
little on its own (+0.05 recall) and a lot together with good sub-queries. A 0.6B model hurts (it copies the prompt's
example), a 4B local model helps (+0.15–0.20), a strong free model closes most of the gap (26 of 27 ideas). Recommended
local default: `ollama:qwen3:4b` or larger; `opencode` if the user has it.

### Alcubierre warp drive: the catalog lacks the topic

The catalog (mostly lefttosolve/MathOverflow mathematics; 325 physics problems) has no problem about warp drives,
exotic matter, quantum inequalities or superluminal travel. The closest real entries are the cosmic censorship
hypothesis / chronology protection conjecture (Wikipedia list of unsolved problems in physics), the weak and strong
cosmic censorship conjectures, "Proving the Hawking area theorem without cosmic censorship" and "Lorentzian cobordism
through the dominant energy condition". Embeddings alone: best cosine 0.31 (a gene-drive problem); hybrid alone: same.
With opencode sub-queries the hybrid search ranks a relevant problem at 7 and – through `lacuna mcp` – returns 10 matches
with cos ≥ 0.5 incl. both cosmic censorship conjectures (docs/mcp.md). Physics coverage grows with the paper questions
below (gr-qc papers state exactly such open questions).

## Open questions from papers (internal/paperq)

Pipeline per run (`lacuna crawl --catalog --sources paper-questions --extractor llm`):

1. Papers: arXiv AI and physics papers first seen since the last run (6 h overlap), newest first, minus papers that
   already have LLM questions.
2. For the first `--llm-max-papers` (default 40) within `--llm-budget` (default 20 min): fetch `arxiv.org/html/<id>`
   through internal/httpx (User-Agent, robots.txt allows `/html`, its `Crawl-delay: 15` is respected; fetching runs
   ahead of the LLM so the delay overlaps with generation). Extract sections titled open problems / questions /
   conjectures, limitations / future work / outlook / perspectives, then discussion / conclusion / summary (≤ 6,000
   characters, math as TeX alt text), and the page's `License:` line.
3. Prompt: title + abstract + sections; answer as JSON schema `{"questions": [{"question", "kind", "evidence"}]}`, at most
   3 self-contained questions per paper, each with an exact evidence quote ≤ 25 words.
4. Checks: question 25–400 characters with "?"; the evidence quote must be grounded (≥ 70 % of its words occur in the
   text) or the question is dropped; duplicates (word-set Jaccard ≥ 0.6) against the batch and every catalog problem
   title are dropped; ids are renumbered `paper:<arxiv>#q1…`.
5. Records: status open, fields of the paper (ai/physics), tags = kind + paper tags, source URL `arxiv.org/abs/<id>`,
   **license = the paper's arXiv license** (CC BY, CC BY-SA, CC BY-NC-…, CC0 or `arxiv-nonexclusive-distrib-1.0`),
   attribution "Open question paraphrased by Lacuna (<model>) from arXiv:<id> "<title>" by its authors (<license>)";
   only the paraphrased question and the short evidence quote are stored (meta `evidence`, `extracted_from`,
   `paper_license`, `extractor`).
6. Every other paper, and every paper whose LLM call fails, uses the deterministic abstract heuristic
   (`catalog.HeuristicExtractor`, CC0 arXiv metadata).

Local check with real papers (6 arXiv HTML pages fetched with curl, served to the test;
`go test ./internal/paperq -run TestLiveExtract`): qwen3:1.7b 6 papers in 15.6 s; opencode
deepseek-v4.1-flash-free 6 papers → 15 questions in 69 s, all grounded, e.g. "Does the collision-induced flavor
instability occur in neutron star merger environments, where the antineutrino electron lepton number has a larger
abundance and harder spectrum than the neutrino one?" (arXiv:2210.09218). The small model's questions are sometimes
less self-contained ("Can SVLR be …"); the free opencode model's are better.

### Daily run on GitHub Actions

`scripts/paper-questions.sh` (step "paper open questions" in `.github/workflows/snapshot.yml`, after the catalog crawl,
`continue-on-error`, 40 min timeout): installs Ollama on the runner (keyless, free), pulls `qwen3:1.7b`, runs the
extraction with 40 papers / 20 min, falls back to the heuristic if Ollama is unavailable. Why not opencode on the
runner: its free models are meant for interactive use in opencode, rate-limit per client and change over time; a
pinned open-weight model on the runner is reproducible and needs no account. The step writes counts and the latest
questions to the job summary.

First real run: [snapshot run 46935452736](https://github.com/tobiasbarthold/lacuna/actions/runs/46935452736)
(2026-12-02, ubuntu-latest, 4 CPU, green; whole pipeline 28 min incl. publishing `data-latest`):

| | |
|---|---|
| Ollama install / `qwen3:1.7b` pull | 40 s / 4 s |
| eligible new AI + physics papers | 1,976 (first run after the switch: a long look-back) |
| through the LLM (bound 40) | 40 papers, 0 failures, 31 with arXiv HTML sections, 15 min 17 s (~23 s per paper incl. the 15 s crawl delay, overlapped) |
| heuristic (abstract) | 1,936 papers |
| questions stored | 214 (92 from the LLM, 122 heuristic); 1 duplicate and 1 ungrounded question dropped; catalog +88 new problems → 64,857 |
| step time | 16 min 14 s |

Sample questions from that run (paraphrased by qwen3:1.7b, license of the paper):

- What is the exact nature of the quantum corrections that lift the brane-fused cohomologies in the $N=3$ case? (paper:2610.20340#q1, CC-BY-4.0)
- How can pre-training trajectories be optimized to better support long-horizon deliberation and multi-turn agentic reasoning? (paper:2611.39870#q1, arxiv-nonexclusive-distrib-1.0)
- How can the barren plateau problem be mitigated in QML-based tomography tasks? (paper:2507.01246#q2, arxiv-nonexclusive-distrib-1.0)
- What is the optimal measurement basis for achieving high-fidelity state reconstruction in NISQ devices? (paper:2507.01246#q3, arxiv-nonexclusive-distrib-1.0)
- How can the reconstruction change be shown to produce no surviving additional low-energy effects? (paper:2610.29019#q1, CC-BY-4.0) – an example of a
  question that is not self-contained; the small model produces some of these.

The run also showed TeX written by the model with single backslashes (`$\bar{\nu}_e$` decoded by JSON as backspace +
newline); `fixTeX` restores common TeX commands since. With ~40 new papers per day the daily step stays near 15 min;
`llm_papers` (workflow input) and `LACUNA_PAPERQ_MODEL` (env) tune it.
