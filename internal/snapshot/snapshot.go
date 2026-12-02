// Package snapshot builds, verifies and installs Lacuna's shared data snapshot: the
// crawl/link/rank database without the user's local-only tables, compressed with zstd,
// described by manifest.json and published daily as assets of the GitHub release
// "data-latest" (docs/snapshot.md). Daily deltas (changed and deleted rows per table)
// let `lacuna update` stay incremental; every install is verified by sha256 of the
// downloaded files and by a logical content hash of the resulting database, and swapped
// in atomically.
package snapshot

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/store"
)

// FormatVersion is the manifest/delta format this binary writes and understands.
const FormatVersion = 1

// Asset names inside a snapshot directory / release.
const (
	ManifestName = "manifest.json"
	// FullName was the unversioned full asset of format-1 builds before 2026-12-03; builds now
	// name it FullNameFor(version) so a client never sees a full file replaced under a
	// manifest that does not describe it (clients read the name from the manifest).
	FullName = "lacuna.db.zst"
	// RawName is the uncompressed snapshot database the build leaves next to the assets
	// (not uploaded; the next build's delta base when the directory is reused).
	RawName = "lacuna.db"
)

// FullNameFor is the full snapshot's asset name for version v (lacuna-<v>.db.zst).
func FullNameFor(v string) string { return "lacuna-" + v + ".db.zst" }

// Meta keys the build writes into the snapshot database.
const (
	MetaVersion = "snapshot.version"
	MetaBuiltAt = "snapshot.built_at"
	MetaSchema  = "snapshot.schema"
)

