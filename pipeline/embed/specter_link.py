"""SPECTER2 nearest neighbours for `lacuna link --knn` (docs/embeddings.md §4, hybrid linking).

Runs on the GitHub Actions runner (CPU) between the crawl and `lacuna link`:

1. reads the problems and the recent items (window, default 60 days) of a Lacuna database,
2. embeds every row whose text is new or changed with SPECTER2 (allenai/specter2_base + the
   proximity adapter, CLS, 512 tokens, the same text recipe as the Go encoder: "title. body"),
   reusing an on-disk cache for everything else (float16, kept outside the snapshot: the
   Actions cache of the snapshot workflow), within an optional time budget,
3. writes, for each window item, its top-k problems by SPECTER2 cosine and, for each problem,
   its top-k other problems by the ensemble score z_potion + z_specter2 (each cosine normalised
   with the global mean/std of random pairs; measured better than either space alone for
   problem<->problem, calibrate.py §4; potion vectors are read from the database, so run
   `lacuna link --embed-only` first) to a gzip TSV that `lacuna link --knn` turns into edges
   with the SPECTER2 thresholds (internal/link: thresholds, mutual top-k, momentum rules).

SPECTER2 vectors never enter the database or the snapshot; the app keeps potion-science-32M for
interactive queries (idea search, For you, search).

  python specter_link.py --db work/data/lacuna.db --cache specter-cache --out knn.tsv.gz [--budget-min 25]
"""
from __future__ import annotations

import argparse
import gzip
import hashlib
import json
import os
import sqlite3
import sys
import time

import numpy as np

MODEL = "specter2"
DIM = 768
BASE, ADAPTER = "allenai/specter2_base", "allenai/specter2"
CHUNK = 512  # rows per length-sorted chunk; the budget is checked between chunks (512 abstracts ~ 3.5 min on 4 CPUs)
POTION = "potion-science-32M"
# (mean, std) of random (problem, paper) cosines per space, eval set (b) – calibrate.py §4
NORM = {POTION: (0.2930, 0.1309), MODEL: (0.7977, 0.0431)}


def log(msg, *a):
    print("specter: " + (msg % a if a else msg), file=sys.stderr, flush=True)


def embed_text(title, body):
    """Same as store.EmbedText (Go) and fetch_eval.text (eval sets)."""
    title, body = (title or "").strip(), (body or "").strip()
    return title if not body else title + ". " + body


def text_hash(t):
    return hashlib.sha1(t.encode("utf-8")).hexdigest()[:16]


# Item kinds linked by SPECTER2: papers and questions carry an abstract / body. Title-only items (HN posts,
# repos, models, articles) gave mostly spurious "addresses" on the real data (docs/embeddings.md §4b); they
# get no embedding edges (exact references still link them).
LINK_KINDS = ("paper", "question")


def read_rows(db, item_days, now):
    """problems, linkable window items, ids of other window items (their embedding edges are dropped)."""
    con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
    try:
        probs = [("problem", i, embed_text(t, s)) for i, t, s in
                 con.execute("SELECT id, title, statement FROM problems ORDER BY id")]
        since = now - item_days * 86400
        items, others = [], []
        for i, t, s, k in con.execute(
                "SELECT id, title, summary, kind FROM items WHERE MAX(COALESCE(published_at, 0), COALESCE(first_seen_at, 0)) >= ? "
                "ORDER BY MAX(COALESCE(published_at, 0), COALESCE(first_seen_at, 0)) DESC, id", (since,)):
            if k in LINK_KINDS:
                items.append(("item", i, embed_text(t, s)))
            else:
                others.append(i)
    finally:
        con.close()
    return probs, items, others


def potion_vectors(db):
    """Problem vectors of the Go query model (internal/embed blobs: 0x01 int8 + scale, 0x02 float16)."""
    con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
    out = {}
    try:
        for id_, b in con.execute("SELECT owner_id, blob FROM vectors WHERE owner_kind = 'problem' AND model = ?", (POTION,)):
            if b[0] == 1:
                v = np.frombuffer(b, dtype=np.int8, offset=5).astype(np.float32) * np.frombuffer(b[1:5], dtype="<f4")[0]
            elif b[0] == 2:
                v = np.frombuffer(b, dtype="<f2", offset=1).astype(np.float32)
            else:
                continue
            out[id_] = v / (np.linalg.norm(v) + 1e-12)
    finally:
        con.close()
    return out


