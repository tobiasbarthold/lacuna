# End-to-end: Claude Code CLI + `lacuna mcp` ("warp drive")

Evidence for the use case "I connect Claude and say: hey, warp drive, look" (review follow-up, R1, 2026-12-02).
Tobias' Claude configuration was not changed: the MCP server was given to one non-interactive run through a temporary
config file in the agent's scratchpad (`--strict-mcp-config` ignores every other server).

Setup (all local; the `lacuna` binary only reads local files – no LLM backend, model file pre-placed):

```sh
gh release download data-latest -p lacuna.db.zst -p manifest.json -D work/r1/dl
gh release download models -p model-potion-science-32M -D work/r1/data/models
go build -o work/r1/bin/lacuna ./cmd/lacuna            # commit 721b0bd + docs
work/r1/bin/lacuna update --from work/r1/dl --data-dir work/r1/data --full
#   updated (none) → 20261202T182947Z (full, 52.3 MB downloaded, 267ms)
```

Temporary MCP config (`<scratchpad>/mcp.json`):

```json
{"mcpServers": {"lacuna": {"command": "…/work/r1/bin/lacuna",
  "args": ["mcp", "--data-dir", "…/work/r1/data"], "env": {"LACUNA_LLM": "none"}}}}
```

Run (one call):

```sh
claude -p "I have an idea: an Alcubierre warp drive. Which open problems in Lacuna are relevant and what recent developments exist? Use the lacuna tools." \
  --mcp-config <scratchpad>/mcp.json --strict-mcp-config --allowedTools "mcp__lacuna__*" --output-format stream-json --verbose
```

Result: success, model `claude-opus-5-5`, 12 turns, 37.8 s; MCP server `lacuna` connected with 6 tools.

## Tool calls made by Claude

The agent followed the server instructions: it decomposed the idea into concepts itself and passed them to `related_problems`, then opened the best matches and searched recent developments per concept.

1. `related_problems` `{"idea": "Alcubierre warp drive: faster-than-light travel by contracting space in front of and expanding space behind a ship", "concepts": ["Alcubierre metric", "negative energy density", "energy conditions in general relativity", "quantum energy inequalities", "closed timelike curves", "superluminal travel causality", "chronology protection conjecture", "exotic matter traversable wormholes"], "limit": 15}`
2. `search_problems` `{"query": "warp drive negative energy exotic matter", "field": "physics", "limit": 10}`
3. `search_problems` `{"query": "averaged null energy condition quantum inequality", "limit": 10}`
4. `get_problem` `{"id": "wiki:List_of_unsolved_problems_in_physics#the_cosmic_censorship_hypothesis_and_the_chronology_protection_conjecture"}`
5. `get_problem` `{"id": "lts:mo-454368"}`
6. `recent_developments` `{"topic": "warp drive Alcubierre metric energy conditions", "field": "physics", "since": "180d", "limit": 15}`
7. `recent_developments` `{"topic": "negative energy density quantum energy inequalities", "field": "physics", "since": "180d", "limit": 10}`
8. `search_problems` `{"query": "closed timelike curves causality violation spacetime", "limit": 8}`
9. `search_problems` `{"query": "traversable wormhole", "limit": 8}`
10. `recent_developments` `{"topic": "traversable wormholes exotic matter closed timelike curves", "field": "physics", "since": "90d", "limit": 8}`

`related_problems` answered with per-match explanations, e.g. (excerpt):

| match | cos | matched concept | closest concepts (why) |
|---|---|---|---|
| The cosmic censorship hypothesis and the chronology protection conjecture (Wikipedia) | 0.61 | chronology protection conjecture | chronology protection conjecture 0.61 |
| Problem of time (Wikipedia) | 0.59 | energy conditions in general relativity | energy conditions in GR 0.59, superluminal travel causality 0.43, closed timelike curves 0.39 |
| Complexity in the interdefinability of timelike, lightlike and spacelike relations | 0.59 | closed timelike curves | closed timelike curves 0.59, superluminal travel causality 0.35 |
| Closed curve problem (Wikipedia, mathematics) | 0.64 | closed timelike curves | closed timelike curves 0.64 – a word-level false friend |