// File describes one compressed asset.
type File struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`       // compressed bytes
	SHA256    string `json:"sha256"`     // of the compressed file
	RawSize   int64  `json:"raw_size"`   // decompressed bytes
	RawSHA256 string `json:"raw_sha256"` // of the decompressed file
}

// Delta turns snapshot From (content hash FromHash) into snapshot To (ToHash).
type Delta struct {
	From     string `json:"from"`
	To       string `json:"to"`
	FromHash string `json:"from_hash"`
	ToHash   string `json:"to_hash"`
	Upserts  int64  `json:"upserts"`
	Deletes  int64  `json:"deletes"`
	File
}

// Manifest describes the latest snapshot and the deltas leading to it.
type Manifest struct {
	Format      int               `json:"format"`
	Version     string            `json:"version"` // e.g. 20261202T031500Z (UTC build time)
	Schema      int               `json:"schema"`  // store schema version (PRAGMA user_version)
	BuiltAt     time.Time         `json:"built_at"`
	BuiltBy     string            `json:"built_by"`     // lacuna version
	ContentHash string            `json:"content_hash"` // logical hash of all shipped rows
	Full        File              `json:"full"`
	Deltas      []Delta           `json:"deltas"` // oldest first; consecutive (Deltas[i].To == Deltas[i+1].From)
	Tables      map[string]int64  `json:"tables"` // rows per shipped table
	Models      map[string]string `json:"models"` // embedding / ranking model versions
	Pruned      map[string]int64  `json:"pruned,omitempty"`
	// ItemAgeDays is the feed-item retention the build used (0 = all kept); lower than
	// requested when the size guard had to prune further.
	ItemAgeDays  float64 `json:"item_age_days,omitempty"`
	BuildSeconds float64 `json:"build_seconds"`
}

// ReadManifest parses a manifest file.
func ReadManifest(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseManifest(b)
}

// ParseManifest parses and sanity-checks manifest JSON.
func ParseManifest(b []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("snapshot: manifest: %w", err)
	}
	if m.Format == 0 || m.Version == "" || m.Full.Name == "" || m.Full.SHA256 == "" {
		return nil, fmt.Errorf("snapshot: manifest is incomplete")
	}
	if m.Format > FormatVersion {
		return nil, fmt.Errorf("snapshot: manifest format %d is newer than this binary supports (%d); update lacuna", m.Format, FormatVersion)
	}
	for _, f := range append([]File{m.Full}, deltaFiles(m.Deltas)...) {
		if !safeName(f.Name) {
			return nil, fmt.Errorf("snapshot: bad asset name %q", f.Name)
		}
	}
	return &m, nil
}

func deltaFiles(ds []Delta) []File {
	out := make([]File, len(ds))
	for i, d := range ds {
		out[i] = d.File
	}
	return out
}

// safeName accepts plain file names only (no paths).
func safeName(n string) bool {
	return n != "" && n != "." && n != ".." && !strings.ContainsAny(n, `/\:`) && filepath.Base(n) == n
}

func writeManifest(path string, m *Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'), 0o644)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// VersionAt formats a snapshot version for build time t.
func VersionAt(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// DeltaName is the asset name of the delta from → to.
func DeltaName(from, to string) string { return "delta-" + from + "-" + to + ".db.zst" }

// SupportedSchema is the newest store schema this binary can open.
func SupportedSchema(ctx context.Context) (int, error) {
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		return 0, err
	}
	defer st.Close()
	return st.SchemaVersion(ctx)
}

// openRaw opens a SQLite file with one connection (ATTACH and pragmas stay on it)
// without running migrations.
func openRaw(path string, readOnly bool) (*sql.DB, error) {
	q := "_pragma=busy_timeout(10000)"
	if readOnly {
		q += "&mode=ro"
	}
	dsn := store.FileURI(path, q)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// table is one shipped table: its columns (declared order and types) and key columns.
type table struct {
	Name  string
	Cols  []string
	Types []string
	PK    []string // primary key columns in key order; all columns when the table has none
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func (t table) colList(prefix string) string {
	out := make([]string, len(t.Cols))
	for i, c := range t.Cols {
		out[i] = prefix + quoteIdent(c)
	}
	return strings.Join(out, ", ")
}

func (t table) pkList(prefix string) string {
	out := make([]string, len(t.PK))
	for i, c := range t.PK {
		out[i] = prefix + quoteIdent(c)
	}
	return strings.Join(out, ", ")
}

func (t table) colDefs(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		typ := ""
		for j, x := range t.Cols {
			if x == c {
				typ = t.Types[j]
			}
		}
		out[i] = quoteIdent(c) + " " + typ
	}
	return strings.Join(out, ", ")
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// shippedTables lists the tables a snapshot carries in schema ("main" or an attached
// name): every ordinary table except SQLite internals, FTS virtual tables and their
// shadow tables (rebuilt by triggers) and store.LocalOnlyTables. Sorted by name.
func shippedTables(ctx context.Context, q querier, schema string) ([]table, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, COALESCE(sql, '') FROM `+quoteIdent(schema)+`.sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	type entry struct{ name, sql string }
	var all []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.name, &e.sql); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var virtual []string
	for _, e := range all {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(e.sql)), "CREATE VIRTUAL TABLE") {
			virtual = append(virtual, e.name)
		}
	}
	local := map[string]bool{}
	for _, t := range store.LocalOnlyTables {
		local[t] = true
	}
	var out []table
	for _, e := range all {
		if strings.HasPrefix(e.name, "sqlite_") || local[e.name] || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(e.sql)), "CREATE VIRTUAL TABLE") {
			continue
		}
		shadow := false
		for _, v := range virtual {
			if strings.HasPrefix(e.name, v+"_") {
				shadow = true
			}
		}
		if shadow {
			continue
		}
		t, err := tableInfo(ctx, q, schema, e.name)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func tableInfo(ctx context.Context, q querier, schema, name string) (table, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, type, pk FROM pragma_table_info(?, ?) ORDER BY cid`, name, schema)
	if err != nil {
		return table{}, err
	}
	defer rows.Close()
	t := table{Name: name}
	pk := map[int]string{}
	for rows.Next() {
		var col, typ string
		var k int
		if err := rows.Scan(&col, &typ, &k); err != nil {
			return table{}, err
		}
		t.Cols = append(t.Cols, col)
		t.Types = append(t.Types, typ)
		if k > 0 {
			pk[k] = col
		}
	}
	if err := rows.Err(); err != nil {
		return table{}, err
	}
	for i := 1; i <= len(pk); i++ {
		t.PK = append(t.PK, pk[i])
	}
	if len(t.PK) == 0 {
		t.PK = append([]string(nil), t.Cols...)
	}
	return t, nil
}

func sameTables(a, b []table) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || strings.Join(a[i].Cols, ",") != strings.Join(b[i].Cols, ",") ||
			strings.Join(a[i].PK, ",") != strings.Join(b[i].PK, ",") {
			return false
		}
	}
	return true
}

func metaValue(ctx context.Context, db *sql.DB, key string) string {
	var v string
	if err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v); err != nil {
		return ""
	}
	return v
}

func userVersion(ctx context.Context, db *sql.DB) (int, error) {
	var v int
	err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v)
	return v, err
}
