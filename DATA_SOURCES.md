# Data sources, licences and attribution

Lacuna's **code** is Apache-2.0 ([LICENSE](LICENSE)). The **data** in the snapshot (release `data-latest`) is a
collection from the sources below; every row keeps the licence of its source:

- `items.license` – feed entries (papers, repos, models, posts, articles, questions),
- `problems.license` + `problems.attribution` + `problems.source_url` – open problems; merged duplicates keep every
  source in `problems.meta.refs` (id, URL, licence, attribution per source),
- shown on every problem page in the app ("Source · licence · attribution") and returned by the MCP tool `get_problem`.

If you redistribute the snapshot or parts of it, keep those columns and follow each licence. Lacuna stores **full
text only where the licence allows it**; everything else is title, short snippet, link and public signals.

Thank you to arXiv for use of its open access interoperability.

How Lacuna fetches: every request goes through one client (`internal/httpx`) that identifies itself as
`lacuna/<version> (+https://github.com/tobiasbarthold/lacuna)`, honours robots.txt, keeps per-host rate limits, backs
off on 429/5xx and caches responses. The daily crawl runs once on GitHub Actions for everybody; users download the
result instead of crawling themselves (`lacuna crawl` exists, but is optional).

## Licence values

| value | meaning in Lacuna |
|---|---|
| `CC0-1.0` | public domain dedication – free use, attribution appreciated |
| `CC-BY-4.0` | attribution required |
| `CC-BY-SA-4.0` | attribution + share-alike for adapted text |
| `CC-BY-NC-4.0`, `CC-BY-NC-SA-4.0`, `CC-BY-NC-ND-4.0` | arXiv papers whose authors chose these licences (recorded, see arXiv) |
| `arxiv-nonexclusive-distrib-1.0` | arXiv's default licence for the paper's **full text**: arXiv may distribute it, nobody else is granted rights |
| `Apache-2.0` | Apache License 2.0 – attribution / NOTICE |
| `metadata-only` | only title, link, a short snippet (≤ 600 characters) and public counts are stored; the content stays at the source |
| `link-only` | only title and link are stored, no statement text |
| SPDX ids (`mit`, `apache-2.0`, `other` …) | GitHub repository / Hugging Face model licence as reported by the source (metadata about the repo or model, not a licence for Lacuna's text) |
| empty | the source states none; only title, link and signals are stored |

## Feed sources (daily, `internal/feed`)

| source | endpoint | stored | licence / terms | attribution |
|---|---|---|---|---|
| **arXiv** (AI: cs.AI/LG/CL/CV/RO, stat.ML; math: math.\*, math-ph; physics: hep-th/ph, gr-qc, quant-ph, cond-mat, astro-ph, physics.\*; biology excluded) | `rss.arxiv.org/atom/<categories>` | title, authors, full abstract, categories, link | arXiv metadata (titles, authors, abstracts) is CC0 1.0 under the [arXiv API terms](https://info.arxiv.org/help/api/tou.html); `items.license` records the licence of the **paper itself** from `dc:rights` (arXiv non-exclusive, CC BY, CC BY-SA, CC BY-NC*, CC0) – Lacuna never copies full text into the feed | link to the abstract page; authors shown |
| **Hugging Face Daily Papers** | `huggingface.co/api/daily_papers` | merged into the arXiv entry: upvotes, comments, linked repo stars, AI keywords | [HF terms](https://huggingface.co/terms-of-service); the paper keeps its arXiv licence | link to the paper |
| **Hugging Face trending models** | `huggingface.co/api/models?sort=trendingScore` | model id, pipeline tag, tags, likes, downloads, trending score; a one-line summary written by Lacuna | HF terms; `license` = the model's own licence tag | link to the model page |
| **Hacker News** | `hn.algolia.com/api/v1/search_by_date` (stories ≥ 10 points about AI/math/physics) | title, link, points, comments, ≤ 600 characters of text posts | `metadata-only`; [HN API](https://hn.algolia.com/api) (public, keyless) | link to the story / discussion |
| **GitHub – new repositories** | `api.github.com/search/repositories` (created in the last 7–30 days, star thresholds per topic) and `github.com/trending` (no query strings, as robots.txt asks) | name, description, topics, language, stars, forks, star velocity | [GitHub terms](https://docs.github.com/en/site-policy/github-terms/github-terms-of-service); `license` = the repo's SPDX id | link to the repo |
| **Quanta Magazine** | `quantamagazine.org/{mathematics,physics,computer-science}/feed/` | title, authors, link, ≤ 600-character snippet | `metadata-only` – links and snippets only, the article stays on Quanta | "Quanta Magazine" + link |
| **AI-lab blogs** (OpenAI, Google DeepMind, Google Research, Microsoft Research, Mistral, Hugging Face, Allen AI, BAIR, Apple ML, Amazon Science, NVIDIA Developer, Qwen) | each lab's public RSS/Atom feed (`internal/feed/news.go`, `LabFeeds`) | title, authors, link, ≤ 600-character snippet | `metadata-only` – links and snippets only | lab name + link |
| **MathOverflow** (Stack Exchange) | `api.stackexchange.com/2.3/questions?site=mathoverflow` (keyless) | title, ≤ 600 characters of the question, tags, author name, score, views, answers | `CC-BY-SA-4.0` ([Stack Exchange licensing](https://stackoverflow.com/help/licensing)) | author name + link to the question (as Stack Exchange requires) |
| **INSPIRE-HEP** (hep-th, gr-qc: recent and most cited) | `inspirehep.net/api/literature` | title, abstract, authors, arXiv id, DOIs, citation count | `CC0-1.0` (INSPIRE metadata) | link to the record / arXiv |

Duplicates across sources are merged into one entry (arXiv id, DOI, URL, title similarity); every source occurrence
is kept in `item_sources` and shown on the entry.

## Open-problem catalog (`internal/catalog`)

| source | endpoint | stored | licence | attribution (stored per problem) |
|---|---|---|---|---|
| **google-deepmind/formal-conjectures** | GitHub tarball of `main` | docstring statement, Lean declaration name, MSC tags, status (open/solved), references; link to the exact file and line | `Apache-2.0` | "google-deepmind/formal-conjectures (Copyright 2025 The Formal Conjectures Authors), Apache-2.0" |
| **lefttosolve.com** (all ~62k problems incl. the physics section) | `lefttosolve.com/api/problems`, `/api/physics`, `/api/problems/<id>` | excerpt (full statement for the top problems by prize), status, prize, difficulty, fame, upstream source | **per problem, from its upstream source**: Lean declarations Apache-2.0; Wikipedia / OEIS / MathOverflow texts CC BY-SA 4.0; AI Science Tracker questions Apache-2.0; Open Problem Garden link-only (no text kept); anything else `metadata-only` | e.g. "Text: Wikipedia contributors, CC BY-SA 4.0; listed by lefttosolve.com" – always ends with "listed by lefttosolve.com" |
| **teorth/erdosproblems** | `raw.githubusercontent.com/teorth/erdosproblems/main/data/problems.yaml` | number, status, prize, formalisation status, OEIS links – **no statement text**; link to erdosproblems.com | `Apache-2.0` (repository metadata) | "Metadata from teorth/erdosproblems (Apache-2.0); statement at erdosproblems.com (link only)" |
| **Wikipedia** – *List of unsolved problems in mathematics* / *in physics* | article HTML for the revision id, then `?oldid=<rev>&action=raw` (robots.txt-compatible) | one entry per bullet: title, statement shortened to 300 characters, section, linked article | `CC-BY-SA-4.0` | `From "<page>" by Wikipedia contributors (https://en.wikipedia.org/w/index.php?title=<page>&oldid=<rev>), CC BY-SA 4.0 (https://creativecommons.org/licenses/by-sa/4.0/); text shortened` |
| **Open Problem Garden** | `openproblemgarden.org/category/<subject>` (10 s crawl delay) | title, subject, importance stars, authors, link – **no text** | `link-only` (no licence stated) | "Open Problem Garden (openproblemgarden.org); no license stated, link only" |
| **Open questions from new papers** (AI and physics) | the stored arXiv abstract; with an LLM also `arxiv.org/html/<id>` (limitations / future work / outlook / discussion / conclusion sections) | heuristic: verbatim abstract sentences; LLM: a **paraphrased** question + an evidence quote of ≤ 25 words, link to the paper | heuristic: `CC0-1.0` (arXiv metadata); LLM: the paper's licence from its HTML page (default `arxiv-nonexclusive-distrib-1.0`) – the paraphrase is Lacuna's, the quote is a short citation | heuristic: `From the abstract of arXiv:<id> "<title>" (arXiv metadata, CC0 1.0); extracted by Lacuna (heuristic)`; LLM: `Open question paraphrased by Lacuna (<model>) from arXiv:<id> "<title>" by its authors (<licence>); the evidence quote is a short citation` |
| **Community contributions** | GitHub issue forms in this repo → `contrib/*.json` | problems, paper ↔ problem links, corrections | `CC-BY-4.0` (contributors confirm it in the form) | `@<login> via GitHub issue #<n> (CC BY 4.0)` |

Duplicates across sources are merged into one problem; the statement comes from the first source in the order
formal-conjectures → lefttosolve → Wikipedia → paper questions → erdosproblems → Open Problem Garden, and its licence
and attribution become the problem's. The other sources stay listed with their own licence.

**Quotes from papers.** For papers under arXiv's default licence (`arxiv-nonexclusive-distrib-1.0`, which grants
redistribution rights only to arXiv) Lacuna never ships full text: the open question is Lacuna's own paraphrase, and the
evidence is a short, attributed quotation (at most 25 words, enforced in code by `paperq.MaxEvidenceWords`) used to
support that statement, with a link to the paper – the basis is the quotation right (e.g. 17 U.S.C. § 107 fair use,
§ 51 UrhG / Art. 5(3)(d) InfoSoc Directive). Authors who want a quote removed can open a correction issue.

## Signals and other runtime data

| what | endpoint | use | licence |
|---|---|---|---|
| Wikipedia pageviews | `wikimedia.org/api/rest_v1/metrics/pageviews/per-article/…` | problem fame (30 and 90 days) | Wikimedia analytics data, CC0 |
| GitHub reactions on contribution issues | `api.github.com/repos/tobiasbarthold/lacuna/issues` | vote counts per problem (`votes`, never used by the global ranking) | counts only, no user data in the snapshot |
| Embedding model `potion-science-32M` | release `models` of this repo (int8 export of [minishlab/potion-science-32M](https://huggingface.co/minishlab/potion-science-32M)) | linking, semantic search, For you | MIT (upstream) |
| LLM for paper questions on the runner | Ollama `qwen3:1.7b` | paraphrasing open questions (only the generated text is shipped) | Qwen3 weights: Apache-2.0 |
| Your LLM, your GitHub login | local Ollama / OpenAI-compatible server / opencode CLI; GitHub device flow | optional features on your machine | your own; nothing leaves your machine except what you send to them |

## Training and backtests only (not in the snapshot)

`pipeline/` uses these to train and evaluate the ranking (docs/ranking.md); none of their data is shipped, only the
trained model (`internal/rank/model`):

| source | use | licence |
|---|---|---|
| arXiv metadata snapshot (HF dataset `librarian-bots/arxiv-metadata-snapshot`) | corpus 2021-09 – 2024-12 for novelty / topic growth | CC0 1.0 (arXiv metadata) |
| [OpenAlex](https://openalex.org) `api.openalex.org/works` | citation labels (12 months after v1) | CC0 1.0 |
| HN Algolia, HF Daily Papers (historical) | day-one signals | as above |
| [GH Archive](https://www.gharchive.org) `data.gharchive.org/<hour>.json.gz` + GitHub GraphQL | repository backtest (star / fork counts per repo, aggregated, nothing stored) | public GitHub event data, GitHub terms |
| Hugging Face model files (`minishlab/potion-*`, `allenai/specter2*`) | embedding model comparison | MIT / Apache-2.0 |

## Corrections and removal

Wrong attribution, a licence problem, or you are a rights holder and want something removed or linked only: open a
[correction issue](https://github.com/tobiasbarthold/lacuna/issues/new?template=correction.yml) or any issue in this
repository; it takes effect with the next daily snapshot.
