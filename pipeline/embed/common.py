"""Shared helpers for the embedding evaluation (package C).

Standard-library downloads, identified as Lacuna, spaced per host and cached on disk
under pipeline/embed/data/cache (gitignored).
"""
from __future__ import annotations

import hashlib
import json
import os
import re
import time
import urllib.error
import urllib.request
from typing import Dict, Optional

ROOT = os.path.dirname(os.path.abspath(__file__))
DATA = os.path.join(ROOT, "data")
CACHE = os.path.join(DATA, "cache")
MODELS = os.path.join(ROOT, "models")
REPO = os.path.dirname(os.path.dirname(ROOT))
CORPUS = os.path.join(REPO, "pipeline", "data", "arxiv_corpus.parquet")  # built by D1's fetch_arxiv.py

USER_AGENT = "lacuna/0.1 (+https://github.com/tobiasbarthold/lacuna)"
_last: Dict[str, float] = {}


def http_get(url: str, min_interval: float = 0.4, retries: int = 4, timeout: float = 120.0) -> bytes:
    h = hashlib.sha1(url.encode()).hexdigest()
    host = url.split("/")[2]
    path = os.path.join(CACHE, re.sub(r"[^a-z0-9.]", "_", host.lower()), h[:2], h)
    if os.path.exists(path):
        with open(path, "rb") as f:
            return f.read()
    delay = 2.0
    for attempt in range(retries):
        wait = _last.get(host, 0) + min_interval - time.time()
        if wait > 0:
            time.sleep(wait)
        _last[host] = time.time()
        try:
            req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
            with urllib.request.urlopen(req, timeout=timeout) as r:
                body = r.read()
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path + ".tmp", "wb") as f:
                f.write(body)
            os.replace(path + ".tmp", path)
            return body
        except urllib.error.HTTPError as e:
            if e.code == 429:
                raise
            if e.code >= 500 and attempt < retries - 1:
                time.sleep(delay)
                delay *= 2
                continue
            raise
        except (urllib.error.URLError, TimeoutError, ConnectionError):
            if attempt < retries - 1:
                time.sleep(delay)
                delay *= 2
                continue
            raise
    raise RuntimeError("unreachable")


def http_json(url: str, **kw):
    return json.loads(http_get(url, **kw))


def download(url: str, dest: str) -> str:
    if os.path.exists(dest):
        return dest
    os.makedirs(os.path.dirname(dest), exist_ok=True)
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    with urllib.request.urlopen(req, timeout=600) as r, open(dest + ".tmp", "wb") as f:
        while True:
            b = r.read(1 << 20)
            if not b:
                break
            f.write(b)
    os.replace(dest + ".tmp", dest)
    return dest


def fetch_hf(repo: str, files) -> str:
    """Download selected files of a Hugging Face repo into pipeline/embed/models/<repo>."""
    dest = os.path.join(MODELS, repo.replace("/", "__"))
    for f in files:
        download("https://huggingface.co/%s/resolve/main/%s" % (repo, f), os.path.join(dest, f))
    return dest


def abstract_from_index(inv) -> str:
    """OpenAlex abstract_inverted_index -> text."""
    if not inv:
        return ""
    pos = []
    for w, idx in inv.items():
        for i in idx:
            pos.append((i, w))
    pos.sort()
    return " ".join(w for _, w in pos)


def read_jsonl(path):
    with open(path) as f:
        return [json.loads(l) for l in f if l.strip()]


def write_jsonl(path, rows):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path + ".tmp", "w") as f:
        for r in rows:
            f.write(json.dumps(r, ensure_ascii=False) + "\n")
    os.replace(path + ".tmp", path)
