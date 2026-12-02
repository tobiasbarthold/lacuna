"""Decision-model ("Jev-like") features: benchmark as extra ranking features.

Typed questions per paper (title + abstract as the state):
  novelty       score 0..10  How novel is the main contribution compared with prior work?
  concrete      noul         The paper reports a concrete new result (proved theorem, measurement,
                             benchmark improvement), not only a survey, position or proposal.
  open_problem  noul         The paper addresses a well-known open problem or long-standing challenge.
  significance  score 0..10  How significant will this paper likely be for its field?
Answer probabilities are read from the next-token distribution over the option letters
(OneJev's onejev-labels-v2 prompt: system turn, <state> block, question, lettered options,
"Answer with one letter"; chat template with thinking off; temperature 1), served by a local
Ollama (raw prompt, logprobs/top_logprobs). Features: expected level for scores, P(yes) for nouls.

Protocol (no test tuning): the stacker (LightGBM lambdarank, 4 leaves) combining the base
LightGBM score with the decision features is fit on the validation period (late 2023, top-40
of every validation query by the base model); test = 2024, the top-K (K=30) of every query
re-ranked, NDCG@50 over the full query list, paired bootstrap vs. the base model.

  python decision.py --model onejev4b --gguf PATH --template PATH   (Ollama must be running)
"""
from __future__ import annotations

import argparse
import json
import math
import os
import time
import urllib.request

import numpy as np

from common import DATA, ROOT

OLLAMA = os.environ.get("OLLAMA_HOST", "http://127.0.0.1:11434")
LLAMA = os.environ.get("LLAMA_SERVER", "http://127.0.0.1:8091")
SYSTEM = ("Apply the question to the state. Choose exactly one of the listed options. "
          "Respond with only its uppercase letter, with no explanation or reasoning.")
LETTERS = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
LEVELS = ["not at all", "", "", "", "", "moderately", "", "", "", "", "extremely"]
QUESTIONS = {
    "novelty": ("score", "How novel is the paper's main contribution compared with prior work? "
                         "(0 = incremental or known, 10 = entirely new idea or direction)"),
    "concrete": ("noul", "The paper reports a concrete new result (a proved theorem, a measurement, or a "
                         "benchmark improvement), not only a survey, position or proposal."),
    "open_problem": ("noul", "The paper addresses a well-known open problem or long-standing challenge of its field."),
    "significance": ("score", "How significant will this paper likely be for its field? "
                              "(0 = negligible, 10 = landmark paper)"),
}


def question_suffix(kind: str, text: str):
    if kind == "noul":
        opts = [("yes", "the statement is true / the answer is yes"), ("no", "the statement is false / the answer is no")]
        header = "Question: " + text
    else:
        opts = [("level %d" % i, LEVELS[i]) for i in range(11)]
        header = "Rate the state: " + text
    lines = ["%s. %s: %s" % (LETTERS[i], n, d) if d else "%s. %s" % (LETTERS[i], n) for i, (n, d) in enumerate(opts)]
    letters = [LETTERS[i] for i in range(len(opts))]
    return "%s\n\nOptions:\n%s\n\nAnswer with one letter: %s." % (header, "\n".join(lines), ", ".join(letters)), letters


def render(template: str, title: str, abstract: str, suffix: str) -> str:
    import jinja2
    env = jinja2.Environment(extensions=["jinja2.ext.loopcontrols"], trim_blocks=False, lstrip_blocks=False)

    def raise_exception(msg):
        raise ValueError(msg)
    env.globals["raise_exception"] = raise_exception
    words = abstract.split()
    state = "Title: %s\nAbstract: %s" % (title, " ".join(words[:300]))
    msgs = [{"role": "system", "content": SYSTEM},
            {"role": "user", "content": "<state>\n%s\n</state>\n\n%s" % (state, suffix)}]
    return env.from_string(template).render(messages=msgs, add_generation_prompt=True, enable_thinking=False,
                                            bos_token="", eos_token="")


