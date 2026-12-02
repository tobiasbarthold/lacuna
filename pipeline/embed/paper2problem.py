"""Paper -> problem retrieval (the direction lacuna link runs): each cited paper of the
problem-paper set queries a pool of ALL formal-conjectures research problems (every file's
first research statement, ~same text recipe as fetch_eval.py); relevant = problems citing it.
Reports recall@5 and, for top-5 hits, the share that are citing problems per cosine band
(a lower bound on precision: uncited but related problems count as false).

  .venv/bin/python paper2problem.py [encoder]
"""
import json
import os
import re
import sys
import tarfile

import numpy as np

from common import DATA
import eval as E

ENC = sys.argv[1] if len(sys.argv) > 1 else "potion-science-32M"


def all_fc():
    out = {}
    with tarfile.open(os.path.join(DATA, "formal-conjectures.tar.gz")) as tf:
        for m in tf.getmembers():
            if not m.isfile() or not m.name.endswith(".lean") or "/FormalConjectures/" not in m.name:
                continue
            if "/Util/" in m.name or "/ForMathlib/" in m.name:
                continue
            src = tf.extractfile(m).read().decode("utf-8", "replace")
            mod = re.search(r"/-!(.*?)-/", src, re.S)
            hm = re.search(r"^\s*#\s+(.+)$", mod.group(1), re.M) if mod else None
            heading = hm.group(1).strip() if hm else ""
            for dm in re.finditer(r"/--((?:(?!-/).)*)-/\s*@\[([^\]]*)\]\s*(?:theorem|lemma)\s+(\S+)", src, re.S):
                if "research" in dm.group(2):
                    body = re.sub(r"\[([^\]]+)\]\([^)]+\)", r"\1", dm.group(1))
                    body = " ".join(body.replace("`", "").replace("**", "").split())
                    out["fc:" + dm.group(3)] = (heading or dm.group(3)) + ". " + body
                    break
    return out


d = json.load(open(os.path.join(DATA, "eval_prob.json")))
pool = all_fc()
for q in d["queries"]:
    pool[q["qid"]] = q["text"]
pids = sorted(pool)
citing = {}
for q in d["queries"]:
    for r in q["rel"]:
        citing.setdefault(r, set()).add(q["qid"])
papers = sorted(citing)
enc = E.ENCODERS[ENC]()
P = enc([pool[p] for p in pids])
X = enc([d["docs"][p] for p in papers])
S = X @ P.T
pidx = {p: i for i, p in enumerate(pids)}
rec5, top = [], []
for i, p in enumerate(papers):
    order = np.argsort(-S[i], kind="stable")[:5]
    rel = {pidx[c] for c in citing[p]}
    rec5.append(len(rel & set(order.tolist())) / min(5, len(rel)))
    for rank, j in enumerate(order):
        top.append((S[i, j], j in rel, rank))
top = np.array([(s, t, r) for s, t, r in top], dtype=float)
print("%s: %d papers -> pool of %d problems; recall@5 = %.3f" % (ENC, len(papers), len(pids), np.mean(rec5)))
print("cos band     top-5 hits  citing share (precision lower bound)  top-1 hits  citing share")
for lo, hi in ((0.0, 0.5), (0.5, 0.6), (0.6, 0.65), (0.65, 0.7), (0.7, 0.75), (0.75, 0.8), (0.8, 1.01)):
    m = (top[:, 0] >= lo) & (top[:, 0] < hi)
    m1 = m & (top[:, 2] == 0)
    print("[%.2f,%.2f)  %6d      %.3f                                  %6d      %.3f" % (
        lo, hi, m.sum(), top[m, 1].mean() if m.any() else 0, m1.sum(), top[m1, 1].mean() if m1.any() else 0))
for t in (0.5, 0.6, 0.65, 0.7, 0.75):
    m = top[:, 0] >= t
    print("t=%.2f: keeps %.1f%% of top-5 hits, %.1f%% of true top-5 hits, precision lb %.3f" % (
        t, 100 * m.mean(), 100 * top[m, 1].sum() / max(1, top[:, 1].sum()), top[m, 1].mean()))
