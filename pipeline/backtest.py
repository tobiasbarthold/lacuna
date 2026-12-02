"""Time-held-out ranking backtest + training of the shipped LightGBM ranker.

Papers: train v1 2022-01..2023-08, validate 2023-09..2023-12, test 2024 (never used for any
choice). Queries = (primary field, ISO week of v1); metric NDCG@50 with gain 2^grade-1
(grade from the citation percentile); 95 % CI by paired bootstrap over queries (2000 resamples).
Methods: recency-only, signals-only (hand-set weights, HN-style gravity; also without gravity),
LightGBM lambdarank. Hyper-parameters / feature sets are chosen on validation only; the test
model is retrained on train+validation with the chosen setting. The shipped model is then
trained on all labelled years and written to internal/rank/model.

  python backtest.py [--encoder NAME] [--out DIR] [--results FILE]
"""
from __future__ import annotations

import argparse
import itertools
import json
import math
import os
from datetime import date, timedelta

import lightgbm as lgb
import numpy as np

from common import DATA, MODEL_DIR, ROOT
from features import EPOCH, OBS_DAYS, Featurizer, save_json
from metrics import bootstrap, overlap, per_query_ndcg, strip_boot

SPLITS = {"train": (date(2022, 1, 1), date(2023, 8, 31)), "val": (date(2023, 9, 1), date(2023, 12, 31)),
          "test": (date(2024, 1, 1), date(2024, 12, 31))}
BASE_PARAMS = {
    "objective": "lambdarank", "metric": "ndcg", "eval_at": [50], "learning_rate": 0.05,
    "feature_fraction": 0.8, "bagging_fraction": 0.8, "bagging_freq": 1, "lambdarank_truncation_level": 60,
    "verbose": -1, "seed": 42, "deterministic": True, "num_threads": 4, "force_row_wise": True,
}
GRID = {"num_leaves": [15, 63], "min_data_in_leaf": [50, 200], "pca_dims": [0, 16]}


def mask_between(dates, a: date, b: date) -> np.ndarray:
    return np.array([a <= d <= b for d in dates])


def query_keys(data):
    return ["%s|%s" % (f, w) for f, w in zip(data.pfield, data.week)]


# ---- baselines -----------------------------------------------------------------------------

def recency_scores(data) -> np.ndarray:
    return data.day[data.rows].astype(np.float64)


def signal_base(X, names):
    col = {n: X[:, i] for i, n in enumerate(names)}
    hf = np.nan_to_num(col["hf_upvotes"])
    return 1 + 3 * col["hn_points"] + 3 * hf + 0.5 * col["has_code"] + 0.5 * (col["cross_sources"] - 1)


def signals_scores(data, X, names, gravity: bool = True) -> np.ndarray:
    base = signal_base(X, names)
    if not gravity:
        return base
    ages = []
    for d, row in zip(data.date, data.rows):
        week_end = d + timedelta(days=6 - d.weekday())
        ages.append(((week_end - d).days + OBS_DAYS) * 24 + 12)
    return base / np.power(np.array(ages, dtype=np.float64) + 2, 1.8)


# ---- LightGBM --------------------------------------------------------------------------------

def grouped(X, y, keys):
    order = np.argsort(np.array(keys), kind="stable")
    ks = [keys[i] for i in order]
    sizes = [len(list(g)) for _, g in itertools.groupby(ks)]
    return X[order], y[order], sizes


def fit_lgb(X, y, keys, params, rounds, Xv=None, yv=None, kv=None):
    Xs, ys, gs = grouped(X, y, keys)
    dtrain = lgb.Dataset(Xs, ys, group=gs, free_raw_data=False)
    if Xv is None:
        return lgb.train(params, dtrain, num_boost_round=rounds)
    Xvs, yvs, gvs = grouped(Xv, yv, kv)
    dval = lgb.Dataset(Xvs, yvs, group=gvs, reference=dtrain)
    return lgb.train(params, dtrain, num_boost_round=rounds, valid_sets=[dval],
                     callbacks=[lgb.early_stopping(100, verbose=False)])


def evaluate(methods, keys, grades, mask, fields, n=2000):
    per = {m: per_query_ndcg(s[mask], grades[mask], [k for k, t in zip(keys, mask) if t]) for m, s in methods.items()}
    res = {"overall": bootstrap(per, n=n)}
    for f in fields:
        res[f] = bootstrap(per, n=n, subset=[q for q in per["recency"] if q.startswith(f + "|")])
    return res


