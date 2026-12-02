"""Decision-model ("Jev-like") features: benchmark as extra ranking features.

Typed questions per paper (title + abstract as the state):
  novelty       score 0..10  How novel is the main contribution compared with prior work?
  concrete      noul         The paper reports a concrete new result (proved theorem, measurement,
                             benchmark improvement), not only a survey, position or proposal.
  open_problem  noul         The paper addresses a well-known open problem or long-standing challenge.
  significance  score 0..10  How significant will this paper likely be for its field?
Answer probabilities are read from the next-token distribution over the option letters
(OneJev's onejev-labels-v2 prompt: system turn, <state> block, question, lettered options,
"Answer with one letter"; chat template with thinking off; temperature 1), served by a local
Ollama (raw prompt, logprobs/top_logprobs). Features: expected level for scores, P(yes) for nouls.

Protocol (no test tuning): the stacker (LightGBM lambdarank, 4 leaves) combining the base
LightGBM score with the decision features is fit on the validation period (late 2023, top-12
of every validation query by the base model); test = 2024, the top-10 of every query in every 4th ISO week (40 queries)
re-ranked, NDCG@50 over the full query list, paired bootstrap vs. the base model.

  python decision.py --model onejev4b --gguf PATH --template PATH   (Ollama must be running)
"""
from __future__ import annotations

import argparse
import glob
import gzip
import json
import math
import os
import time
import urllib.request

import numpy as np

from common import DATA, ROOT

OLLAMA = os.environ.get("OLLAMA_HOST", "http://127.0.0.1:11434")
LLAMA = os.environ.get("LLAMA_SERVER", "http://127.0.0.1:8091")
SYSTEM = ("Apply the question to the state. Choose exactly one of the listed options. "
          "Respond with only its uppercase letter, with no explanation or reasoning.")
LETTERS = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
LEVELS = ["not at all", "", "", "", "", "moderately", "", "", "", "", "extremely"]
QUESTIONS = {
    "novelty": ("score", "How novel is the paper's main contribution compared with prior work? "
                         "(0 = incremental or known, 10 = entirely new idea or direction)"),
    "concrete": ("noul", "The paper reports a concrete new result (a proved theorem, a measurement, or a "
                         "benchmark improvement), not only a survey, position or proposal."),
    "open_problem": ("noul", "The paper addresses a well-known open problem or long-standing challenge of its field."),
    "significance": ("score", "How significant will this paper likely be for its field? "
                              "(0 = negligible, 10 = landmark paper)"),
}


def question_suffix(kind: str, text: str):
    if kind == "noul":
        opts = [("yes", "the statement is true / the answer is yes"), ("no", "the statement is false / the answer is no")]
        header = "Question: " + text
    else:
        opts = [("level %d" % i, LEVELS[i]) for i in range(11)]
        header = "Rate the state: " + text
    lines = ["%s. %s: %s" % (LETTERS[i], n, d) if d else "%s. %s" % (LETTERS[i], n) for i, (n, d) in enumerate(opts)]
    letters = [LETTERS[i] for i in range(len(opts))]
    return "%s\n\nOptions:\n%s\n\nAnswer with one letter: %s." % (header, "\n".join(lines), ", ".join(letters)), letters


def render(template: str, title: str, abstract: str, suffix: str) -> str:
    import jinja2
    env = jinja2.Environment(extensions=["jinja2.ext.loopcontrols"], trim_blocks=False, lstrip_blocks=False)

    def raise_exception(msg):
        raise ValueError(msg)
    env.globals["raise_exception"] = raise_exception
    words = abstract.split()
    state = "Title: %s\nAbstract: %s" % (title, " ".join(words[:300]))
    msgs = [{"role": "system", "content": SYSTEM},
            {"role": "user", "content": "<state>\n%s\n</state>\n\n%s" % (state, suffix)}]
    return env.from_string(template).render(messages=msgs, add_generation_prompt=True, enable_thinking=False,
                                            bos_token="", eos_token="")


