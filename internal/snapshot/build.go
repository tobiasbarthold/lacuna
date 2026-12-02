package snapshot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	rankmodel "github.com/tobiasbarthold/lacuna/internal/rank/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
	"github.com/tobiasbarthold/lacuna/internal/version"
)

// BuildOptions configures Build.
type BuildOptions struct {
	Source string // pipeline database (crawl + link + rank + contributions)
	OutDir string // receives manifest.json, lacuna.db.zst, the new delta and lacuna.db (raw)

	// PrevDB is the previous snapshot database (as downloaded); with it Build writes a
	// delta prev → new. PrevManifest's deltas are carried over so clients that are a few
	// days behind can still chain deltas.
	PrevDB       string
	PrevManifest *Manifest
	KeepDeltas   int // deltas kept in the manifest (default 7)

	// MaxItemAge drops feed items first seen and published longer ago (0 = keep all),
	// except items with community (contributed) edges.
	MaxItemAge time.Duration
	// LinkedItemAge keeps items that address a problem (edge type addresses, or a citation /
	// LLM / exact link) up to this age when it exceeds MaxItemAge: problem momentum counts
	// them over 90 days, plain embedding "mentions" do not count.
	LinkedItemAge time.Duration
	// MaxBytes is the hard size limit of the compressed full snapshot (0 = none). Above it
	// Build lowers the item retention step by step (never below MinItemAge, default 30 days)
	// and fails when even that is too big.
	MaxBytes   int64
	MinItemAge time.Duration
	// DropItemVectors drops item embeddings (recomputable locally with `lacuna link`).
	DropItemVectors bool

	Version string // default VersionAt(Now())
	Now     func() time.Time
	Level   zstd.EncoderLevel // default DefaultLevel
	Logf    func(format string, args ...any)
}

// Build makes a snapshot of opt.Source in opt.OutDir and returns its manifest.
func Build(ctx context.Context, opt BuildOptions) (*Manifest, error) {
	t0 := time.Now()
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	if opt.KeepDeltas <= 0 {
		opt.KeepDeltas = 7
	}
	if opt.Level == 0 {
		opt.Level = DefaultLevel
	}
	now := opt.Now().UTC()
	if opt.Version == "" {
		opt.Version = VersionAt(now)
	}
	if !safeName(opt.Version) || strings.Contains(opt.Version, "-") {
		return nil, fmt.Errorf("snapshot: bad version %q (no '-', '/', ':')", opt.Version)
	}
	if err := os.MkdirAll(opt.OutDir, 0o755); err != nil {
		return nil, err
	}
	raw := filepath.Join(opt.OutDir, RawName)
	if opt.MinItemAge <= 0 {
		opt.MinItemAge = 30 * 24 * time.Hour
	}
	age := opt.MaxItemAge
	var m *Manifest
	for {
		var err error
		if m, err = buildFull(ctx, opt, raw, now, age); err != nil {
			return nil, err
		}
		if opt.MaxBytes <= 0 || m.Full.Size <= opt.MaxBytes {
			break
		}
		if age > 0 && age <= opt.MinItemAge {
			return nil, fmt.Errorf("snapshot: %d bytes compressed exceeds the limit of %d bytes even with feed items limited to %.0f days",
				m.Full.Size, opt.MaxBytes, age.Hours()/24)
		}
		next := 365 * 24 * time.Hour
		if age > 0 {
			next = (age * 4 / 5).Truncate(24 * time.Hour)
		}
		next = max(next, opt.MinItemAge)
		opt.Logf("size guard: %d bytes > %d with item age %v: rebuilding with %.0f days", m.Full.Size, opt.MaxBytes, age, next.Hours()/24)
		age = next
	}

	// 4. Delta from the previous snapshot, carrying over the previous chain.
	if opt.PrevDB != "" {
		d, err := buildDelta(ctx, opt, raw, m)
		switch {
		case errors.Is(err, errNoDelta):
			opt.Logf("no delta: %v (clients download the full snapshot)", err)
		case err != nil:
			return nil, err
		default:
			if opt.PrevManifest != nil && opt.PrevManifest.Version == d.From {
				for _, pd := range opt.PrevManifest.Deltas {
					m.Deltas = append(m.Deltas, pd)
				}
			}
			m.Deltas = append(m.Deltas, d)
			m.Deltas = chainTo(m.Deltas, m.Version)
			if len(m.Deltas) > opt.KeepDeltas {
				m.Deltas = m.Deltas[len(m.Deltas)-opt.KeepDeltas:]
			}
		}
	}
	if m.Deltas == nil {
		m.Deltas = []Delta{} // "deltas": [] (never null) for jq and other clients
	}
	m.BuildSeconds = time.Since(t0).Seconds()
	if err := writeManifest(filepath.Join(opt.OutDir, ManifestName), m); err != nil {
		return nil, err
	}
	return m, nil
}