def gate(res, model="lightgbm", baselines=("recency", "signals", "signals_nogravity")):
    o = res["overall"]
    return all(not overlap(o[model], o[b]) and o[model]["ndcg50"] > o[b]["ndcg50"] for b in baselines)


def run_papers(data, encoder, out_dir, splits=SPLITS, grid=GRID, base_params=BASE_PARAMS, max_rounds=2000, n_clusters=64,
               scores_path=None,
               bootstrap_n=2000, n_vectors=50, log=print):
    keys = query_keys(data)
    m = {s: mask_between(data.date, a, b) for s, (a, b) in splits.items()}
    day_of = lambda d: (d - EPOCH).days  # noqa: E731
    results = {"sizes": {s: {"papers": int(v.sum()), "queries": len(set(k for k, t in zip(keys, v) if t))}
                         for s, v in m.items()}}
    results["sizes"]["by_field"] = {f: int(sum(1 for x in data.pfield if x == f)) for f in sorted(set(data.pfield))}

    # 1) model selection on validation (featurizer fitted on train only)
    feats = {}
    best = None
    for nl, md, pd in itertools.product(grid["num_leaves"], grid["min_data_in_leaf"], grid["pca_dims"]):
        if pd not in feats:
            fz = Featurizer(pca_dims=pd, n_clusters=n_clusters).fit(data, m["train"], day_of(splits["train"][1]) + 1)
            feats[pd] = (fz, fz.transform(data))
        fz, X = feats[pd]
        p = dict(base_params, num_leaves=nl, min_data_in_leaf=md)
        tr, va = m["train"], m["val"]
        bst = fit_lgb(X[tr], data.grade[tr], [k for k, t in zip(keys, tr) if t], p, max_rounds,
                      X[va], data.grade[va], [k for k, t in zip(keys, va) if t])
        s = bst.predict(X, num_iteration=bst.best_iteration)
        per = per_query_ndcg(s[va], data.grade[va], [k for k, t in zip(keys, va) if t])
        score = float(np.mean(list(per.values())))
        log("val: leaves=%d min_data=%d pca=%d rounds=%d ndcg50=%.4f" % (nl, md, pd, bst.best_iteration, score))
        cand = {"num_leaves": nl, "min_data_in_leaf": md, "pca_dims": pd, "rounds": max(bst.best_iteration, 20),
                "val_ndcg50": round(score, 4)}
        if best is None or score > best["val_ndcg50"]:
            best, best_val_scores = cand, s
    results["selected"] = best
    fz, X = feats[best["pca_dims"]]
    va = m["val"]
    val_methods = {"recency": recency_scores(data), "signals": signals_scores(data, X, fz.names),
                   "signals_nogravity": signals_scores(data, X, fz.names, gravity=False)}
    results["validation_baselines"] = {k: v["ndcg50"] for k, v in
                                       strip_boot(evaluate(val_methods, keys, data.grade, va, [])["overall"]).items()}

    # 2) test: featurizer + model refit on train+val with the selected setting
    trv = m["train"] | m["val"]
    p = dict(base_params, num_leaves=best["num_leaves"], min_data_in_leaf=best["min_data_in_leaf"])
    fz = Featurizer(pca_dims=best["pca_dims"], n_clusters=n_clusters).fit(data, trv, day_of(splits["val"][1]) + 1)
    X = fz.transform(data)
    bst = fit_lgb(X[trv], data.grade[trv], [k for k, t in zip(keys, trv) if t], p, best["rounds"])
    te = m["test"]
    methods = {"recency": recency_scores(data), "signals": signals_scores(data, X, fz.names),
               "signals_nogravity": signals_scores(data, X, fz.names, gravity=False),
               "lightgbm": bst.predict(X)}
    res = evaluate(methods, keys, data.grade, te, sorted(set(data.pfield)), n=bootstrap_n)
    diff = res["overall"]["lightgbm"]["_boot"] - np.maximum.reduce(
        [res["overall"][b]["_boot"] for b in ("recency", "signals", "signals_nogravity")])
    results["test"] = {k: strip_boot(v) for k, v in res.items()}
    results["test_paired_diff_vs_best_baseline_ci95"] = [round(float(np.percentile(diff, 2.5)), 4),
                                                         round(float(np.percentile(diff, 97.5)), 4)]
    results["gate_passed"] = gate(res)
    if scores_path:  # base-model scores for the decision-model stacking benchmark (decision.py)
        ids = [data.ids[i] for i in data.rows]
        dump = {ids[j]: {"split": "val" if va[j] else "test", "query": keys[j], "grade": int(data.grade[j]),
                         "score": float(best_val_scores[j] if va[j] else methods["lightgbm"][j])}
                for j in range(len(ids)) if va[j] or te[j]}
        with open(scores_path, "w") as f:
            json.dump(dump, f)
    imp = bst.feature_importance("gain")
    results["feature_importance_gain"] = {n: round(float(v), 1) for n, v in
                                          sorted(zip(fz.names, imp), key=lambda x: -x[1])}
    log("test: " + json.dumps({k: v["ndcg50"] for k, v in results["test"]["overall"].items()}) +
        " gate=%s" % results["gate_passed"])

    # 3) shipped model: all labelled papers
    allm = m["train"] | m["val"] | m["test"]
    fz = Featurizer(pca_dims=best["pca_dims"], n_clusters=n_clusters).fit(data, allm, day_of(splits["test"][1]) + 1)
    X = fz.transform(data)
    bst = fit_lgb(X[allm], data.grade[allm], [k for k, t in zip(keys, allm) if t], p, best["rounds"])
    export(bst, fz, X[te], encoder, out_dir, n_vectors)
    return results