def ask(model: str, prompt: str, letters, options: dict):
    """Next-token log-probabilities over the option letters. Backends: llama.cpp llama-server
    (/completion, n_probs; default) or Ollama (/api/generate with logprobs) when model != "llama"."""
    if model == "llama":
        url, body = LLAMA + "/completion", {"prompt": prompt, "n_predict": 1, "n_probs": 40, "temperature": 0,
                                            "cache_prompt": True}
    else:
        url, body = OLLAMA + "/api/generate", {"model": model, "prompt": prompt, "raw": True, "stream": False,
                                               "logprobs": True, "top_logprobs": 20,
                                               "options": dict({"num_predict": 1, "temperature": 0, "num_ctx": 2048},
                                                               **options)}
    req = urllib.request.Request(url, data=json.dumps(body).encode(), headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=600) as r:
        out = json.loads(r.read())
    if model == "llama":
        tops = out["completion_probabilities"][0]["top_logprobs"]
        n_prompt = out.get("tokens_evaluated", 0)
    else:
        tops = out["logprobs"][0]["top_logprobs"]
        n_prompt = out.get("prompt_eval_count", 0)
    lp = {}
    for t in tops:
        k = t["token"].strip()
        if k in letters and k not in lp:
            lp[k] = t["logprob"]
    floor = min(t["logprob"] for t in tops) - 1.0
    z = np.array([lp.get(L, floor) for L in letters])
    p = np.exp(z - z.max())
    return p / p.sum(), n_prompt


def features_for(model, template, title, abstract, options):
    feats, tokens = {}, 0
    for qid, (kind, text) in QUESTIONS.items():
        suffix, letters = question_suffix(kind, text)
        p, n = ask(model, render(template, title, abstract, suffix), letters, options)
        tokens += n
        feats[qid] = float(p[0]) if kind == "noul" else float((p * np.arange(len(p))).sum())
    return feats, tokens


# llama.cpp /v1/systemone accepts 2..10 score levels: 0..9, rescaled to 0..10 below
SYSTEMONE_LEVELS = ["level %d%s" % (i, {0: ": not at all", 5: ": moderately", 9: ": extremely"}.get(i, "")) for i in range(10)]


def ask_systemone(title: str, abstract: str):
    """All questions in one /v1/systemone call (llama.cpp native decision models, e.g. Kev)."""
    words = abstract.split()
    qs = {}
    for qid, (kind, text) in QUESTIONS.items():
        qs[qid] = {"type": kind, "instructions": text}
        if kind == "score":
            qs[qid]["criteria"] = SYSTEMONE_LEVELS
    body = {"state": "Title: %s\nAbstract: %s" % (title, " ".join(words[:300])), "questions": qs}
    req = urllib.request.Request(LLAMA + "/v1/systemone", data=json.dumps(body).encode(),
                                 headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=600) as r:
        out = json.loads(r.read())
    feats = {}
    for qid, (kind, _) in QUESTIONS.items():
        a = out["answers"][qid]
        probs = a.get("probabilities") or {}
        if kind == "noul":
            v = a.get("noul")
            feats[qid] = float(v if isinstance(v, (int, float)) else probs.get("true", probs.get("yes", 0.0)))
        else:
            v = a.get("score")
            if not isinstance(v, (int, float)):
                v = sum(p * int(k) for k, p in probs.items())
            feats[qid] = float(v) * 10.0 / 9.0
    return feats, (out.get("usage") or {}).get("input_tokens", 0)


def run_items(model, template, items, out_path, options=None):
    """items: list of (arxiv_id, title, abstract); appends to out_path (jsonl, resumable)."""
    done = set()
    if os.path.exists(out_path):
        with open(out_path) as f:
            done = {json.loads(line)["arxiv_id"] for line in f if line.strip()}
    t0, n = time.time(), 0
    with open(out_path, "a") as f:
        for aid, title, abstract in items:
            if aid in done:
                continue
            s = time.time()
            if model == "systemone":
                feats, tokens = ask_systemone(title, abstract)
            else:
                feats, tokens = features_for(model, template, title, abstract, options or {})
            f.write(json.dumps({"arxiv_id": aid, **feats, "tokens": tokens, "seconds": round(time.time() - s, 3)}) + "\n")
            f.flush()
            n += 1
            if n % 100 == 0:
                print("%d items, %.2f s/item" % (n, (time.time() - t0) / n), flush=True)


VAL_TOP, TEST_TOP = 12, 10
DEC_FEATS = ["novelty", "concrete", "open_problem", "significance"]


