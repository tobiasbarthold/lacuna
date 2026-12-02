"""Threshold calibration for the linking spaces (docs/embeddings.md §4): potion-science-32M (Go,
local runs) vs SPECTER2 (hybrid: kNN from pipeline/embed/specter_link.py on the Actions runner).

Inputs (all cached by eval.py and paper2problem.py, no model is loaded here):
  data/emb_<enc>_{pp,prob}_{q,d}.npy   eval sets (a) paper->paper, (b) problem->paper
  data/emb_<enc>_p2p.npz               paper -> all 1,603 formal-conjectures problems

Reports, with 95 % bootstrap CIs (2,000 resamples of queries / papers / problems, seeded):
  1. recall@10 / MRR on (a) and (b), paired difference SPECTER2 - potion
  2. paper -> problem ("addresses" = best problem >= t, "mentions" = top-5 >= t): share of papers
     linked, share of edges that go to a problem citing the paper (precision lower bound: related
     but uncited problems count as false), share of the true top-5 hits kept
  3. random (problem, paper) pairs >= t and the expected spurious problems per paper in 65k
  4. problem <-> problem: recall@5 of problems citing a common paper (potion, SPECTER2 and the
     ensemble z_potion + z_specter2 with global normalisation constants); mutual top-5 >= t in the
     pool; precision lower bound = share of edges between two problems that cite a common paper
     (among edges whose ends both cite papers)

  ../.venv/bin/python calibrate.py
"""
import json
import os

import numpy as np

from common import DATA
import eval as E

ENCS = ("potion-science-32M", "specter2")
GRID = {
    "potion-science-32M": (0.65, 0.70, 0.75, 0.80),
    "specter2": (0.92, 0.925, 0.93, 0.935, 0.94, 0.945, 0.95),
}
B = 2000
N_PROBLEMS = 65000


def ci(stat, n, rng, fn):
    """mean of fn over index resamples: (point, lo, hi)."""
    idx = rng.integers(0, n, size=(B, n))
    vals = np.array([fn(i) for i in idx])
    vals = vals[~np.isnan(vals)]
    return stat, np.percentile(vals, 2.5), np.percentile(vals, 97.5)


def fmt(t):
    return "%.3f [%.3f, %.3f]" % t


def retrieval():
    print("## 1. retrieval (eval sets)")
    for s in ("pp", "prob"):
        queries, ids, _ = E.load_set(s)
        di = {d: i for i, d in enumerate(ids)}
        rng = np.random.default_rng(7)
        idx = rng.integers(0, len(queries), size=(B, len(queries)))
        rec = {}
        for enc in ENCS:
            Q = np.load(os.path.join(DATA, "emb_%s_%s_q.npy" % (enc, s))).astype(np.float32)
            D = np.load(os.path.join(DATA, "emb_%s_%s_d.npy" % (enc, s))).astype(np.float32)
            r, rr, _, _ = E.per_query(Q, D, queries, di)
            rec[enc] = r
            print("%-4s %-20s recall@10 %s  MRR %s" % (s, enc, fmt(E.boot(r, idx)), fmt(E.boot(rr, idx))))
        print("%-4s Δ recall@10 specter2 - potion %s" % (s, fmt(E.boot(rec["specter2"] - rec["potion-science-32M"], idx))))


def p2p_data(enc):
    z = np.load(os.path.join(DATA, "emb_%s_p2p.npz" % enc))
    d = json.load(open(os.path.join(DATA, "eval_prob.json")))
    pids, papers = list(z["pids"]), list(z["papers"])
    pidx = {p: i for i, p in enumerate(pids)}
    citing = {}
    for q in d["queries"]:
        for r in q["rel"]:
            citing.setdefault(r, set()).add(pidx[q["qid"]])
    return z["P"].astype(np.float32), z["X"].astype(np.float32), pids, papers, citing, d


def paper_to_problem():
    print("\n## 2. paper -> problem (526 cited papers -> 1,603 formal-conjectures problems)")
    for enc in ENCS:
        P, X, pids, papers, citing, _ = p2p_data(enc)
        S = X @ P.T
        order = np.argsort(-S, axis=1, kind="stable")[:, :5]
        sc = np.take_along_axis(S, order, axis=1)
        true = np.array([[j in citing[p] for j in order[i]] for i, p in enumerate(papers)])
        n_rel5 = np.array([min(5, len(citing[p])) for p in papers])
        rng = np.random.default_rng(11)
        r5 = true.sum(axis=1) / n_rel5
        print("%s: recall@5 %s" % (enc, fmt(ci(r5.mean(), len(papers), rng, lambda i: r5[i].mean()))))
        for t in GRID[enc]:
            top1 = sc[:, 0] >= t
            t1 = true[:, 0]

            def prec1(i):
                m = top1[i]
                return t1[i][m].mean() if m.any() else np.nan
            m5 = sc >= t

            def prec5(i):
                m = m5[i]
                return true[i][m].mean() if m.any() else np.nan
            kept = true[m5].sum() / max(1, true.sum())
            print("  t=%.3f addresses: %4.1f%% of papers, citing %s | mentions: %.2f/paper, citing %s, keeps %.0f%% of true top-5 hits" % (
                t, 100 * top1.mean(), fmt(ci(prec1(np.arange(len(papers))), len(papers), rng, prec1)),
                m5.sum(axis=1).mean(), fmt(ci(prec5(np.arange(len(papers))), len(papers), rng, prec5)), 100 * kept))


