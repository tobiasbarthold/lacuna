#!/usr/bin/env bash
# Quantize a model2vec model to Lacuna's int8 file and upload it as GitHub release asset
# model-<name> (release tag "models"), where `lacuna` downloads it on first use.
#
#   scripts/publish-model.sh [name] [hf repo]      # default: potion-science-32M minishlab/potion-science-32M
#   DRY_RUN=1 scripts/publish-model.sh             # build + print sha256, no upload
#
# Afterwards put the printed sha256/size into internal/embed/download.go (Models).
# Needs: pipeline/embed/.venv (python3 -m venv + pip install -r pipeline/embed/requirements.txt), curl, gh.
set -euo pipefail

name="${1:-potion-science-32M}"
repo="${2:-minishlab/potion-science-32M}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
py="$root/pipeline/embed/.venv/bin/python"
src="$root/pipeline/embed/models/${repo//\//__}"
out="$root/pipeline/embed/models/model-$name"

mkdir -p "$src"
for f in config.json model.safetensors tokenizer.json; do
  if [ ! -s "$src/$f" ]; then
    curl -fsSL -A "lacuna (+https://github.com/tobiasbarthold/lacuna)" -o "$src/$f.tmp" "https://huggingface.co/$repo/resolve/main/$f"
    mv "$src/$f.tmp" "$src/$f"
  fi
done

"$py" "$root/pipeline/embed/export_model.py" "$src" "$out" --name "$name" --source "$repo" \
  --parity "$root/internal/embed/testdata/parity_$name.json"

sha="$(shasum -a 256 "$out" | cut -d' ' -f1)"
size="$(wc -c < "$out" | tr -d ' ')"
echo "model-$name sha256=$sha size=$size"

if [ "${DRY_RUN:-}" = "1" ]; then
  exit 0
fi
if ! gh release view models --repo tobiasbarthold/lacuna >/dev/null 2>&1; then
  gh release create models --repo tobiasbarthold/lacuna --title "Embedding models" --latest=false \
    --notes "Quantized static embedding models (int8) used by lacuna for linking and idea search. Built by scripts/publish-model.sh from the MIT-licensed upstream models named in each file header."
fi
gh release upload models "$out" --repo tobiasbarthold/lacuna --clobber
echo "uploaded: https://github.com/tobiasbarthold/lacuna/releases/download/models/model-$name"
