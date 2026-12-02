"""Training distributions of the corpus-dependent paper features (review I3).

novelty, topic_growth and topic_share look at the papers of the 90 days before a paper. This script
computes them exactly as in training (features.PaperData + Featurizer.from_spec on the shipped
features.json, corpus = data/arxiv_corpus.parquet) for the labelled 2022-2024 papers and writes

- results/corpus_feature_stats.json: quantiles per field (training side of docs/ranking.md §10),
  corpus papers per field in a 90-day window, and
- ../internal/rank/model/corpus_fallback.json: per-field medians, which Go uses when a paper's
  90-day corpus window is not covered (no corpus.db yet) instead of biased values.

  python corpus_stats.py
"""
from __future__ import annotations

import json
import os

import numpy as np

from common import DATA, FIELDS
from features import Featurizer, load_paper_data

HERE = os.path.dirname(os.path.abspath(__file__))
SPEC = os.path.join(HERE, "..", "internal", "rank", "model", "features.json")
QS = [0.05, 0.25, 0.5, 0.75, 0.95]
CORPUS_FEATURES = ["novelty", "topic_growth", "topic_share", "cluster_rate"]


def main():
    spec = json.load(open(SPEC))
    data = load_paper_data(spec["encoder"])
    fz = Featurizer.from_spec(spec).index(data)
    x = fz.transform(data)
    names = [f["name"] for f in spec["features"]]
    out = {"source": "training sample 2022-2024 (pipeline/features.py, shipped features.json)", "quantiles": QS,
           "fields": {}}
    fallback = {"note": "per-field training medians of the corpus-dependent features (pipeline/corpus_stats.py)",
                "fields": {}}
    pf = np.array(data.pfield)
    for f in FIELDS:
        m = pf == f
        st = {"papers": int(m.sum())}
        med = {}
        for n in CORPUS_FEATURES:
            v = x[m, names.index(n)]
            v = v[~np.isnan(v)]
            st[n] = [round(float(q), 4) for q in np.quantile(v, QS)]
            med[n] = round(float(np.median(v)), 6)
        # corpus density: papers of the field in a 90-day window (mean over 2022-2024 windows)
        days = data.day[data.fmask[f]]
        lo, hi = int(days.min()) + 120, int(days.max())
        counts = [int(((days >= d - 90) & (days < d)).sum()) for d in range(lo, hi, 30)]
        st["corpus_per_90d"] = int(np.mean(counts))
        out["fields"][f] = st
        fallback["fields"][f] = med
    os.makedirs(os.path.join(HERE, "results"), exist_ok=True)
    with open(os.path.join(HERE, "results", "corpus_feature_stats.json"), "w") as fh:
        json.dump(out, fh, indent=1)
    with open(os.path.join(HERE, "..", "internal", "rank", "model", "corpus_fallback.json"), "w") as fh:
        json.dump(fallback, fh, indent=1)
    print(json.dumps(out, indent=1))


if __name__ == "__main__":
    main()
