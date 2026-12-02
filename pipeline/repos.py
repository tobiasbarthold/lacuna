"""Repo ranking backtest (GitHub, created 2024-01..2024-06; label = stars after 6 months).

Population: repos of the sample with >= 1 star within 7 days of creation. Queries = (field,
ISO week of creation); train 2024-01..03, validate 2024-04, test 2024-05..06. Label = mid-rank
percentile of stars at 182 days within (field, creation month), graded like papers.
Features use only the first 7 days. stars_7d is capped at 100 (only the first stargazer page
with timestamps is fetched for every repo); the cap is reached by < 2 % of repos.

  python repos.py [--out DIR]
"""
from __future__ import annotations

import argparse
import math
import os
from collections import defaultdict
from datetime import date, datetime, timedelta, timezone

import numpy as np

from backtest import BASE_PARAMS, fit_lgb, gate, write_model
from common import DATA, FIELDS, MODEL_DIR, ROOT, iso_week, read_jsonl
from features import grade, percentiles, save_json
from metrics import bootstrap, per_query_ndcg, strip_boot

SPLITS = {"train": (date(2024, 1, 1), date(2024, 3, 31)), "val": (date(2024, 4, 1), date(2024, 4, 30)),
          "test": (date(2024, 5, 1), date(2024, 6, 30))}
FEATURES = [
    ("stars_1d", "log1p(stars within 1 day of creation) / log1p(stars_scale)"),
    ("stars_7d", "log1p(min(stars within 7 days, 100)) / log1p(stars_scale)"),
    ("star_growth", "log1p(stars_7d) - log1p(stars_1d) (raw counts)"),
    ("desc_words", "whitespace tokens in the description"),
    ("n_topics", "number of GitHub topics"),
    ("lang_python", "1 if primary language is Python"),
    ("lang_notebook", "1 if primary language is Jupyter Notebook"),
    ("mentions_paper", "1 if the description mentions arxiv / paper"),
    ("field_id", "query field: ai=0, math=1, physics=2"),
    ("n_fields", "number of Lacuna fields of the repo's topics"),
]
GRID = {"num_leaves": [7, 15], "min_data_in_leaf": [20, 60]}


