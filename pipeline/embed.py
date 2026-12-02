"""Document embeddings for the ranking pipeline (pluggable encoder).

Encoders are named "<backend>:<hf repo>"; the default is model2vec:minishlab/potion-science-32M
(static token table + mean pooling + L2 norm, so the Go side can reproduce it without a
transformer). Model files are downloaded once with the standard library into
pipeline/models/<repo> and loaded offline. Doc text = title + ". " + abstract.

To try another model: add a backend to ENCODERS (or use another model2vec repo) and run
  python retrain.py --encoder model2vec:minishlab/potion-base-32M
Embeddings are cached per encoder in data/emb_<slug>.npy (float16, rows = corpus order).

  python embed.py [--encoder NAME]
"""
from __future__ import annotations

import argparse
import os
import re

import numpy as np

from common import DATA, ROOT, download, http_json

DEFAULT_ENCODER = "model2vec:minishlab/potion-science-32M"
MODELS = os.path.join(ROOT, "models")


def slug(name: str) -> str:
    return re.sub(r"[^a-zA-Z0-9]+", "_", name).strip("_").lower()


def fetch_hf_repo(repo: str, files=None) -> str:
    """Download a Hugging Face model repo (top-level files only) into pipeline/models."""
    dest = os.path.join(MODELS, repo.replace("/", "__"))
    os.makedirs(dest, exist_ok=True)
    if files is None:
        tree = http_json("https://huggingface.co/api/models/%s/tree/main" % repo, cache=False)
        files = [x["path"] for x in tree if x["type"] == "file" and not x["path"].startswith(".")
                 and x["path"].split(".")[-1] in ("json", "safetensors", "txt")]
    for f in files:
        p = os.path.join(dest, f)
        if not os.path.exists(p):
            download("https://huggingface.co/%s/resolve/main/%s" % (repo, f), p)
    return dest


class Model2Vec:
    def __init__(self, repo: str):
        from model2vec import StaticModel
        path = fetch_hf_repo(repo, ["config.json", "model.safetensors", "tokenizer.json"])
        self.model = StaticModel.from_pretrained(path)
        self.dim = self.model.dim

    def encode(self, texts):
        return self.model.encode(list(texts), batch_size=4096, show_progress_bar=False).astype(np.float32)


ENCODERS = {"model2vec": Model2Vec}


def get_encoder(name: str = DEFAULT_ENCODER):
    backend, repo = name.split(":", 1)
    return ENCODERS[backend](repo)


def doc_text(title: str, abstract: str) -> str:
    return (title or "").strip() + ". " + (abstract or "").strip()


def normalize(v: np.ndarray) -> np.ndarray:
    n = np.linalg.norm(v, axis=1, keepdims=True)
    return v / np.maximum(n, 1e-12)


def corpus_embeddings(encoder: str = DEFAULT_ENCODER) -> np.ndarray:
    """Embeddings of data/arxiv_corpus.parquet in corpus row order (computed once, cached)."""
    out = os.path.join(DATA, "emb_%s.npy" % slug(encoder))
    if os.path.exists(out):
        return np.load(out).astype(np.float32)
    import pyarrow.parquet as pq
    t = pq.read_table(os.path.join(DATA, "arxiv_corpus.parquet"), columns=["title", "abstract"])
    texts = [doc_text(a, b) for a, b in zip(t.column("title").to_pylist(), t.column("abstract").to_pylist())]
    enc = get_encoder(encoder)
    parts = [enc.encode(texts[i:i + 50000]) for i in range(0, len(texts), 50000)]
    emb = normalize(np.concatenate(parts)).astype(np.float16)
    np.save(out, emb)
    return emb.astype(np.float32)


if __name__ == "__main__":
    ap = argparse.ArgumentParser()
    ap.add_argument("--encoder", default=DEFAULT_ENCODER)
    a = ap.parse_args()
    e = corpus_embeddings(a.encoder)
    print("embeddings:", e.shape)