// buildFull makes the raw snapshot database (pipeline DB without local-only rows, items
// older than age pruned) and its compressed full asset (steps 1–3 of Build).
func buildFull(ctx context.Context, opt BuildOptions, raw string, now time.Time, age time.Duration) (*Manifest, error) {
	for _, p := range []string{raw, raw + "-wal", raw + "-shm", raw + "-journal"} {
		os.Remove(p)
	}

	// 1. Copy the pipeline DB (migrated to the current schema) with VACUUM INTO.
	src, err := store.Open(ctx, opt.Source)
	if err != nil {
		return nil, fmt.Errorf("open source: %w", err)
	}
	_, err = src.DB.ExecContext(ctx, `VACUUM INTO ?`, raw)
	src.Close()
	if err != nil {
		return nil, fmt.Errorf("vacuum into: %w", err)
	}

	// 2. Strip local-only rows, prune, stamp, compact.
	db, err := openRaw(raw, false)
	if err != nil {
		return nil, err
	}
	m := &Manifest{Format: FormatVersion, Version: opt.Version, BuiltAt: now, BuiltBy: version.Version,
		Models: map[string]string{}, Pruned: map[string]int64{}}
	err = func() error {
		for _, t := range store.LocalOnlyTables {
			res, err := db.ExecContext(ctx, `DELETE FROM `+quoteIdent(t))
			if err != nil {
				return fmt.Errorf("clear %s: %w", t, err)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				m.Pruned["local:"+t] = n
			}
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM sqlite_sequence`); err != nil && !strings.Contains(err.Error(), "no such table") {
			return err
		}
		if age > 0 {
			linked := now.Add(-max(age, opt.LinkedItemAge)).Unix()
			n, err := pruneItems(ctx, db, now.Add(-age).Unix(), linked)
			if err != nil {
				return fmt.Errorf("prune items: %w", err)
			}
			m.Pruned["items"] = n
			m.ItemAgeDays = age.Hours() / 24
		}
		if opt.DropItemVectors {
			res, err := db.ExecContext(ctx, `DELETE FROM vectors WHERE owner_kind = 'item'`)
			if err != nil {
				return err
			}
			m.Pruned["item_vectors"], _ = res.RowsAffected()
		}
		if m.Schema, err = userVersion(ctx, db); err != nil {
			return err
		}
		for k, v := range map[string]string{MetaVersion: opt.Version, MetaBuiltAt: now.Format(time.RFC3339), MetaSchema: fmt.Sprint(m.Schema)} {
			if _, err := db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, v); err != nil {
				return err
			}
		}
		models, err := modelVersions(ctx, db)
		if err != nil {
			return err
		}
		m.Models = models
		for _, s := range []string{`PRAGMA journal_mode = DELETE`, `VACUUM`} {
			if _, err := db.ExecContext(ctx, s); err != nil {
				return fmt.Errorf("%s: %w", s, err)
			}
		}
		var ok string
		if err := db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&ok); err != nil || ok != "ok" {
			return fmt.Errorf("quick_check: %v %s", err, ok)
		}
		m.ContentHash, m.Tables, err = ContentHash(ctx, db)
		return err
	}()
	db.Close()
	if err != nil {
		return nil, err
	}
	opt.Logf("snapshot %s: schema %d, hash %s, tables %v", opt.Version, m.Schema, m.ContentHash[:12], m.Tables)

	// 3. Compress.
	if m.Full, err = compressFile(raw, filepath.Join(opt.OutDir, FullNameFor(opt.Version)), opt.Level); err != nil {
		return nil, fmt.Errorf("compress: %w", err)
	}
	opt.Logf("full: %d → %d bytes", m.Full.RawSize, m.Full.Size)
	return m, nil

}

func buildDelta(ctx context.Context, opt BuildOptions, raw string, m *Manifest) (Delta, error) {
	prev, err := openRaw(opt.PrevDB, true)
	if err != nil {
		return Delta{}, fmt.Errorf("open previous snapshot: %w", err)
	}
	from := metaValue(ctx, prev, MetaVersion)
	fromHash, _, herr := ContentHash(ctx, prev)
	prev.Close()
	if herr != nil {
		return Delta{}, fmt.Errorf("hash previous snapshot: %w", herr)
	}
	if from == "" {
		return Delta{}, fmt.Errorf("%w: previous database has no %s", errNoDelta, MetaVersion)
	}
	if from >= m.Version {
		return Delta{}, fmt.Errorf("previous snapshot %s is not older than %s", from, m.Version)
	}
	name := DeltaName(from, m.Version)
	rawDelta := filepath.Join(opt.OutDir, name+".db")
	defer os.Remove(rawDelta)
	st, err := makeDelta(ctx, opt.PrevDB, raw, rawDelta, from, m.Version, fromHash, m.ContentHash)
	if err != nil {
		return Delta{}, err
	}
	// The delta must reproduce the new snapshot exactly: apply it to a copy of prev.
	check := filepath.Join(opt.OutDir, "delta-check.db")
	defer os.Remove(check)
	if err := copyFile(opt.PrevDB, check); err != nil {
		return Delta{}, err
	}
	if err := applyDelta(ctx, check, rawDelta); err != nil {
		return Delta{}, fmt.Errorf("delta self-check: %w", err)
	}
	cdb, err := openRaw(check, true)
	if err != nil {
		return Delta{}, err
	}
	got, _, err := ContentHash(ctx, cdb)
	cdb.Close()
	if err != nil {
		return Delta{}, err
	}
	if got != m.ContentHash {
		return Delta{}, fmt.Errorf("delta self-check: hash %s, want %s", got, m.ContentHash)
	}
	f, err := compressFile(rawDelta, filepath.Join(opt.OutDir, name), opt.Level)
	if err != nil {
		return Delta{}, err
	}
	opt.Logf("delta %s: %d upserts, %d deletes, %d → %d bytes", name, st.Upserts, st.Deletes, f.RawSize, f.Size)
	return Delta{From: from, To: m.Version, FromHash: fromHash, ToHash: m.ContentHash, Upserts: st.Upserts, Deletes: st.Deletes, File: f}, nil
}

// chainTo keeps the longest suffix of ds that is consecutive and ends at version to.
func chainTo(ds []Delta, to string) []Delta {
	if len(ds) == 0 || ds[len(ds)-1].To != to {
		return nil
	}
	i := len(ds) - 1
	for i > 0 && ds[i-1].To == ds[i].From && ds[i-1].ToHash == ds[i].FromHash {
		i--
	}
	return append([]Delta(nil), ds[i:]...)
}

// pruneItems deletes items first seen and published before cutoff (unix seconds) that have
// no community edge and – unless older than linkedCutoff – no problem-addressing edge, with
// their sources, signals, aliases, vectors, scores and edges.
func pruneItems(ctx context.Context, db *sql.DB, cutoff, linkedCutoff int64) (int64, error) {
	stmts := []string{
		`CREATE TEMP TABLE pruned AS SELECT id FROM items WHERE published_at < ?1 AND first_seen_at < ?1
			AND id NOT IN (SELECT src FROM edges WHERE origin = 'community')
			AND id NOT IN (SELECT dst FROM edges WHERE origin = 'community')
			AND NOT (published_at >= ?2 AND id IN (SELECT src FROM edges WHERE type = 'addresses' OR origin != 'embed'))`,
		`DELETE FROM item_sources WHERE item_id IN (SELECT id FROM temp.pruned)`,
		`DELETE FROM signals WHERE item_id IN (SELECT id FROM temp.pruned)`,
		`DELETE FROM item_aliases WHERE item_id IN (SELECT id FROM temp.pruned)`,
		`DELETE FROM vectors WHERE owner_kind = 'item' AND owner_id IN (SELECT id FROM temp.pruned)`,
		`DELETE FROM scores WHERE owner_kind = 'item' AND owner_id IN (SELECT id FROM temp.pruned)`,
		`DELETE FROM edges WHERE src IN (SELECT id FROM temp.pruned) OR dst IN (SELECT id FROM temp.pruned)`,
		`DELETE FROM items WHERE id IN (SELECT id FROM temp.pruned)`,
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int64
	for i, s := range stmts {
		var args []any
		if i == 0 {
			args = []any{cutoff, linkedCutoff}
		}
		res, err := tx.ExecContext(ctx, s, args...)
		if err != nil {
			return 0, err
		}
		if i == len(stmts)-1 {
			n, _ = res.RowsAffected()
		}
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE temp.pruned`); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// modelVersions names the embedding and ranking models the snapshot was computed with.
func modelVersions(ctx context.Context, db querier) (map[string]string, error) {
	out := map[string]string{}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT model FROM vectors ORDER BY model`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	for _, n := range names {
		v := n
		if info, ok := embed.Models[n]; ok {
			v += " sha256:" + info.SHA256[:12]
		}
		out["embedding"] = strings.TrimSpace(out["embedding"] + " " + v)
	}
	sum := sha256.Sum256(rankmodel.RankerText)
	out["paper_ranker"] = "lightgbm sha256:" + hex.EncodeToString(sum[:])[:12]
	return out, rows.Err()
}
