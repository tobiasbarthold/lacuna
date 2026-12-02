"""Historic day-1 signals for arXiv papers (no author / affiliation data).

- Hacker News (Algolia, keyless): every story whose URL contains arxiv.org, weekly windows
  2021-09..2025-01 (windows with > 1000 hits are split). Output data/hn_arxiv.jsonl:
  {arxiv_id, points, comments, created_at_i}.
- Hugging Face Daily Papers (keyless, exists from 2023-05-04): one request per day.
  Output data/hf_daily.jsonl: {arxiv_id, date, upvotes, github}.

Values are the counts as of today (Algolia/HF expose no point-in-time history). HN stories
receive almost all points within ~48 h and HF daily papers within the listing day, so the
final value is used as a proxy for the value seen at age <= 7 days (documented in docs/ranking.md).

  python fetch_signals.py
"""
from __future__ import annotations

import os
import re
import urllib.parse
from datetime import date, timedelta

from common import DATA, http_json, utc_ts, write_jsonl

RE_ARXIV = re.compile(r"arxiv\.org/(?:abs|pdf|html)/(\d{4}\.\d{4,5})", re.I)


def hn_window(a: int, b: int, out: list) -> None:
    q = urllib.parse.urlencode({
        "query": "arxiv.org", "restrictSearchableAttributes": "url", "tags": "story",
        "numericFilters": "created_at_i>=%d,created_at_i<%d" % (a, b), "hitsPerPage": 1000,
        "attributesToRetrieve": "url,points,num_comments,created_at_i",
    })
    d = http_json("https://hn.algolia.com/api/v1/search_by_date?" + q, min_interval=0.5)
    if d.get("nbHits", 0) > 1000 and b - a > 3600:
        m = (a + b) // 2
        hn_window(a, m, out)
        hn_window(m, b, out)
        return
    for h in d.get("hits", []):
        m = RE_ARXIV.search(h.get("url") or "")
        if m:
            out.append({"arxiv_id": m.group(1), "points": h.get("points") or 0,
                        "comments": h.get("num_comments") or 0, "created_at_i": h["created_at_i"]})


def fetch_hn():
    out = []
    d = date(2021, 9, 1)
    while d < date(2025, 2, 1):
        e = d + timedelta(days=7)
        hn_window(utc_ts(d), utc_ts(e), out)
        d = e
    n = write_jsonl(os.path.join(DATA, "hn_arxiv.jsonl"), out)
    print("hn: %d arxiv stories" % n, flush=True)


def fetch_hf():
    out = []
    d = date(2023, 5, 1)
    while d <= date(2025, 1, 10):
        rows = http_json("https://huggingface.co/api/daily_papers?date=%s" % d.isoformat(), min_interval=0.7)
        for p in rows:
            pid = (p.get("paper") or {}).get("id", "")
            if re.match(r"^\d{4}\.\d{4,5}$", pid):
                out.append({"arxiv_id": pid, "date": d.isoformat(), "upvotes": p["paper"].get("upvotes") or 0,
                            "github": p["paper"].get("githubRepo") or ""})
        d += timedelta(days=1)
    n = write_jsonl(os.path.join(DATA, "hf_daily.jsonl"), out)
    print("hf: %d daily paper entries" % n, flush=True)


if __name__ == "__main__":
    os.makedirs(DATA, exist_ok=True)
    fetch_hn()
    fetch_hf()
