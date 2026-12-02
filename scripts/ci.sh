#!/usr/bin/env bash
# Local CI: formatting, vet, tests (plain + race), CGO-free cross builds into dist/.
# Usage: bash scripts/ci.sh   (exits non-zero on the first failure)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST="$ROOT/dist"
VERSION="${LACUNA_VERSION:-$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)}"
LDFLAGS="-s -w -X github.com/tobiasbarthold/lacuna/internal/version.Version=$VERSION"

step() { printf '\n==> %s\n' "$*"; }

step "gofmt"
unformatted="$(gofmt -l "$ROOT/cmd" "$ROOT/internal")"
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

step "ok"
