package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/paths"
)

// TestUpdateRefusesWhileInUse (review I8): on Windows a running `lacuna mcp` (or serve) keeps the
// snapshot open, so `lacuna update` must stop with a clear message before downloading anything.
func TestUpdateRefusesWhileInUse(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "mcp", "--data-dir", dir)
	cmd.Env = append(os.Environ(), "LACUNA_TEST_RUN_MAIN=1")
	stdin, err := cmd.StdinPipe() // the MCP server runs until stdin closes
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { stdin.Close(); cmd.Wait() }()
	marker := ""
	for i := 0; i < 200 && marker == ""; i++ {
		m, _ := filepath.Glob(paths.SnapshotDB(dir) + ".inuse-*")
		if len(m) > 0 {
			marker = m[0]
		}
		time.Sleep(25 * time.Millisecond)
	}
	if marker == "" {
		t.Fatal("lacuna mcp created no in-use marker")
	}
	var out, errb bytes.Buffer
	err = runUpdate(context.Background(), []string{"--data-dir", dir, "--from", t.TempDir()}, &out, &errb)
	if err == nil {
		t.Fatalf("update succeeded while the snapshot is in use: %s", out.String())
	}
	if !strings.Contains(err.Error(), "in use") || !strings.Contains(err.Error(), "stop it") {
		t.Fatalf("unclear error: %v", err)
	}
}
