"""Ranking metrics: NDCG@k per query, bootstrap confidence intervals over queries."""
from __future__ import annotations

from collections import defaultdict
from typing import Dict, List, Sequence

import numpy as np


def query_index(keys: Sequence[str]) -> Dict[str, np.ndarray]:
    g = defaultdict(list)
    for i, k in enumerate(keys):
        g[k].append(i)
    return {k: np.array(v) for k, v in sorted(g.items())}


def ndcg_at(scores: np.ndarray, grades: np.ndarray, k: int, tiebreak: np.ndarray) -> float:
    """NDCG@k with gain 2^grade-1; ties in score broken by `tiebreak` (fixed random keys)."""
    gains = np.power(2.0, grades) - 1.0
    order = np.lexsort((tiebreak, -scores))[:k]
    disc = 1.0 / np.log2(np.arange(2, len(order) + 2))
    dcg = float((gains[order] * disc).sum())
    ideal = np.sort(gains)[::-1][:k]
    idcg = float((ideal * disc[: len(ideal)]).sum())
    return dcg / idcg if idcg > 0 else float("nan")


def per_query_ndcg(scores, grades, keys, k=50, seed=0) -> Dict[str, float]:
    rng = np.random.default_rng(seed)
    tb = rng.random(len(scores))
    out = {}
    for q, idx in query_index(keys).items():
        v = ndcg_at(np.asarray(scores)[idx], np.asarray(grades)[idx], k, tb[idx])
        if np.isfinite(v):
            out[q] = v
    return out


def bootstrap(per_method: Dict[str, Dict[str, float]], n: int = 2000, seed: int = 1,
              subset: List[str] = None) -> Dict[str, dict]:
    """Paired bootstrap over queries (same resampled queries for every method)."""
    qs = sorted(set.intersection(*[set(v) for v in per_method.values()]))
    if subset is not None:
        qs = [q for q in qs if q in set(subset)]
    rng = np.random.default_rng(seed)
    idx = rng.integers(0, len(qs), size=(n, len(qs)))
    out = {}
    for m, d in per_method.items():
        v = np.array([d[q] for q in qs])
        bs = v[idx].mean(axis=1)
        out[m] = {"ndcg50": round(float(v.mean()), 4), "ci95": [round(float(np.percentile(bs, 2.5)), 4),
                                                                 round(float(np.percentile(bs, 97.5)), 4)],
                  "queries": len(qs), "_boot": bs}
    return out


def strip_boot(res: Dict[str, dict]) -> Dict[str, dict]:
    return {m: {k: v for k, v in r.items() if k != "_boot"} for m, r in res.items()}


def overlap(a: dict, b: dict) -> bool:
    return not (a["ci95"][0] > b["ci95"][1] or b["ci95"][0] > a["ci95"][1])
