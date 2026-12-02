"""GH Archive extraction for the repo backtest (runs on GitHub Actions, stdlib only).

GitHub no longer lists stargazers with timestamps (docs/ranking.md §5), but GH Archive
(https://www.gharchive.org, one gzipped JSON file per hour, meant for bulk download) records
every public WatchEvent (= star), ForkEvent and CreateEvent. For a *block* of consecutive
creation weeks we stream each hour once (curl | gzip -dc | grep, nothing is stored) and keep
only events of repositories whose numeric id lies in the id range of repos created in the block
(GitHub ids increase with creation time). A block of n creation weeks needs n+1 weeks of hours:
the last created repo still needs its first 7 days.

  python gharchive.py --block 2024a --out repos_2024a.jsonl.gz   # one job per block, ~30 min
  python gharchive.py --block 2024a --repair 2024-02-10-5 --out repair_2024a.json.gz  # re-stream missing hours

Output: one JSON object per repo with >= 2 distinct stargazers in the block's hours: GitHub id,
names seen, sorted unix times of the first star / fork per actor, and the repository
CreateEvent (time, name, description at creation) when the repo was created public;
plus <out>.stats.json (id range, hours, missing hours, runtime).
Event payloads changed in late 2025 (ForkEvent.repo became the fork itself, no repository
CreateEvents), so blocks end before 2025-09.
"""
from __future__ import annotations

import argparse
import gzip
import json
import os
import subprocess
import sys
import time
from datetime import date, datetime, timedelta, timezone

UA = "lacuna/0.1 (+https://github.com/tobiasbarthold/lacuna)"
URL = "https://data.gharchive.org/%s.json.gz"
ID_MARGIN = 40000  # ~1.5 h of repo ids on each side of the block (exact cohort via createdAt later)

# name -> (first Monday of the creation window, creation weeks, split). Fixed before any model result:
# 7 blocks x 4 weeks of hours (~88 GB streamed, ~31 min per block on a runner); 2023-06 and 2024-06 were
# dropped after the first block showed ~1,550 pool repos per block (enough training data, test precision first).
BLOCKS = {
    "2023a": ("2023-02-27", 3, "train"),
    "2023c": ("2023-10-02", 3, "train"),
    "2024a": ("2024-02-05", 3, "train"),
    "2024c": ("2024-10-07", 3, "val"),
    "2025a": ("2025-01-13", 3, "test"),
    "2025b": ("2025-04-07", 3, "test"),
    "2025c": ("2025-07-07", 3, "test"),
}


def block_start(name: str) -> datetime:
    d = date.fromisoformat(BLOCKS[name][0])
    return datetime(d.year, d.month, d.day, tzinfo=timezone.utc)


def block_hours(name: str):
    """All hours of a block: creation weeks + 7 days."""
    n = (BLOCKS[name][1] * 7 + 7) * 24
    s = block_start(name)
    return [s + timedelta(hours=i) for i in range(n)]


def hour_key(t: datetime) -> str:
    return "%04d-%02d-%02d-%d" % (t.year, t.month, t.day, t.hour)


