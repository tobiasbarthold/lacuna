"""Paper features and labels for the Lacuna ranker (spec mirrored in internal/rank/model/features.json).

Every feature uses only information available <= 7 days after the arXiv v1 date
(observation window) and no author/affiliation data. Two stages:
  raw (no fitting): signals, text stats, novelty                  -> PaperData
  fitted on the training split (Featurizer.fit): signal scales, cluster centroids, PCA of the
  doc embedding, target-encoded rates of primary category and topic cluster, topic growth.
The Go implementation reads all constants from features.json; definitions are in FEATURES.
"""
from __future__ import annotations

import json
import math
import os
import re
from collections import defaultdict
from datetime import date, datetime, timezone
from typing import Dict, List, Optional

import numpy as np

from common import DATA, FIELDS, arxiv_fields, iso_week, parse_date, read_jsonl

EPOCH = date(2021, 9, 1)
OBS_DAYS = 7
NOVELTY_DAYS = 90
GROWTH_RECENT, GROWTH_BASE = 30, 90
HF_START = date(2023, 5, 4)  # first Hugging Face Daily Papers listing
N_CLUSTERS = 64
TE_SMOOTH = 20.0

# Categories of the live arXiv RSS groups (internal/feed/arxiv.go arxivGroups).
RSS_AI = {"cs.AI", "cs.LG", "cs.CL", "cs.CV", "cs.RO", "stat.ML"}
RSS_PHYS_PREFIX = ("hep-th", "hep-ph", "gr-qc", "quant-ph", "cond-mat", "astro-ph", "physics")

LICENSE_CODES = {
    "http://arxiv.org/licenses/nonexclusive-distrib/1.0/": 0,
    "http://creativecommons.org/licenses/by/4.0/": 1,
    "http://creativecommons.org/licenses/by-sa/4.0/": 2,
    "http://creativecommons.org/publicdomain/zero/1.0/": 3,
    "http://creativecommons.org/licenses/by-nc-sa/4.0/": 4,
    "http://creativecommons.org/licenses/by-nc-nd/4.0/": 5,
}

GRADE_EDGES = [0.5, 0.8, 0.95, 0.99]  # percentile -> relevance grade 0..4

FEATURES = [
    ("hn_points", "log1p(max points of HN stories linking the paper, posted <= 7 d after v1) / log1p(hn_scale)"),
    ("hn_comments", "log1p(max comments of those HN stories) / log1p(hn_comments_scale)"),
    ("hf_upvotes", "log1p(max HF Daily Papers upvotes of listings <= 7 d after v1) / log1p(hf_scale); NaN before 2023-05-04"),
    ("cross_sources", "1 + [HN story] + [HF daily listing] (number of sources that reported the paper)"),
    ("has_code", "1 if the abstract contains 'github.com' or HF lists a githubRepo, else 0"),
    ("n_categories", "number of arXiv categories (primary + cross-lists)"),
    ("n_fields", "number of Lacuna fields of the categories"),
    ("field_id", "query field: ai=0, math=1, physics=2"),
    ("license_code", "license_codes[license URL], other/unknown = 6"),
    ("title_words", "whitespace tokens in title"),
    ("abstract_words", "whitespace tokens in abstract"),
    ("title_colon", "1 if title contains ':'"),
    ("abstract_numbers", "count of abstract tokens containing a digit"),
    ("cat_rate", "smoothed train mean label percentile of the primary category (cat_rate table, default 0.5)"),
    ("novelty", "1 - max cosine(doc, docs of the same field with v1 in [d-90, d)); NaN if none"),
    ("cluster_rate", "smoothed train mean label percentile of the nearest centroid's cluster"),
    ("topic_growth", "log((n30+1)/(n60_90/2+1)) of the cluster minus the same for the whole field (same-field docs, windows [d-30,d) and [d-90,d-30))"),
    ("topic_share", "log((n30_cluster+1)/(n30_field+1))"),
]


