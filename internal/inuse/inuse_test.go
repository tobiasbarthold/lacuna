package inuse

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestHoldAndBusy(t *testing.T) {
	db := filepath.Join(t.TempDir(), "data", "lacuna.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		t.Fatal(err)
	}
	release, err := Hold(db)
	if err != nil {
		t.Fatal(err)
	}
	// a marker of another (live) process: hold one under a foreign pid
	other := db + ".inuse-99999999"
	if runtime.GOOS == "windows" {
		f, err := openExclusive(other)
		if err != nil {
			t.Fatal(err)
		}
		if err := Check(db); !errors.Is(err, ErrBusy) {
			t.Fatalf("held marker not detected: %v", err)
		}
		f.Close()
	}
	// a stale marker (crashed process) is cleaned up
	if err := os.WriteFile(other, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Check(db); err != nil {
		t.Fatalf("stale marker reported busy: %v", err)
	}
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(other); !os.IsNotExist(err) {
			t.Fatalf("stale marker not removed: %v", err)
		}
		if _, err := os.Stat(Marker(db)); err != nil {
			t.Fatalf("own marker missing: %v", err)
		}
	}
	release()
	if _, err := os.Stat(Marker(db)); !os.IsNotExist(err) {
		t.Fatalf("marker left after release: %v", err)
	}
}
