"""Shared helpers for the Lacuna ranking pipeline.

Downloads use only the standard library (urllib), identify as Lacuna, are rate
limited per host and cached on disk under pipeline/data/cache (gitignored).
"""
from __future__ import annotations

import hashlib
import json
import os
import re
import time
import unicodedata
import urllib.error
import urllib.request
from datetime import date, datetime, timezone
from typing import Dict, List, Optional

ROOT = os.path.dirname(os.path.abspath(__file__))
DATA = os.path.join(ROOT, "data")
CACHE = os.path.join(DATA, "cache")
REPO = os.path.dirname(ROOT)
MODEL_DIR = os.path.join(REPO, "internal", "rank", "model")

USER_AGENT = "lacuna/0.1 (+https://github.com/tobiasbarthold/lacuna)"

FIELDS = ["ai", "math", "physics"]

_last_call: Dict[str, float] = {}


def _cache_path(url: str, data: Optional[bytes]) -> str:
    h = hashlib.sha1(url.encode() + (data or b"")).hexdigest()
    host = re.sub(r"[^a-z0-9.]", "_", url.split("/")[2].lower())
    return os.path.join(CACHE, host, h[:2], h + ".json")


def http_get(url: str, min_interval: float = 0.5, headers: Optional[Dict[str, str]] = None,
             cache: bool = True, retries: int = 5, timeout: float = 60.0) -> bytes:
    """GET url politely: on-disk cache, per-host spacing, backoff on 429/5xx."""
    path = _cache_path(url, None)
    if cache and os.path.exists(path):
        with open(path, "rb") as f:
            return f.read()
    host = url.split("/")[2]
    hdrs = {"User-Agent": USER_AGENT, "Accept": "application/json"}
    if headers:
        hdrs.update(headers)
    delay = 2.0
    for attempt in range(retries):
        wait = _last_call.get(host, 0) + min_interval - time.time()
        if wait > 0:
            time.sleep(wait)
        _last_call[host] = time.time()
        try:
            req = urllib.request.Request(url, headers=hdrs)
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                body = resp.read()
            if cache:
                os.makedirs(os.path.dirname(path), exist_ok=True)
                tmp = path + ".tmp"
                with open(tmp, "wb") as f:
                    f.write(body)
                os.replace(tmp, path)
            return body
        except urllib.error.HTTPError as e:
            if e.code in (429, 500, 502, 503, 504) and attempt < retries - 1:
                ra = e.headers.get("Retry-After")
                time.sleep(float(ra) if ra and ra.isdigit() else delay)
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


def download(url: str, dest: str, chunk: int = 1 << 20) -> None:
    """Stream a large file to dest (overwrites)."""
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    tmp = dest + ".part"
    with urllib.request.urlopen(req, timeout=120) as resp, open(tmp, "wb") as f:
        while True:
            b = resp.read(chunk)
            if not b:
                break
            f.write(b)
    os.replace(tmp, dest)


# ---- arXiv category -> Lacuna field (mirror of internal/feed/arxiv.go ArxivFields) ----

AI_CATS = {"cs.AI", "cs.LG", "cs.CL", "cs.CV", "cs.RO", "cs.NE", "cs.MA", "cs.IR", "stat.ML"}


def cat_fields(c: str) -> List[str]:
    c = c.strip()
    if c in AI_CATS:
        return ["ai"]
    if c.startswith("math.") or c in ("math", "math-ph"):
        return ["math", "physics"] if c in ("math-ph", "math.MP") else ["math"]
    if (c.startswith("hep-") or c in ("gr-qc", "quant-ph", "physics") or c.startswith("cond-mat")
            or c.startswith("astro-ph") or c.startswith("physics.") or c.startswith("nucl-")
            or c.startswith("nlin")):
        if c in ("physics.bio-ph", "physics.med-ph"):
            return []
        return ["physics"]
    return []


def arxiv_fields(cats: List[str]) -> List[str]:
    has = set()
    for c in cats:
        has.update(cat_fields(c))
    return [f for f in FIELDS if f in has]


