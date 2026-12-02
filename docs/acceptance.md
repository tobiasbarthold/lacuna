Baue Lacuna (Multica TOB-309) komplett fertig, bis alle Abnahmekriterien unten nachweislich erfüllt sind. Danach schauen Tobias und du gemeinsam rein. Vorher keine Designfragen an ihn: Du entscheidest selbst und gehst Tobias nur bei echten Blockern an (Kosten, Zugang).

Zuerst lesen: TOB-309 (`~/.local/share/multica-local/multica issue get TOB-309`) und die Memory `lacuna-project.md`. Dort stehen Konzept, Entscheidungen und Stack. Repo: ~/IdeaProjects/lacuna (git init, Code Apache-2.0).

Bekannte Fakten aus der Planung:
- arXiv: `export.arxiv.org/api` liefert von hier 403, `rss.arxiv.org/atom/<cat>` funktioniert. Historie über OpenAlex (CC0, kostenlos, `cited_by_count` + `counts_by_year`).
- lefttosolve: keyless JSON (`/api/problems?limit&offset&q`, `/api/problems/<id>`, `/api/stats`), ca. 62,7k Probleme. Für die Physik-Sektion (`/physics`) habe ich keine API gefunden; selbst suchen, sonst als HTML parsen.
- HF: `/api/daily_papers` (upvotes, githubRepo, ai_keywords), `/api/models?sort=trendingScore`. HN: `hn.algolia.com/api/v1` (Filter URL-encoden).

## Abnahmekriterien (alle Pflicht, keine weichen Ausnahmen)
1. **App:** Go, ein Binary `lacuna` mit `serve` (Web-UI auf localhost, öffnet den Browser), `mcp` (stdio-MCP-Server, offizielles go-sdk), `crawl`, `update` (Snapshot laden). CGO-frei (modernc SQLite), cross-kompiliert für darwin/arm64, darwin/amd64, linux/amd64, linux/arm64, windows/amd64, alle lokal gebaut. Desktop-Fenster mit Wails um dieselbe UI: macOS lokal gebaut und gestartet; Release-Workflow baut Binaries + Wails-Apps für Windows/Linux/macOS echt grün auf GitHub.
2. **Feed-Quellen:** arXiv-RSS (KI: cs.AI/LG/CL/CV/RO, stat.ML; Mathe: alle math.*; Physik: hep-th/ph, gr-qc, quant-ph, cond-mat, astro-ph, physics.*), HF Daily Papers und Trending Models, HN, neue GitHub-Repos mit Stars-Tempo, Quanta, MathOverflow (StackExchange API), INSPIRE-HEP, RSS der großen KI-Labore. Jede Quelle hat einen Fixture-Test und einen Live-Smoke-Test. Dubletten über Quellen hinweg werden zusammengeführt (arXiv-ID, URL, Titel-Ähnlichkeit).
3. **Katalog offener Probleme:** lefttosolve (alles inkl. Physik), google-deepmind/formal-conjectures, teorth/erdosproblems, Wikipedia-Listen ungelöster Probleme Mathe und Physik (CC BY-SA mit Attribution), Open Problem Garden nur als Link. Dazu offene Fragen aus KI- und Physik-Papern ("Limitations/Future work"), extrahiert über das optionale LLM-Backend. Dubletten zusammengeführt, Lizenz und Quelle pro Eintrag gespeichert.
4. **Verknüpfung:** Embeddings (SPECTER2 oder messbar besseres, CPU) verknüpfen Paper mit Problemen und Probleme untereinander. Problem-Graph mit PageRank-Zentralität. "Bewegung bei offenen Problemen" zeigt neue Paper je Problem.
5. **Ranking ohne Upvotes:**
   - Backtest-Harness mit historischen Labels: OpenAlex-Zitationen nach 12 Monaten als Perzentil je Fachgebiet, Stars/Downloads für Repos/Modelle.
   - Baselines: nur Aktualität, nur Signale.
   - LightGBM auf Signalen + Embeddings + Neuheit, ohne Autor-Berühmtheit; Inferenz in Go (z. B. dmitryikh/leaves), das Training darf Python sein.
   - Gate: auf zeitlich zurückgehaltenem Jahr NDCG@50 besser als beide Baselines, 95 %-Bootstrap-CI ohne Überlappung.
   - Offene Jev-Alternativen recherchieren (Nimble 9B, Kev, Laya, …), die besten 2–3 als Zusatz-Merkmale messen. Übernommen wird nur, was NDCG signifikant hebt und im Actions-Runner (4 CPU, 16 GB, < 2 h/Tag) läuft; sonst begründet verwerfen.
   - Problem-Ranking: Berühmtheit (Wikipedia-Pageviews, Zitationen, Preisgeld), Momentum, Zentralität, Angreifbarkeit.
   - Alle Zahlen kommen in `docs/ranking.md`.
