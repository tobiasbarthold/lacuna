"""Repo ranking backtest on GH Archive star histories (package D2b, docs/ranking.md §5).

Data: pipeline/gharchive.py (Actions) streams GH Archive hours of blocks of creation weeks and keeps the
first star/fork per user of repos created in the block; pipeline/fetch_repo_meta.py adds today's GitHub
metadata (creation time, stars = label, description, topics, language, license).

Population = what the live GitHub source (internal/feed/github.go) would show at age 7 days: non-fork
repos created in the block's weeks that are (a) tagged with a live topic and have >= its minimum stars
(machine-learning 3, mathematics / lean4 / physics / quantum-computing 2) or (b) have >= 15 stars and a
field keyword (feed.Classify) in name + description + topics; biology excluded (feed.IsBio). Fields as
in the live source (topic field + keyword fields); a repo is listed in every field it belongs to.
Label: stars today (GraphQL stargazerCount, 2026-12) -> mid-rank percentile within (field, ISO creation
week) -> grades as papers. Queries = (field, ISO creation week); splits by block (gharchive.BLOCKS):
train 2023-2024H1, validation 2024-10, test 2025 (held out, evaluated once).
Features use only what the live crawler can know at age <= 7 days (star / fork counts from the signal
series; text of the creation-time description; no owner data).

  python repos.py [--out DIR] [--results FILE]
"""
from __future__ import annotations

import argparse
import gzip
import itertools
import json
import math
import os
from collections import Counter, defaultdict
from datetime import datetime, timezone

import numpy as np

from backtest import BASE_PARAMS, fit_lgb, gate, write_model
from common import DATA, FIELDS, MODEL_DIR, ROOT, classify, is_bio, iso_week
from features import TE_SMOOTH, grade, percentiles, save_json, spherical_kmeans
from gharchive import BLOCKS, block_start
from metrics import bootstrap, per_query_ndcg, strip_boot

GH_DIR = os.path.join(DATA, "gharchive")
META = os.path.join(GH_DIR, "meta.jsonl")
DAY = 86400
LIVE_TOPICS = {"machine-learning": ("ai", 3), "mathematics": ("math", 2), "lean4": ("math", 2),
               "physics": ("physics", 2), "quantum-computing": ("physics", 2)}
GENERIC_MIN_STARS = 15  # live search minimum without topic (internal/feed/github.go)
POOL_MIN_STARS = 2  # backtest candidate pool: keyword or live-topic repos with >= 2 stars at 7 d
LANGS = ["Python", "Jupyter Notebook", "TypeScript", "JavaScript", "C++", "Rust", "Go", "C", "Lean", "Julia",
         "Java", "HTML", "Shell", "MATLAB", "TeX", "Fortran"]  # lang_code = index, other = len, none = len + 1
N_CLUSTERS = 32
ENCODER = "model2vec:minishlab/potion-science-32M"

# Feature groups. "signal" features follow the semantics of internal/rank KindSpec (value of the signal
# at item age <= at_days, NaN if the live crawler cannot have observed it, log1p).
SIGNAL_FEATURES = [
    ("stars_1d", {"signal": "gh_stars", "at_days": 1, "transform": "log1p"}),
    ("stars_3d", {"signal": "gh_stars", "at_days": 3, "transform": "log1p"}),
    ("stars_7d", {"signal": "gh_stars", "at_days": 7, "transform": "log1p"}),
    ("forks_7d", {"signal": "gh_forks", "at_days": 7, "transform": "log1p"}),
    ("n_fields", {"builtin": "n_fields"}),
    ("field_id", {"builtin": "field_id"}),
]
TAG_FEATURES = [("n_tags", {"builtin": "n_tags"})]
TEXT_FEATURES = [
    ("desc_words", {"builtin": "summary_words"}),
    ("mentions_paper", {"builtin": "mentions_paper"}),
    ("lang_code", {"builtin": "lang_code"}),
    ("has_license", {"builtin": "has_license"}),
    ("cluster_rate", {"builtin": "cluster_rate"}),
]
DEFINITIONS = {
    "stars_1d": "log1p(stars at age <= 1 d); NaN if the repo had fewer stars than its live query's minimum then",
    "stars_3d": "log1p(stars at age <= 3 d); NaN as stars_1d",
    "stars_7d": "log1p(stars at age <= 7 d)",
    "forks_7d": "log1p(forks at age <= 7 d)",
    "n_fields": "number of Lacuna fields of the item",
    "field_id": "first field of the item: ai=0, math=1, physics=2",
    "n_tags": "number of GitHub topics + 1 if a primary language is known (= len(item.Tags))",
    "desc_words": "whitespace tokens of the description",
    "mentions_paper": "1 if the lower-cased description contains 'arxiv' or 'paper'",
    "lang_code": "index of the primary language in constants.langs; other = len(langs), none = len(langs)+1",
    "has_license": "1 if GitHub reports a license (SPDX id other than NOASSERTION)",
    "cluster_rate": "constants.cluster_rate[argmax(doc . centroids)], doc = embedding of doc_text",
}
GRID = {"num_leaves": [7, 15, 31], "min_data_in_leaf": [20, 50]}
VARIANTS = [  # (name, groups, pca_dims); "signals" variants need no Go changes beyond internal/rank KindSpec
    ("signals", ("signal",), 0), ("signals+tags", ("signal", "tags"), 0),
    ("signals+text", ("signal", "text"), 0), ("signals+text+pca", ("signal", "text"), 16),
    ("signals+tags+text+pca", ("signal", "tags", "text"), 16),
]
SIMPLER_MARGIN = 0.01  # a variant needing more Go code must beat the best "signals" variant by this on validation


