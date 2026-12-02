"""Embedding model comparison on the Lacuna linking tasks (docs/embeddings.md).

Encoders (query side / doc side may differ: "cross" rows embed queries with a static model and
docs with full SPECTER2, the only way a transformer doc encoder could serve Go-side queries):
  potion-science-32M   minishlab/potion-science-32M (model2vec, 256-d)
  potion-base-8M       minishlab/potion-base-8M (model2vec, 256-d)
  specter2-static      model2vec distill of allenai/specter2_base + proximity adapter, CLS pooling, PCA 256
  specter2-static-768  same without PCA (768-d, raw space of the teacher's CLS outputs)
  specter2             allenai/specter2_base + allenai/specter2 (proximity) adapter, CLS, max 512 tokens

Metrics per query: recall@10 = |relevant in top 10| / min(10, |relevant|), MRR = 1 / rank of the
first relevant doc. 95 % CIs: 2000 bootstrap resamples of queries (seeded); paired differences
against potion-science-32M use the same resamples.

  .venv/bin/python eval.py [--only "NAME|NAME"]
"""
from __future__ import annotations

import argparse
import json
import os
import sys

import numpy as np

from common import DATA, MODELS, REPO, fetch_hf

os.environ.setdefault("HF_HOME", os.path.join(MODELS, "hf"))

SETS = ["pp", "prob"]
SPECTER_REVISIONS = ("allenai/specter2_base", "allenai/specter2")


def l2(x):
    x = np.asarray(x, dtype=np.float32)
    return x / (np.linalg.norm(x, axis=1, keepdims=True) + 1e-12)


def m2v(path):
    from model2vec import StaticModel
    m = StaticModel.from_pretrained(path)
    return lambda texts: l2(m.encode(list(texts), batch_size=2048, show_progress_bar=False))


def potion(repo):
    local = os.path.join(REPO, "pipeline", "models", repo.replace("/", "__"))  # D1's copy, if present
    if not os.path.exists(os.path.join(local, "model.safetensors")):
        local = fetch_hf(repo, ["config.json", "model.safetensors", "tokenizer.json"])
    return m2v(local)


def specter_model():
    import adapters
    import torch
    from transformers import AutoModel, AutoTokenizer
    tok = AutoTokenizer.from_pretrained(SPECTER_REVISIONS[0])
    model = AutoModel.from_pretrained(SPECTER_REVISIONS[0])
    adapters.init(model)
    model.load_adapter(SPECTER_REVISIONS[1], source="hf", load_as="proximity", set_active=True)
    model.set_active_adapters("proximity")
    assert model.active_adapters is not None, "proximity adapter not active"
    model.eval()
    torch.set_num_threads(max(1, (os.cpu_count() or 2) - 2))
    return tok, model


def specter2_static(pca):
    path = os.path.join(MODELS, "specter2-static-%s" % (pca or "768"))
    if not os.path.exists(os.path.join(path, "model.safetensors")):
        from model2vec.distill import distill_from_model
        tok, model = specter_model()
        sm = distill_from_model(model, tok, pca_dims=pca, pooling="first", quantize_to="float32")
        sm.save_pretrained(path)
    return m2v(path)


def specter2_full():
    import torch
    tok, model = specter_model()
    dev = os.environ.get("LACUNA_TORCH_DEVICE", "cpu")  # MPS ran out of memory next to other jobs
    model.to(dev)

    def enc(texts):
        texts = list(texts)
        order = np.argsort([len(t) for t in texts])
        out = np.zeros((len(texts), 768), dtype=np.float32)
        with torch.no_grad():
            for b in range(0, len(texts), 32):
                idx = order[b:b + 32]
                x = tok([texts[i] for i in idx], padding=True, truncation=True, max_length=512, return_tensors="pt")
                x = {k: v.to(dev) for k, v in x.items()}
                out[idx] = model(**x).last_hidden_state[:, 0, :].float().cpu().numpy()
                if b % 3200 == 0:
                    print("  specter2 %d/%d" % (b, len(texts)), file=sys.stderr, flush=True)
        return l2(out)
    return enc


ENCODERS = {
    "potion-science-32M": lambda: potion("minishlab/potion-science-32M"),
    "potion-base-8M": lambda: potion("minishlab/potion-base-8M"),
    "specter2-static": lambda: specter2_static(256),
    "specter2-static-768": lambda: specter2_static(None),
    "specter2": specter2_full,
}
# (row name, query encoder, doc encoder)
ROWS = [
    ("potion-science-32M", "potion-science-32M", "potion-science-32M"),
    ("potion-base-8M", "potion-base-8M", "potion-base-8M"),
    ("specter2-static (256)", "specter2-static", "specter2-static"),
    ("specter2-static-768", "specter2-static-768", "specter2-static-768"),
    ("specter2 (full, upper bound)", "specter2", "specter2"),
    ("cross: static-768 query / specter2 docs", "specter2-static-768", "specter2"),
]