class Cache:
    """index.tsv (kind, id, text hash) + vecs.npy (float16, one row per index line)."""

    def __init__(self, path):
        self.path = path
        self.rows = {}  # (kind, id) -> (hash, vector)
        idx, vec = os.path.join(path, "index.tsv"), os.path.join(path, "vecs.npy")
        if os.path.exists(idx) and os.path.exists(vec):
            V = np.load(vec)
            with open(idx, encoding="utf-8") as f:
                lines = [l.rstrip("\n").split("\t") for l in f if l.strip()]
            if len(lines) == len(V) and V.shape[1:] == (DIM,):
                for (k, i, h), v in zip(lines, V):
                    self.rows[(k, i)] = (h, v)
            else:
                log("cache %s is inconsistent (%d index lines, %s vectors): ignored", path, len(lines), V.shape)

    def get(self, kind, id_, h):
        r = self.rows.get((kind, id_))
        return r[1] if r is not None and r[0] == h else None

    def save(self, keep):
        """keep: list of (kind, id, hash, vector) – everything else is dropped."""
        os.makedirs(self.path, exist_ok=True)
        V = np.stack([k[3] for k in keep]).astype(np.float16) if keep else np.zeros((0, DIM), np.float16)
        np.save(os.path.join(self.path, "vecs.tmp.npy"), V)
        with open(os.path.join(self.path, "index.tmp"), "w", encoding="utf-8") as f:
            for k in keep:
                f.write("%s\t%s\t%s\n" % k[:3])
        os.replace(os.path.join(self.path, "vecs.tmp.npy"), os.path.join(self.path, "vecs.npy"))
        os.replace(os.path.join(self.path, "index.tmp"), os.path.join(self.path, "index.tsv"))


def load_specter(threads):
    import adapters
    import torch
    from transformers import AutoModel, AutoTokenizer
    torch.set_num_threads(threads)
    tok = AutoTokenizer.from_pretrained(BASE)
    model = AutoModel.from_pretrained(BASE)
    adapters.init(model)
    model.load_adapter(ADAPTER, source="hf", load_as="proximity", set_active=True)
    model.set_active_adapters("proximity")
    assert model.active_adapters is not None, "proximity adapter not active"
    model.eval()

    def enc(texts, batch=32):
        order = np.argsort([len(t) for t in texts], kind="stable")
        out = np.zeros((len(texts), DIM), dtype=np.float32)
        with torch.inference_mode():
            for b in range(0, len(texts), batch):
                idx = order[b:b + batch]
                x = tok([texts[i] for i in idx], padding=True, truncation=True, max_length=512, return_tensors="pt")
                out[idx] = model(**x).last_hidden_state[:, 0, :].float().numpy()
        return out / (np.linalg.norm(out, axis=1, keepdims=True) + 1e-12)
    return enc


