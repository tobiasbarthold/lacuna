"""Parity fixtures for the Go ranker (internal/rank/testdata), computed with the Python reference code.

  python rank_fixture.py            # writes internal/rank/testdata/{paper_parity,problem_parity}.json

paper_parity.json: a small synthetic arXiv corpus (categories, text, licence, v1 date, int8 doc vectors
in the Go blob encoding, HN / HF day-1 signals) and, for the labelled rows, the 34 model features as
features.Featurizer computes them from the shipped constants (features.json) plus the LightGBM scores of
the shipped ranker.txt. The Go test loads the corpus into a temporary SQLite store and must reproduce
both. problem_parity.json: problem rows and problems.score_all's output. kinds/repo + kind_parity.json:
a tiny per-kind LightGBM model in the drop-in format with Python predictions.
"""
from __future__ import annotations

import json
import math
import os
from datetime import date, datetime, timedelta, timezone

import lightgbm as lgb
import numpy as np

from common import MODEL_DIR, REPO, primary_field
from features import PaperData, Featurizer, LICENSE_CODES
import problems

OUT = os.path.join(REPO, "internal", "rank", "testdata")

CATS = ["cs.LG", "cs.CL cs.AI", "cs.CV cs.LG stat.ML", "cs.RO", "math.CO", "math.NT math.AG", "math-ph math.MP quant-ph",
        "hep-th gr-qc", "quant-ph cs.LG", "cond-mat.str-el", "astro-ph.CO", "math.OC cs.LG", "eess.SP cs.LG",
        "physics.optics"]
LICENSES = list(LICENSE_CODES) + ["http://creativecommons.org/licenses/by-nc/4.0/", ""]
WORDS = ("we prove a new bound for the spectral gap of random graphs using 3 lemmas and 2.5x faster "
         "transformer models scale with data 10 times more efficient quantum error correction codes").split()


def quantize(v: np.ndarray):
    """Go embed.Quantize: scale = max|v| / 127 (float32), codes = round-half-even(v / scale)."""
    v = v.astype(np.float32)
    amax = np.float32(np.max(np.abs(v)))
    s = np.float32(amax / np.float32(127))
    q = np.clip(np.rint(v / s), -127, 127).astype(np.int8)
    return q, s


