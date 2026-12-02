package snapshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/store"
)

// UpdateOptions configures Update.
type UpdateOptions struct {
	DB     string // database to update (paths.SnapshotDB(dataDir))
	Source Source
	Full   bool // skip deltas
	// ReplaceLocal allows replacing a database that is not a snapshot (built locally with
	// lacuna crawl/link/rank) by the snapshot; without it Update returns ErrLocalDatabase.
	ReplaceLocal bool
	Logf         func(format string, args ...any)
	// BeforeSwap/AfterSwap let a running server close and reopen its handle on DB
	// around the atomic rename (required on Windows, recommended everywhere).
	BeforeSwap func() error
	AfterSwap  func()
}

// UpdateResult reports what Update did.
type UpdateResult struct {
	From       string        `json:"from"` // previous snapshot version ("" = none / locally crawled)
	To         string        `json:"to"`
	Mode       string        `json:"mode"` // up-to-date | delta | full
	Deltas     int           `json:"deltas,omitempty"`
	Downloaded int64         `json:"downloaded_bytes"`
	Fallback   string        `json:"fallback,omitempty"` // why a possible delta update fell back to full
	Duration   time.Duration `json:"duration"`
}

// ErrLocalDatabase: the database to update was built locally (no snapshot version) and holds
// data; replacing it needs UpdateOptions.ReplaceLocal.
var ErrLocalDatabase = errors.New("the database was built locally (lacuna crawl), not from a snapshot; updating replaces it with the snapshot")

// Update brings opt.DB to the source's latest snapshot: nothing if it is current, a
// chain of deltas when the local content hash matches the chain's base and the deltas
// are smaller than the full file, otherwise the full snapshot. Every download is checked
// by sha256, the result by the manifest's content hash, and the new database replaces
// the old one by an atomic rename. Rows of local-only tables in the old database are
// carried over.
func Update(ctx context.Context, opt UpdateOptions) (UpdateResult, error) {
	t0 := time.Now()
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	var res UpdateResult
	dir := filepath.Dir(opt.DB)
	work := filepath.Join(dir, ".update")
	if err := os.MkdirAll(work, 0o755); err != nil {
		return res, err
	}
	defer os.RemoveAll(work)

	mpath := filepath.Join(work, ManifestName)
	if _, err := opt.Source.Fetch(ctx, ManifestName, mpath); err != nil {
		return res, fmt.Errorf("manifest from %s: %w", opt.Source, err)
	}
	m, err := ReadManifest(mpath)
	if err != nil {
		return res, err
	}
	res.To = m.Version
	supported, err := SupportedSchema(ctx)
	if err != nil {
		return res, err
	}
	if m.Schema > supported {
		return res, fmt.Errorf("snapshot %s needs schema %d, this lacuna supports %d: update lacuna", m.Version, m.Schema, supported)
	}

	localVersion, localSchema, exists, err := localState(ctx, opt.DB)
	if err != nil {
		return res, err
	}
	res.From = localVersion
	if exists && localVersion == "" && !opt.ReplaceLocal {
		if n, err := localRows(ctx, opt.DB); err != nil {
			return res, err
		} else if n > 0 {
			return res, fmt.Errorf("%s: %w", opt.DB, ErrLocalDatabase)
		}
	}
	if exists && localVersion == m.Version && !opt.Full {
		res.Mode, res.Duration = "up-to-date", time.Since(t0)
		return res, nil
	}

	next := filepath.Join(work, "next.db")
	if exists && !opt.Full {
		chain := deltaChain(m.Deltas, localVersion, m.Version)
		var size int64
		for _, d := range chain {
			size += d.Size
		}
		switch {
		case localVersion == "":
			res.Fallback = "local database is not a snapshot"
		case chain == nil:
			res.Fallback = "no delta chain from " + localVersion
		case localSchema != m.Schema:
			res.Fallback = fmt.Sprintf("schema %d → %d", localSchema, m.Schema)
		case size >= m.Full.Size:
			res.Fallback = "deltas larger than the full snapshot"
		default:
			n, err := updateByDeltas(ctx, opt, work, next, chain, m)
			res.Downloaded += n
			if err == nil {
				res.Mode, res.Deltas = "delta", len(chain)
				break
			}
			res.Fallback = err.Error()
			opt.Logf("delta update failed, downloading the full snapshot: %v", err)
		}
	}
	if res.Mode == "" {
		n, err := downloadFull(ctx, opt, work, next, m, exists)
		res.Downloaded += n
		if err != nil {
			return res, err
		}
		res.Mode = "full"
	}
	if err := swap(ctx, opt, next); err != nil {
		return res, err
	}
	res.Duration = time.Since(t0)
	return res, nil
}

// localState reads the snapshot version and schema of the existing database.
// localRows counts the feed items and problems of a database (0 for an empty or new one).
func localRows(ctx context.Context, path string) (int64, error) {
	db, err := openRaw(path, true)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var n int64
	for _, t := range []string{"items", "problems"} {
		var c int64
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+t).Scan(&c); err != nil {
			if strings.Contains(err.Error(), "no such table") {
				continue
			}
			return 0, err
		}
		n += c
	}
	return n, nil
}

func localState(ctx context.Context, path string) (ver string, schema int, exists bool, err error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return "", 0, false, nil
	}
	db, err := openRaw(path, false)
	if err != nil {
		return "", 0, true, err
	}
	defer db.Close()
	if schema, err = userVersion(ctx, db); err != nil {
		return "", 0, true, err
	}
	return metaValue(ctx, db, MetaVersion), schema, true, nil
}

