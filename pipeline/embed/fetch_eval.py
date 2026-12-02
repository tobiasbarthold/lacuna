"""Build the offline embedding eval sets (package C, docs/embeddings.md).

(a) paper->paper: arXiv papers 2023-2024 (D1's corpus, 100 per field ai/math/physics, seeded);
    relevant = their OpenAlex referenced works that have an abstract (<= 20 sampled per paper).
(b) problem->paper: google-deepmind/formal-conjectures files whose module doc or problem
    docstring cites papers (arXiv ids / DOIs); query = heading + the first research-problem
    docstring, relevant = the cited papers (title + abstract via OpenAlex, arXiv corpus fallback).
Shared distractors: 20,000 random corpus papers (seeded).

OpenAlex keyless budget is ~1000 requests/day per IP; this script needs ~80 and caches all
responses under data/cache, so reruns are free. Output: data/eval_pp.json, data/eval_prob.json.

  .venv/bin/python fetch_eval.py
"""
from __future__ import annotations

import io
import json
import os
import random
import re
import tarfile
import urllib.parse

import pyarrow.parquet as pq

from common import CORPUS, DATA, abstract_from_index, download, http_json

SEED = 20261202
N_PER_FIELD = 100
MAX_REFS = 15
N_DISTRACT = 20000
OA = "https://api.openalex.org/works?"
FC_TARBALL = "https://codeload.github.com/google-deepmind/formal-conjectures/tar.gz/refs/heads/main"

RE_ARXIV = re.compile(r"(?:arxiv\.org/(?:abs|pdf)/|arXiv:\s*)((?:[a-z\-]+(?:\.[A-Z]{2})?/\d{7})|\d{4}\.\d{4,5})", re.I)
RE_DOI = re.compile(r"(?:doi\.org/|doi:\s*)(10\.\d{4,9}/[^\s)\]>,;\"'}]+)", re.I)
RE_LOC_ARXIV = re.compile(r"arxiv\.org/(?:abs|pdf)/((?:[a-z\-]+(?:\.[A-Z]{2})?/\d{7})|\d{4}\.\d{4,5})", re.I)


def norm_arxiv(a: str) -> str:
    return a.lower().rstrip(".")


def oa_batch(filter_key: str, values, select: str):
    out = []
    values = list(values)
    for b in range(0, len(values), 100):
        flt = filter_key + ":" + "|".join(values[b:b + 100])
        url = OA + urllib.parse.urlencode({"filter": flt, "per_page": 100, "select": select})
        out.extend(http_json(url)["results"])
    return out


def load_corpus():
    t = pq.read_table(CORPUS, columns=["id", "title", "abstract", "created", "pfield"])
    return {c: t.column(c).to_pylist() for c in ("id", "title", "abstract", "created", "pfield")}


def text(title, abstract):
    return (title or "").strip() + ". " + (abstract or "").strip()


def paper_paper(c, rng):
    by_field = {"ai": [], "math": [], "physics": []}
    for i, (cr, pf) in enumerate(zip(c["created"], c["pfield"])):
        if "2023-01-01" <= cr <= "2024-12-31" and pf in by_field and len(c["abstract"][i]) > 300:
            by_field[pf].append(i)
    sample = []
    for f in sorted(by_field):
        idx = sorted(by_field[f])
        rng.shuffle(idx)
        sample.extend((f, i) for i in idx[:N_PER_FIELD * 2])  # spare: some lack references
    ids = {c["id"][i]: (f, i) for f, i in sample}
    works = oa_batch("doi", ["10.48550/arxiv." + a for a in sorted(ids)], "id,doi,referenced_works,locations")
    refs_of = {}
    for w in works:
        aid = None
        for loc in w.get("locations") or []:
            for u in (loc.get("landing_page_url") or "", loc.get("pdf_url") or ""):
                m = RE_LOC_ARXIV.search(u)
                if m and norm_arxiv(m.group(1)) in ids:
                    aid = norm_arxiv(m.group(1))
        d = (w.get("doi") or "").lower()
        if aid is None and "10.48550/arxiv." in d:
            aid = d.split("10.48550/arxiv.")[1]
        if aid in ids and len(w.get("referenced_works") or []) >= 5:
            refs_of[aid] = [r.rsplit("/", 1)[1] for r in w["referenced_works"]]
    queries, need = [], set()
    per_field = {"ai": 0, "math": 0, "physics": 0}
    for aid in sorted(refs_of):
        f, i = ids[aid]
        if per_field[f] >= N_PER_FIELD:
            continue
        per_field[f] += 1
        rs = sorted(refs_of[aid])
        rng.shuffle(rs)
        rs = rs[:MAX_REFS]
        need.update(rs)
        queries.append({"qid": "arxiv:" + aid, "field": f, "text": text(c["title"][i], c["abstract"][i]), "cand": rs})
    meta = {}
    for w in oa_batch("openalex", sorted(need), "id,title,abstract_inverted_index"):
        ab = abstract_from_index(w.get("abstract_inverted_index"))
        if w.get("title") and len(ab) >= 200:
            meta[w["id"].rsplit("/", 1)[1]] = text(w["title"], ab)
    docs = {}
    out = []
    for q in queries:
        rel = [r for r in q.pop("cand") if r in meta]
        if len(rel) >= 3:
            q["rel"] = ["oa:" + r for r in rel]
            for r in rel:
                docs["oa:" + r] = meta[r]
            out.append(q)
    print("paper-paper: %d queries (%s), %d relevant docs" % (
        len(out), {f: sum(q["field"] == f for q in out) for f in per_field}, len(docs)), flush=True)
    return out, docs


