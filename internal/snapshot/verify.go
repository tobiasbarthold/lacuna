package snapshot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// VerifyResult reports what Verify checked.
type VerifyResult struct {
	Version     string           `json:"version"`
	ContentHash string           `json:"content_hash"`
	Tables      map[string]int64 `json:"tables"`
	Deltas      int              `json:"deltas_checked"`
	BaseApplied string           `json:"base_applied,omitempty"` // base version the delta chain was replayed from
}

// Verify checks a snapshot directory: the full file's sha256 (compressed and raw),
// SQLite quick_check, content hash and row counts against the manifest, and the sha256
// of every delta present in dir. With base (a database at an older snapshot version) it
// also replays the delta chain from base and compares the content hash.
func Verify(ctx context.Context, dir, base string) (VerifyResult, error) {
	var res VerifyResult
	m, err := ReadManifest(filepath.Join(dir, ManifestName))
	if err != nil {
		return res, err
	}
	res.Version = m.Version
	work, err := os.MkdirTemp(dir, ".verify-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(work)
	raw := filepath.Join(work, "full.db")
	if err := decompressFile(filepath.Join(dir, m.Full.Name), raw, m.Full); err != nil {
		return res, err
	}
	db, err := openRaw(raw, true)
	if err != nil {
		return res, err
	}
	var ok string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&ok); err != nil || ok != "ok" {
		db.Close()
		return res, fmt.Errorf("quick_check: %v %s", err, ok)
	}
	if v := metaValue(ctx, db, MetaVersion); v != m.Version {
		db.Close()
		return res, fmt.Errorf("database says version %q, manifest %q", v, m.Version)
	}
	res.ContentHash, res.Tables, err = ContentHash(ctx, db)
	db.Close()
	if err != nil {
		return res, err
	}
	if res.ContentHash != m.ContentHash {
		return res, fmt.Errorf("content hash %s, manifest says %s", res.ContentHash, m.ContentHash)
	}
	for t, n := range m.Tables {
		if res.Tables[t] != n {
			return res, fmt.Errorf("table %s: %d rows, manifest says %d", t, res.Tables[t], n)
		}
	}
	for _, d := range m.Deltas {
		p := filepath.Join(dir, d.Name)
		if _, err := os.Stat(p); os.IsNotExist(err) {
			continue // older deltas live only in the release
		}
		if sum, n, err := fileSHA256(p); err != nil {
			return res, err
		} else if sum != d.SHA256 || n != d.Size {
			return res, fmt.Errorf("%s: sha256/size mismatch", d.Name)
		}
		res.Deltas++
	}
	if base == "" {
		return res, nil
	}
	bdb, err := openRaw(base, true)
	if err != nil {
		return res, err
	}
	from := metaValue(ctx, bdb, MetaVersion)
	bdb.Close()
	chain := deltaChain(m.Deltas, from, m.Version)
	if chain == nil {
		return res, fmt.Errorf("no delta chain from base version %q", from)
	}
	next := filepath.Join(work, "next.db")
	if err := copyFile(base, next); err != nil {
		return res, err
	}
	opt := UpdateOptions{DB: base, Source: DirSource(dir), Logf: func(string, ...any) {}}
	if _, err := applyChain(ctx, opt, work, next, chain, m); err != nil {
		return res, err
	}
	res.BaseApplied = from
	return res, nil
}
