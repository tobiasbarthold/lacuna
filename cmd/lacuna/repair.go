package main

import (
	"context"
	"encoding/json"
	"io"

	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/repair"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func init() {
	register("repair", "fix stored data from older versions (paper fields, paper-question TeX); idempotent", runRepair)
}

func runRepair(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("repair", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	dbPath := fs.String("db", "", "database file (default <data-dir>/data/lacuna.db)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	dir, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	if *dbPath == "" {
		*dbPath = paths.SnapshotDB(dir)
	}
	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	stats, err := repair.All(ctx, st.DB)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(stats)
}