def load_set(name):
    with open(os.path.join(DATA, "eval_%s.json" % name)) as f:
        d = json.load(f)
    doc_ids = sorted(d["docs"])
    return d["queries"], doc_ids, [d["docs"][i] for i in doc_ids]


def embed_cached(enc_name, set_name, part, texts, get_enc):
    path = os.path.join(DATA, "emb_%s_%s_%s.npy" % (enc_name, set_name, part))
    if os.path.exists(path):
        return np.load(path).astype(np.float32)
    v = get_enc()(texts)
    np.save(path, v.astype(np.float32))  # float16 breaks near-degenerate spaces (static-768: cos 0.9965 +- 0.0015)
    return v


def per_query(Q, D, queries, doc_index):
    S = Q @ D.T
    rec, rr, pos_cos, neg_cos = [], [], [], []
    for qi, q in enumerate(queries):
        s = S[qi]
        rel = np.array([doc_index[r] for r in q["rel"]])
        order = np.argsort(-s, kind="stable")
        rank = np.empty(len(s), dtype=np.int64)
        rank[order] = np.arange(1, len(s) + 1)
        rr_ = rank[rel]
        rec.append(np.sum(rr_ <= 10) / min(10, len(rel)))
        rr.append(1.0 / rr_.min())
        pos_cos.extend(s[rel].tolist())
        mask = np.ones(len(s), bool)
        mask[rel] = False
        neg_cos.append(np.sort(s[mask])[::-1][:50])
    return np.array(rec), np.array(rr), np.array(pos_cos), np.array(neg_cos)


def boot(x, idx):
    m = x[idx].mean(axis=1)
    return x.mean(), np.percentile(m, 2.5), np.percentile(m, 97.5)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--only", default="", help="row names separated by |")
    args = ap.parse_args()
    rows = [r for r in ROWS if not args.only or r[0] in args.only.split("|")]
    encs = {}

    memo = {}

    def getter(n):
        # memoised per text: pp and prob share the 20k distractors
        def g():
            if n not in encs:
                raw = ENCODERS[n]()
                cache = memo.setdefault(n, {})

                def enc(texts):
                    todo = sorted({t for t in texts if t not in cache})
                    if todo:
                        for t, v in zip(todo, raw(todo)):
                            cache[t] = v
                    return np.stack([cache[t] for t in texts])
                encs[n] = enc
            return encs[n]
        return g

    report = {}
    for set_name in SETS:
        queries, doc_ids, doc_texts = load_set(set_name)
        doc_index = {d: i for i, d in enumerate(doc_ids)}
        rng = np.random.default_rng(7)
        idx = rng.integers(0, len(queries), size=(2000, len(queries)))
        base = None
        print("\n== %s: %d queries, %d docs" % (set_name, len(queries), len(doc_ids)))
        print("%-42s %-22s %-22s %s" % ("model", "recall@10 [95% CI]", "MRR [95% CI]", "d recall@10 vs potion-science"))
        for row, qe, de in rows:
            Q = embed_cached(qe, set_name, "q", [q["text"] for q in queries], getter(qe))
            D = embed_cached(de, set_name, "d", doc_texts, getter(de))
            rec, rr, pos, neg = per_query(Q, D, queries, doc_index)
            r = boot(rec, idx)
            m = boot(rr, idx)
            if qe == de == "potion-science-32M":
                base = rec
            diff = ""
            if base is not None and qe != "potion-science-32M":
                dd = rec - base
                d = boot(dd, idx)
                diff = "%+.3f [%+.3f, %+.3f]" % d
            print("%-42s %.3f [%.3f, %.3f]   %.3f [%.3f, %.3f]   %s" % (row, *r, *m, diff), flush=True)
            report.setdefault(set_name, {})[row] = {
                "recall10": r, "mrr": m, "pos_cos_pct": np.percentile(pos, [10, 25, 50, 75, 90]).tolist(),
                "neg_top1_pct": np.percentile(neg[:, 0], [50, 90, 99]).tolist(),
                "neg_top10_pct": np.percentile(neg[:, 9], [50, 90, 99]).tolist()}
    with open(os.path.join(DATA, "eval_report.json"), "w") as f:
        json.dump(report, f, indent=1)


if __name__ == "__main__":
    main()