def primary_field(cats: List[str]) -> Optional[str]:
    """Field used for the backtest query (field, week): the primary category's
    field, else the first mapped field of the cross-lists."""
    if cats:
        pf = cat_fields(cats[0])
        if pf:
            return pf[0]
    fs = arxiv_fields(cats)
    return fs[0] if fs else None


# Biology/medicine keywords (mirror of internal/feed/classify.go bioKeywords).
BIO_KEYWORDS = [
    "biology", "biological", "bioinformatic*", "biomedical", "biomedicine", "medical", "medicine", "clinical",
    "clinic*", "patient*", "disease*", "cancer*", "tumor*", "tumour*", "protein*", "genom*", "gene", "genes",
    "genetic*", "dna", "rna", "mrna", "chromatin", "cell biology", "single-cell", "enzyme*", "antibod*", "virus*",
    "viral", "pathology", "radiology", "drug discovery", "drug*", "healthcare", "health", "neuron*",
    "neuroscience", "brain", "molecular biology", "microbio*", "bacteri*", "vaccine*", "epidemi*", "ecology",
    "evolutionary biology", "species", "organism*", "biotech*", "pharma*", "ehr", "mri", "ct scan*", "x-ray*",
    "surgical", "surgery", "diagnos*", "alzheimer*", "covid*", "sars-cov-2", "immun*", "transcriptom*",
    "proteom*", "omics", "crispr", "biomarker*", "histopatholog*", "dermatolog*", "cardio*", "oncolog*",
]


def normalize_title(t: str) -> str:
    t = unicodedata.normalize("NFKD", t.lower())
    out = []
    for ch in t:
        if unicodedata.category(ch) == "Mn":
            continue
        out.append(ch if ch.isalnum() else " ")
    return " ".join("".join(out).split())


def _bio_matcher():
    words, prefixes, phrases = set(), [], []
    for k in BIO_KEYWORDS:
        star = k.endswith("*")
        n = normalize_title(k.rstrip("*"))
        if " " in n:
            phrases.append(" " + n if star else " " + n + " ")
        elif star:
            prefixes.append(n)
        else:
            words.add(n)
    return words, tuple(prefixes), phrases


_BIO = _bio_matcher()


def is_bio(text: str) -> bool:
    norm = normalize_title(text)
    words, prefixes, phrases = _BIO
    padded = " " + norm + " "
    if any(p in padded for p in phrases):
        return True
    return any(w in words or w.startswith(prefixes) for w in norm.split())


