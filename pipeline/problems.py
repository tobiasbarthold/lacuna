"""Reference implementation of the open-problem score (Go port: package D2, internal/rank).

score = 0.35 * fame + 0.25 * momentum + 0.20 * centrality + 0.20 * tractability   (each in [0, 1])

fame         = 0.5 * sat(pageviews_30d, 100_000) + 0.3 * sat(citations, 1_000) + 0.2 * sat(prize_usd, 1_000_000)
               sat(x, ref) = min(1, log1p(x) / log1p(ref))
               pageviews_30d: Wikipedia REST per-article pageviews (all-access, user agents) of the problem's
               page summed over the last 30 days; citations: OpenAlex cited_by_count of the source paper /
               reference that states the problem (0 if none); prize_usd: prize money listed by the source.
momentum     = sat(new_papers_90d, 20): papers linked to the problem (edges paper->problem) with
               published_at in the last 90 days.
centrality   = mid-rank percentile of the problem's PageRank among all problems in the snapshot
               (rank-based so the long tail of tiny PageRank values does not compress the scale).
tractability = 0.4 * has_lean + 0.3 * min(partial_results, 3) / 3 + 0.3 * difficulty_score
               has_lean: a Lean statement exists (formal-conjectures / lean_name); partial_results: papers or
               catalog notes marking partial progress (status partial counts as 1); difficulty_score from the
               source's difficulty tag: easy 1.0, medium 0.6, hard 0.3, famous/very hard 0.1, unknown 0.5;
               a numeric difficulty x on lefttosolve's 0..100 scale (higher = harder) maps to 1 - x/100.
Solved problems get score 0 (they stay searchable). Ties are broken by id for determinism.
The weights are a documented prior (no historic label for "a problem worth working on" exists);
the UI exposes every component as its own sort order.
"""
from __future__ import annotations

import math
from typing import Dict, List

WEIGHTS = {"fame": 0.35, "momentum": 0.25, "centrality": 0.20, "tractability": 0.20}
FAME = {"pageviews_30d": (0.5, 100_000), "citations": (0.3, 1_000), "prize_usd": (0.2, 1_000_000)}
MOMENTUM_REF = 20
DIFFICULTY = {"easy": 1.0, "medium": 0.6, "hard": 0.3, "very hard": 0.1, "famous": 0.1, "": 0.5}


def sat(x: float, ref: float) -> float:
    return min(1.0, math.log1p(max(x, 0.0)) / math.log1p(ref))


def difficulty_score(d) -> float:
    s = str(d if d is not None else "").strip().lower()
    if s in DIFFICULTY:
        return DIFFICULTY[s]
    try:
        x = float(s)
    except ValueError:
        return 0.5
    if not math.isfinite(x):
        return 0.5
    return min(1.0, max(0.0, 1.0 - x / 100.0))


def percentile_ranks(values: List[float]) -> List[float]:
    n = len(values)
    if n == 1:
        return [0.5]
    order = sorted(range(n), key=lambda i: values[i])
    out = [0.0] * n
    i = 0
    while i < n:
        j = i
        while j + 1 < n and values[order[j + 1]] == values[order[i]]:
            j += 1
        for k in range(i, j + 1):
            out[order[k]] = ((i + j) / 2.0) / (n - 1)
        i = j + 1
    return out


def score_all(problems: List[dict]) -> Dict[str, dict]:
    cent = percentile_ranks([float(p.get("pagerank", 0.0)) for p in problems])
    out = {}
    for p, c in zip(problems, cent):
        fame = sum(w * sat(float(p.get(k, 0) or 0), ref) for k, (w, ref) in FAME.items())
        momentum = sat(float(p.get("new_papers_90d", 0) or 0), MOMENTUM_REF)
        partial = min(int(p.get("partial_results", 0) or 0) + (1 if p.get("status") == "partial" else 0), 3)
        tract = (0.4 * (1.0 if p.get("has_lean") else 0.0) + 0.3 * partial / 3.0
                 + 0.3 * difficulty_score(p.get("difficulty", "")))
        comp = {"fame": fame, "momentum": momentum, "centrality": c, "tractability": tract}
        s = sum(WEIGHTS[k] * v for k, v in comp.items())
        if p.get("status") == "solved":
            s = 0.0
        out[p["id"]] = {"score": round(s, 6), **{k: round(v, 6) for k, v in comp.items()}}
    return out


if __name__ == "__main__":
    import json
    import sys
    rows = json.load(open(sys.argv[1])) if len(sys.argv) > 1 else []
    print(json.dumps(score_all(rows), indent=1))
