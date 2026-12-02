package paths

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestDataDirPrecedence(t *testing.T) {
	t.Setenv("LACUNA_DATA_DIR", "")
	t.Setenv("XDG_DATA_HOME", "")
	flagDir := t.TempDir()
	if d, _ := DataDir(flagDir); d != flagDir {
		t.Errorf("flag: %s", d)
	}
	env := t.TempDir()
	t.Setenv("LACUNA_DATA_DIR", env)
	if d, _ := DataDir(""); d != env {
		t.Errorf("env: %s", d)
	}
	t.Setenv("LACUNA_DATA_DIR", "")
	xdg := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdg)
	if d, _ := DataDir(""); d != filepath.Join(xdg, "lacuna") {
		t.Errorf("xdg: %s", d)
	}
	t.Setenv("XDG_DATA_HOME", "")
	if runtime.GOOS != "windows" {
		home := t.TempDir()
		t.Setenv("HOME", home)
		if d, _ := DataDir(""); d != filepath.Join(home, ".lacuna") {
			t.Errorf("home: %s", d)
		}
	}
	if SnapshotDB("/x") != filepath.Join("/x", "data", "lacuna.db") || UserDB("/x") != filepath.Join("/x", "user.db") {
		t.Error("db paths")
	}
}