# Field keywords (mirror of internal/feed/classify.go fieldKeywords; tests/test_repos.py checks the sync).
FIELD_KEYWORDS = {
    "ai": [
        "ai", "agi", "llm", "llms", "gpt", "chatgpt", "genai", "rlhf", "lora", "qlora", "rag", "nlp", "mcp",
        "machine learning", "deep learning", "neural net*", "neural network*", "language model*", "transformer*",
        "diffusion model*", "reinforcement learning", "artificial intelligence", "computer vision", "multimodal",
        "embedding*", "fine-tun*", "finetun*", "pytorch", "tensorflow", "jax", "openai", "anthropic", "deepmind",
        "hugging face", "huggingface", "mistral", "llama*", "claude", "gemini", "qwen*", "deepseek*", "gemma",
        "inference", "vllm", "llama.cpp", "ollama", "gguf", "agentic", "ai agent*", "coding agent*", "chatbot*",
        "tokenizer*", "attention mechanism", "mixture of experts", "moe", "text-to-image", "text-to-speech",
        "speech recognition", "stable diffusion", "robot*", "robotics", "interpretability", "pretrain*",
        "pre-train*", "distillation", "quantization", "cuda", "tpu", "tpus", "neurips", "icml", "iclr", "cvpr",
        "emnlp", "vlm", "vlms", "sora", "midjourney", "copilot", "perceptron", "backpropagation",
        "gradient descent", "large language", "open weight*", "foundation model*", "ai model*", "frontier model*",
        "reasoning model*", "world model*",
    ],
    "math": [
        "math", "maths", "mathematics", "mathematical", "mathematician*", "theorem*", "conjecture*", "lemma*",
        "proofs", "formal proof*", "mathematical proof*", "lean4", "lean 4", "mathlib", "coq", "rocq", "isabelle",
        "agda", "number theory", "prime number*", "primes", "topology", "topological", "algebra*", "algebraic",
        "geometry", "geometric", "combinatori*", "riemann", "erdos", "erdős", "calculus", "polynomial*",
        "graph theory", "probability theory", "category theory", "homotopy", "manifold*", "fibonacci", "fermat",
        "hilbert", "euler", "gauss*", "galois", "arithmetic", "set theory", "knot theory", "aperiodic",
        "sphere packing", "langlands", "olympiad", "formalization", "formalized", "millennium prize",
        "fields medal", "abel prize", "group theory", "differential equation*", "pde", "pdes",
        "matrix multiplication", "symmetry",
    ],
    "physics": [
        "physics", "physicist*", "quantum", "particle*", "cosmology", "cosmological", "black hole*",
        "gravitational", "gravity", "relativity", "string theory", "dark matter", "dark energy", "neutrino*",
        "higgs", "cern", "lhc", "fusion", "plasma", "superconduct*", "condensed matter", "astrophysic*",
        "telescope", "jwst", "galaxy", "galaxies", "qubit*", "spacetime", "thermodynamic*", "photon*", "fermion*",
        "boson*", "entanglement", "hadron*", "collider", "quark*", "gluon*", "electrons", "supernova*", "big bang",
        "cosmic inflation", "wormhole*", "magnetism", "magnetic field*", "laser*", "semiconductor physics",
        "tokamak", "stellarator", "muon*", "antimatter", "nuclear physics", "quantum optics", "superfluid*",
        "topological insulator*", "graphene", "metamaterial*", "exoplanet*", "astronomy", "astronomer*", "pulsar*",
        "quasar*", "ligo", "gravitational wave*", "standard model", "symmetry breaking",
    ],
}


def _matcher(keywords):
    words, prefixes, phrases = set(), [], []
    for k in keywords:
        star = k.endswith("*")
        n = normalize_title(k.rstrip("*"))
        if " " in n:
            phrases.append(" " + n if star else " " + n + " ")
        elif star:
            prefixes.append(n)
        else:
            words.add(n)
    return words, tuple(prefixes), phrases


def _hits(m, norm: str) -> int:
    words, prefixes, phrases = m
    padded = " " + norm + " "
    n = sum(1 for p in phrases if p in padded)
    return n + sum(1 for w in norm.split() if w in words or (prefixes and w.startswith(prefixes)))


_FIELD_M = {f: _matcher(k) for f, k in FIELD_KEYWORDS.items()}


def classify(text: str, min_hits: int = 1) -> List[str]:
    """Fields the text is about (mirror of feed.Classify: keyword hits >= min_hits per field)."""
    norm = normalize_title(text)
    return [f for f in FIELDS if _hits(_FIELD_M[f], norm) >= min_hits]


def arxiv_is_bio(cats: List[str], title: str) -> bool:
    if cats and (cats[0].startswith("q-bio") or cats[0] in ("physics.bio-ph", "physics.med-ph")):
        return True
    return is_bio(title)


# ---- dates ----

def iso_week(d: date) -> str:
    y, w, _ = d.isocalendar()
    return "%04d-W%02d" % (y, w)


def parse_date(s: str) -> date:
    return datetime.strptime(s[:10], "%Y-%m-%d").date()


def utc_ts(d: date) -> int:
    return int(datetime(d.year, d.month, d.day, tzinfo=timezone.utc).timestamp())


def read_jsonl(path: str):
    with open(path) as f:
        for line in f:
            line = line.strip()
            if line:
                yield json.loads(line)


def write_jsonl(path: str, rows) -> int:
    tmp = path + ".tmp"
    n = 0
    with open(tmp, "w") as f:
        for r in rows:
            f.write(json.dumps(r, ensure_ascii=False, separators=(",", ":")) + "\n")
            n += 1
    os.replace(tmp, path)
    return n
