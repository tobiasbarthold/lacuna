"""Repo backtest (GH Archive) on a synthetic fixture + Go/Python keyword sync."""
from __future__ import annotations

import gzip
import json
import math
import os
import re
import sys
from datetime import datetime, timezone

import numpy as np

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

import fetch_repo_meta  # noqa: E402
import gharchive  # noqa: E402
import repos  # noqa: E402
from backtest import BASE_PARAMS, fit_lgb  # noqa: E402
from common import FIELD_KEYWORDS, REPO, classify  # noqa: E402


def test_keywords_match_go():
    go = open(os.path.join(REPO, "internal", "feed", "classify.go")).read()
    block = go[go.index("var fieldKeywords"):go.index("// bioKeywords")]
    for f, body in re.findall(r"model\.Field(\w+): \{(.*?)\n\t\},", block, re.S):
        assert FIELD_KEYWORDS[f.lower()] == re.findall(r'"([^"]*)"', body), f
    assert classify("ggml org llama.cpp LLM inference") == ["ai"]
    assert classify("lean4 formalization of the Fermat conjecture") == ["math"]
    assert classify("a todo app") == []


def test_node_id_and_blocks():
    assert fetch_repo_meta.node_id(612354784) == "R_kgDOJH_K4A"  # ggml-org/llama.cpp
    for name, (start, weeks, split) in gharchive.BLOCKS.items():
        hours = gharchive.block_hours(name)
        assert len(hours) == (weeks + 1) * 7 * 24 and hours[0].weekday() == 0
        assert split in ("train", "val", "test") and hours[-1] < datetime(2025, 9, 1, tzinfo=timezone.utc)
    line = (b'{"type":"WatchEvent","actor":{"id":7},"repo":{"id":100,"name":"a/b"},"payload":{"action":"started"},'
            b'"created_at":"2024-02-05T01:02:03Z"}')
    assert gharchive.parse(line, 50, 150)[:4] == ("W", 1707094923, 100, 7)
    assert gharchive.parse(line, 101, 150) is None


def _fixture(tmp_path, rng):
    gh_dir = tmp_path / "gh"
    gh_dir.mkdir()
    meta, rid = {}, 1000
    topics = [("machine-learning", "neural network training"), ("physics", "plasma simulation"),
              ("mathematics", "theorem prover"), ("lean4", "formal proofs"), ("quantum-computing", "qubit compiler")]
    for b in ("2023a", "2023c", "2024c", "2025a"):
        start = int(gharchive.block_start(b).timestamp())
        with gzip.open(gh_dir / ("repos_%s.jsonl.gz" % b), "wt") as f:
            for _ in range(500):
                rid += 1
                created = start + int(rng.integers(0, 21 * 86400))
                quality = rng.normal()
                n = int(rng.poisson(math.exp(1.2 + 0.8 * quality))) + 2
                stars = sorted(created + int(x) for x in rng.exponential(3 * 86400, size=n))
                t, d = topics[int(rng.integers(0, len(topics)))]
                desc = ("%s with paper" % d) if quality > 1 else d
                f.write(json.dumps({"id": rid, "names": ["o/r%d" % rid], "stars": stars, "forks": stars[: n // 4],
                                    "create_ts": created, "create_name": "o/r%d" % rid, "desc": desc}) + "\n")
                meta[rid] = {"id": rid, "name": "o/r%d" % rid, "fork": False, "archived": False,
                             "created_at": datetime.fromtimestamp(created, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
                             "stars": int(n * math.exp(1.5 * quality + rng.normal())), "forks": 0,
                             "description": desc, "language": "Python", "license": "MIT", "topics": [t]}
    return str(gh_dir), meta


def test_repo_backtest_end_to_end(tmp_path):
    rng = np.random.default_rng(3)
    gh_dir, meta = _fixture(tmp_path, rng)
    blocks = ["2023a", "2023c", "2024c", "2025a"]
    rs, st = repos.build(blocks, gh_dir=gh_dir, meta=meta, log=lambda *_: None)
    assert st["population"] == len(rs) > 1500 and {r["split"] for r in rs} == {"train", "val", "test"}
    emb = rng.normal(size=(len(rs), 16)).astype(np.float32)
    emb /= np.linalg.norm(emb, axis=1, keepdims=True)
    out = tmp_path / "model"
    variants = [("signals", ("signal",), 0), ("signals+text+pca", ("signal", "text"), 4)]
    res = repos.run(rs, emb, str(out), bootstrap_n=200, variants=variants,
                    grid={"num_leaves": [7], "min_data_in_leaf": [20]}, n_vectors=20, log=lambda *_: None)
    o = res["test"]["overall"]
    assert set(o) == {"recency", "signals", "signals_stars", "signals_gravity", "lightgbm"}
    assert o["lightgbm"]["ndcg50"] > o["recency"]["ndcg50"]
    # export path (the shipped model is only written when the gate passes; exercise it directly)
    rows = repos.expand(rs)
    fz = repos.RepoFeaturizer(("signal", "text"), 4).fit(rs, rows, emb, np.arange(len(rows)))
    X = fz.transform(rs, rows, emb)
    bst = fit_lgb(X, np.array([r["grade"] for r in rows]), [r["query"] for r in rows],
                  dict(BASE_PARAMS, num_leaves=7, min_data_in_leaf=20), 20)
    repos.export(bst, fz, X, str(out), 20)
    spec = json.loads((out / "features.json").read_text())
    vec = json.loads((out / "testvectors.json").read_text())
    assert spec["kind"] == "repo" and [f["name"] for f in spec["features"]] == vec["feature_names"]
    assert all(("signal" in f) or ("builtin" in f) for f in spec["features"])
    assert len(spec["constants"]["pca_components"]) == 4 and len(vec["rows"]) == 20
    assert (out / "ranker.txt").read_text().splitlines()[1] == "version=v3"
