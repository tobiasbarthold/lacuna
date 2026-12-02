"""Threshold analysis for lacuna link (docs/embeddings.md §4), potion-science-32M vectors from eval.py.

For a cosine threshold t:
  recall(t)    = share of true (problem, cited paper) pairs with cos >= t
  neg_rate(t)  = share of (problem, random paper) pairs with cos >= t
  false/paper  = neg_rate(t) * 70,000 problems  (expected spurious problems per paper before top-k)
Paper<->paper (citation pairs) gives the same view for problem<->problem "related".
"""
import json
import os
import sys

import numpy as np

from common import DATA

ENC = sys.argv[1] if len(sys.argv) > 1 else "potion-science-32M"


def load(name):
    d = json.load(open(os.path.join(DATA, "eval_%s.json" % name)))
    ids = sorted(d["docs"])
    Q = np.load(os.path.join(DATA, "emb_%s_%s_q.npy" % (ENC, name))).astype(np.float32)
    D = np.load(os.path.join(DATA, "emb_%s_%s_d.npy" % (ENC, name))).astype(np.float32)
    return d["queries"], {k: i for i, k in enumerate(ids)}, Q, D


for name, n_other in (("prob", 70000), ("pp", 70000)):
    qs, idx, Q, D = load(name)
    S = Q @ D.T
    pos, rank1 = [], []
    neg_mask = np.ones_like(S, dtype=bool)
    for i, q in enumerate(qs):
        r = [idx[x] for x in q["rel"]]
        pos.extend(S[i, r])
        neg_mask[i, r] = False
    pos = np.array(pos)
    neg = S[neg_mask]
    print("== %s (%s): %d positive pairs, %d negative pairs" % (name, ENC, len(pos), len(neg)))
    print("positive cos percentiles 10/25/50/75/90:", np.round(np.percentile(pos, [10, 25, 50, 75, 90]), 3))
    print("negative cos percentiles 50/99/99.9/99.99:", np.round(np.percentile(neg, [50, 99, 99.9, 99.99]), 3))
    print("  t     recall  neg_rate     false/paper@70k  precision@1:%d" % 1000)
    for t in (0.45, 0.5, 0.55, 0.6, 0.65, 0.7, 0.75, 0.8, 0.85):
        rec = (pos >= t).mean()
        nr = (neg >= t).mean()
        # precision if 1 in 1000 (paper, problem) candidate pairs were truly linked
        prec = rec * 1e-3 / (rec * 1e-3 + nr * (1 - 1e-3)) if rec > 0 else 0
        print("  %.2f  %.3f   %.2e   %8.1f          %.3f" % (t, rec, nr, nr * n_other, prec))
