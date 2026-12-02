"""Build the arXiv corpus 2021-09..2024-12 for AI / math / physics.

Source: Hugging Face dataset librarian-bots/arxiv-metadata-snapshot (CC0 mirror of the
arXiv metadata snapshot: id, title, abstract, categories, comments, versions). Each
~280 MB shard is downloaded (stdlib urllib), filtered and overwritten by the next, so
peak disk use stays below 1 GB. Output: data/arxiv_corpus.parquet (all papers of the
window, used for novelty / topic growth and as sampling frame).

  python fetch_arxiv.py
"""
from __future__ import annotations

import os
import sys
from datetime import datetime

import pyarrow as pa
import pyarrow.parquet as pq

from common import DATA, arxiv_fields, arxiv_is_bio, download, http_json, primary_field

REPO = "librarian-bots/arxiv-metadata-snapshot"
MIN_PREFIX, MAX_PREFIX = "2109", "2412"


def shard_urls():
    tree = http_json("https://huggingface.co/api/datasets/%s/tree/main/data" % REPO, cache=False)
    names = sorted(x["path"] for x in tree if x["path"].endswith(".parquet"))
    return ["https://huggingface.co/datasets/%s/resolve/main/%s" % (REPO, n) for n in names]


def v1_date(versions) -> str:
    for v in versions or []:
        if v.get("version") == "v1":
            return datetime.strptime(v["created"], "%a, %d %b %Y %H:%M:%S %Z").strftime("%Y-%m-%d")
    return ""


def filter_shard(path: str):
    t = pq.read_table(path, columns=["id", "title", "abstract", "categories", "comments", "versions", "license"])
    ids = t.column("id").to_pylist()
    keep = [i for i, x in enumerate(ids) if len(x) >= 9 and x[4] == "." and MIN_PREFIX <= x[:4] <= MAX_PREFIX]
    if not keep:
        return []
    t = t.take(pa.array(keep))
    rows = []
    for r in t.to_pylist():
        cats = (r["categories"] or "").split()
        fields = arxiv_fields(cats)
        title = " ".join((r["title"] or "").split())
        if not fields or arxiv_is_bio(cats, title):
            continue
        created = v1_date(r["versions"])
        if not ("2021-09-01" <= created <= "2024-12-31"):
            continue
        rows.append({
            "id": r["id"], "title": title, "abstract": " ".join((r["abstract"] or "").split()),
            "categories": " ".join(cats), "comments": r["comments"] or "", "license": r["license"] or "",
            "created": created, "fields": " ".join(fields), "pfield": primary_field(cats),
        })
    return rows


def main():
    os.makedirs(DATA, exist_ok=True)
    out = os.path.join(DATA, "arxiv_corpus.parquet")
    tmp = os.path.join(DATA, "shard.parquet")
    parts = []
    for i, url in enumerate(shard_urls()):
        part = os.path.join(DATA, "arxiv_part_%02d.parquet" % i)
        if not os.path.exists(part):
            download(url, tmp)
            rows = filter_shard(tmp)
            pq.write_table(pa.Table.from_pylist(rows) if rows else pa.table({"id": pa.array([], pa.string())}), part)
            print("shard %d: %d rows" % (i, len(rows)), flush=True)
        parts.append(part)
    if os.path.exists(tmp):
        os.remove(tmp)
    tables = [pq.read_table(p) for p in parts]
    tables = [t for t in tables if t.num_rows]
    corpus = pa.concat_tables(tables).sort_by("id") if tables else None
    if corpus is None:
        sys.exit("no rows")
    pq.write_table(corpus, out)
    print("corpus: %d papers -> %s" % (corpus.num_rows, out))
    for p in parts:
        os.remove(p)


if __name__ == "__main__":
    main()