def in_rss(cats: List[str]) -> bool:
    for c in cats:
        if c in RSS_AI or c.startswith("math.") or c == "math-ph" or c.startswith(RSS_PHYS_PREFIX):
            if c not in ("physics.bio-ph", "physics.med-ph"):
                return True
    return False


def label_c12(counts_by_year: Dict[str, int], d: date) -> float:
    """Citations in the first ~12 months: all citations of the publication year plus the
    share (month-1)/12 of the following year's citations (OpenAlex counts_by_year is yearly)."""
    y, m = d.year, d.month
    return counts_by_year.get(str(y), 0) + counts_by_year.get(str(y + 1), 0) * (m - 1) / 12.0


def percentiles(values: List[float]) -> List[float]:
    """Mid-rank percentile in (0, 1) with ties averaged."""
    n = len(values)
    order = sorted(range(n), key=lambda i: values[i])
    out = [0.0] * n
    i = 0
    while i < n:
        j = i
        while j + 1 < n and values[order[j + 1]] == values[order[i]]:
            j += 1
        p = ((i + j) / 2.0 + 0.5) / n
        for k in range(i, j + 1):
            out[order[k]] = p
        i = j + 1
    return out


def grade(p: float) -> int:
    return sum(1 for e in GRADE_EDGES if p >= e)


class PaperData:
    """Corpus (all papers in the live RSS categories) + labelled sample with raw features."""

    def __init__(self, corpus: Dict[str, list], emb: np.ndarray, labels: Dict[str, dict],
                 hn: Dict[str, list], hf: Dict[str, list]):
        keep = [i for i, c in enumerate(corpus["categories"]) if in_rss(c.split())]
        self.emb = emb[keep]
        col = {k: [v[i] for i in keep] for k, v in corpus.items()}
        self.ids = col["id"]
        self.cdate = [parse_date(x) for x in col["created"]]
        self.day = np.array([(d - EPOCH).days for d in self.cdate], dtype=np.int32)
        self.fields = [arxiv_fields(c.split()) for c in col["categories"]]
        self.fmask = {f: np.array([f in fs for fs in self.fields]) for f in FIELDS}
        n_days = int(self.day.max()) + 2
        self.n_days = n_days
        # labelled sample
        rows = []
        for i, aid in enumerate(self.ids):
            lab = labels.get(aid)
            if lab is None or not (date(2022, 1, 1) <= self.cdate[i] <= date(2024, 12, 31)):
                continue
            rows.append(i)
        self.rows = np.array(rows, dtype=np.int64)
        R = self.rows
        self.pfield = [col["pfield"][i] for i in R]
        self.cats = [col["categories"][i].split() for i in R]
        self.week = [iso_week(self.cdate[i]) for i in R]
        self.month = [self.cdate[i].strftime("%Y-%m") for i in R]
        self.date = [self.cdate[i] for i in R]
        c12 = [label_c12(labels[self.ids[i]]["counts_by_year"], self.cdate[i]) for i in R]
        self.c12 = np.array(c12)
        groups = defaultdict(list)
        for j, (f, m) in enumerate(zip(self.pfield, self.month)):
            groups[(f, m)].append(j)
        pct = np.zeros(len(R))
        for idx in groups.values():
            for j, p in zip(idx, percentiles([c12[k] for k in idx])):
                pct[j] = p
        self.pct = pct
        self.grade = np.array([grade(p) for p in pct], dtype=np.int32)
        self.raw = self._raw(col, hn, hf)
        self.novelty = self._novelty()

    # -- raw signal / text features ------------------------------------------------------
    def _raw(self, col, hn, hf) -> Dict[str, np.ndarray]:
        out = defaultdict(list)
        for i in self.rows:
            aid, d = self.ids[i], self.cdate[i]
            t0 = datetime(d.year, d.month, d.day, tzinfo=timezone.utc).timestamp()
            stories = [s for s in hn.get(aid, []) if t0 <= s["created_at_i"] < t0 + (OBS_DAYS + 1) * 86400]
            hf_rows = [h for h in hf.get(aid, []) if 0 <= (parse_date(h["date"]) - d).days <= OBS_DAYS]
            title, abstract = col["title"][i], col["abstract"][i]
            cats = col["categories"][i].split()
            out["hn_points"].append(max([s["points"] for s in stories], default=0))
            out["hn_comments"].append(max([s["comments"] for s in stories], default=0))
            out["hf_upvotes"].append(max([h["upvotes"] for h in hf_rows], default=0) if d >= HF_START else math.nan)
            out["cross_sources"].append(1 + (1 if stories else 0) + (1 if hf_rows else 0))
            out["has_code"].append(1 if ("github.com" in abstract.lower() or any(h["github"] for h in hf_rows)) else 0)
            out["n_categories"].append(len(cats))
            out["n_fields"].append(len(self.fields[i]))
            out["license_code"].append(LICENSE_CODES.get(col["license"][i], 6))
            out["title_words"].append(len(title.split()))
            out["abstract_words"].append(len(abstract.split()))
            out["title_colon"].append(1 if ":" in title else 0)
            out["abstract_numbers"].append(sum(1 for w in abstract.split() if re.search(r"\d", w)))
        res = {k: np.array(v, dtype=np.float64) for k, v in out.items()}
        res["field_id"] = np.array([FIELDS.index(f) for f in self.pfield], dtype=np.float64)
        return res

    def _novelty(self) -> np.ndarray:
        nov = np.full(len(self.rows), np.nan)
        for f in FIELDS:
            ref = np.where(self.fmask[f])[0]
            ref = ref[np.argsort(self.day[ref], kind="stable")]
            ref_day = self.day[ref]
            q = [j for j, pf in enumerate(self.pfield) if pf == f]
            by_day = defaultdict(list)
            for j in q:
                by_day[int(self.day[self.rows[j]])].append(j)
            for d, js in by_day.items():
                a, b = np.searchsorted(ref_day, d - NOVELTY_DAYS), np.searchsorted(ref_day, d)
                if b <= a:
                    continue
                sims = self.emb[self.rows[js]] @ self.emb[ref[a:b]].T
                nov[js] = 1.0 - sims.max(axis=1)
        return nov


