#!/usr/bin/env bash
# Local CI: formatting, vet, tests (plain + race), CGO-free cross builds into dist/.
# Usage: bash scripts/ci.sh   (exits non-zero on the first failure)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST="$ROOT/dist"
VERSION="${LACUNA_VERSION:-$(git -C "$ROOT" describe --tags --match "v*" --always --dirty 2>/dev/null || echo dev)}"
LDFLAGS="-s -w -X github.com/tobiasbarthold/lacuna/internal/version.Version=$VERSION"

step() { printf '\n==> %s\n' "$*"; }

step "gofmt"
unformatted="$(gofmt -l "$ROOT/cmd" "$ROOT/internal" "$ROOT/desktop")"
if [ -n "$unformatted" ]; then
  echo "gofmt needed:"
  echo "$unformatted"
  exit 1
fi

step "go vet"
go -C "$ROOT" vet ./...

step "go test"
go -C "$ROOT" test -count=1 ./...

step "go test -race"
go -C "$ROOT" test -count=1 -race ./...

step "cross builds (CGO_ENABLED=0)"
mkdir -p "$DIST"
build() {
  local goos="$1" goarch="$2" ext="$3"
  local out="$DIST/lacuna-$goos-$goarch$ext"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go -C "$ROOT" build -trimpath -ldflags "$LDFLAGS" -o "$out" ./cmd/lacuna
  printf '  %-28s %s\n' "$(basename "$out")" "$(du -h "$out" | cut -f1)"
}
build darwin arm64 ""
build darwin amd64 ""
build linux amd64 ""
build linux arm64 ""
build windows amd64 ".exe"

# desktop/ is its own module (Wails, CGO). Tested where the webview toolchain exists: macOS always,
# Linux with WebKitGTK 4.1 headers; the release workflow builds and tests it on all three OSes.
if [ "$(uname)" = "Darwin" ] || pkg-config --exists webkit2gtk-4.1 2>/dev/null; then
  step "desktop (Wails): vet + test"
  tags=""; [ "$(uname)" = "Darwin" ] || tags="-tags=webkit2_41"
  go -C "$ROOT/desktop" vet $tags ./...
  go -C "$ROOT/desktop" test -count=1 $tags ./... 2>&1 | grep -v "ld: warning"
fi

step "pipeline tests (python: features, backtest, export on a fixture)"
VENV="$ROOT/pipeline/.venv"
if [ ! -x "$VENV/bin/python" ]; then
  # macOS: the Apple-signed /usr/bin/python3 (allowed by the local firewall); elsewhere python3 on PATH
  if [ "$(uname)" = "Darwin" ] && [ -x /usr/bin/python3 ]; then PY=/usr/bin/python3; else PY=python3; fi
  "$PY" -m venv "$VENV"
fi
"$VENV/bin/python" -m pip install -q --disable-pip-version-check -r "$ROOT/pipeline/requirements.txt"
"$VENV/bin/python" -m pytest -q -p no:cacheprovider "$ROOT/pipeline/tests" 2>&1 | tail -3

step "ok"
