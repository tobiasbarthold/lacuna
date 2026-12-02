"""Citation labels from OpenAlex for a stratified sample of the arXiv corpus.

Sample: papers with arXiv v1 date 2022-01..2024-12, stratified by (primary field, month),
PER_STRATUM papers each (seeded, reproducible). Lookup by arXiv DataCite DOI
(10.48550/arXiv.<id>), 100 DOIs per request (OR filter). OpenAlex resolves the arXiv DOI
also for works merged with their journal version, so journal citations are included.

Keyless OpenAlex allows ~1000 requests/day per IP (x-ratelimit headers); this script needs
~520 and stops cleanly on HTTP 429 (rerun the next day: responses are cached on disk).
Output data/labels_openalex.jsonl: {arxiv_id, openalex, cited_by_count, counts_by_year}.

  python fetch_openalex.py
"""
from __future__ import annotations

import os
import random
import re
import sys
import urllib.error
import urllib.parse
from collections import defaultdict

import pyarrow.parquet as pq

from common import DATA, http_json, write_jsonl

PER_STRATUM = int(os.environ.get("LACUNA_PER_STRATUM", "470"))
SEED = 20221
RE_ID = re.compile(r"(\d{4}\.\d{4,5})")


def sample_ids():
    t = pq.read_table(os.path.join(DATA, "arxiv_corpus.parquet"), columns=["id", "created", "pfield"])
    strata = defaultdict(list)
    for i, c, f in zip(t.column("id").to_pylist(), t.column("created").to_pylist(), t.column("pfield").to_pylist()):
        if "2022-01-01" <= c <= "2024-12-31":
            strata[(f, c[:7])].append(i)
    rng = random.Random(SEED)
    out = []
    for k in sorted(strata):
        ids = sorted(strata[k])
        rng.shuffle(ids)
        out.extend(ids[:PER_STRATUM])
    return sorted(out)


def main():
    ids = sample_ids()
    print("sample: %d papers" % len(ids), flush=True)
    rows, seen = [], set()
    for b in range(0, len(ids), 100):
        batch = ids[b:b + 100]
        flt = "doi:" + "|".join("10.48550/arxiv." + i for i in batch)
        url = "https://api.openalex.org/works?" + urllib.parse.urlencode({
            "filter": flt, "per_page": 100, "select": "id,doi,cited_by_count,counts_by_year,locations"})
        try:
            d = http_json(url, min_interval=0.3, retries=1)
        except urllib.error.HTTPError as e:
            if e.code == 429:
                print("OpenAlex budget exhausted at batch %d; rerun later (cached)" % (b // 100), flush=True)
                break
            raise
        want = set(batch)
        for r in d.get("results", []):
            found = set()
            for loc in r.get("locations") or []:
                for u in (loc.get("landing_page_url") or "", loc.get("pdf_url") or ""):
                    if "arxiv" in u.lower():
                        found.update(m for m in RE_ID.findall(u) if m in want)
            if r.get("doi") and "10.48550/arxiv." in r["doi"].lower():
                found.update(m for m in RE_ID.findall(r["doi"]) if m in want)
            for aid in found:
                if aid in seen:
                    continue
                seen.add(aid)
                rows.append({"arxiv_id": aid, "openalex": r["id"].rsplit("/", 1)[-1],
                             "cited_by_count": r.get("cited_by_count") or 0,
                             "counts_by_year": {str(c["year"]): c["cited_by_count"] for c in r.get("counts_by_year") or []}})
        if (b // 100) % 50 == 0:
            print("batch %d: %d labelled" % (b // 100, len(rows)), flush=True)
    n = write_jsonl(os.path.join(DATA, "labels_openalex.jsonl"), rows)
    print("labels: %d of %d sampled papers found in OpenAlex" % (n, len(ids)))
    if n < 0.8 * len(ids):
        sys.exit(1)


if __name__ == "__main__":
    main()