def paper_fixture(spec: dict, seed: int = 3):
    rng = np.random.default_rng(seed)
    cents = np.array(spec["constants"]["centroids"], dtype=np.float32)
    corpus = {k: [] for k in ("id", "title", "abstract", "categories", "license", "created", "pfield")}
    embs, papers, labels, hn, hf = [], [], {}, {}, {}
    d0, days = date(2024, 3, 1), 130
    i = 0
    for day in range(days):
        d = d0 + timedelta(days=day)
        for _ in range(3 if day < days - 12 else 6):
            cats = CATS[int(rng.integers(len(CATS)))]
            k = int(rng.integers(8))  # few topics so clusters and growth vary
            v = cents[k] + 0.03 * rng.normal(size=cents.shape[1]).astype(np.float32)
            v = v / np.linalg.norm(v)
            q, s = quantize(v)
            deq = q.astype(np.float32) * s
            aid = "24%02d.%05d" % (d.month, i)
            title = " ".join(rng.choice(WORDS, int(rng.integers(3, 14))))
            if rng.random() < 0.3:
                title = "Model%d: %s" % (i, title)
            abstract = " ".join(rng.choice(WORDS, int(rng.integers(20, 120))))
            code = rng.random() < 0.2
            if code:
                abstract += " Code at https://github.com/x/y%d." % i
            lic = LICENSES[int(rng.integers(len(LICENSES)))]
            corpus["id"].append(aid)
            corpus["title"].append(title)
            corpus["abstract"].append(abstract)
            corpus["categories"].append(cats)
            corpus["license"].append(lic)
            corpus["created"].append(d.isoformat())
            corpus["pfield"].append(primary_field(cats.split()))
            embs.append(deq)
            ts = int(datetime(d.year, d.month, d.day, tzinfo=timezone.utc).timestamp())
            p = {"id": aid, "title": title, "abstract": abstract, "categories": cats.split(), "license": lic,
                 "created": d.isoformat(), "scale": float(s), "vec": [int(x) for x in q]}
            if day >= days - 12:
                labels[aid] = {"arxiv_id": aid, "counts_by_year": {"2024": 1}}
                if rng.random() < 0.35:
                    pts = int(rng.integers(1, 600))
                    hn[aid] = [{"arxiv_id": aid, "points": pts, "comments": pts // 4, "created_at_i": ts + 3600}]
                    p["hn"] = {"points": pts, "comments": pts // 4}
                if rng.random() < 0.3:
                    up = int(rng.integers(0, 120))
                    gh = "https://github.com/a/b" if rng.random() < 0.5 else ""
                    hf[aid] = [{"arxiv_id": aid, "date": (d + timedelta(days=1)).isoformat(), "upvotes": up, "github": gh}]
                    p["hf"] = {"upvotes": up, "github": gh}
            papers.append(p)
            i += 1
    data = PaperData(corpus, np.array(embs, dtype=np.float32), labels, hn, hf)
    fz = Featurizer.from_spec(spec).index(data)
    X = fz.transform(data)
    bst = lgb.Booster(model_file=os.path.join(MODEL_DIR, spec["model_file"]))
    scores = bst.predict(X)
    rows = {}
    for j, r in enumerate(data.rows):
        rows[data.ids[r]] = {"features": [None if not math.isfinite(x) else float(x) for x in X[j]],
                             "score": float(scores[j])}
    return {"feature_names": fz.names, "papers": papers, "expected": rows,
            "tolerance": {"features": 1e-5, "score": 1e-4}}


def problem_fixture(seed: int = 4):
    rng = np.random.default_rng(seed)
    rows = []
    diffs = ["", "easy", "medium", "hard", "very hard", "famous", "Hard", "37", "70", "100", "0", "x"]
    for i in range(40):
        rows.append({
            "id": "p%02d" % i,
            "pageviews_30d": float(rng.choice([0, 0, 120, 4500, 98000, 2_000_000])),
            "citations": float(rng.choice([0, 0, 3, 250, 5000])),
            "prize_usd": float(rng.choice([0, 0, 0, 500, 10000, 1_000_000])),
            "new_papers_90d": int(rng.choice([0, 0, 1, 4, 30])),
            "pagerank": float(rng.choice([0.0, 1e-5, 1e-5, 3e-4, 0.002, 0.01])),
            "partial_results": int(rng.choice([0, 0, 1, 5])),
            "has_lean": bool(rng.random() < 0.3),
            "difficulty": diffs[i % len(diffs)],
            "status": ["open", "open", "partial", "solved", "unknown"][i % 5],
        })
    return {"rows": rows, "expected": problems.score_all(rows)}


def kind_model_fixture(seed: int = 6):
    """A tiny repo LightGBM model in the per-kind drop-in format (rank.KindSpec) + expected
    predictions, so the Go KindModel is tested end to end (D2b's repo ranker uses the same format)."""
    from backtest import write_model
    rng = np.random.default_rng(seed)
    spec = {"kind": "repo", "model_file": "ranker.txt", "features": [
        {"name": "stars_7d", "signal": "gh_stars", "at_days": 7, "transform": "log1p"},
        {"name": "age_days", "builtin": "age_days"},
        {"name": "cross_sources", "builtin": "cross_sources"}]}
    n = 400
    X = np.column_stack([np.log1p(rng.integers(0, 5000, n)), rng.uniform(0, 30, n), rng.integers(1, 4, n)]).astype(float)
    X[rng.random(n) < 0.1, 0] = np.nan
    y = np.nan_to_num(X[:, 0]) * 0.5 + X[:, 2] - 0.05 * X[:, 1] + rng.normal(0, 0.3, n)
    bst = lgb.train({"objective": "regression", "num_leaves": 4, "min_data_in_leaf": 10, "verbose": -1, "seed": 1,
                     "deterministic": True, "num_threads": 1}, lgb.Dataset(X, y), num_boost_round=12)
    d = os.path.join(OUT, "kinds", "repo")
    os.makedirs(d, exist_ok=True)
    write_model(bst, [f["name"] for f in spec["features"]], os.path.join(d, "ranker.txt"))
    with open(os.path.join(d, "features.json"), "w") as f:
        json.dump(spec, f, indent=1)
        f.write("\n")
    rows = [[math.log1p(120), 3.0, 2.0], [None, 10.0, 1.0], [math.log1p(4000), 0.5, 3.0]]
    Xr = np.array([[np.nan if v is None else v for v in r] for r in rows], dtype=np.float64)
    return {"rows": rows, "scores": [float(v) for v in bst.predict(Xr)]}


def main():
    spec = json.load(open(os.path.join(MODEL_DIR, "features.json")))
    os.makedirs(OUT, exist_ok=True)
    for name, obj in (("paper_parity.json", paper_fixture(spec)), ("problem_parity.json", problem_fixture()),
                      ("kind_parity.json", kind_model_fixture())):
        with open(os.path.join(OUT, name), "w") as f:
            json.dump(obj, f, separators=(",", ":"))
            f.write("\n")
        print("written", os.path.join(OUT, name))


if __name__ == "__main__":
    main()