def ask(model: str, prompt: str, letters, options: dict):
    """Next-token log-probabilities over the option letters. Backends: llama.cpp llama-server
    (/completion, n_probs; default) or Ollama (/api/generate with logprobs) when model != "llama"."""
    if model == "llama":
        url, body = LLAMA + "/completion", {"prompt": prompt, "n_predict": 1, "n_probs": 40, "temperature": 0,
                                            "cache_prompt": True}
    else:
        url, body = OLLAMA + "/api/generate", {"model": model, "prompt": prompt, "raw": True, "stream": False,
                                               "logprobs": True, "top_logprobs": 20,
                                               "options": dict({"num_predict": 1, "temperature": 0, "num_ctx": 2048},
                                                               **options)}
    req = urllib.request.Request(url, data=json.dumps(body).encode(), headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=600) as r:
        out = json.loads(r.read())
    if model == "llama":
        tops = out["completion_probabilities"][0]["top_logprobs"]
        n_prompt = out.get("tokens_evaluated", 0)
    else:
        tops = out["logprobs"][0]["top_logprobs"]
        n_prompt = out.get("prompt_eval_count", 0)
    lp = {}
    for t in tops:
        k = t["token"].strip()
        if k in letters and k not in lp:
            lp[k] = t["logprob"]
    floor = min(t["logprob"] for t in tops) - 1.0
    z = np.array([lp.get(L, floor) for L in letters])
    p = np.exp(z - z.max())
    return p / p.sum(), n_prompt


def features_for(model, template, title, abstract, options):
    feats, tokens = {}, 0
    for qid, (kind, text) in QUESTIONS.items():
        suffix, letters = question_suffix(kind, text)
        p, n = ask(model, render(template, title, abstract, suffix), letters, options)
        tokens += n
        feats[qid] = float(p[0]) if kind == "noul" else float((p * np.arange(len(p))).sum())
    return feats, tokens


SYSTEMONE_LEVELS = ["level %d%s" % (i, (": " + LEVELS[i]) if LEVELS[i] else "") for i in range(11)]


def ask_systemone(title: str, abstract: str):
    """All questions in one /v1/systemone call (llama.cpp native decision models, e.g. Kev)."""
    words = abstract.split()
    qs = {}
    for qid, (kind, text) in QUESTIONS.items():
        qs[qid] = {"type": kind, "instructions": text}
        if kind == "score":
            qs[qid]["criteria"] = SYSTEMONE_LEVELS
    body = {"state": "Title: %s\nAbstract: %s" % (title, " ".join(words[:300])), "questions": qs}
    req = urllib.request.Request(LLAMA + "/v1/systemone", data=json.dumps(body).encode(),
                                 headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=600) as r:
        out = json.loads(r.read())
    feats = {}
    for qid, (kind, _) in QUESTIONS.items():
        a = out["answers"][qid]
        probs = a.get("probabilities") or {}
        if kind == "noul":
            v = a.get("noul")
            feats[qid] = float(v if isinstance(v, (int, float)) else probs.get("true", probs.get("yes", 0.0)))
        else:
            v = a.get("score")
            if not isinstance(v, (int, float)):
                v = sum(p * SYSTEMONE_LEVELS.index(k) for k, p in probs.items() if k in SYSTEMONE_LEVELS)
            feats[qid] = float(v)
    return feats, (out.get("usage") or {}).get("input_tokens", 0)


def run_items(model, template, items, out_path, options=None):
    """items: list of (arxiv_id, title, abstract); appends to out_path (jsonl, resumable)."""
    done = set()
    if os.path.exists(out_path):
        with open(out_path) as f:
            done = {json.loads(line)["arxiv_id"] for line in f if line.strip()}
    t0, n = time.time(), 0
    with open(out_path, "a") as f:
        for aid, title, abstract in items:
            if aid in done:
                continue
            s = time.time()
            if model == "systemone":
                feats, tokens = ask_systemone(title, abstract)
            else:
                feats, tokens = features_for(model, template, title, abstract, options or {})
            f.write(json.dumps({"arxiv_id": aid, **feats, "tokens": tokens, "seconds": round(time.time() - s, 3)}) + "\n")
            f.flush()
            n += 1
            if n % 100 == 0:
                print("%d items, %.2f s/item" % (n, (time.time() - t0) / n), flush=True)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--model", required=True)
    ap.add_argument("--template", default="")
    ap.add_argument("--items", required=True, help="jsonl with arxiv_id,title,abstract")
    ap.add_argument("--out", required=True)
    ap.add_argument("--cpu", action="store_true", help="num_gpu 0, num_thread 4 (Actions-runner proxy)")
    ap.add_argument("--limit", type=int, default=0)
    a = ap.parse_args()
    template = open(a.template).read() if a.template else ""
    items = [json.loads(line) for line in open(a.items) if line.strip()]
    if a.limit:
        items = items[: a.limit]
    opts = {"num_gpu": 0, "num_thread": 4} if a.cpu else {}
    run_items(a.model, template, [(x["arxiv_id"], x["title"], x["abstract"]) for x in items], a.out, opts)


if __name__ == "__main__":
    main()
