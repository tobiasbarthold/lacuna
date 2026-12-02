// Package paths resolves Lacuna's on-disk locations.
//
// Data dir precedence: --data-dir flag, $LACUNA_DATA_DIR, $XDG_DATA_HOME/lacuna,
// %APPDATA%\lacuna (Windows), ~/.lacuna.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

// DataDir returns the data directory; flagValue wins when non-empty.
func DataDir(flagValue string) (string, error) {
	if flagValue != "" {
		return filepath.Abs(flagValue)
	}
	if v := os.Getenv("LACUNA_DATA_DIR"); v != "" {
		return filepath.Abs(v)
	}
	if v := os.Getenv("XDG_DATA_HOME"); v != "" {
		return filepath.Join(v, "lacuna"), nil
	}
	if runtime.GOOS == "windows" {
		if v := os.Getenv("APPDATA"); v != "" {
			return filepath.Join(v, "lacuna"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".lacuna"), nil
}

// SnapshotDB is the shared (snapshot / crawl) database inside dataDir.
func SnapshotDB(dataDir string) string { return filepath.Join(dataDir, "data", "lacuna.db") }

// UserDB is the local-only database (watchlist, notes, prefs, feedback, LLM cache).
func UserDB(dataDir string) string { return filepath.Join(dataDir, "user.db") }

// HTTPCache is the on-disk HTTP response cache used by crawlers.
func HTTPCache(dataDir string) string { return filepath.Join(dataDir, "cache", "http") }
