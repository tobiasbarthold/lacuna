"""Fast end-to-end test on a synthetic fixture: features -> backtest -> export (< 1 min)."""
from __future__ import annotations

import json
import math
import os
import sys
from datetime import date, datetime, timedelta, timezone

import numpy as np

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from common import arxiv_fields, arxiv_is_bio, primary_field  # noqa: E402
from features import PaperData, grade, label_c12, percentiles  # noqa: E402
from metrics import ndcg_at  # noqa: E402
import backtest  # noqa: E402
import problems  # noqa: E402

CATS = {"ai": ["cs.LG", "cs.CL cs.AI", "cs.CV"], "math": ["math.CO", "math.NT math.AG"], "physics": ["hep-th", "quant-ph cs.LG"]}


def make_fixture(n_per_day=9, seed=0):
    rng = np.random.default_rng(seed)
    dim = 16
    topics = rng.normal(size=(6, dim))
    corpus = {k: [] for k in ("id", "title", "abstract", "categories", "license", "created", "pfield")}
    embs, labels, hn, hf = [], {}, {}, {}
    d, i = date(2021, 10, 1), 0
    while d <= date(2024, 12, 31):
        for _ in range(n_per_day):
            f = ["ai", "math", "physics"][i % 3]
            cats = CATS[f][i % len(CATS[f])]
            t = rng.integers(6)
            e = topics[t] + 0.7 * rng.normal(size=dim)
            hot = rng.random() < 0.15
            aid = "%02d%02d.%05d" % (d.year % 100, d.month, i)
            corpus["id"].append(aid)
            corpus["title"].append("Paper %d: on topic %d" % (i, t))
            corpus["abstract"].append(("We study topic %d. " % t) * (5 + i % 7) + ("Code: github.com/x/y" if hot else ""))
            corpus["categories"].append(cats)
            corpus["license"].append("http://creativecommons.org/licenses/by/4.0/")
            corpus["created"].append(d.isoformat())
            corpus["pfield"].append(primary_field(cats.split()))
            embs.append(e / np.linalg.norm(e))
            ts = datetime(d.year, d.month, d.day, tzinfo=timezone.utc).timestamp()
            pts = int(rng.integers(20, 400)) if hot else 0
            if pts:
                hn[aid] = [{"arxiv_id": aid, "points": pts, "comments": pts // 3, "created_at_i": int(ts) + 3600}]
            if hot and d >= date(2023, 5, 4):
                hf[aid] = [{"arxiv_id": aid, "date": (d + timedelta(days=1)).isoformat(), "upvotes": pts // 10, "github": ""}]
            cites = rng.poisson(1 + (25 if hot else 0) + 20 * (t == 2))
            labels[aid] = {"arxiv_id": aid, "counts_by_year": {str(d.year): cites, str(d.year + 1): 2 * cites}}
            i += 1
        d += timedelta(days=1)
    return PaperData(corpus, np.array(embs, dtype=np.float32), labels, hn, hf)


def test_helpers():
    assert arxiv_fields(["math-ph"]) == ["math", "physics"]
    assert arxiv_fields(["physics.bio-ph"]) == []
    assert primary_field(["cs.DS", "math.CO"]) == "math"
    assert arxiv_is_bio(["cs.LG"], "Deep learning for cancer detection")
    assert not arxiv_is_bio(["cs.LG"], "Scaling laws for transformers")
    assert label_c12({"2023": 4, "2024": 12}, date(2023, 4, 10)) == 4 + 12 * 3 / 12
    assert percentiles([0, 0, 5]) == [1 / 3, 1 / 3, 5 / 6]
    assert [grade(p) for p in (0.1, 0.6, 0.9, 0.97, 0.995)] == [0, 1, 2, 3, 4]
    s = np.array([3.0, 2.0, 1.0])
    assert math.isclose(ndcg_at(s, np.array([2, 1, 0]), 50, np.zeros(3)), 1.0)
    assert ndcg_at(-s, np.array([2, 1, 0]), 50, np.zeros(3)) < 1.0


def test_backtest_end_to_end(tmp_path):
    data = make_fixture()
    assert len(data.rows) > 2500
    assert np.isnan(data.raw["hf_upvotes"][0])  # before HF Daily Papers existed
    grid = {"num_leaves": [7], "min_data_in_leaf": [5], "pca_dims": [0, 4]}
    params = dict(backtest.BASE_PARAMS, num_threads=1)
    res = backtest.run_papers(data, "fixture", str(tmp_path), grid=grid, base_params=params, max_rounds=200,
                              n_clusters=6, bootstrap_n=200, n_vectors=10, log=lambda *_: None)
    o = res["test"]["overall"]
    assert o["lightgbm"]["ndcg50"] > o["recency"]["ndcg50"]
    assert res["gate_passed"]
    for f in ("ranker.txt", "features.json", "testvectors.json"):
        assert os.path.getsize(tmp_path / f) > 0
    spec = json.loads((tmp_path / "features.json").read_text())
    vec = json.loads((tmp_path / "testvectors.json").read_text())
    assert vec["feature_names"] == [x["name"] for x in spec["features"]]
    assert len(vec["rows"]) == 10 and vec["rows"][0][vec["feature_names"].index("hf_upvotes")] is None


def test_problem_score():
    rows = [
        {"id": "a", "pageviews_30d": 90000, "citations": 400, "prize_usd": 1_000_000, "new_papers_90d": 12,
         "pagerank": 0.01, "partial_results": 3, "has_lean": True, "difficulty": "hard"},
        {"id": "b", "pageviews_30d": 0, "citations": 0, "prize_usd": 0, "new_papers_90d": 0,
         "pagerank": 0.0001, "partial_results": 0, "has_lean": False, "difficulty": ""},
    ]
    s = problems.score_all(rows)
    assert s["a"]["score"] > s["b"]["score"]
    assert 0 <= s["b"]["score"] <= 1 and 0 <= s["a"]["score"] <= 1
