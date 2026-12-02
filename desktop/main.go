// Command Lacuna (desktop) shows Lacuna's local web UI in a native window (Wails v2).
//
// It mounts the same internal/server handler as `lacuna serve` in-process as the
// webview's asset handler (no TCP port is opened) and uses the same data directory
// as the CLI: --data-dir, $LACUNA_DATA_DIR, $XDG_DATA_HOME/lacuna, %APPDATA%\lacuna, ~/.lacuna.
package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"

	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/version"
)

//go:embed build/appicon.png
var appIcon []byte

func main() {
	fs := flag.NewFlagSet("lacuna-desktop", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // Finder may pass extra arguments (-psn_…); unknown flags are ignored
	dataDir := fs.String("data-dir", "", "data directory (default: same as the lacuna CLI)")
	offline := fs.Bool("offline", false, "never download anything (no first-run download, no update on start)")
	_ = fs.Parse(os.Args[1:])

	dir, err := paths.DataDir(*dataDir)
	if err != nil {
		fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fatal(err)
	}
	logf := openLog(filepath.Join(dir, "desktop.log"))
	logf("lacuna desktop %s, data dir %s, offline=%v", version.Version, dir, *offline)

	a := newApp(dir, *offline, logf)
	a.initServer(context.Background())

	err = wails.Run(&options.App{
		Title:                    "Lacuna",
		Width:                    1440,
		Height:                   900,
		MinWidth:                 900,
		MinHeight:                600,
		BackgroundColour:         &options.RGBA{R: 15, G: 17, B: 21, A: 255}, // --bg of the dark theme
		AssetServer:              &assetserver.Options{Handler: a},
		Menu:                     a.menu(),
		OnStartup:                a.startup,
		OnDomReady:               a.domReady,
		OnShutdown:               a.shutdown,
		EnableDefaultContextMenu: true, // copy / paste / look up in the webview
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               "io.github.tobiasbarthold.lacuna",
			OnSecondInstanceLaunch: a.secondInstance,
		},
		Mac: &mac.Options{
			About: &mac.AboutInfo{
				Title:   "Lacuna " + version.Version,
				Message: "Open problems and new developments in AI, mathematics and physics.\n\n" + version.RepoURL + "\nData: " + dir,
				Icon:    appIcon,
			},
		},
		Windows: &windows.Options{
			Theme: windows.SystemDefault,
		},
		Linux: &linux.Options{
			Icon:        appIcon,
			ProgramName: "lacuna",
		},
	})
	if err != nil {
		fatal(err)
	}
}

// openLog writes the desktop log to path (GUI apps have no visible stderr); falls back to stderr.
func openLog(path string) func(string, ...any) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return log.New(os.Stderr, "", log.LstdFlags).Printf
	}
	return log.New(io.MultiWriter(f, os.Stderr), "", log.LstdFlags).Printf
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "lacuna desktop:", err)
	os.Exit(1)
}
