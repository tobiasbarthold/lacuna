package store

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFileURI(t *testing.T) {
	cases := map[string]string{
		"rel/x.db":          "file:rel/x.db",
		"/home/u/a #1/x.db": "file:///home/u/a%20%231/x.db",
		"/tmp/q?x%y.db":     "file:///tmp/q%3Fx%25y.db",
	}
	if runtime.GOOS == "windows" {
		cases = map[string]string{
			`C:\Users\a b\x.db`:  "file:///C:/Users/a%20b/x.db",
			`\\srv\share\x#1.db`: "file:////srv/share/x%231.db",
			`rel\x.db`:           "file:rel/x.db",
		}
	}
	for in, want := range cases {
		if got := FileURI(in, ""); got != want {
			t.Errorf("FileURI(%q) = %q, want %q", in, got, want)
		}
	}
	if got := FileURI("x.db", "mode=ro"); got != "file:x.db?mode=ro" {
		t.Errorf("query: %q", got)
	}
}

// TestOpenSpecialPath opens a database in a directory whose name contains URI
// metacharacters ('#', '?' is not allowed on Windows, '%', space).
func TestOpenSpecialPath(t *testing.T) {
	name := "data #1 100%"
	if runtime.GOOS != "windows" {
		name += " ?x"
	}
	dir := filepath.Join(t.TempDir(), name)
	p := filepath.Join(dir, "lacuna.db")
	ctx := context.Background()
	st, err := Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(ctx, "k", "v"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("database not at the expected path: %v", err)
	}
	st, err = Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, _ := st.GetMeta(ctx, "k"); v != "v" {
		t.Fatalf("reopened value %q", v)
	}
}