// deltaChain returns the consecutive deltas from → to, or nil.
func deltaChain(ds []Delta, from, to string) []Delta {
	for i := range ds {
		if ds[i].From != from {
			continue
		}
		chain := []Delta{ds[i]}
		for j := i + 1; j < len(ds) && chain[len(chain)-1].To != to; j++ {
			if ds[j].From != chain[len(chain)-1].To {
				return nil
			}
			chain = append(chain, ds[j])
		}
		if chain[len(chain)-1].To == to {
			return chain
		}
		return nil
	}
	return nil
}

// checkpoint folds a WAL into the main file so the file can be copied or replaced.
func checkpoint(ctx context.Context, path string) error {
	db, err := openRaw(path, false)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

func updateByDeltas(ctx context.Context, opt UpdateOptions, work, next string, chain []Delta, m *Manifest) (int64, error) {
	if err := checkpoint(ctx, opt.DB); err != nil {
		return 0, err
	}
	if err := copyFile(opt.DB, next); err != nil {
		return 0, err
	}
	return applyChain(ctx, opt, work, next, chain, m)
}

// applyChain checks that next (a copy of the local database) is the chain's base by
// content hash, downloads, verifies and applies every delta, and checks the final hash.
func applyChain(ctx context.Context, opt UpdateOptions, work, next string, chain []Delta, m *Manifest) (int64, error) {
	var downloaded int64
	db, err := openRaw(next, false)
	if err != nil {
		return 0, err
	}
	// The copy must not be in WAL mode while deltas are applied file by file.
	if _, err := db.ExecContext(ctx, `PRAGMA journal_mode = DELETE`); err != nil {
		db.Close()
		return 0, err
	}
	base, _, err := ContentHash(ctx, db)
	db.Close()
	if err != nil {
		return 0, err
	}
	if base != chain[0].FromHash {
		return 0, fmt.Errorf("local data differs from snapshot %s (locally crawled or modified)", chain[0].From)
	}
	for _, d := range chain {
		zpath := filepath.Join(work, d.Name)
		n, err := opt.Source.Fetch(ctx, d.Name, zpath)
		downloaded += n
		if err != nil {
			return downloaded, fmt.Errorf("download %s: %w", d.Name, err)
		}
		rawPath := zpath + ".db"
		if err := decompressFile(zpath, rawPath, d.File); err != nil {
			return downloaded, err
		}
		os.Remove(zpath)
		if err := applyDelta(ctx, next, rawPath); err != nil {
			return downloaded, fmt.Errorf("apply %s: %w", d.Name, err)
		}
		os.Remove(rawPath)
		opt.Logf("applied %s (%d upserts, %d deletes)", d.Name, d.Upserts, d.Deletes)
	}
	db, err = openRaw(next, true)
	if err != nil {
		return downloaded, err
	}
	got, _, err := ContentHash(ctx, db)
	db.Close()
	if err != nil {
		return downloaded, err
	}
	if got != m.ContentHash {
		return downloaded, fmt.Errorf("content hash after deltas %s, manifest says %s", got, m.ContentHash)
	}
	return downloaded, nil
}

func downloadFull(ctx context.Context, opt UpdateOptions, work, next string, m *Manifest, exists bool) (int64, error) {
	zpath := filepath.Join(work, m.Full.Name)
	n, err := opt.Source.Fetch(ctx, m.Full.Name, zpath)
	if err != nil {
		return n, fmt.Errorf("download %s: %w", m.Full.Name, err)
	}
	opt.Logf("downloaded %s (%d bytes)", m.Full.Name, n)
	if err := decompressFile(zpath, next, m.Full); err != nil {
		return n, err
	}
	os.Remove(zpath)
	if exists {
		if err := checkpoint(ctx, opt.DB); err != nil {
			return n, err
		}
		if err := copyLocalTables(ctx, opt.DB, next); err != nil {
			return n, fmt.Errorf("keep local tables: %w", err)
		}
	}
	return n, nil
}

// copyLocalTables carries the user's local-only rows (watchlist, notes, …) from old into next.
func copyLocalTables(ctx context.Context, old, next string) error {
	db, err := openRaw(next, false)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS old`, store.FileURI(old, "mode=ro")); err != nil {
		return err
	}
	for _, t := range store.LocalOnlyTables {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM old.sqlite_master WHERE type = 'table' AND name = ?`, t).Scan(&n); err != nil || n == 0 {
			continue
		}
		oldT, err := tableInfo(ctx, db, "old", t)
		if err != nil {
			return err
		}
		newT, err := tableInfo(ctx, db, "main", t)
		if err != nil {
			return err
		}
		var cols []string
		for _, c := range oldT.Cols {
			for _, x := range newT.Cols {
				if c == x {
					cols = append(cols, c)
				}
			}
		}
		if len(cols) == 0 {
			continue
		}
		ct := table{Cols: cols}
		if _, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO main.`+quoteIdent(t)+` (`+ct.colList("")+`) SELECT `+ct.colList("")+` FROM old.`+quoteIdent(t)); err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
	}
	_, err = db.ExecContext(ctx, `DETACH DATABASE old`)
	return err
}

// swap replaces opt.DB with next atomically (rename) after folding the old WAL, and
// removes the old -wal/-shm files so they cannot be replayed onto the new file.
func swap(ctx context.Context, opt UpdateOptions, next string) error {
	if opt.BeforeSwap != nil {
		if err := opt.BeforeSwap(); err != nil {
			return err
		}
	}
	if opt.AfterSwap != nil {
		defer opt.AfterSwap()
	}
	if _, err := os.Stat(opt.DB); err == nil {
		if err := checkpoint(ctx, opt.DB); err != nil {
			return fmt.Errorf("checkpoint %s: %w", opt.DB, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(opt.DB), 0o755); err != nil {
		return err
	}
	for _, p := range []string{opt.DB + "-wal", opt.DB + "-shm"} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return os.Rename(next, opt.DB)
}
