"""GitHub repo sample with stargazer timestamps (labels: stars at 6 months).

Population: non-fork repos created 2024-01-01..2024-06-30 with the topics the live GitHub
source queries (machine-learning, mathematics, lean4, physics, quantum-computing) and at
least 2 stars today; then restricted (in features.py) to repos with >= 1 star within 7 days,
which approximates what the live crawler can see. Weekly creation windows keep every search
under the 1000-result cap. Stargazers (application/vnd.github.star+json) are listed oldest
first; the 6-month count is found by binary search over pages (exact up to 40k stars).
Uses `gh api` (the user's GitHub CLI auth, free), polite spacing, on-disk cache.
Output data/repos.jsonl.

  python fetch_github.py
"""
from __future__ import annotations

import hashlib
import json
import os
import random
import subprocess
import time
from datetime import date, datetime, timedelta

from common import CACHE, DATA, write_jsonl

TOPICS = {"machine-learning": "ai", "mathematics": "math", "lean4": "math", "physics": "physics",
          "quantum-computing": "physics"}
MAX_REPOS = int(os.environ.get("LACUNA_MAX_REPOS", "2400"))
_last = [0.0]


def gh(path: str, star: bool = False, interval: float = 0.25):
    key = hashlib.sha1((path + str(star)).encode()).hexdigest()
    cp = os.path.join(CACHE, "api.github.com", key[:2], key + ".json")
    if os.path.exists(cp):
        with open(cp) as f:
            return json.load(f)
    for attempt in range(4):
        wait = _last[0] + interval - time.time()
        if wait > 0:
            time.sleep(wait)
        _last[0] = time.time()
        cmd = ["gh", "api", "-H", "X-GitHub-Api-Version: 2022-11-28"]
        if star:
            cmd += ["-H", "Accept: application/vnd.github.star+json"]
        p = subprocess.run(cmd + [path], capture_output=True, text=True)
        if p.returncode == 0:
            data = json.loads(p.stdout or "null")
            os.makedirs(os.path.dirname(cp), exist_ok=True)
            with open(cp, "w") as f:
                json.dump(data, f)
            return data
        if "rate limit" in (p.stderr + p.stdout).lower():
            time.sleep(60 * (attempt + 1))
            continue
        if "404" in p.stderr or "Not Found" in p.stdout:
            return None
        time.sleep(5 * (attempt + 1))
    raise RuntimeError("gh api failed: %s" % path)


def ts(s: str) -> float:
    return datetime.strptime(s, "%Y-%m-%dT%H:%M:%SZ").timestamp()


def search_candidates():
    cands = {}
    for topic, field in TOPICS.items():
        d = date(2024, 1, 1)
        while d < date(2024, 7, 1):
            e = min(d + timedelta(days=6), date(2024, 6, 30))
            q = "topic:%s created:%s..%s stars:>=2 fork:false" % (topic, d.isoformat(), e.isoformat())
            for page in range(1, 11):
                r = gh("search/repositories?q=%s&sort=stars&order=desc&per_page=100&page=%d"
                       % (q.replace(" ", "+"), page), interval=2.2)
                items = (r or {}).get("items") or []
                for it in items:
                    fn = it["full_name"]
                    c = cands.setdefault(fn, {"repo": fn, "created_at": it["created_at"], "fields": [],
                                              "description": it.get("description") or "",
                                              "topics": it.get("topics") or [], "language": it.get("language") or "",
                                              "stars_now": it["stargazers_count"]})
                    if field not in c["fields"]:
                        c["fields"].append(field)
                if len(items) < 100:
                    break
            d = e + timedelta(days=1)
        print("topic %s: %d candidates so far" % (topic, len(cands)), flush=True)
    return cands


def stars_until(repo: str, n_now: int, until: float):
    """Number of stars with starred_at <= until, plus timestamps of the first 100 stars."""
    first = gh("repos/%s/stargazers?per_page=100&page=1" % repo, star=True) or []
    times = [ts(s["starred_at"]) for s in first if s.get("starred_at")]
    if not times or times[-1] > until or len(times) < 100:
        return sum(1 for t in times if t <= until), times
    lo, hi = 2, max(2, min(400, (n_now + 99) // 100))
    last_full = 1  # highest page whose first star is <= until
    while lo <= hi:
        mid = (lo + hi) // 2
        pg = gh("repos/%s/stargazers?per_page=100&page=%d" % (repo, mid), star=True) or []
        if pg and ts(pg[0]["starred_at"]) <= until:
            last_full = mid
            lo = mid + 1
        else:
            hi = mid - 1
    pg = gh("repos/%s/stargazers?per_page=100&page=%d" % (repo, last_full), star=True) or []
    return (last_full - 1) * 100 + sum(1 for s in pg if ts(s["starred_at"]) <= until), times


def stargazers_accessible() -> bool:
    """As of 2026-12-02 GitHub no longer lists stargazers of other users' repos: REST returns 404
    (authenticated) / 401 (anonymous) and GraphQL returns empty edges. Without star timestamps
    neither day-7 features nor 6-month labels can be reconstructed."""
    p = subprocess.run(["gh", "api", "-H", "Accept: application/vnd.github.star+json",
                        "repos/ggml-org/llama.cpp/stargazers?per_page=1"], capture_output=True, text=True)
    return p.returncode == 0 and "starred_at" in p.stdout


def main():
    if not stargazers_accessible():
        print("GitHub stargazer timestamps are not accessible; repo backtest skipped (see docs/ranking.md)")
        return
    cands = search_candidates()
    names = sorted(cands)
    random.Random(2024).shuffle(names)
    names = sorted(names[:MAX_REPOS])
    rows = []
    for i, fn in enumerate(names):
        c = cands[fn]
        created = ts(c["created_at"])
        n6, first = stars_until(fn, c["stars_now"], created + 182 * 86400)
        c["stars_6m"] = n6
        c["first_star_ts"] = first
        rows.append(c)
        if i % 200 == 0:
            print("repos %d/%d" % (i, len(names)), flush=True)
    n = write_jsonl(os.path.join(DATA, "repos.jsonl"), rows)
    print("repos: %d (of %d candidates)" % (n, len(cands)))


if __name__ == "__main__":
    main()