def random_pairs():
    print("\n## 3. random (problem, paper) pairs >= t (eval set b, %d problems per paper)" % N_PROBLEMS)
    queries, ids, _ = E.load_set("prob")
    di = {d: i for i, d in enumerate(ids)}
    for enc in ENCS:
        Q = np.load(os.path.join(DATA, "emb_%s_prob_q.npy" % enc)).astype(np.float32)
        D = np.load(os.path.join(DATA, "emb_%s_prob_d.npy" % enc)).astype(np.float32)
        S = Q @ D.T
        mask = np.ones_like(S, bool)
        pos = []
        for i, q in enumerate(queries):
            r = [di[x] for x in q["rel"]]
            pos.extend(S[i, r])
            mask[i, r] = False
        pos, neg = np.array(pos), S[mask]
        for t in GRID[enc]:
            print("  %-20s t=%.3f true pairs kept %.3f, random pairs %.2e -> %.0f spurious problems per paper" % (
                enc, t, (pos >= t).mean(), (neg >= t).mean(), (neg >= t).mean() * N_PROBLEMS))


def norm_consts():
    """Global (mean, std) of random (problem, paper) cosines per space (eval set b) – the
    affine normalisation of the related ensemble (pipeline/embed/specter_link.py ENSEMBLE)."""
    queries, ids, _ = E.load_set("prob")
    out = {}
    for enc in ENCS:
        Q = np.load(os.path.join(DATA, "emb_%s_prob_q.npy" % enc)).astype(np.float32)
        D = np.load(os.path.join(DATA, "emb_%s_prob_d.npy" % enc)).astype(np.float32)
        S = Q @ D.T
        out[enc] = (float(S.mean()), float(S.std()))
    return out


def problem_problem():
    print("\n## 4. problem <-> problem (1,603 formal-conjectures problems; truth: two problems citing a common paper)")
    consts = norm_consts()
    print("normalisation (mean, std of random pairs): " + ", ".join("%s %.4f %.4f" % (k, *v) for k, v in consts.items()))
    data = {e: p2p_data(e) for e in ENCS}
    _, _, pids, _, _, d = data["specter2"]
    refs = {pids.index(q["qid"]): set(q["rel"]) for q in d["queries"]}
    lab = sorted(refs)
    partners = {i: {j for j in lab if j != i and refs[i] & refs[j]} for i in lab}
    qs = [i for i in lab if partners[i]]
    sims = {}
    for enc in ENCS:
        P = data[enc][0]
        sims[enc] = P @ P.T
    mu_p, sd_p = consts["potion-science-32M"]
    mu_s, sd_s = consts["specter2"]
    sims["ensemble"] = (sims["potion-science-32M"] - mu_p) / sd_p + (sims["specter2"] - mu_s) / sd_s
    for S in sims.values():
        np.fill_diagonal(S, -1e9)
    rng = np.random.default_rng(5)
    idx = rng.integers(0, len(qs), size=(B, len(qs)))
    rec = {}
    for name, S in sims.items():
        r = []
        for i in qs:
            top = set(np.argsort(-S[i], kind="stable")[:5].tolist())
            r.append(len(top & partners[i]) / min(5, len(partners[i])))
        rec[name] = np.array(r)
        print("  %-20s recall@5 of co-citing problems (%d problems) %s" % (name, len(qs), fmt(E.boot(rec[name], idx))))
    for name in ("specter2", "ensemble"):
        print("  Δ %s - potion %s" % (name, fmt(E.boot(rec[name] - rec["potion-science-32M"], idx))))
    grid = {"potion-science-32M": (0.65, 0.70, 0.75), "specter2": (0.925, 0.95), "ensemble": (4.0, 5.0, 5.5, 6.0, 6.5, 7.0)}
    iu = np.triu_indices(len(pids), 1)
    for name, S in sims.items():
        order = np.argsort(-S, axis=1, kind="stable")[:, :5]
        allp = S[iu]
        for t in grid[name]:
            top = [set(j for j in order[i] if S[i, j] >= t) for i in range(len(pids))]
            edges = sorted({(min(i, j), max(i, j)) for i in range(len(pids)) for j in top[i] if i in top[j]})
            lab_e = np.array([(i in refs and j in refs) for i, j in edges], bool)
            good = np.array([bool(refs.get(i, set()) & refs.get(j, set())) for i, j in edges], bool)
            e = np.flatnonzero(lab_e)
            g = good[e]
            print("  %-20s t=%-5g %5d mutual top-5 edges (%.2f per problem), %3d between citing problems, sharing a cited paper %s; all pairs >= t %.2e" % (
                name, t, len(edges), 2 * len(edges) / len(pids), len(e), fmt(ci(g.mean(), len(e), rng, lambda i: g[i].mean())), (allp >= t).mean()))


if __name__ == "__main__":
    retrieval()
    paper_to_problem()
    random_pairs()
    problem_problem()