The static query embedder (potion-science-32M, docs/embeddings.md) also returns word-level false friends ("closed
curves", "n conjecture"); the `why` column makes them easy to spot, and Claude discarded them explicitly before
following up with targeted searches.

## Claude's answer (verbatim)

# Alcubierre warp drive: what Lacuna has

**Short answer:** Lacuna has no open problem that names the warp drive, exotic matter or quantum energy inequalities. The idea's core obstacles connect to about five entries, mostly about causality. The catalog has a gap on energy conditions, and nothing in the last 6 months is directly about warp drives.

I split the idea into 8 concepts: Alcubierre metric, negative energy density, energy conditions in GR, quantum energy inequalities, closed timelike curves (CTCs, paths that loop back in time), superluminal causality, chronology protection, and exotic matter / traversable wormholes.

## Relevant open problems

| Problem | Matched concept | Why it's relevant |
|---|---|---|
| **Cosmic censorship hypothesis and chronology protection conjecture** (`wiki:…#the_cosmic_censorship_hypothesis_and_the_chronology_protection_conjecture`) | chronology protection (cos 0.61) | The most relevant match. A warp bubble moving faster than light can in principle be combined into CTCs. Whether physics forbids that is exactly the chronology protection conjecture. Graph neighbour: *Proving the Hawking Area Theorem without Cosmic Censorship* (`lts:mo-373973`). [Wikipedia](https://en.wikipedia.org/wiki/List_of_unsolved_problems_in_physics#Quantum_gravity), CC BY-SA 4.0 |
| **"Is this set a manifold?"** (`lts:mo-454368`) | energy conditions (0.54), superluminal causality (0.46), CTCs (0.41) | Asks about the structure of spacetimes that satisfy Einstein's equations but are *not strongly causal*. That is the kind of spacetime a warp drive can produce. Neighbours: `lts:mo-483282`, `lts:mo-371679` (homotopy of causal path spaces). [MathOverflow 454368](https://mathoverflow.net/questions/454368), CC BY-SA |
| **Causality of Killing vector fields in a Lorentzian Ricci-flat spacetime** (`lts:mo-483282`) | found by keyword search (0.68) | Asks whether a symmetry direction of a vacuum spacetime can switch between null and timelike/spacelike. The Alcubierre metric is built on a related idea: a shift vector that changes the causal character of the "ship worldline". Only an indirect link. [MathOverflow](https://lefttosolve.com/p/mo-483282) |
| **Problem of time** (`wiki:…#Problem_of_time`) | energy conditions (0.59), causality (0.43) | Background problem: a full warp-drive analysis needs QFT in curved spacetime or quantum gravity, and the problem of time sits there. CC BY-SA 4.0 |
| **Timelike/lightlike/spacelike interdefinability** (`lts:arxiv-2112.15152`) | CTCs (0.59) | Mathematical-logic question about Minkowski causal structure. Only marginally useful for physics. |

**Matches that are not real matches**, even though the tool rated them as "match": *Closed curve problem*, *Bonnesen's inequality*, *intersections between closed curves*, *n conjecture*, *Sato–Tate*, and *Kaplansky's unit conjecture*. They came up only because of shared words ("closed curve", "conjecture"). The same goes for the Hardy, Sobolev and Bernstein inequality problems from the "quantum inequality" search.

## Recent developments (last 30–90 days)

Lacuna has **no paper on warp drives, Alcubierre or quantum energy inequalities** in that window. These are the closest:

- **Glowing Shadows of Deformed Kerr-like Wormholes** ([arXiv:2612.02333](https://arxiv.org/abs/2612.02333), Dec 1). Observable signatures of wormhole "mimickers". This is the same family of exotic-matter geometries.
- **Thin-shell wormholes from quantum-improved Schwarzschild exteriors, supported by Chaplygin gas** ([arXiv:2611.41726](https://arxiv.org/abs/2611.41726)). Directly relevant to the question of which matter can hold up such geometries.
- **Modular tomography of perturbative quantum causal shadows I and II** ([2611.39785](https://arxiv.org/abs/2611.39785), [2611.39791](https://arxiv.org/abs/2611.39791)). They move from averaged positivity to local positivity in AdS₃/CFT₂. Structurally this is the same type of statement as "averaged energy conditions", so it's a good entry point for the negative-energy side.
- **A non-prompt null ray cures its own singularity** ([2610.22478](https://arxiv.org/abs/2610.22478)). Linked to the cosmic censorship / chronology protection entry.
- **Singularities of the cosmological time and Cauchy Busemann functions** ([2611.38939](https://arxiv.org/abs/2611.38939)). Global causal structure.
- Ignore two items: a GadgetReview article ("wormhole model that lets humans survive time travel") is pop science with no paper behind it, and a Reddit post about "GPT-6 unifies quantum gravity" is not a credible source.

## Gaps

What follows is my own background knowledge, not from Lacuna:
- **What blocks Alcubierre:** the metric violates the weak and null energy conditions. Quantum energy inequalities (Ford–Roman, Pfenning) limit how much negative energy you can have and for how long, so the bubble wall would have to be extremely thin and need enormous amounts of negative energy.
- **The "positive energy warp drive" debate (2021–2024):** Lentz and Bobrick–Martire claimed solutions that need no negative energy. Later analyses showed that superluminal versions still violate energy conditions. Fell–Heisenberg (2024) built a subluminal, physically consistent "warp shell" with positive energy.

The open questions in that area aren't in the catalog. For example: is there a superluminal warp solution that respects the averaged null energy condition (ANEC), and how do the quantum inequalities scale for bubble walls? You could submit one as a community contribution.

Do you want me to put the chronology protection problem and `lts:mo-454368` on your watchlist?
