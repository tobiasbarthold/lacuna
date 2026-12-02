#!/usr/bin/env bash
# Daily open-question extraction from new AI/physics papers with a small CPU model (docs/llm.md).
# Used by .github/workflows/snapshot.yml after the catalog crawl; free and keyless: Ollama is
# installed on the runner and serves $LACUNA_PAPERQ_MODEL (default qwen3:1.7b, ~1.4 GB).
#
#   scripts/paper-questions.sh DATA_DIR [MAX_PAPERS=40] [BUDGET=20m]
#
# Without Ollama (install or pull fails) it falls back to the deterministic abstract heuristic,
# so the pipeline never depends on the LLM.
set -uo pipefail
DATA="$1"
MAX="${2:-40}"
BUDGET="${3:-20m}"
MODEL="${LACUNA_PAPERQ_MODEL:-qwen3:1.7b}"
LACUNA="${LACUNA_BIN:-./lacuna}"

up() { curl -sf http://127.0.0.1:11434/api/tags > /dev/null; }

if ! command -v ollama > /dev/null; then
  t0=$(date +%s)
  curl -fsSL https://ollama.com/install.sh | sh > ollama-install.log 2>&1 || tail -5 ollama-install.log
  echo "ollama install: $(( $(date +%s) - t0 )) s"
fi
if command -v ollama > /dev/null && ! up; then
  nohup ollama serve > ollama-serve.log 2>&1 &
fi
for _ in $(seq 1 30); do up && break; sleep 1; done

t0=$(date +%s)
if up && ollama pull "$MODEL" > ollama-pull.log 2>&1; then
  echo "model $MODEL pulled in $(( $(date +%s) - t0 )) s"
  LACUNA_LLM="ollama:$MODEL" LACUNA_LLM_TIMEOUT=4m "$LACUNA" crawl --catalog --data-dir "$DATA" --sources paper-questions \
    --extractor llm --llm-max-papers "$MAX" --llm-budget "$BUDGET" -v 2>&1 |
    grep -E 'paper-questions|^SOURCE|^records|^catalog|^database' | grep -v ' GET ' | tail -40
else
  echo "::warning::Ollama unavailable: paper questions from the abstract heuristic only"
  tail -3 ollama-pull.log 2> /dev/null
  "$LACUNA" crawl --catalog --data-dir "$DATA" --sources paper-questions 2>&1 | tail -8
fi
