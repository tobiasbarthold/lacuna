"""Export a model2vec model to Lacuna's quantized static-embedding file (read by internal/embed).

Layout (little endian):
  "LCNEMB01" | uint32 header length | header JSON
  vocab: vocab_size x (uint16 byte length + UTF-8 token), in token-id order
  [mapping: vocab_size x int32]   if header.has_mapping (token id -> embedding row)
  [weights: vocab_size x float32] if header.has_weights (per-token pooling weight)
  scales: rows x float32 (int8 row scale: value = q * scale)
  data:   rows x dim x int8

  .venv/bin/python export_model.py <model dir> <out file> --name NAME --source HF_REPO [--license MIT]
  .venv/bin/python export_model.py ... --parity <testdata json>   # also write Go parity vectors
"""
from __future__ import annotations

import argparse
import base64
import json
import os
import struct

import numpy as np

MAGIC = b"LCNEMB01"


def load(model_dir):
    from safetensors.numpy import load_file
    t = load_file(os.path.join(model_dir, "model.safetensors"))
    with open(os.path.join(model_dir, "tokenizer.json")) as f:
        tok = json.load(f)
    with open(os.path.join(model_dir, "config.json")) as f:
        cfg = json.load(f)
    return t, tok, cfg


def tokenizer_spec(tok):
    n, p, m = tok["normalizer"], tok["pre_tokenizer"], tok["model"]
    if m["type"] != "WordPiece" or n["type"] != "BertNormalizer" or p["type"] != "BertPreTokenizer":
        raise SystemExit("unsupported tokenizer: %s / %s / %s" % (n["type"], p["type"], m["type"]))
    strip = n.get("strip_accents")
    return {
        "type": "WordPiece",
        "clean_text": bool(n.get("clean_text", True)),
        "handle_chinese_chars": bool(n.get("handle_chinese_chars", True)),
        "strip_accents": bool(n.get("lowercase", True) if strip is None else strip),
        "lowercase": bool(n.get("lowercase", True)),
        "unk_token": m["unk_token"],
        "continuing_subword_prefix": m.get("continuing_subword_prefix", "##"),
        "max_input_chars_per_word": int(m.get("max_input_chars_per_word", 100)),
        # added tokens are matched on the raw text before normalization (normalized=false)
        "added_tokens": [{"id": a["id"], "content": a["content"], "normalized": a.get("normalized", False)}
                         for a in tok.get("added_tokens") or []],
    }


def export(model_dir, out, name, source, license_):
    t, tok, cfg = load(model_dir)
    emb = t["embeddings"].astype(np.float32)
    vocab = tok["model"]["vocab"]
    tokens = [None] * len(vocab)
    for s, i in vocab.items():
        tokens[i] = s
    assert all(x is not None for x in tokens)
    weights = t.get("weights")
    mapping = t.get("mapping")
    rows, dim = emb.shape
    if mapping is None and rows != len(tokens):
        raise SystemExit("rows %d != vocab %d without mapping" % (rows, len(tokens)))
    spec = tokenizer_spec(tok)
    unk_id = vocab.get(spec["unk_token"])
    header = {
        "format": 1, "name": name, "source": source, "license": license_, "dim": int(dim), "rows": int(rows),
        "vocab_size": len(tokens), "quant": "int8", "normalize": bool(cfg.get("normalize", True)),
        "median_token_length": int(np.median([len(x) for x in tokens])), "max_length": 512,
        "unk_id": -1 if unk_id is None else int(unk_id), "has_weights": weights is not None,
        "has_mapping": mapping is not None, "tokenizer": spec,
    }
    amax = np.abs(emb).max(axis=1)
    scales = (amax / 127.0).astype(np.float32)
    q = np.zeros_like(emb, dtype=np.int8)
    nz = scales > 0
    q[nz] = np.clip(np.rint(emb[nz] / scales[nz, None]), -127, 127).astype(np.int8)
    hj = json.dumps(header, ensure_ascii=False, sort_keys=True).encode()
    with open(out + ".tmp", "wb") as f:
        f.write(MAGIC)
        f.write(struct.pack("<I", len(hj)))
        f.write(hj)
        for s in tokens:
            b = s.encode("utf-8")
            f.write(struct.pack("<H", len(b)))
            f.write(b)
        if mapping is not None:
            f.write(np.asarray(mapping, dtype="<i4").tobytes())
        if weights is not None:
            f.write(np.asarray(weights, dtype="<f4").tobytes())
        f.write(scales.astype("<f4").tobytes())
        f.write(q.tobytes())
    os.replace(out + ".tmp", out)
    return header