def topk(Q, D, k, floor, skip_self=False, block=512, Q2=None, D2=None):
    """Row-wise top-k of Q @ D.T with score >= floor: per row [(col, score, cos), ...].
    With Q2/D2 (potion vectors of the same rows) the score is the ensemble
    z_specter2 + z_potion and cos stays the SPECTER2 cosine."""
    out = []
    k = min(k, D.shape[0] - (1 if skip_self else 0))
    if k <= 0:
        return [[] for _ in range(Q.shape[0])]
    for s in range(0, Q.shape[0], block):
        C = Q[s:s + block] @ D.T
        S = C
        if Q2 is not None:
            S = (C - NORM[MODEL][0]) / NORM[MODEL][1] + (Q2[s:s + block] @ D2.T - NORM[POTION][0]) / NORM[POTION][1]
        if skip_self:
            S[np.arange(S.shape[0]), np.arange(s, s + S.shape[0])] = -1e9
        part = np.argpartition(-S, k - 1, axis=1)[:, :k]
        sc = np.take_along_axis(S, part, axis=1)
        order = np.argsort(-sc, axis=1, kind="stable")
        part, sc = np.take_along_axis(part, order, axis=1), np.take_along_axis(sc, order, axis=1)
        cs = np.take_along_axis(C, part, axis=1)
        for r in range(S.shape[0]):
            out.append([(int(c), float(v), float(x)) for c, v, x in zip(part[r], sc[r], cs[r]) if v >= floor])
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--db", required=True)
    ap.add_argument("--cache", required=True, help="cache directory (index.tsv + vecs.npy)")
    ap.add_argument("--out", default="", help="kNN file for lacuna link --knn (.tsv.gz); required unless --shard")
    ap.add_argument("--item-days", type=int, default=60, help="items first seen / published within this many days are (re)linked")
    ap.add_argument("--budget-min", type=float, default=0, help="stop embedding after this many minutes (0 = no limit); the rest follows next run")
    ap.add_argument("--topk-item", type=int, default=5)
    ap.add_argument("--topk-related", type=int, default=5)
    ap.add_argument("--floor", type=float, default=0.90, help="drop item->problem pairs below this cosine (lacuna link applies the real thresholds)")
    ap.add_argument("--related-floor", type=float, default=5.0, help="drop problem pairs below this ensemble score")
    ap.add_argument("--threads", type=int, default=os.cpu_count() or 2)
    ap.add_argument("--stats", default="", help="write run statistics as JSON here")
    ap.add_argument("--shard", default="", help="I/N: embed only rows with hash(kind, id) %% N == I, save the cache, no kNN (bootstrap matrix)")
    ap.add_argument("--merge", action="append", default=[], help="also take vectors from this cache directory (shard caches); repeatable")
    args = ap.parse_args()
    shard = None
    if args.shard:
        i, n = (int(x) for x in args.shard.split("/"))
        if not 0 <= i < n:
            ap.error("--shard I/N needs 0 <= I < N")
        shard = (i, n)
    if not args.out and shard is None:
        ap.error("--out is required")

    t_start = time.time()
    probs, items, others = read_rows(args.db, args.item_days, int(time.time()))
    cache = Cache(args.cache)
    for d in args.merge:
        extra = Cache(d)
        log("merge %s: %d rows", d, len(extra.rows))
        for k, r in extra.rows.items():
            cache.rows.setdefault(k, r)
    log("db: %d problems, %d items in the %d-day window; cache: %d rows", len(probs), len(items), args.item_days, len(cache.rows))
    vec, todo = {}, []
    for kind, id_, text in items + probs:  # items first: today's papers matter most for movement
        h = text_hash(text)
        v = cache.get(kind, id_, h)
        if v is not None:
            vec[(kind, id_)] = (h, v)
        elif shard is None or int(hashlib.sha1((kind + "\t" + id_).encode()).hexdigest()[:8], 16) % shard[1] == shard[0]:
            todo.append((kind, id_, text, h))
    stats = {"problems": len(probs), "items_window": len(items), "cached": len(vec), "to_embed": len(todo)}
    t_load = time.time()
    embedded, t_model = 0, 0.0
    if todo:
        enc = load_specter(args.threads)
        t_model = time.time() - t_load
        log("model loaded in %.1fs; embedding %d rows (%d threads)", t_model, len(todo), args.threads)
        t0 = last_save = time.time()
        for c in range(0, len(todo), CHUNK):
            if c > 0 and args.budget_min > 0 and time.time() - t0 > args.budget_min * 60:
                log("budget of %.0f min reached: %d rows left for the next run", args.budget_min, len(todo) - c)
                break
            chunk = todo[c:c + CHUNK]
            V = enc([t for _, _, t, _ in chunk])
            for (kind, id_, _, h), v in zip(chunk, V):
                vec[(kind, id_)] = (h, v.astype(np.float16))
            embedded += len(chunk)
            log("embedded %d/%d (%.1f rows/s)", embedded, len(todo), embedded / max(1e-9, time.time() - t0))
            if time.time() - last_save > 15 * 60:  # a timeout or cancel keeps what is done (the cache is saved with always())
                cache.save([(k, i, vec[(k, i)][0], vec[(k, i)][1]) for k, i, _ in items + probs if (k, i) in vec])
                last_save = time.time()
        stats["embed_seconds"] = round(time.time() - t0, 1)
    stats["embedded"] = embedded
    stats["model_load_seconds"] = round(t_model, 1)
    t0 = time.time()
    cache.save([(k, i, vec[(k, i)][0], vec[(k, i)][1]) for k, i, _ in items + probs if (k, i) in vec])
    stats["cache_rows"] = sum(1 for k, i, _ in items + probs if (k, i) in vec)
    stats["cache_save_seconds"] = round(time.time() - t0, 1)
    if shard is not None:
        stats["total_seconds"] = round(time.time() - t_start, 1)
        log("shard %d/%d done: %s", shard[0], shard[1], json.dumps(stats))
        if args.stats:
            with open(args.stats, "w") as f:
                json.dump(stats, f, indent=1)
        return

    # nearest neighbours
    t0 = time.time()
    pot = potion_vectors(args.db)
    pids = [i for _, i, _ in probs if ("problem", i) in vec]
    rel_ids = [i for i in pids if i in pot]  # problem<->problem needs both spaces
    stats["problems_without_potion"] = len(pids) - len(rel_ids)
    iids = [i for _, i, _ in items if ("item", i) in vec]
    P = np.stack([vec[("problem", i)][1] for i in pids]).astype(np.float32) if pids else np.zeros((0, DIM), np.float32)
    X = np.stack([vec[("item", i)][1] for i in iids]).astype(np.float32) if iids else np.zeros((0, DIM), np.float32)
    P /= np.linalg.norm(P, axis=1, keepdims=True) + 1e-12
    X /= np.linalg.norm(X, axis=1, keepdims=True) + 1e-12
    item_hits = topk(X, P, args.topk_item, args.floor) if len(pids) and len(iids) else [[] for _ in iids]
    stats["item_knn_seconds"] = round(time.time() - t0, 1)
    t0 = time.time()
    prob_hits = []
    if rel_ids:
        pos = {i: r for r, i in enumerate(pids)}
        R = P[[pos[i] for i in rel_ids]]
        R2 = np.stack([pot[i] for i in rel_ids]).astype(np.float32)
        prob_hits = topk(R, R, args.topk_related, args.related_floor, skip_self=True, Q2=R2, D2=R2)
    stats["problem_knn_seconds"] = round(time.time() - t0, 1)
    stats["missing_problems"] = len(probs) - len(rel_ids)
    stats["missing_items"] = len(items) - len(iids)
    n_i = n_p = 0
    with gzip.open(args.out + ".tmp", "wt", encoding="utf-8", compresslevel=6) as f:
        f.write("#lacuna-knn\tv1\tmodel=%s\tdim=%d\titems=%d\tproblems=%d\tmissing_items=%d\tmissing_problems=%d\tfloor=%.4f\trelated=ensemble\trelated_floor=%.4f\n" % (
            MODEL, DIM, len(iids), len(rel_ids), stats["missing_items"], stats["missing_problems"], args.floor, args.related_floor))
        # X: an item with a vector – lacuna link replaces exactly these items' embedding edges
        # (items outside the window or without a vector yet keep theirs)
        for r, hs in enumerate(item_hits):
            f.write("X\t%s\n" % iids[r])
            for c, s, _ in hs:
                f.write("I\t%s\t%s\t%.4f\n" % (iids[r], pids[c], s))
                n_i += 1
        for i in others:  # covered, no neighbours: their old embedding edges go
            f.write("X\t%s\n" % i)
        for r, hs in enumerate(prob_hits):
            for c, s, cos in hs:  # ensemble score, SPECTER2 cosine (stored as the edge weight)
                f.write("P\t%s\t%s\t%.4f\t%.4f\n" % (rel_ids[r], rel_ids[c], s, cos))
                n_p += 1
        # N: a problem without a vector yet (budget) – its old related edges are kept
        have = set(rel_ids)
        for _, i, _ in probs:
            if i not in have:
                f.write("N\t%s\n" % i)
    os.replace(args.out + ".tmp", args.out)
    stats.update(item_pairs=n_i, problem_pairs=n_p, total_seconds=round(time.time() - t_start, 1))
    log("done: %s", json.dumps(stats))
    if args.stats:
        with open(args.stats, "w") as f:
            json.dump(stats, f, indent=1)


if __name__ == "__main__":
    main()