def fc_problems():
    tb = download(FC_TARBALL, os.path.join(DATA, "formal-conjectures.tar.gz"))
    probs = []
    with tarfile.open(tb) as tf:
        for m in tf.getmembers():
            if not m.isfile() or not m.name.endswith(".lean") or "/FormalConjectures/" not in m.name:
                continue
            if "/Util/" in m.name or "/ForMathlib/" in m.name:
                continue
            src = tf.extractfile(m).read().decode("utf-8", "replace")
            mod = re.search(r"/-!(.*?)-/", src, re.S)
            moddoc = mod.group(1) if mod else ""
            heading = ""
            hm = re.search(r"^\s*#\s+(.+)$", moddoc, re.M)
            if hm:
                heading = hm.group(1).strip()
            best = None
            for dm in re.finditer(r"/--((?:(?!-/).)*)-/\s*@\[([^\]]*)\]\s*(?:theorem|lemma)\s+(\S+)", src, re.S):
                if "research" in dm.group(2):
                    best = dm
                    break
            if best is None:
                continue
            doc = best.group(1)
            refs = set()
            for blob in (moddoc, doc):
                for a in RE_ARXIV.findall(blob):
                    refs.add("arxiv:" + norm_arxiv(a))
                for d in RE_DOI.findall(blob):
                    d = d.lower().rstrip(".")
                    if d.startswith("10.48550/arxiv."):
                        refs.add("arxiv:" + d.split("10.48550/arxiv.")[1])
                    else:
                        refs.add("doi:" + d)
            if not refs:
                continue
            body = re.sub(r"\[([^\]]+)\]\([^)]+\)", r"\1", doc)
            body = " ".join(body.replace("`", "").replace("**", "").split())
            title = heading or best.group(3)
            probs.append({"qid": "fc:" + best.group(3), "file": m.name.split("/", 1)[1], "text": title + ". " + body, "refs": sorted(refs)})
    return probs


def problem_paper(c):
    probs = fc_problems()
    arx = sorted({r[6:] for p in probs for r in p["refs"] if r.startswith("arxiv:")})
    dois = sorted({r[4:] for p in probs for r in p["refs"] if r.startswith("doi:")})
    print("formal-conjectures: %d problems with paper refs (%d arXiv, %d DOI)" % (len(probs), len(arx), len(dois)), flush=True)
    corpus_idx = {a: i for i, a in enumerate(c["id"])}
    found = {}
    for a in arx:
        i = corpus_idx.get(a)
        if i is not None:
            found["arxiv:" + a] = text(c["title"][i], c["abstract"][i])
    sel = "id,doi,title,abstract_inverted_index,locations"
    oa_vals = ["10.48550/arxiv." + a for a in arx if "arxiv:" + a not in found] + dois
    for w in oa_batch("doi", [urllib.parse.quote(v, safe="/.") for v in oa_vals], sel):
        ab = abstract_from_index(w.get("abstract_inverted_index"))
        if not w.get("title") or len(ab) < 200:
            continue
        t = text(w["title"], ab)
        d = (w.get("doi") or "").lower().replace("https://doi.org/", "")
        if d:
            found.setdefault("doi:" + d, t)
            if d.startswith("10.48550/arxiv."):
                found.setdefault("arxiv:" + d.split("10.48550/arxiv.")[1], t)
        for loc in w.get("locations") or []:
            for u in (loc.get("landing_page_url") or "", loc.get("pdf_url") or ""):
                m = RE_LOC_ARXIV.search(u)
                if m:
                    found.setdefault("arxiv:" + norm_arxiv(m.group(1)), t)
    out, docs = [], {}
    for p in probs:
        rel = [r for r in p["refs"] if r in found]
        if rel:
            out.append({"qid": p["qid"], "file": p["file"], "text": p["text"], "rel": rel})
            for r in rel:
                docs[r] = found[r]
    print("problem-paper: %d queries, %d relevant docs" % (len(out), len(docs)), flush=True)
    return out, docs


def distractors(c, rng, exclude):
    idx = [i for i in range(len(c["id"])) if len(c["abstract"][i]) > 200 and ("arxiv:" + c["id"][i]) not in exclude]
    rng.shuffle(idx)
    return {"arxiv:" + c["id"][i]: text(c["title"][i], c["abstract"][i]) for i in sorted(idx[:N_DISTRACT])}


def main():
    os.makedirs(DATA, exist_ok=True)
    c = load_corpus()
    rng = random.Random(SEED)
    pp_q, pp_docs = paper_paper(c, rng)
    pr_q, pr_docs = problem_paper(c)
    excl = {q["qid"] for q in pp_q} | set(pp_docs) | set(pr_docs)
    dis = distractors(c, random.Random(SEED + 1), excl)
    with open(os.path.join(DATA, "eval_pp.json"), "w") as f:
        json.dump({"queries": pp_q, "docs": {**dis, **pp_docs}}, f)
    with open(os.path.join(DATA, "eval_prob.json"), "w") as f:
        json.dump({"queries": pr_q, "docs": {**dis, **pr_docs}}, f)
    print("distractors: %d" % len(dis))


if __name__ == "__main__":
    main()