def stream(hour: datetime):
    """Yields candidate lines of one hour; the generator returns True if curl succeeded."""
    curl = subprocess.Popen(["curl", "-sSf", "--retry", "4", "--retry-delay", "5", "--retry-all-errors", "-A", UA, URL % hour_key(hour)],
                            stdout=subprocess.PIPE)
    gz = subprocess.Popen(["gzip", "-dc"], stdin=curl.stdout, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    curl.stdout.close()
    grep = subprocess.Popen(["grep", "-E", '"type":"(WatchEvent|ForkEvent|CreateEvent)"'], stdin=gz.stdout,
                            stdout=subprocess.PIPE, env=dict(os.environ, LC_ALL="C"))
    gz.stdout.close()
    for line in grep.stdout:
        yield line
    grep.wait()
    gz.wait()
    return curl.wait() == 0


def parse(line: bytes, lo: int, hi: int):
    if b'"CreateEvent"' in line and b'"ref_type":"repository"' not in line:
        return None
    e = json.loads(line)
    rid = e["repo"]["id"]
    if not lo <= rid <= hi:
        return None
    t = e["type"]
    ts = int(datetime.strptime(e["created_at"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp())
    if t == "WatchEvent":
        return ("W", ts, rid, e["actor"]["id"], e["repo"]["name"], "")
    if t == "ForkEvent":
        return ("F", ts, rid, e["actor"]["id"], e["repo"]["name"], "")
    if t == "CreateEvent":
        desc = (e["payload"].get("description") or "").replace("\t", " ").replace("\n", " ").replace("\r", " ")
        return ("C", ts, rid, e["actor"]["id"], e["repo"]["name"], desc[:500])
    return None


def id_range(block):
    """Id range of repos created in the block: 1st/99th percentile of repository CreateEvent ids in
    the first and the last creation hour, widened by ID_MARGIN."""
    hours = block_hours(block)
    first, last = hours[0], hours[BLOCKS[block][1] * 7 * 24 - 1]
    out = {}
    for name, h in (("first", first), ("last", last)):
        evs, _, ok = hour_events(h, 0, 1 << 62)
        if not ok:
            raise RuntimeError("cannot stream %s" % hour_key(h))
        ids = sorted(e[2] for e in evs if e[0] == "C")
        out[name] = {"hour": hour_key(h), "creates": len(ids), "p1": ids[len(ids) // 100],
                     "p99": ids[len(ids) * 99 // 100]}
    out["lo"] = out["first"]["p1"] - ID_MARGIN
    out["hi"] = out["last"]["p99"] + ID_MARGIN
    return out


def hour_events(h: datetime, lo: int, hi: int, tries: int = 5):
    """Parsed events of one hour; a failed transfer (connection reset mid-stream) is retried from the
    start so no partial hour is kept. Returns (events, lines, ok); after `tries` failures the events
    of the longest attempt are returned with ok=False (the hour is listed as missing)."""
    best = ([], 0)
    for k in range(tries):
        evs, n = [], 0
        gen = stream(h)
        while True:
            try:
                line = next(gen)
            except StopIteration as stop:
                ok = stop.value
                break
            n += 1
            r = parse(line, lo, hi)
            if r:
                evs.append(r)
        if ok and n > 0:
            return evs, n, True
        if n >= best[1]:
            best = (evs, n)
        print("retry %s (attempt %d, %d lines)" % (hour_key(h), k + 1, n), flush=True)
        time.sleep(15 * (k + 1))
    return best[0], best[1], False


def cmd_repair(a):
    """Re-streams single hours of a block (listed as missing by an earlier run) and writes their raw
    star/fork events; repos.py replaces the block's events inside those hours with these."""
    rng = id_range(a.block)
    out = {"block": a.block, "range": rng, "hours": {}, "events": []}
    for key in a.repair.split(","):
        y, mo, d, hh = (int(x) for x in key.split("-"))
        evs, n, ok = hour_events(datetime(y, mo, d, hh, tzinfo=timezone.utc), rng["lo"], rng["hi"])
        out["hours"][key] = {"ok": ok, "lines": n}
        out["events"] += [[k, ts, rid, actor] for k, ts, rid, actor, _, _ in evs if k in ("W", "F")]
    with gzip.open(a.out, "wt") as f:
        json.dump(out, f)
    print(json.dumps(out["hours"]), len(out["events"]))


def cmd_block(a):
    """Streams every hour of the block once; keeps first star/fork per (repo, actor) in memory and the
    creation events on local disk; writes repos with >= 2 distinct stargazers."""
    rng = id_range(a.block)
    lo, hi = rng["lo"], rng["hi"]
    hours = block_hours(a.block)
    if a.max_hours:
        hours = hours[:a.max_hours]
    st = {"block": a.block, "range": rng, "hours": len(hours), "missing": [], "events": 0, "lines": 0}
    stars, forks = {}, {}
    t0 = time.time()
    ctmp = a.out + ".creates.tsv.gz"
    with gzip.open(ctmp, "wt") as cf:
        for i, h in enumerate(hours):
            evs, n, ok = hour_events(h, lo, hi)
            st["lines"] += n
            if not ok:
                st["missing"].append(hour_key(h))
            for k, ts, rid, actor, name, desc in evs:
                st["events"] += 1
                if k == "C":
                    cf.write("%d\t%d\t%s\t%s\n" % (rid, ts, name, desc))
                    continue
                d = (stars if k == "W" else forks).setdefault(rid, {})
                if actor not in d or ts < d[actor][0]:
                    d[actor] = (ts, name)
            if i % 24 == 0 or i == len(hours) - 1:
                print("%s lines=%d events=%d repos_starred=%d %.0fs" % (hour_key(h), n, st["events"], len(stars),
                                                                         time.time() - t0), flush=True)
    keep = {rid for rid, d in stars.items() if len(d) >= 2}
    creates = {}
    with gzip.open(ctmp, "rt") as cf:
        for line in cf:
            rid, ts, name, desc = line.rstrip("\n").split("\t", 3)
            rid = int(rid)
            if rid in keep and rid not in creates:
                creates[rid] = (int(ts), name, desc)
    os.remove(ctmp)
    with gzip.open(a.out, "wt") as out:
        for rid in sorted(keep):
            names = sorted({nm for _, nm in stars[rid].values()} | {nm for _, nm in forks.get(rid, {}).values()})
            row = {"id": rid, "names": names, "stars": sorted(t for t, _ in stars[rid].values()),
                   "forks": sorted(t for t, _ in forks.get(rid, {}).values())}
            if rid in creates:
                row["create_ts"], row["create_name"], row["desc"] = creates[rid]
            out.write(json.dumps(row, separators=(",", ":")) + "\n")
    st.update(seconds=round(time.time() - t0, 1), repos_starred=len(stars), repos_2plus_stars=len(keep),
              repos_forked=len(forks), creates_matched=len(creates))
    with open(a.out.replace(".jsonl.gz", ".stats.json"), "w") as f:
        json.dump(st, f)
    print(json.dumps(st))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--block", required=True, choices=sorted(BLOCKS))
    ap.add_argument("--out", required=True)
    ap.add_argument("--max-hours", type=int, default=0, help="debug: only the first N hours")
    ap.add_argument("--repair", default="", help="comma-separated hours (YYYY-MM-DD-H) to re-stream only")
    a = ap.parse_args()
    if a.repair:
        cmd_repair(a)
    else:
        cmd_block(a)


if __name__ == "__main__":
    sys.exit(main())
