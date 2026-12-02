Lacuna desktop for Linux
========================

Needs GTK 3 and WebKitGTK 4.1 (most current desktops have them):
  Debian / Ubuntu 22.04+:  sudo apt install libwebkit2gtk-4.1-0
  Fedora:                  sudo dnf install webkit2gtk4.1
  Arch:                    sudo pacman -S webkit2gtk-4.1

Run it directly:      ./lacuna-desktop
Install for you:      ./install.sh   (~/.local/bin, menu entry, icon)

The app uses the same data directory as the `lacuna` command-line tool
(~/.lacuna, or $XDG_DATA_HOME/lacuna, or --data-dir / $LACUNA_DATA_DIR).
On first start it offers to download the daily data snapshot.
More: https://github.com/tobiasbarthold/lacuna#readme