def write_model(bst, names, path):
    """LightGBM text model, readable by github.com/dmitryikh/leaves: real feature names, and the
    header version=v4 written as v3 (leaves accepts only v3; the tree format of numerical,
    non-linear trees is unchanged in v4 - the Go parity test on testvectors.json checks this)."""
    text = bst.model_to_string()
    lines = text.split("\n")
    for i, line in enumerate(lines[:20]):
        if line == "version=v4":
            lines[i] = "version=v3"
        elif line.startswith("feature_names="):
            assert len(line.split(" ")) == len(names)
            lines[i] = "feature_names=" + " ".join(names)
    with open(path, "w") as f:
        f.write("\n".join(lines))


def export(bst, fz, X_sample, encoder, out_dir, n_vectors=50):
    os.makedirs(out_dir, exist_ok=True)
    write_model(bst, fz.names, os.path.join(out_dir, "ranker.txt"))
    spec = fz.spec(encoder)
    spec["model_file"] = "ranker.txt"
    spec["score"] = "raw LightGBM score (no transformation); higher = more predicted impact"
    save_json(os.path.join(out_dir, "features.json"), spec)
    rng = np.random.default_rng(5)
    idx = rng.choice(len(X_sample), min(n_vectors, len(X_sample)), replace=False)
    rows = X_sample[idx]
    rows[0, fz.names.index("hf_upvotes")] = np.nan  # exercise the missing-value path
    scores = bst.predict(rows)
    vec = {"feature_names": fz.names, "rows": [[None if not math.isfinite(x) else round(float(x), 9) for x in r]
                                                 for r in rows],
           "scores": [float(s) for s in scores], "tolerance": 1e-9}
    # scores must be recomputed from the rounded rows the Go test will see
    rr = np.array([[np.nan if x is None else x for x in r] for r in vec["rows"]], dtype=np.float64)
    vec["scores"] = [float(s) for s in bst.predict(rr)]
    save_json(os.path.join(out_dir, "testvectors.json"), vec)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--encoder", default=None)
    ap.add_argument("--out", default=MODEL_DIR)
    ap.add_argument("--results", default=os.path.join(ROOT, "results", "backtest_papers.json"))
    a = ap.parse_args()
    from embed import DEFAULT_ENCODER
    from features import load_paper_data
    enc = a.encoder or DEFAULT_ENCODER
    data = load_paper_data(enc)
    print("labelled papers: %d" % len(data.rows), flush=True)
    res = run_papers(data, enc, a.out, scores_path=os.path.join(DATA, "base_scores.json"))
    res["encoder"] = enc
    os.makedirs(os.path.dirname(a.results), exist_ok=True)
    save_json(a.results, res)
    print("written", a.results)


if __name__ == "__main__":
    main()