def prepare(out_path):
    """Benchmark items: top-VAL_TOP of every validation query and top-TEST_TOP of every test query
    by the base LightGBM model (data/base_scores.json written by backtest.py)."""
    import pyarrow.parquet as pq
    base = json.load(open(os.path.join(DATA, "base_scores.json")))
    by_q = {}
    for aid, r in base.items():
        by_q.setdefault(r["query"] + "|" + r["split"], []).append((r["score"], aid))
    want = {}
    for q, lst in by_q.items():
        if q.endswith("|test") and int(q.split("|")[1][-2:]) % 4:
            continue  # test: every 4th ISO week (40 of 159 queries) to bound local LLM time
        top = VAL_TOP if q.endswith("|val") else TEST_TOP
        for _, aid in sorted(lst, reverse=True)[:top]:
            want[aid] = q.endswith("|val")
    t = pq.read_table(os.path.join(DATA, "arxiv_corpus.parquet"), columns=["id", "title", "abstract"])
    rows = [{"arxiv_id": i, "title": ti, "abstract": ab, "val": want[i]}
            for i, ti, ab in zip(t.column("id").to_pylist(), t.column("title").to_pylist(),
                                 t.column("abstract").to_pylist()) if i in want]
    rows.sort(key=lambda r: (not r["val"], r["arxiv_id"]))  # validation items first
    with open(out_path, "w") as f:
        for r in rows:
            f.write(json.dumps(r) + "\n")
    print("items: %d (val %d)" % (len(rows), sum(r["val"] for r in rows)))