PARITY_TEXTS = [
    "", " ", "Alcubierre warp drive", "alcubierre WARP drive!!", "Riemann hypothesis",
    "Erdős problem on arithmetic progressions", "Schrödinger equation with a δ-potential", "Hilbert's tenth problem",
    "The Collatz conjecture: does every orbit reach 1?", "Navier–Stokes existence and smoothness",
    "Let $f(n,k)$ be the minimal number such that $f(n,k) < c_k^n$ for all $n > 0$.",
    "∑_{n≥1} 1/n^s = ζ(s) for ℜ(s) > 1", "Graph neural networks for molecular property prediction",
    "Scaling laws for neural language models", "Attention Is All You Need", "LoRA: Low-Rank Adaptation of Large Language Models",
    "Quantum error correction below the surface code threshold", "Black hole information paradox and the Page curve",
    "AdS/CFT correspondence at finite N", "Twin prime conjecture (bounded gaps between primes)",
    "Is P = NP?", "Hadwiger–Nelson problem: chromatic number of the plane", "Goldbach's conjecture",
    "Sunflower conjecture of Erdős and Rado", "Cap sets in F_3^n and the polynomial method", "Hodge conjecture",
    "Yang–Mills existence and mass gap", "Kakeya conjecture in three dimensions", "Union-closed sets conjecture",
    "Diffusion models beat GANs on image synthesis", "Mixture-of-experts routing with top-2 gating",
    "Reinforcement learning from human feedback (RLHF)", "Strong cosmic censorship in general relativity",
    "Dark matter direct detection with xenon TPCs", "Topological insulators and Majorana zero modes",
    "Fractional quantum Hall effect at ν = 5/2", "the the the the", "naïve café résumé coöperate",
    "Ångström-scale imaging", "İstanbul and DİYARBAKIR", "straße STRASSE", "ﬁnite ﬁeld ligatures",
    "東京大学の研究", "数学 物理 人工智能", "한국어 텍스트", "Ελληνικά: θεώρημα του Φερμά", "Русский текст: гипотеза Пуанкаре",
    "العربية", "emoji 🚀 rocket 🧪", "tab\tseparated\nnewline\r\nend", "control\u0000char\u0007bell​zero-width",
    "soft­hyphen", "non breaking space", "x" * 150, "supercalifragilisticexpialidociousness",
    "pneumonoultramicroscopicsilicovolcanoconiosis", "[CLS] special [SEP] tokens [MASK] in text", "[UNK]",
    "C++ and C# and F#", "e-mail: someone@example.org, url https://arxiv.org/abs/2301.00001v2",
    "arXiv:2612.00059", "10.48550/arXiv.2612.00059", "1,000,000 $ prize ≈ €900k",
    "x^2 + y^2 = z^2 ; a_{n+1} = 3a_n + 1", "O(n log n) sorting lower bound", "f: ℝ → ℝ continuous",
    "∀ε>0 ∃δ>0", "«quoted» „German“ ‚single‘", "dash–en—em−minus", "ellipsis… and · middle dot",
    "UPPER lower MiXeD", "123456789 3.14159 2.71828", "self-supervised pre-training", "state-of-the-art",
    "Bose–Einstein condensate", "Lévy flights in turbulent media", "Gödel's incompleteness theorems",
    "Poincaré conjecture", "Noether's theorem", "Kähler manifolds", "Möbius function", "Dvořák",
    "über-efficient Transformer", "co-operation vs cooperation", "deep    learning   spaces",
    "A" * 5, "!!!???...", "'single quotes' and \"double quotes\"", "back`tick` and pipe|tilde~caret^",
    "Fermat's Last Theorem was proved by Wiles in 1995.",
    "We study the spectral gap of random regular graphs and prove Alon's conjecture.",
    "We introduce a new benchmark for mathematical reasoning with large language models.",
    "Gravitational waves from binary neutron star mergers constrain the equation of state.",
    "Let G be a finite group. Is every element a commutator?",
    "A long sentence " * 400,
    "Physics-informed neural networks (PINNs) for solving partial differential equations.",
    "Does there exist a Hadamard matrix of every order divisible by 4?",
    "Primes in arithmetic progressions; Siegel zeros; L-functions.",
    "Ricci flow with surgery on three-manifolds", "Sphere packing in dimension 8 and 24 (Viazovska)",
]


def write_parity(model_dir, out_json, name):
    from model2vec import StaticModel
    m = StaticModel.from_pretrained(model_dir)
    texts = PARITY_TEXTS[:100]
    assert len(texts) == 100, len(texts)
    v = m.encode(texts, show_progress_bar=False).astype(np.float32)
    ids = m.tokenize(texts[:60], max_length=512)
    with open(out_json, "w") as f:
        json.dump({"model": name, "texts": texts, "token_ids_first60": ids, "dim": int(v.shape[1]),
                   "vectors_f16_b64": base64.b64encode(v.astype("<f2").tobytes()).decode()}, f, ensure_ascii=False)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("model_dir")
    ap.add_argument("out")
    ap.add_argument("--name", required=True)
    ap.add_argument("--source", required=True)
    ap.add_argument("--license", default="MIT")
    ap.add_argument("--parity", default="")
    a = ap.parse_args()
    h = export(a.model_dir, a.out, a.name, a.source, a.license)
    print("wrote %s: %d x %d int8, vocab %d" % (a.out, h["rows"], h["dim"], h["vocab_size"]))
    if a.parity:
        write_parity(a.model_dir, a.parity, a.name)
        print("wrote", a.parity)


if __name__ == "__main__":
    main()