6. **UI:**
   - Feed: Top / Neu, Zeitraum, Fachgebiet KI/Mathe/Physik, Tags, mehr laden.
   - Problemliste mit allen Sortierungen.
   - Problemseite: verwandte Paper, Graph-Nachbarn, Quelle/Lizenz.
   - Suche.
   - "Daran will ich arbeiten" als Watchlist: Neues hervorgehoben, Notizen, Export eines Kontext-Pakets für Agenten.
   - "Für dich" lokal: Stern/Ausblenden + Embeddings.
   - "Idee → Probleme" (z. B. Alcubierre-Warp-Drive): mit LLM-Backend, Fallback nur über Embeddings.
   - Per Headless-Chrome-Screenshots bei 1440 und 1920 px geprüft. Sauber, schnell, ohne kaputte Zustände; leere und Fehler-Zustände sind gestaltet.
7. **MCP:** `search_problems`, `get_problem`, `related_problems(idea)`, `recent_developments(topic, field, since)`, `problem_graph(id, depth)`, `watchlist`. Mit echtem MCP-Client getestet (go-sdk-Client oder Inspector-CLI), ohne Tobias' Claude-Konfiguration zu ändern.
8. **LLM-Backend austauschbar:** Ollama, OpenAI-kompatible Schnittstelle, opencode-CLI (dauerhaft kostenloses Modell). Alles Kernige funktioniert ohne LLM. Jedes Backend ist mit einem lokal kostenlos verfügbaren Modell getestet.
9. **Ohne Server:**
   - Actions-Workflow: täglich crawlen, Ranking rechnen, Snapshot als Release-Asset `data-latest` (Größe < 150 MB komprimiert, Laufzeit gemessen).
   - Die App lädt den Snapshot, inkrementell wo möglich, und kann auch selbst crawlen.
   - Die ganze Pipeline lokal end-to-end getestet und auf GitHub echt gelaufen (Run-Link als Beleg).
10. **Beiträge:** GitHub-Issue-Formulare (neues Problem, Paper↔Problem, Korrektur). Bot-Workflow prüft Format und Dubletten und übernimmt die Beiträge. Votes = Reactions, landen im Snapshot. Logik mit Fixtures getestet. GitHub-Login per Device Flow in der App.
11. **Doku:**
    - README: Installation unsigniert pro OS (Gatekeeper/SmartScreen-Schritte), MCP-Einrichtung für Claude Code / opencode / Claude Desktop.
    - `DATA_SOURCES.md` mit Lizenzen und Attribution.
    - `docs/architecture.md`.
12. **Qualität:** `go test ./...`, `go vet`, Race-Tests und das Python-Training laufen grün über `scripts/ci.sh`. Ein unabhängiges Opus-Review am Ende ist abgearbeitet.

## Regeln
- **Keine neuen Kosten.** Nichts Bezahltes, keine Abo- oder Key-pflichtigen Dienste mit Abrechnung. Im Zweifel fragen und bis dahin anderes weiterbauen.
- **Öffentliches GitHub-Repo `tobiasbarthold/lacuna` früh anlegen und regelmäßig pushen** (öffentlich = Actions kostenlos). Alle Workflows (Wails-Builds Windows/Linux/macOS, täglicher Snapshot, Release `data-latest`, Bot) laufen dort echt und grün. Nie Secrets committen.
- **Keine Permission-Popups.** Diese Regel wörtlich in jeden Subagent-Brief.
- **Wenige, kurze Agents:** Opus für Implementierung/Review, Sonnet für Suchen/Messen. Implementierer aufteilen statt lange Sessions.
- **Disk:** 26 GB frei. Platz überwachen, Modelle und Caches nach Gebrauch löschen, nie unter 10 GB.
- **Vor jedem lokalen 9B-Modell** freien RAM und laufende Builds/Docker prüfen (Absturzgefahr).
- **Freundlich crawlen:** User-Agent `lacuna/<version> (+repo-URL)`, Rate-Limits einhalten, Caching.
- **Biologie ist ausgeschlossen.**
- **Fortschritt:** TOB-309 pro Meilenstein kurz kommentieren, Board schlank halten.

## Abschluss
1. TOB-309-Kommentar mit Stand jedes Kriteriums und Belegen (Testausgaben, NDCG-Tabelle, Screenshot-Pfade).
2. Links zu den grünen Actions-Runs und zum Release.
3. Startbefehle für die gemeinsame Durchsicht.
4. Bei Fertigstellung oder endgültigem Scheitern per Sprache melden: `say -v Anna "Lacuna ist fertig, wir können gemeinsam reinschauen." &`