def load_paper_data(encoder: str) -> PaperData:
    import pyarrow.parquet as pq
    from embed import corpus_embeddings
    t = pq.read_table(os.path.join(DATA, "arxiv_corpus.parquet"),
                      columns=["id", "title", "abstract", "categories", "license", "created", "pfield"])
    corpus = {c: t.column(c).to_pylist() for c in t.column_names}
    labels = {r["arxiv_id"]: r for r in read_jsonl(os.path.join(DATA, "labels_openalex.jsonl"))}
    hn, hf = defaultdict(list), defaultdict(list)
    for r in read_jsonl(os.path.join(DATA, "hn_arxiv.jsonl")):
        hn[r["arxiv_id"]].append(r)
    for r in read_jsonl(os.path.join(DATA, "hf_daily.jsonl")):
        hf[r["arxiv_id"]].append(r)
    return PaperData(corpus, corpus_embeddings(encoder), labels, hn, hf)


# ---- fitted stage ----------------------------------------------------------------------

def spherical_kmeans(x: np.ndarray, k: int, iters: int = 25, seed: int = 7) -> np.ndarray:
    rng = np.random.default_rng(seed)
    c = x[rng.choice(len(x), k, replace=False)].copy()
    for _ in range(iters):
        a = np.argmax(x @ c.T, axis=1)
        for j in range(k):
            m = x[a == j]
            if len(m):
                v = m.sum(axis=0)
                c[j] = v / max(np.linalg.norm(v), 1e-12)
    return c