def evaluate(feat_path, n_boot=2000):
    """Stacker fit on validation items, applied to the test top-K; NDCG@50 over full test queries."""
    import lightgbm as lgb
    from metrics import bootstrap, per_query_ndcg, strip_boot
    base = json.load(open(os.path.join(DATA, "base_scores.json")))
    dec = {}
    for path in sorted(glob.glob(feat_path)):  # one file, or a glob over the per-shard files
        for line in open(path):
            if line.strip():
                r = json.loads(line)
                dec[r["arxiv_id"]] = r
    secs = [r["seconds"] for r in dec.values()]
    def rows(split):
        ids = [a for a, r in base.items() if r["split"] == split]
        return ids, np.array([base[a]["score"] for a in ids]), np.array([base[a]["grade"] for a in ids]), \
            [base[a]["query"] for a in ids]
    # validation: items with decision features, grouped by query
    vid, vs, vg, vq = rows("val")
    keep = [j for j, a in enumerate(vid) if a in dec]
    order = sorted(keep, key=lambda j: vq[j])
    Xv = np.array([[vs[j]] + [dec[vid[j]][f] for f in DEC_FEATS] for j in order])
    yv = vg[order]
    groups = [sum(1 for j in order if vq[j] == q) for q in sorted(set(vq[j] for j in order))]
    params = {"objective": "lambdarank", "num_leaves": 4, "min_data_in_leaf": 20, "learning_rate": 0.05,
              "verbose": -1, "seed": 1, "deterministic": True, "num_threads": 2, "eval_at": [50]}
    stack = lgb.train(params, lgb.Dataset(Xv, yv, group=groups), num_boost_round=150)
    # linear alternative chosen on validation: base_z + w * mean of standardised decision features
    mu = Xv[:, 1:].mean(axis=0)
    sd = Xv[:, 1:].std(axis=0) + 1e-9
    bz = (Xv[:, 0] - Xv[:, 0].mean()) / (Xv[:, 0].std() + 1e-9)
    qv = [vq[j] for j in order]
    best_w, best_v = 0.0, -1.0
    for w in [0, 0.1, 0.2, 0.3, 0.5, 0.75, 1.0, 1.5, 2.0]:
        sc = bz + w * ((Xv[:, 1:] - mu) / sd).mean(axis=1)
        v = float(np.mean(list(per_query_ndcg(sc, yv, qv).values())))
        if v > best_v:
            best_w, best_v = w, v
    stack_val = float(np.mean(list(per_query_ndcg(stack.predict(Xv), yv, qv).values())))
    base_val = float(np.mean(list(per_query_ndcg(Xv[:, 0], yv, qv).values())))
    use_linear = best_v >= stack_val
    # test: re-rank the top-K of every query, keep the rest in base order
    tid, ts, tg, tq = rows("test")
    final = ts.copy()
    by_q = {}
    for j, q in enumerate(tq):
        by_q.setdefault(q, []).append(j)
    bmu, bsd = Xv[:, 0].mean(), Xv[:, 0].std() + 1e-9
    for q, js in by_q.items():
        if int(q.split("|")[1][-2:]) % 4:
            continue
        top = sorted(js, key=lambda j: -ts[j])[:TEST_TOP]
        top = [j for j in top if tid[j] in dec]
        if not top:
            continue
        X = np.array([[ts[j]] + [dec[tid[j]][f] for f in DEC_FEATS] for j in top])
        if use_linear:
            s = (X[:, 0] - bmu) / bsd + best_w * ((X[:, 1:] - mu) / sd).mean(axis=1)
        else:
            s = stack.predict(X)
        # place the re-ranked block above every other item of the query
        hi = ts[js].max() + 1.0
        rank = np.argsort(np.argsort(-s))
        for k, j in enumerate(top):
            final[j] = hi + (len(top) - rank[k])
    sel = [j for j, q in enumerate(tq) if int(q.split("|")[1][-2:]) % 4 == 0]
    per = {"base": per_query_ndcg(ts[sel], tg[sel], [tq[j] for j in sel]),
           "with_decision": per_query_ndcg(final[sel], tg[sel], [tq[j] for j in sel])}
    res = bootstrap(per, n=n_boot)
    diff = res["with_decision"]["_boot"] - res["base"]["_boot"]
    out = {"items": len(dec), "seconds_per_item_mean": round(float(np.mean(secs)), 3),
           "seconds_per_item_median": round(float(np.median(secs)), 3),
           "seconds_per_item_p90": round(float(np.percentile(secs, 90)), 3),
           "tokens_per_item_mean": round(float(np.mean([r["tokens"] for r in dec.values()])), 1),
           "validation": {"base": round(base_val, 4), "lgb_stacker": round(stack_val, 4),
                          "linear": round(best_v, 4), "linear_w": best_w, "chosen": "linear" if use_linear else "lgb"},
           "test": strip_boot(res), "test_diff_ci95": [round(float(np.percentile(diff, 2.5)), 4),
                                                       round(float(np.percentile(diff, 97.5)), 4)],
           "test_diff_mean": round(float(diff.mean()), 4)}
    corr = {f: round(float(np.corrcoef([dec[a][f] for a in vid if a in dec],
                                       [base[a]["grade"] for a in vid if a in dec])[0, 1]), 3) for f in DEC_FEATS}
    out["val_corr_with_grade"] = corr
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("cmd", choices=["prepare", "run", "evaluate"])
    ap.add_argument("--model", default="llama")
    ap.add_argument("--template", default="")
    ap.add_argument("--items", default=os.path.join(DATA, "decision_items.jsonl"))
    ap.add_argument("--out", default="")
    ap.add_argument("--cpu", action="store_true", help="num_gpu 0, num_thread 4 (Actions-runner proxy)")
    ap.add_argument("--limit", type=int, default=0)
    ap.add_argument("--shard", default="", help="i/n: process only items i, i+n, i+2n, ... (Actions matrix)")
    a = ap.parse_args()
    if a.cmd == "prepare":
        return prepare(a.items)
    if a.cmd == "evaluate":
        res = evaluate(a.out)
        print(json.dumps(res, indent=1))
        return
    template = open(a.template).read() if a.template else ""
    opener = gzip.open if a.items.endswith(".gz") else open
    with opener(a.items, "rt") as f:
        items = [json.loads(line) for line in f if line.strip()]
    if a.shard:  # "i/n": every n-th item starting at i (balances validation and test items per shard)
        i, n = (int(x) for x in a.shard.split("/"))
        items = items[i::n]
    if a.limit:
        items = items[: a.limit]
    opts = {"num_gpu": 0, "num_thread": 4} if a.cpu else {}
    run_items(a.model, template, [(x["arxiv_id"], x["title"], x["abstract"]) for x in items], a.out, opts)


if __name__ == "__main__":
    main()
