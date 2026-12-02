"""One-command retrain: fetch (cached) -> embed -> backtest papers + repos -> export model files.

  pipeline/.venv/bin/python pipeline/retrain.py [--encoder model2vec:minishlab/potion-science-32M] [--skip-fetch]

Writes internal/rank/model/{ranker.txt,features.json,testvectors.json} (+ kinds/repo/ when the repo model
passes its gate) and pipeline/results/backtest_{papers,repos}.json. The repo backtest needs the GH Archive
artifacts of .github/workflows/gharchive.yml in pipeline/data/gharchive/ (see pipeline/README.md). All downloads are cached under pipeline/data
(gitignored), so a rerun only re-fetches what is missing. Note: OpenAlex allows ~1000 keyless
requests/day; the label fetch needs ~520 (it stops cleanly and resumes from the cache).
"""
from __future__ import annotations

import argparse
import os
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))


def step(*args):
    print("==>", " ".join(args), flush=True)
    subprocess.run([sys.executable, os.path.join(HERE, args[0])] + list(args[1:]), check=True, cwd=HERE)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--encoder", default="model2vec:minishlab/potion-science-32M")
    ap.add_argument("--skip-fetch", action="store_true")
    a = ap.parse_args()
    if not a.skip_fetch:
        if not os.path.exists(os.path.join(HERE, "data", "arxiv_corpus.parquet")):
            step("fetch_arxiv.py")
        step("fetch_signals.py")
        step("fetch_openalex.py")
        if os.path.isdir(os.path.join(HERE, "data", "gharchive")):
            step("fetch_repo_meta.py")
    step("embed.py", "--encoder", a.encoder)
    step("backtest.py", "--encoder", a.encoder)
    if os.path.exists(os.path.join(HERE, "data", "gharchive", "meta.jsonl")):
        step("repos.py")


if __name__ == "__main__":
    main()