def ts(s: str) -> int:
    return int(datetime.strptime(s, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp())


def load_meta(path=META):
    out = {}
    with open(path) as f:
        for line in f:
            if line.strip():
                r = json.loads(line)
                out[r["id"]] = r
    return out


def load_block(path):
    with gzip.open(path, "rt") as f:
        for line in f:
            yield json.loads(line)


def load_repair(gh_dir, block):
    """Re-streamed hours of a block (gharchive.py --repair): the hour windows and their events per repo."""
    p = os.path.join(gh_dir, "repair_%s.json.gz" % block)
    if not os.path.exists(p):
        return [], {}
    with gzip.open(p, "rt") as f:
        d = json.load(f)
    wins = []
    for key, h in d["hours"].items():
        if h["ok"]:
            y, mo, dd, hh = (int(x) for x in key.split("-"))
            t = int(datetime(y, mo, dd, hh, tzinfo=timezone.utc).timestamp())
            wins.append((t, t + 3600))
    ev = defaultdict(lambda: {"W": {}, "F": {}})
    for k, t, rid, actor in d["events"]:
        if any(a <= t < b for a, b in wins):
            e = ev[rid][k]
            e[actor] = min(t, e.get(actor, t))
    return wins, ev


def repaired(r, wins, ev):
    """Replaces the stars/forks of r inside re-streamed hours (a partial transfer was kept there)."""
    if not wins:
        return r
    out = dict(r)
    for k, key in (("W", "stars"), ("F", "forks")):
        keep = [t for t in r[key] if not any(a <= t < b for a, b in wins)]
        out[key] = sorted(keep + list(ev.get(r["id"], {}).get(k, {}).values()))
    return out


def build(blocks=None, gh_dir=GH_DIR, meta=None, log=print):
    """One record per repo of the live-feed population (see module doc), with counts at 1/3/7 days."""
    meta = meta if meta is not None else load_meta()
    out, st = [], Counter()
    for b in blocks or sorted(BLOCKS):
        p = os.path.join(gh_dir, "repos_%s.jsonl.gz" % b)
        if not os.path.exists(p):
            continue
        start = int(block_start(b).timestamp())
        end = start + BLOCKS[b][1] * 7 * DAY
        wins, ev = load_repair(gh_dir, b)
        for r in load_block(p):
            r = repaired(r, wins, ev)
            m = meta.get(r["id"])
            if m is None:  # never looked up: cannot reach 2 stars in 7 days
                continue
            if m.get("missing"):
                if r.get("create_ts") and start <= r["create_ts"] < end:
                    st["deleted_or_private_now"] += 1
                continue
            created = ts(m["created_at"])
            if not start <= created < end or m["fork"]:
                continue
            s = {d: sum(1 for t in r["stars"] if t <= created + d * DAY) for d in (1, 3, 7)}
            f7 = sum(1 for t in r["forks"] if t <= created + 7 * DAY)
            if s[7] < 2:
                continue
            st["candidates_2plus_stars_7d"] += 1
            name = r.get("create_name") or (m["name"] if m["name"] in r["names"] else r["names"][0])
            desc = r.get("desc") or m["description"]
            topics = m["topics"]
            if is_bio(desc) or is_bio(" ".join(topics)):
                st["bio"] += 1
                continue
            text = name.replace("-", " ").replace("_", " ").replace("/", " ") + " " + desc + " " + \
                " ".join(topics).replace("-", " ")
            cls = classify(text)
            # route_min: the smallest star count at which a live search query returns the repo
            fields, route_min = set(), None
            if cls and s[7] >= POOL_MIN_STARS:
                fields |= set(cls)
                route_min = GENERIC_MIN_STARS
            for t in topics:
                if t in LIVE_TOPICS and s[7] >= LIVE_TOPICS[t][1]:
                    fields |= set(cls) | {LIVE_TOPICS[t][0]}
                    route_min = min(route_min or 99, LIVE_TOPICS[t][1])
            if not fields:
                continue
            st["live_population"] += s[7] >= route_min
            out.append({"id": r["id"], "block": b, "split": BLOCKS[b][2], "name": name, "created": created,
                        "week": iso_week(datetime.fromtimestamp(created, timezone.utc).date()),
                        "fields": [f for f in FIELDS if f in fields], "s1": s[1], "s3": s[3], "s7": s[7], "f7": f7,
                        "route_min": route_min, "live": s[7] >= route_min, "stars_now": m["stars"], "desc": desc,
                        "desc_at_creation": bool(r.get("desc")), "topics": topics, "language": m["language"],
                        "license": m["license"] not in ("", None, "NOASSERTION")})
    st["population"] = len(out)
    log("repos: " + json.dumps(st))
    return out, dict(st)


def doc_text(r) -> str:
    """Embedding text (Go: repo full name with - _ / as spaces + '. ' + description)."""
    return r["name"].replace("-", " ").replace("_", " ").replace("/", " ") + ". " + (r["desc"] or "")


def expand(repos):
    """One row per (repo, field) with label grades within (field, creation week)."""
    rows = []
    for i, r in enumerate(repos):
        for f in r["fields"]:
            rows.append({"i": i, "field": f, "query": "%s|%s" % (f, r["week"])})
    g = defaultdict(list)
    for j, row in enumerate(rows):
        g[row["query"]].append(j)
    for idx in g.values():
        for j, p in zip(idx, percentiles([repos[rows[j]["i"]]["stars_now"] for j in idx])):
            rows[j]["pct"], rows[j]["grade"] = p, grade(p)
    return rows


class RepoFeaturizer:
    def __init__(self, groups=("signal",), pca_dims=0):
        self.groups, self.pca_dims, self.c = groups, pca_dims, {}

    @property
    def spec_features(self):
        fs = list(SIGNAL_FEATURES)
        if "tags" in self.groups:
            fs += TAG_FEATURES
        if "text" in self.groups:
            fs += TEXT_FEATURES
            fs += [("emb_pc%d" % (k + 1), {"builtin": "emb_pc", "index": k}) for k in range(self.pca_dims)]
        return fs

    @property
    def names(self):
        return [n for n, _ in self.spec_features]

    def fit(self, repos, rows, emb, train_rows):
        if "text" in self.groups:
            tr_repos = sorted({rows[j]["i"] for j in train_rows})
            sub = emb[tr_repos]
            self.c["centroids"] = spherical_kmeans(sub, N_CLUSTERS)
            cl = np.argmax(emb @ self.c["centroids"].T, axis=1)
            acc = defaultdict(list)
            for j in train_rows:
                acc[int(cl[rows[j]["i"]])].append(rows[j]["pct"])
            self.c["cluster_rate"] = [round((sum(acc[k]) + 0.5 * TE_SMOOTH) / (len(acc[k]) + TE_SMOOTH), 5)
                                      for k in range(N_CLUSTERS)]
            if self.pca_dims:
                mu = sub.mean(axis=0)
                _, _, vt = np.linalg.svd(sub - mu, full_matrices=False)
                self.c["pca_mean"], self.c["pca_components"] = mu, vt[: self.pca_dims]
        return self

    def transform(self, repos, rows, emb):
        X = np.full((len(rows), len(self.names)), np.nan)
        cl = np.argmax(emb @ self.c["centroids"].T, axis=1) if "centroids" in self.c else None
        pcs = (emb - self.c["pca_mean"]) @ self.c["pca_components"].T if self.pca_dims else None
        for j, row in enumerate(rows):
            r = repos[row["i"]]
            v = {"stars_1d": math.log1p(r["s1"]) if r["s1"] >= r["route_min"] else np.nan,
                 "stars_3d": math.log1p(r["s3"]) if r["s3"] >= r["route_min"] else np.nan,
                 "stars_7d": math.log1p(r["s7"]), "forks_7d": math.log1p(r["f7"]),
                 "n_fields": len(r["fields"]), "field_id": FIELDS.index(r["fields"][0]),
                 "n_tags": len(r["topics"]) + (1 if r["language"] else 0),
                 "desc_words": len((r["desc"] or "").split()),
                 "mentions_paper": 1.0 if ("arxiv" in (r["desc"] or "").lower() or
                                           "paper" in (r["desc"] or "").lower()) else 0.0,
                 "lang_code": LANGS.index(r["language"]) if r["language"] in LANGS else
                 (len(LANGS) if r["language"] else len(LANGS) + 1),
                 "has_license": 1.0 if r["license"] else 0.0}
            if cl is not None:
                v["cluster_rate"] = self.c["cluster_rate"][cl[row["i"]]]
            for k in range(self.pca_dims):
                v["emb_pc%d" % (k + 1)] = pcs[row["i"], k]
            X[j] = [v[n] for n in self.names]
        return X

    def spec(self):
        feats = []
        for n, s in self.spec_features:
            d = dict(name=n, **s)
            d["definition"] = DEFINITIONS.get(n, "(doc - pca_mean) . pca_components[%d]" % s.get("index", 0))
            feats.append(d)
        out = {"version": 1, "kind": "repo", "model_file": "ranker.txt", "observation_window_days": 7,
               "features": feats, "missing": "NaN (LightGBM missing value)",
               "score": "raw LightGBM score (no transformation); higher = more predicted stars",
               "label": "stars ~1.5-3.5 years after creation (GitHub, 2026-12), mid-rank percentile within "
                        "(field, ISO creation week), grades as papers"}
        if "text" in self.groups:
            out["encoder"] = ENCODER
            out["doc_text"] = "repo full name with '-', '_', '/' replaced by spaces + '. ' + description; " \
                              "model2vec mean pooling, L2-normalised"
            out["constants"] = {"langs": LANGS, "cluster_rate": self.c["cluster_rate"],
                                "centroids": [[round(float(x), 6) for x in row] for row in self.c["centroids"]]}
            if self.pca_dims:
                out["constants"]["pca_mean"] = [round(float(x), 7) for x in self.c["pca_mean"]]
                out["constants"]["pca_components"] = [[round(float(x), 7) for x in row]
                                                      for row in self.c["pca_components"]]
        return out


def baselines(repos, rows, scales):
    """recency; live signals-only formula (internal/rank DefaultSignalsSpecs[repo] at age 7 d: star velocity,
    stars, forks; trending/HN terms do not exist historically); stars at 7 d only; HN-style gravity."""
    out = {k: np.zeros(len(rows)) for k in ("recency", "signals", "signals_stars", "signals_gravity")}
    for j, row in enumerate(rows):
        r = repos[row["i"]]
        week_end = datetime.strptime(r["week"] + "-7", "%G-W%V-%u").replace(tzinfo=timezone.utc).timestamp() + DAY
        age_h = (week_end + 7 * DAY - r["created"]) / 3600
        live = (2 * math.log1p(r["s7"] / 7) / math.log1p(scales["velocity"]) +
                math.log1p(r["s7"]) / math.log1p(scales["stars"]) + 0.5 * math.log1p(r["f7"]) / math.log1p(scales["forks"]))
        base = 1 + 3 * math.log1p(r["s7"]) / math.log1p(scales["stars"])
        out["recency"][j] = r["created"]
        out["signals"][j] = live
        out["signals_stars"][j] = r["s7"]
        out["signals_gravity"][j] = base / math.pow(age_h + 2, 1.8)
    return out


def fit_scales(repos, rows, mask):
    def p99(v):
        v = [x for x in v if x > 0]
        return max(float(np.percentile(v, 99)), 1.0) if len(v) >= 10 else 100.0
    sel = [repos[rows[j]["i"]] for j in np.where(mask)[0]]
    return {"stars": p99([r["s7"] for r in sel]), "velocity": p99([r["s7"] / 7 for r in sel]),
            "forks": p99([r["f7"] for r in sel])}


def evaluate(methods, keys, y, mask, n):
    sel = [k for k, t in zip(keys, mask) if t]
    per = {m: per_query_ndcg(s[mask], y[mask], sel) for m, s in methods.items()}
    res = {"overall": bootstrap(per, n=n)}
    for f in FIELDS:
        sub = [q for q in per["recency"] if q.startswith(f + "|")]
        if len(sub) >= 5:
            res[f] = bootstrap(per, n=n, subset=sub)
    return res


def run(repos, emb, out_dir=None, bootstrap_n=2000, variants=VARIANTS, grid=GRID, n_vectors=50, log=print):
    rows = expand(repos)
    keys = [r["query"] for r in rows]
    y = np.array([r["grade"] for r in rows])
    split = np.array([repos[r["i"]]["split"] for r in rows])
    m = {s: split == s for s in ("train", "val", "test")}
    sel = lambda mask: [k for k, t in zip(keys, mask) if t]  # noqa: E731
    res = {"sizes": {s: {"rows": int(v.sum()), "repos": len({rows[j]["i"] for j in np.where(v)[0]}),
                         "queries": len(set(sel(v)))} for s, v in m.items()},
           "by_field": {f: sum(1 for r in rows if r["field"] == f) for f in FIELDS}}
    # 1) selection on validation
    cands = []
    for vname, groups, pd in variants:
        fz = RepoFeaturizer(groups, pd).fit(repos, rows, emb, np.where(m["train"])[0])
        X = fz.transform(repos, rows, emb)
        for nl, md in itertools.product(grid["num_leaves"], grid["min_data_in_leaf"]):
            p = dict(BASE_PARAMS, num_leaves=nl, min_data_in_leaf=md)
            bst = fit_lgb(X[m["train"]], y[m["train"]], sel(m["train"]), p, 1000, X[m["val"]], y[m["val"]], sel(m["val"]))
            per = per_query_ndcg(bst.predict(X[m["val"]], num_iteration=bst.best_iteration), y[m["val"]], sel(m["val"]))
            sc = float(np.mean(list(per.values())))
            log("repos val: %s leaves=%d min_data=%d rounds=%d ndcg50=%.4f" % (vname, nl, md, bst.best_iteration, sc))
            cands.append({"variant": vname, "groups": list(groups), "pca_dims": pd, "num_leaves": nl,
                          "min_data_in_leaf": md, "rounds": max(bst.best_iteration, 20), "val_ndcg50": round(sc, 4)})
    best_all = max(cands, key=lambda c: c["val_ndcg50"])
    best_sig = max((c for c in cands if c["groups"] == ["signal"]), key=lambda c: c["val_ndcg50"])
    best = best_all if best_all["val_ndcg50"] >= best_sig["val_ndcg50"] + SIMPLER_MARGIN else best_sig
    res["validation_candidates"] = cands
    res["selected"] = best
    scales = fit_scales(repos, rows, m["train"])
    vb = baselines(repos, rows, scales)
    res["validation_baselines"] = {k: v["ndcg50"] for k, v in
                                   strip_boot(evaluate(vb, keys, y, m["val"], 200)["overall"]).items()}
    # 2) test: refit on train+val with the selected setting, evaluate once
    trv = m["train"] | m["val"]
    p = dict(BASE_PARAMS, num_leaves=best["num_leaves"], min_data_in_leaf=best["min_data_in_leaf"])
    fz = RepoFeaturizer(tuple(best["groups"]), best["pca_dims"]).fit(repos, rows, emb, np.where(trv)[0])
    X = fz.transform(repos, rows, emb)
    bst = fit_lgb(X[trv], y[trv], sel(trv), p, best["rounds"])
    methods = baselines(repos, rows, fit_scales(repos, rows, trv))
    methods["lightgbm"] = bst.predict(X)
    te = evaluate(methods, keys, y, m["test"], bootstrap_n)
    bl = [b for b in methods if b != "lightgbm"]
    diff = te["overall"]["lightgbm"]["_boot"] - np.maximum.reduce([te["overall"][b]["_boot"] for b in bl])
    res["test"] = {k: strip_boot(v) for k, v in te.items()}
    res["test_paired_diff_vs_best_baseline_ci95"] = [round(float(np.percentile(diff, 2.5)), 4),
                                                     round(float(np.percentile(diff, 97.5)), 4)]
    res["gate_passed"] = gate(te, baselines=tuple(bl))
    # secondary: only repos the live search returns at age 7 d (topic minimum or >= 15 stars), same grades
    live = np.array([repos[r["i"]]["live"] for r in rows])
    res["test_live_population"] = {k: strip_boot(v) for k, v in
                                   evaluate(methods, keys, y, m["test"] & live, bootstrap_n).items()}
    res["test_live_population"]["rows"] = int((m["test"] & live).sum())
    res["feature_importance_gain"] = {n: round(float(v), 1) for n, v in
                                      sorted(zip(fz.names, bst.feature_importance("gain")), key=lambda x: -x[1])}
    log("repos test: " + json.dumps({k: v["ndcg50"] for k, v in res["test"]["overall"].items()}) +
        " gate=%s" % res["gate_passed"])
    if out_dir and res["gate_passed"]:
        allm = m["train"] | m["val"] | m["test"]
        fz = RepoFeaturizer(tuple(best["groups"]), best["pca_dims"]).fit(repos, rows, emb, np.where(allm)[0])
        X = fz.transform(repos, rows, emb)
        bst = fit_lgb(X, y, keys, p, best["rounds"])
        export(bst, fz, X[m["test"]], out_dir, n_vectors)
        res["shipped"] = os.path.join(os.path.relpath(out_dir, os.path.dirname(ROOT)), "ranker.txt")
    return res


def export(bst, fz, X_sample, out_dir, n_vectors=50):
    os.makedirs(out_dir, exist_ok=True)
    write_model(bst, fz.names, os.path.join(out_dir, "ranker.txt"))
    save_json(os.path.join(out_dir, "features.json"), fz.spec())
    rng = np.random.default_rng(5)
    rows = X_sample[rng.choice(len(X_sample), min(n_vectors, len(X_sample)), replace=False)]
    vec = {"feature_names": fz.names, "rows": [[None if not math.isfinite(x) else round(float(x), 9) for x in r]
                                                for r in rows], "tolerance": 1e-9}
    rr = np.array([[np.nan if x is None else x for x in r] for r in vec["rows"]], dtype=np.float64)
    vec["scores"] = [float(s) for s in bst.predict(rr)]
    save_json(os.path.join(out_dir, "testvectors.json"), vec)


def embed(repos):
    from embed import get_encoder, normalize
    return normalize(get_encoder(ENCODER).encode([doc_text(r) for r in repos]))


def describe(repos):
    """Dataset table for docs/ranking.md §5."""
    out = {}
    for s in ("train", "val", "test"):
        rs = [r for r in repos if r["split"] == s]
        if rs:
            out[s] = {"repos": len(rs), "blocks": sorted({r["block"] for r in rs}),
                      "median_stars_7d": float(np.median([r["s7"] for r in rs])),
                      "median_stars_now": float(np.median([r["stars_now"] for r in rs])),
                      "share_desc_at_creation": round(float(np.mean([r["desc_at_creation"] for r in rs])), 3),
                      "by_field": {f: sum(1 for r in rs if f in r["fields"]) for f in FIELDS}}
    if repos:
        s7 = np.log1p([r["s7"] for r in repos])
        now = np.log1p([r["stars_now"] for r in repos])
        out["corr_log_stars7d_log_stars_now"] = round(float(np.corrcoef(s7, now)[0, 1]), 3)
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default=os.path.join(MODEL_DIR, "kinds", "repo"))
    ap.add_argument("--results", default=os.path.join(ROOT, "results", "backtest_repos.json"))
    ap.add_argument("--no-export", action="store_true")
    a = ap.parse_args()
    repos, st = build()
    emb = embed(repos)
    res = run(repos, emb, None if a.no_export else a.out)
    res["population"] = st
    res["dataset"] = describe(repos)
    blocks = {}
    for b in sorted(BLOCKS):
        p = os.path.join(GH_DIR, "repos_%s.stats.json" % b)
        if os.path.exists(p):
            with open(p) as f:
                s = json.load(f)
            blocks[b] = {k: s.get(k) for k in ("hours", "missing", "lines", "events", "seconds", "repos_starred",
                                               "repos_2plus_stars", "run")}
    res["gharchive_blocks"] = blocks
    save_json(a.results, res)
    print("written", a.results)


if __name__ == "__main__":
    main()
