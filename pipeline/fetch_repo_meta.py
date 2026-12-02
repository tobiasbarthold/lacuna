"""Current GitHub metadata for the GH Archive repo sample (label + day-1 text fields).

Input: pipeline/data/gharchive/repos_<block>.jsonl.gz (artifacts of .github/workflows/gharchive.yml).
Only repos that can reach >= 2 stars within 7 days of creation are looked up (superset test on the
GH Archive times: the creation event, else the first star, starts the window). GraphQL `nodes(ids:)`
with 100 repositories per request (node ids are derived from the numeric id), via `gh api graphql`
(free, the CLI's own auth, ~1 point per request, 3 in parallel). Deleted / now-private repos come back as null and
are recorded as missing. Resumable cache: pipeline/data/gharchive/meta.jsonl.

  python fetch_repo_meta.py [--blocks 2024a,2025a]
"""
from __future__ import annotations

import argparse
import base64
import glob
import gzip
import json
import os
import struct
import subprocess
import time
from concurrent.futures import ThreadPoolExecutor

from common import DATA

GH_DIR = os.path.join(DATA, "gharchive")
META = os.path.join(GH_DIR, "meta.jsonl")
WEEK = 7 * 86400
WORKERS = 3  # concurrent GraphQL requests (~3 s each; secondary limit allows far more)

QUERY = """query($ids: [ID!]!) { nodes(ids: $ids) { ... on Repository {
  databaseId nameWithOwner createdAt isFork isArchived stargazerCount forkCount description homepageUrl
  primaryLanguage { name } licenseInfo { spdxId } repositoryTopics(first: 20) { nodes { topic { name } } } } } }"""


def node_id(db_id: int) -> str:
    """GitHub next-gen node id of a repository: "R_" + base64url(msgpack([0, id]))."""
    return "R_" + base64.urlsafe_b64encode(b"\x92\x00\xce" + struct.pack(">I", db_id)).decode().rstrip("=")


def load_block(path: str):
    with gzip.open(path, "rt") as f:
        for line in f:
            yield json.loads(line)


def may_qualify(r: dict) -> bool:
    t0 = r.get("create_ts") or r["stars"][0]
    return sum(1 for t in r["stars"] if t <= t0 + WEEK) >= 2


def graphql(ids, tries=5):
    args = ["gh", "api", "graphql", "-f", "query=" + QUERY]
    for i in ids:
        args += ["-f", "ids[]=" + node_id(i)]
    for k in range(tries):
        p = subprocess.run(args, capture_output=True, text=True)
        out = p.stdout.strip()
        if out.startswith("{"):
            d = json.loads(out)
            if d.get("data") and "nodes" in d["data"]:
                return d["data"]["nodes"]
        msg = (p.stderr + out)[:300]
        print("graphql retry %d: %s" % (k, msg), flush=True)
        time.sleep(30 if "rate limit" in msg.lower() else 5 * (k + 1))
    raise RuntimeError("graphql failed")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--blocks", default="")
    a = ap.parse_args()
    paths = sorted(glob.glob(os.path.join(GH_DIR, "repos_*.jsonl.gz")))
    if a.blocks:
        paths = [p for p in paths if os.path.basename(p)[6:-9] in a.blocks.split(",")]
    done = set()
    if os.path.exists(META):
        with open(META) as f:
            done = {json.loads(line)["id"] for line in f if line.strip()}
    todo = []
    for p in paths:
        n = 0
        for r in load_block(p):
            if may_qualify(r):
                n += 1
                if r["id"] not in done:
                    todo.append(r["id"])
        print("%s: %d repos may reach 2 stars in 7 days" % (os.path.basename(p), n), flush=True)
    todo = sorted(set(todo))
    print("to fetch: %d (%d requests)" % (len(todo), (len(todo) + 99) // 100), flush=True)
    t0 = time.time()
    batches = [todo[k:k + 100] for k in range(0, len(todo), 100)]
    with open(META, "a") as out, ThreadPoolExecutor(WORKERS) as ex:
        for k, (ids, nodes) in enumerate(zip(batches, ex.map(graphql, batches))):
            for i, n in zip(ids, nodes):
                if not n or not n.get("databaseId"):
                    row = {"id": i, "missing": True}
                else:
                    row = {"id": i, "name": n["nameWithOwner"], "created_at": n["createdAt"], "fork": n["isFork"],
                           "archived": n["isArchived"], "stars": n["stargazerCount"], "forks": n["forkCount"],
                           "description": n.get("description") or "", "homepage": n.get("homepageUrl") or "",
                           "language": (n.get("primaryLanguage") or {}).get("name", ""),
                           "license": (n.get("licenseInfo") or {}).get("spdxId", ""),
                           "topics": [t["topic"]["name"] for t in (n.get("repositoryTopics") or {}).get("nodes", [])]}
                out.write(json.dumps(row, separators=(",", ":")) + "\n")
            out.flush()
            if k % 20 == 0:
                print("%d/%d %.0fs" % (min((k + 1) * 100, len(todo)), len(todo), time.time() - t0), flush=True)
    print("done %.0fs" % (time.time() - t0))


if __name__ == "__main__":
    main()