class Featurizer:
    def __init__(self, pca_dims: int = 0, n_clusters: int = N_CLUSTERS):
        self.pca_dims = pca_dims
        self.n_clusters = n_clusters
        self.c = {}

    @property
    def names(self) -> List[str]:
        return [n for n, _ in FEATURES] + ["emb_pc%d" % (i + 1) for i in range(self.pca_dims)]

    def fit(self, data: PaperData, train: np.ndarray, corpus_until_day: int):
        """train: boolean mask over labelled rows; corpus_until_day: corpus rows with day < this
        may be used for unsupervised fits (centroids, PCA)."""
        r = data.raw
        c = self.c
        for name, key in (("hn_scale", "hn_points"), ("hn_comments_scale", "hn_comments"), ("hf_scale", "hf_upvotes")):
            v = r[key][train]
            v = v[np.isfinite(v) & (v > 0)]
            c[name] = float(np.percentile(v, 99)) if len(v) >= 10 else 100.0
        pc = defaultdict(list)
        for j in np.where(train)[0]:
            pc[data.cats[j][0]].append(data.pct[j])
        c["cat_rate"] = {k: round((sum(v) + 0.5 * TE_SMOOTH) / (len(v) + TE_SMOOTH), 5) for k, v in sorted(pc.items())}
        pool = np.where(data.day < corpus_until_day)[0]
        rng = np.random.default_rng(11)
        sub = data.emb[rng.choice(pool, min(len(pool), 120000), replace=False)]
        c["centroids"] = spherical_kmeans(sub, self.n_clusters)
        if self.pca_dims:
            mu = sub.mean(axis=0)
            _, _, vt = np.linalg.svd(sub[:40000] - mu, full_matrices=False)
            c["pca_mean"], c["pca_components"] = mu, vt[: self.pca_dims]
        self.index(data)
        k = self.n_clusters
        cl = self.cluster[data.rows]
        cr = defaultdict(list)
        for j in np.where(train)[0]:
            cr[int(cl[j])].append(data.pct[j])
        c["cluster_rate"] = [round((sum(cr[j]) + 0.5 * TE_SMOOTH) / (len(cr[j]) + TE_SMOOTH), 5) for j in range(k)]
        return self

    def index(self, data: PaperData):
        """Cluster of every corpus doc + per (field, cluster) daily prefix counts."""
        k = self.n_clusters
        self.cluster = np.argmax(data.emb @ self.c["centroids"].T, axis=1)
        self.prefix = {}
        for f in FIELDS:
            m = data.fmask[f]
            cnt = np.zeros((k + 1, data.n_days + 1))
            np.add.at(cnt, (self.cluster[m], data.day[m] + 1), 1)
            cnt[k] = cnt[:k].sum(axis=0)
            self.prefix[f] = np.cumsum(cnt, axis=1)  # prefix[f][k, t] = docs with day < t
        return self

    @classmethod
    def from_spec(cls, spec: dict) -> "Featurizer":
        """Featurizer with the fitted constants of a features.json (as the Go ranker reads them);
        call index(data) before transform."""
        c = spec["constants"]
        pcs = c.get("pca_components") or []
        fz = cls(pca_dims=len(pcs), n_clusters=len(c["centroids"]))
        fz.c = {"hn_scale": c["hn_scale"], "hn_comments_scale": c["hn_comments_scale"], "hf_scale": c["hf_scale"],
                "cat_rate": c["cat_rate"], "cluster_rate": c["cluster_rate"],
                "centroids": np.array(c["centroids"], dtype=np.float32)}
        if pcs:
            fz.c["pca_mean"] = np.array(c["pca_mean"], dtype=np.float32)
            fz.c["pca_components"] = np.array(pcs, dtype=np.float32)
        return fz

    def transform(self, data: PaperData) -> np.ndarray:
        c, r = self.c, data.raw
        cols = {
            "hn_points": np.log1p(r["hn_points"]) / math.log1p(c["hn_scale"]),
            "hn_comments": np.log1p(r["hn_comments"]) / math.log1p(c["hn_comments_scale"]),
            "hf_upvotes": np.log1p(r["hf_upvotes"]) / math.log1p(c["hf_scale"]),
            "cat_rate": np.array([c["cat_rate"].get(cs[0], 0.5) for cs in data.cats]),
            "novelty": data.novelty,
        }
        for k in ("cross_sources", "has_code", "n_categories", "n_fields", "field_id", "license_code",
                  "title_words", "abstract_words", "title_colon", "abstract_numbers"):
            cols[k] = r[k]
        cl = self.cluster[data.rows]
        cols["cluster_rate"] = np.array([c["cluster_rate"][j] for j in cl])
        tg, ts = np.zeros(len(cl)), np.zeros(len(cl))
        K = self.n_clusters
        for j, (f, row) in enumerate(zip(data.pfield, data.rows)):
            d, P = int(data.day[row]), self.prefix[f]
            a, b, e = max(d - GROWTH_BASE, 0), max(d - GROWTH_RECENT, 0), d
            n30, nold = P[cl[j], e] - P[cl[j], b], P[cl[j], b] - P[cl[j], a]
            N30, Nold = P[K, e] - P[K, b], P[K, b] - P[K, a]
            tg[j] = math.log((n30 + 1) / (nold / 2 + 1)) - math.log((N30 + 1) / (Nold / 2 + 1))
            ts[j] = math.log((n30 + 1) / (N30 + 1))
        cols["topic_growth"], cols["topic_share"] = tg, ts
        X = [cols[n] for n, _ in FEATURES]
        if self.pca_dims:
            pcs = (data.emb[data.rows] - c["pca_mean"]) @ c["pca_components"].T
            X += [pcs[:, i] for i in range(self.pca_dims)]
        return np.column_stack(X).astype(np.float64)

    def spec(self, encoder: str) -> dict:
        c = self.c
        return {
            "version": 1,
            "encoder": encoder,
            "doc_text": "title + '. ' + abstract, model2vec mean pooling, L2-normalised",
            "observation_window_days": OBS_DAYS,
            "age_normalisation": "signals observed at age a < 7 d are divided by min(1, a / T) with T_hn=1 d, T_hf=2 d "
                                 "(prior, not fitted: no public signal history); a >= 7 d uses the value at 7 d",
            "features": [{"name": n, "definition": d} for n, d in FEATURES]
                        + [{"name": "emb_pc%d" % (i + 1), "definition": "(doc - pca_mean) . pca_components[%d]" % i}
                           for i in range(self.pca_dims)],
            "missing": "NaN (LightGBM missing value)",
            "constants": {
                "hn_scale": c["hn_scale"], "hn_comments_scale": c["hn_comments_scale"], "hf_scale": c["hf_scale"],
                "fields": FIELDS, "license_codes": LICENSE_CODES, "license_other": 6,
                "novelty_window_days": NOVELTY_DAYS, "growth_recent_days": GROWTH_RECENT,
                "growth_base_days": GROWTH_BASE, "cat_rate": c["cat_rate"], "cat_rate_default": 0.5,
                "cluster_rate": c["cluster_rate"],
                "centroids": [[round(float(x), 6) for x in row] for row in c["centroids"]],
                **({"pca_mean": [round(float(x), 6) for x in c["pca_mean"]],
                    "pca_components": [[round(float(x), 6) for x in row] for row in c["pca_components"]]}
                   if self.pca_dims else {}),
            },
            "label": {
                "target": "OpenAlex citations in the first ~12 months: counts_by_year[y] + counts_by_year[y+1]*(m-1)/12",
                "percentile": "mid-rank percentile within (primary field, v1 month)",
                "grade_edges": GRADE_EDGES,
                "gain": "2^grade - 1",
            },
            "rss_categories": {"ai": sorted(RSS_AI), "math": "math.*, math-ph", "physics": list(RSS_PHYS_PREFIX)},
        }


def save_json(path: str, obj) -> None:
    with open(path, "w") as f:
        json.dump(obj, f, indent=1, sort_keys=False)
        f.write("\n")
