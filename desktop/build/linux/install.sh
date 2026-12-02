#!/usr/bin/env bash
# Installs the Lacuna desktop app for the current user (no root):
#   ~/.local/bin/lacuna-desktop, a menu entry and the icon. Uninstall: delete those three files.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
bin="${XDG_BIN_HOME:-$HOME/.local/bin}"
apps="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
icons="${XDG_DATA_HOME:-$HOME/.local/share}/icons/hicolor/1024x1024/apps"
mkdir -p "$bin" "$apps" "$icons"
install -m 0755 "$here/lacuna-desktop" "$bin/lacuna-desktop"
install -m 0644 "$here/lacuna.png" "$icons/lacuna.png"
sed "s|^Exec=.*|Exec=$bin/lacuna-desktop|" "$here/lacuna.desktop" > "$apps/lacuna.desktop"
command -v update-desktop-database > /dev/null && update-desktop-database "$apps" || true
echo "installed: $bin/lacuna-desktop (menu: Lacuna)"
if ! ldconfig -p 2>/dev/null | grep -q libwebkit2gtk-4.1; then
  echo "note: needs WebKitGTK 4.1 – Debian/Ubuntu: sudo apt install libwebkit2gtk-4.1-0; Fedora: sudo dnf install webkit2gtk4.1; Arch: sudo pacman -S webkit2gtk-4.1"
fi