def load(path=None):
    rows = []
    for r in read_jsonl(path or os.path.join(DATA, "repos.jsonl")):
        created = datetime.strptime(r["created_at"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)
        t0 = created.timestamp()
        s1 = sum(1 for t in r["first_star_ts"] if t <= t0 + 86400)
        s7 = sum(1 for t in r["first_star_ts"] if t <= t0 + 7 * 86400)
        if s7 < 1:
            continue
        f = [x for x in FIELDS if x in r["fields"]][0]
        d = (r.get("description") or "").lower()
        rows.append({"repo": r["repo"], "date": created.date(), "field": f, "s1": s1, "s7": s7, "y": r["stars_6m"],
                     "desc_words": len(d.split()), "n_topics": len(r.get("topics") or []),
                     "lang_python": 1 if r.get("language") == "Python" else 0,
                     "lang_notebook": 1 if r.get("language") == "Jupyter Notebook" else 0,
                     "mentions_paper": 1 if ("arxiv" in d or "paper" in d) else 0,
                     "field_id": FIELDS.index(f), "n_fields": len(r["fields"])})
    g = defaultdict(list)
    for i, r in enumerate(rows):
        g[(r["field"], r["date"].strftime("%Y-%m"))].append(i)
    for idx in g.values():
        for i, p in zip(idx, percentiles([rows[i]["y"] for i in idx])):
            rows[i]["pct"], rows[i]["grade"] = p, grade(p)
    return rows


def matrix(rows, scale):
    X = []
    for r in rows:
        X.append([math.log1p(r["s1"]) / math.log1p(scale), math.log1p(min(r["s7"], 100)) / math.log1p(scale),
                  math.log1p(r["s7"]) - math.log1p(r["s1"]), r["desc_words"], r["n_topics"], r["lang_python"],
                  r["lang_notebook"], r["mentions_paper"], r["field_id"], r["n_fields"]])
    return np.array(X, dtype=np.float64)


def run(rows, out_dir=None, bootstrap_n=2000, log=print):
    keys = ["%s|%s" % (r["field"], iso_week(r["date"])) for r in rows]
    y = np.array([r["grade"] for r in rows])
    m = {s: np.array([a <= r["date"] <= b for r in rows]) for s, (a, b) in SPLITS.items()}
    sel = lambda mask: [k for k, t in zip(keys, mask) if t]  # noqa: E731
    scale = float(np.percentile([r["s7"] for r, t in zip(rows, m["train"]) if t], 99))
    X = matrix(rows, scale)
    best = None
    for nl in GRID["num_leaves"]:
        for md in GRID["min_data_in_leaf"]:
            p = dict(BASE_PARAMS, num_leaves=nl, min_data_in_leaf=md)
            bst = fit_lgb(X[m["train"]], y[m["train"]], sel(m["train"]), p, 1000, X[m["val"]], y[m["val"]], sel(m["val"]))
            per = per_query_ndcg(bst.predict(X[m["val"]], num_iteration=bst.best_iteration), y[m["val"]], sel(m["val"]))
            sc = float(np.mean(list(per.values())))
            log("repos val: leaves=%d min_data=%d rounds=%d ndcg50=%.4f" % (nl, md, bst.best_iteration, sc))
            if best is None or sc > best["val_ndcg50"]:
                best = {"num_leaves": nl, "min_data_in_leaf": md, "rounds": max(bst.best_iteration, 20),
                        "val_ndcg50": round(sc, 4)}
    p = dict(BASE_PARAMS, num_leaves=best["num_leaves"], min_data_in_leaf=best["min_data_in_leaf"])
    trv = m["train"] | m["val"]
    bst = fit_lgb(X[trv], y[trv], sel(trv), p, best["rounds"])
    te = m["test"]
    ages = np.array([((r["date"] + timedelta(days=6 - r["date"].weekday()) - r["date"]).days + 7) * 24 + 12
                     for r in rows], dtype=np.float64)
    base = 1 + 3 * X[:, 1]
    methods = {"recency": np.array([r["date"].toordinal() for r in rows], dtype=np.float64),
               "signals": base / np.power(ages + 2, 1.8), "signals_nogravity": base, "lightgbm": bst.predict(X)}
    per = {k: per_query_ndcg(v[te], y[te], sel(te)) for k, v in methods.items()}
    res = {"overall": bootstrap(per, n=bootstrap_n)}
    for f in FIELDS:
        sub = [q for q in per["recency"] if q.startswith(f + "|")]
        if len(sub) >= 5:
            res[f] = bootstrap(per, n=bootstrap_n, subset=sub)
    out = {"sizes": {s: {"repos": int(v.sum()), "queries": len(set(sel(v)))} for s, v in m.items()},
           "by_field": {f: sum(1 for r in rows if r["field"] == f) for f in FIELDS},
           "stars_7d_capped_share": round(sum(1 for r in rows if r["s7"] >= 100) / len(rows), 4),
           "selected": best, "test": {k: strip_boot(v) for k, v in res.items()}, "gate_passed": gate(res)}
    log("repos test: " + str({k: v["ndcg50"] for k, v in out["test"]["overall"].items()}) + " gate=%s" % out["gate_passed"])
    if out_dir and out["gate_passed"]:
        bst = fit_lgb(X, y, keys, p, best["rounds"])
        write_model(bst, [n for n, _ in FEATURES], os.path.join(out_dir, "ranker_repo.txt"))
        save_json(os.path.join(out_dir, "features_repo.json"), {
            "version": 1, "model_file": "ranker_repo.txt", "observation_window_days": 7,
            "features": [{"name": n, "definition": d} for n, d in FEATURES],
            "constants": {"stars_scale": scale, "stars_7d_cap": 100, "fields": FIELDS},
            "label": "stars after 182 days, mid-rank percentile within (field, creation month), grades as papers"})
        out["shipped"] = "ranker_repo.txt"
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default=MODEL_DIR)
    ap.add_argument("--results", default=os.path.join(ROOT, "results", "backtest_repos.json"))
    a = ap.parse_args()
    rows = load()
    print("repos with >= 1 star in 7 days: %d" % len(rows))
    res = run(rows, a.out)
    save_json(a.results, res)


if __name__ == "__main__":
    main()
