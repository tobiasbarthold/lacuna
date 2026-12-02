"""pipeline/embed/specter_link.py on a tiny database with a fake encoder (no torch, no download)."""
from __future__ import annotations

import gzip
import json
import os
import sqlite3
import struct
import sys
import time

import numpy as np

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "embed"))

import specter_link as SL  # noqa: E402

WORDS = ["warp", "drive", "prime", "gap", "graph", "color", "spin", "glass"]


def fake_vec(text, dim):
    v = np.zeros(dim, np.float32)
    for i, w in enumerate(WORDS):
        v[i] = text.lower().count(w)
    v[len(WORDS)] = 0.2  # keep empty texts non-zero
    return v / np.linalg.norm(v)


def make_db(path, now):
    con = sqlite3.connect(path)
    con.executescript("""
        CREATE TABLE problems (id TEXT PRIMARY KEY, title TEXT, statement TEXT);
        CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT, summary TEXT, published_at INTEGER, first_seen_at INTEGER, kind TEXT);
        CREATE TABLE vectors (owner_kind TEXT, owner_id TEXT, model TEXT, dim INTEGER, blob BLOB);
    """)
    probs = [("p:warp", "Warp drive", "Is a warp drive possible?"), ("p:warp2", "Warp drive energy", "warp drive warp"),
             ("p:prime", "Twin primes", "prime gap prime gap"), ("p:graph", "Graph colouring", "graph color graph")]
    con.executemany("INSERT INTO problems VALUES (?,?,?)", probs)
    day = 86400
    con.executemany("INSERT INTO items VALUES (?,?,?,?,?,?)", [
        ("i:warp", "Warp drives", "warp drive warp drive", now - day, now - day, "paper"),
        ("i:prime", "Prime gaps", "prime gap results", now - 2 * day, now - 2 * day, "question"),
        ("i:old", "Old warp", "warp drive", now - 400 * day, now - 400 * day, "paper"),
        ("i:hn", "Warp drive news", "", now - day, now - day, "post"),  # title only: covered, never linked
    ])
    for pid, title, st in probs:  # potion vectors as Go stores them (int8 + scale)
        v = fake_vec(title + ". " + st, 256)
        scale = np.abs(v).max() / 127
        q = np.round(v / scale).astype(np.int8)
        con.execute("INSERT INTO vectors VALUES ('problem', ?, 'potion-science-32M', 256, ?)",
                    (pid, b"\x01" + struct.pack("<f", scale) + q.tobytes()))
    con.commit()
    con.close()


def run(tmp_path, monkeypatch, *extra):
    calls = []

    def fake_load(threads):
        def enc(texts):
            calls.append(len(texts))
            return np.stack([fake_vec(t, SL.DIM) for t in texts])
        return enc
    monkeypatch.setattr(SL, "load_specter", fake_load)
    out = str(tmp_path / "knn.tsv.gz")
    stats = str(tmp_path / "stats.json")
    monkeypatch.setattr(sys, "argv", ["specter_link.py", "--db", str(tmp_path / "x.db"), "--cache", str(tmp_path / "cache"),
                                      "--out", out, "--stats", stats, "--floor", "0.5", "--related-floor", "-100", *extra])
    SL.main()
    with gzip.open(out, "rt") as f:
        lines = [l.rstrip("\n").split("\t") for l in f]
    return lines, json.load(open(stats)), calls


def test_specter_link(tmp_path, monkeypatch):
    make_db(str(tmp_path / "x.db"), int(time.time()))
    lines, stats, calls = run(tmp_path, monkeypatch)
    head = lines[0]
    assert head[:2] == ["#lacuna-knn", "v1"] and "model=specter2" in head and "related=ensemble" in head
    assert stats["problems"] == 4 and stats["items_window"] == 2 and stats["embedded"] == 6 and calls == [6]
    assert [l[1] for l in lines if l[0] == "X"] == ["i:warp", "i:prime", "i:hn"]  # the 400-day-old item is outside the window
    assert not [l for l in lines if l[0] == "I" and l[1] == "i:hn"]
    item = {(l[1], l[2]): float(l[3]) for l in lines if l[0] == "I"}
    best = max((v, p) for (i, p), v in item.items() if i == "i:warp")
    assert best[1] in ("p:warp", "p:warp2") and best[0] > 0.9
    rel = [l for l in lines if l[0] == "P"]
    assert rel and all(len(l) == 5 and l[1] != l[2] for l in rel)
    top = {}
    for l in rel:
        top.setdefault(l[1], []).append((float(l[3]), l[2]))
    assert max(top["p:warp"])[1] == "p:warp2"  # ensemble score: both spaces agree
    assert not [l for l in lines if l[0] == "N"]
    # second run: everything comes from the cache
    lines2, stats2, calls2 = run(tmp_path, monkeypatch)
    assert stats2["embedded"] == 0 and stats2["cached"] == 6 and calls2 == [] and lines2 == lines
    # a changed text is re-embedded, a deleted problem leaves the cache
    con = sqlite3.connect(str(tmp_path / "x.db"))
    con.execute("UPDATE problems SET statement = 'graph color' WHERE id = 'p:graph'")
    con.execute("DELETE FROM problems WHERE id = 'p:prime'")
    con.commit()
    con.close()
    _, stats3, calls3 = run(tmp_path, monkeypatch)
    assert stats3["embedded"] == 1 and calls3 == [1] and stats3["cache_rows"] == 5


def test_specter_link_budget(tmp_path, monkeypatch):
    make_db(str(tmp_path / "x.db"), int(time.time()))
    monkeypatch.setattr(SL, "CHUNK", 2)
    now = time.time()
    t = iter(range(0, 100_000, 100))  # every time.time() call advances 100 s: budget hit after the first chunk
    monkeypatch.setattr(SL.time, "time", lambda: now + next(t))
    lines, stats, _ = run(tmp_path, monkeypatch, "--budget-min", "1")
    assert stats["embedded"] == 2 and stats["missing_problems"] == 4
    assert {l[1] for l in lines if l[0] == "N"} == {"p:warp", "p:warp2", "p:prime", "p:graph"}
    assert [l[1] for l in lines if l[0] == "X"] == ["i:warp", "i:prime", "i:hn"]  # items first


def test_specter_link_shards(tmp_path, monkeypatch):
    make_db(str(tmp_path / "x.db"), int(time.time()))
    calls = []

    def fake_load(threads):
        def enc(texts):
            calls.append(len(texts))
            return np.stack([fake_vec(t, SL.DIM) for t in texts])
        return enc
    monkeypatch.setattr(SL, "load_specter", fake_load)
    db = str(tmp_path / "x.db")
    for i in range(3):
        monkeypatch.setattr(sys, "argv", ["specter_link.py", "--db", db, "--cache", str(tmp_path / ("s%d" % i)), "--shard", "%d/3" % i])
        SL.main()
    assert sum(calls) == 6  # every row in exactly one shard
    merge = []
    for i in range(3):
        merge += ["--merge", str(tmp_path / ("s%d" % i))]
    lines, stats, calls2 = run(tmp_path, monkeypatch, *merge)
    assert stats["embedded"] == 0 and stats["cached"] == 6 and stats["cache_rows"] == 6 and calls2 == []
    assert stats["missing_problems"] == 0 and [l[1] for l in lines if l[0] == "X"] == ["i:warp", "i:prime", "i:hn"]
