#!/usr/bin/env bash
# Builds the Lacuna desktop app with the Wails CLI (v2.17.1) into desktop/build/bin/.
# Usage: bash desktop/build.sh [extra wails build flags, e.g. -platform darwin/universal]
# Needs: Go, the Wails CLI (go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1) and the platform
# webview toolchain (macOS: Xcode CLT; Linux: libgtk-3-dev libwebkit2gtk-4.1-dev + -tags webkit2_41; Windows: WebView2).
set -euo pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$DIR/.." && pwd)"
VERSION="${LACUNA_VERSION:-$(git -C "$ROOT" describe --tags --match "v*" --always --dirty 2>/dev/null || echo dev)}"
WAILS="${WAILS:-wails}"
if ! command -v "$WAILS" >/dev/null 2>&1; then WAILS="$(go env GOPATH)/bin/wails"; fi
cd "$DIR"
"$WAILS" build -clean -skipbindings -trimpath -m \
  -ldflags "-X github.com/tobiasbarthold/lacuna/internal/version.Version=$VERSION" "$@"
