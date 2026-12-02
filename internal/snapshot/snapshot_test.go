package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

var ctx = context.Background()

func exec(t *testing.T, st *store.Store, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := st.DB.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// pipelineDB makes a small pipeline database at path.
func pipelineDB(t *testing.T, path string) *store.Store {
	t.Helper()
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix()
	exec(t, st,
		fmt.Sprintf(`INSERT INTO items(id, kind, title, summary, published_at, first_seen_at) VALUES
			('arxiv:2612.00001', 'paper', 'Spectral gaps of random graphs', 'We bound the gap.', %d, %d),
			('arxiv:2612.00002', 'paper', 'Scaling laws revisited', 'Loss curves.', %d, %d),
			('arxiv:2001.00001', 'paper', 'An old paper', 'Old.', %d, %d),
			('arxiv:2001.00002', 'paper', 'An old paper with a community link', 'Old.', %d, %d)`,
			now, now, now, now, now-400*86400, now-400*86400, now-400*86400, now-400*86400),
		`INSERT INTO item_sources VALUES ('arxiv:2612.00001', 'arxiv', 'math.CO', 1), ('arxiv:2001.00001', 'arxiv', 'cs.LG', 1)`,
		`INSERT INTO signals VALUES ('arxiv:2612.00001', 'hn_points', 12.5, 1), ('arxiv:2001.00001', 'hn_points', 3, 1)`,
		`INSERT INTO problems(id, title, statement, status) VALUES ('erdos:1', 'Erdős problem 1', 'Sum-free sets.', 'open'),
			('lts:2', 'Twin prime conjecture', 'Infinitely many twin primes.', 'open')`,
		`INSERT INTO edges VALUES ('arxiv:2612.00001', 'erdos:1', 'addresses', 0.71, 'embed', 1),
			('arxiv:2001.00001', 'lts:2', 'mentions', 0.6, 'embed', 1),
			('arxiv:2001.00002', 'lts:2', 'addresses', 1, 'community', 1)`,
		`INSERT INTO vectors VALUES ('item', 'arxiv:2612.00001', 'potion-science-32M', 4, x'01020304'),
			('item', 'arxiv:2001.00001', 'potion-science-32M', 4, x'01020305'),
			('problem', 'erdos:1', 'potion-science-32M', 4, x'05060708')`,
		`INSERT INTO scores VALUES ('item', 'arxiv:2612.00001', 'top', 0.25, 1), ('problem', 'erdos:1', 'problem_score', 1.5, 1),
			('item', 'arxiv:2001.00001', 'top', 0.01, 1)`,
		`INSERT INTO meta VALUES ('crawl.last.arxiv', '2026-12-01T00:00:00Z')`,
		`INSERT INTO watchlist VALUES ('problem', 'erdos:1', 1, 0)`,
		`INSERT INTO notes(owner_kind, owner_id, body, created_at, updated_at) VALUES ('problem', 'erdos:1', 'my private note', 1, 1)`,
		`INSERT INTO llm_cache VALUES ('k', 'ollama', 'm', 'r', 1)`,
	)
	return st
}

func build(t *testing.T, src, out, version, prevDir string) *Manifest {
	t.Helper()
	opt := BuildOptions{Source: src, OutDir: out, Version: version, Level: 1, KeepDeltas: 2,
		MaxItemAge: 365 * 24 * time.Hour, Now: func() time.Time { return time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC) }}
	if prevDir != "" {
		opt.PrevDB = filepath.Join(prevDir, RawName)
		pm, err := ReadManifest(filepath.Join(prevDir, ManifestName))
		if err != nil {
			t.Fatal(err)
		}
		opt.PrevManifest = pm
	}
	m, err := Build(ctx, opt)
	if err != nil {
		t.Fatalf("build %s: %v", version, err)
	}
	return m
}

// publish copies the assets of a build dir into the release dir (like the workflow).
func publish(t *testing.T, buildDir, release string) {
	t.Helper()
	os.MkdirAll(release, 0o755)
	entries, _ := os.ReadDir(buildDir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".zst") || e.Name() == ManifestName {
			if err := copyFile(filepath.Join(buildDir, e.Name()), filepath.Join(release, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func hashOf(t *testing.T, path string) string {
	t.Helper()
	db, err := openRaw(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, _, err := ContentHash(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func count(t *testing.T, st *store.Store, q string) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRowContext(ctx, q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestBuildDeltaUpdate(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "pipeline.db")
	src := pipelineDB(t, srcPath)
	defer src.Close() // Windows cannot remove the temp dir while the file is open

	b1 := filepath.Join(dir, "b1")
	m1 := build(t, srcPath, b1, "20261201T030000Z", "")
	if len(m1.Deltas) != 0 || m1.Full.Size == 0 || m1.Schema == 0 {
		t.Fatalf("manifest 1: %+v", m1)
	}
	if m1.Pruned["items"] != 1 || m1.Pruned["local:watchlist"] != 1 || m1.Pruned["local:notes"] != 1 {
		t.Fatalf("pruned: %v", m1.Pruned)
	}
	if m1.Tables["items"] != 3 || m1.Tables["watchlist"] != 0 || m1.Tables["edges"] != 2 {
		t.Fatalf("tables: %v", m1.Tables)
	}
	if !strings.HasPrefix(m1.Models["embedding"], "potion-science-32M sha256:") || m1.Models["paper_ranker"] == "" {
		t.Fatalf("models: %v", m1.Models)
	}
	// The raw snapshot has no local rows and no WAL mode.
	raw, err := openRaw(filepath.Join(b1, RawName), true)
	if err != nil {
		t.Fatal(err)
	}
	var notes, mode string
	raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM notes`).Scan(&notes)
	raw.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode)
	raw.Close()
	if notes != "0" || mode != "delete" {
		t.Fatalf("notes %s, journal %s", notes, mode)
	}
	if _, err := Verify(ctx, b1, ""); err != nil {
		t.Fatalf("verify 1: %v", err)
	}
	release := filepath.Join(dir, "release")
	publish(t, b1, release)

	// A user installs v1 (full) and keeps private rows locally.
	userDB := filepath.Join(dir, "user", "data", "lacuna.db")
	res, err := Update(ctx, UpdateOptions{DB: userDB, Source: DirSource(release)})
	if err != nil || res.Mode != "full" || res.To != m1.Version {
		t.Fatalf("update 1: %+v %v", res, err)
	}
	us, err := store.Open(ctx, userDB)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, us, `INSERT INTO watchlist VALUES ('problem', 'lts:2', 5, 0)`, `INSERT INTO prefs VALUES ('theme', 'dark')`)
	us.Close()
	if res, err := Update(ctx, UpdateOptions{DB: userDB, Source: DirSource(release)}); err != nil || res.Mode != "up-to-date" {
		t.Fatalf("update again: %+v %v", res, err)
	}

	// Day 2: new item, changed score, removed problem, changed title (FTS).
	exec(t, src,
		`INSERT INTO items(id, kind, title, summary, published_at, first_seen_at) VALUES ('arxiv:2612.00003', 'paper', 'Warp drives without exotic matter', 'Alcubierre.', 1796083200, 1796083200)`,
		`UPDATE scores SET value = 0.5 WHERE owner_id = 'arxiv:2612.00001'`,
		`DELETE FROM problems WHERE id = 'lts:2'`,
		`UPDATE items SET title = 'Spectral gaps of random regular graphs' WHERE id = 'arxiv:2612.00001'`,
	)
	b2 := filepath.Join(dir, "b2")
	m2 := build(t, srcPath, b2, "20261202T030000Z", b1)
	if len(m2.Deltas) != 1 || m2.Deltas[0].From != m1.Version || m2.Deltas[0].FromHash != m1.ContentHash || m2.Deltas[0].ToHash != m2.ContentHash {
		t.Fatalf("deltas 2: %+v", m2.Deltas)
	}
	if m2.Deltas[0].Upserts == 0 || m2.Deltas[0].Deletes == 0 {
		t.Fatalf("delta counts: %+v", m2.Deltas[0])
	}
	if _, err := Verify(ctx, b2, filepath.Join(b1, RawName)); err != nil {
		t.Fatalf("verify 2 with base: %v", err)
	}
	publish(t, b2, release)

	// Day 3: another change; the chain v1→v2→v3 stays in the manifest (KeepDeltas 2).
	exec(t, src, `UPDATE scores SET value = 0.75 WHERE owner_id = 'arxiv:2612.00001'`)
	b3 := filepath.Join(dir, "b3")
	m3 := build(t, srcPath, b3, "20261203T030000Z", b2)
	if len(m3.Deltas) != 2 || m3.Deltas[0].To != m2.Version || m3.Deltas[1].From != m2.Version {
		t.Fatalf("deltas 3: %+v", m3.Deltas)
	}
	publish(t, b3, release)

	res, err = Update(ctx, UpdateOptions{DB: userDB, Source: DirSource(release)})
	if err != nil || res.Mode != "delta" || res.Deltas != 2 || res.From != m1.Version || res.To != m3.Version {
		t.Fatalf("delta update: %+v %v", res, err)
	}
	if hashOf(t, userDB) != m3.ContentHash {
		t.Fatal("hash after delta update")
	}
	us, err = store.Open(ctx, userDB)
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, us, `SELECT COUNT(*) FROM watchlist`); n != 1 {
		t.Fatalf("local watchlist rows %d, want 1", n)
	}
	got, err := us.SearchItems(ctx, "regular", 5)
	if err != nil || len(got) != 1 || got[0].ID != "arxiv:2612.00001" {
		t.Fatalf("FTS after delta: %v %v", got, err)
	}
	if got, _ := us.SearchItems(ctx, "warp", 5); len(got) != 1 {
		t.Fatalf("FTS new item: %v", got)
	}
	if n := count(t, us, `SELECT COUNT(*) FROM problems`); n != 1 {
		t.Fatalf("problems %d", n)
	}
	var ok string
	us.DB.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ok)
	if ok != "ok" {
		t.Fatalf("integrity: %s", ok)
	}
	// Local edits to shared data → the delta base check fails → full download, local rows kept.
	exec(t, us, `INSERT INTO items(id, kind, title) VALUES ('url:local', 'post', 'crawled locally')`)
	us.Close()
	// Rebuild v3 → v4 so a delta exists for the user's version.
	exec(t, src, `UPDATE scores SET value = 0.8 WHERE owner_id = 'arxiv:2612.00001'`)
	b4 := filepath.Join(dir, "b4")
	m4 := build(t, srcPath, b4, "20261204T030000Z", b3)
	publish(t, b4, release)
	res, err = Update(ctx, UpdateOptions{DB: userDB, Source: DirSource(release)})
	if err != nil || res.Mode != "full" || !strings.Contains(res.Fallback, "locally") {
		t.Fatalf("fallback update: %+v %v", res, err)
	}
	if hashOf(t, userDB) != m4.ContentHash {
		t.Fatal("hash after full update")
	}
	us, _ = store.Open(ctx, userDB)
	defer us.Close()
	if n := count(t, us, `SELECT COUNT(*) FROM watchlist`) + count(t, us, `SELECT COUNT(*) FROM prefs`); n != 2 {
		t.Fatalf("local rows after full update: %d", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "user", "data", ".update")); !os.IsNotExist(err) {
		t.Fatal("work dir left behind")
	}
}

func TestDeltaChainHelpers(t *testing.T) {
	ds := []Delta{{From: "a", To: "b"}, {From: "b", To: "c"}, {From: "c", To: "d"}}
	if c := deltaChain(ds, "b", "d"); len(c) != 2 {
		t.Fatalf("chain b→d: %v", c)
	}
	if c := deltaChain(ds, "x", "d"); c != nil {
		t.Fatal("no chain from x")
	}
	if c := deltaChain([]Delta{{From: "a", To: "b"}, {From: "c", To: "d"}}, "a", "d"); c != nil {
		t.Fatal("gap must break the chain")
	}
	if c := chainTo([]Delta{{From: "a", To: "b", ToHash: "1"}, {From: "x", To: "c", FromHash: "2"}, {From: "c", To: "d", FromHash: "3"}}, "d"); len(c) != 1 {
		t.Fatalf("chainTo: %v", c)
	}
}

func TestGitHubReleaseSource(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "pipeline.db")
	pipelineDB(t, srcPath).Close()
	b1 := filepath.Join(dir, "b1")
	m1 := build(t, srcPath, b1, "20261201T030000Z", "")

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/releases/tags/data-latest":
			if r.Header.Get("Authorization") != "Bearer tok" {
				t.Errorf("missing token")
			}
			json.NewEncoder(w).Encode(map[string]any{"assets": []map[string]string{
				{"name": ManifestName, "url": srv.URL + "/assets/1"},
				{"name": m1.Full.Name, "url": srv.URL + "/assets/2"},
			}})
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			if r.Header.Get("Accept") != "application/octet-stream" {
				t.Errorf("asset Accept %q", r.Header.Get("Accept"))
			}
			http.Redirect(w, r, "/blob/"+strings.TrimPrefix(r.URL.Path, "/assets/"), http.StatusFound)
		case r.URL.Path == "/blob/1":
			http.ServeFile(w, r, filepath.Join(b1, ManifestName))
		case r.URL.Path == "/blob/2":
			http.ServeFile(w, r, filepath.Join(b1, m1.Full.Name))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond})
	src := &GitHubRelease{API: srv.URL + "/repos/o/r/releases/tags/data-latest", Client: client, Token: "tok"}
	userDB := filepath.Join(dir, "u", "data", "lacuna.db")
	res, err := Update(ctx, UpdateOptions{DB: userDB, Source: src})
	if err != nil || res.Mode != "full" || res.Downloaded < m1.Full.Size {
		t.Fatalf("update via release API: %+v %v", res, err)
	}
	if hashOf(t, userDB) != m1.ContentHash {
		t.Fatal("hash")
	}
	// Plain HTTP base URL source.
	hs, err := NewSource(srv.URL+"/nothing", client, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Update(ctx, UpdateOptions{DB: filepath.Join(dir, "v", "lacuna.db"), Source: hs}); err == nil {
		t.Fatal("want error for a missing manifest")
	}
}

func TestCorruptDownloadRejected(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "pipeline.db")
	pipelineDB(t, srcPath).Close()
	b1 := filepath.Join(dir, "b1")
	m1 := build(t, srcPath, b1, "20261201T030000Z", "")
	if m1.Full.Name != "lacuna-20261201T030000Z.db.zst" {
		t.Fatalf("full asset %q (versioned name expected)", m1.Full.Name)
	}
	f, _ := os.OpenFile(filepath.Join(b1, m1.Full.Name), os.O_WRONLY|os.O_APPEND, 0)
	f.Write([]byte("x"))
	f.Close()
	userDB := filepath.Join(dir, "u", "lacuna.db")
	if _, err := Update(ctx, UpdateOptions{DB: userDB, Source: DirSource(b1)}); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("want sha256 error, got %v", err)
	}
	if _, err := os.Stat(userDB); !os.IsNotExist(err) {
		t.Fatal("a failed update must not create the database")
	}
	if _, err := Verify(ctx, b1, ""); err == nil {
		t.Fatal("verify must fail")
	}
}

func TestParseManifestRejectsPaths(t *testing.T) {
	b := []byte(`{"format":1,"version":"v","full":{"name":"../evil","sha256":"x"}}`)
	if _, err := ParseManifest(b); err == nil {
		t.Fatal("want error")
	}
	b = []byte(`{"format":99,"version":"v","full":{"name":"a","sha256":"x"}}`)
	if _, err := ParseManifest(b); err == nil {
		t.Fatal("want format error")
	}
}

// A database built locally (lacuna crawl, no snapshot version) is never replaced silently.
func TestUpdateRefusesLocalDatabase(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "pipeline.db")
	pipelineDB(t, srcPath).Close()
	b1 := filepath.Join(dir, "b1")
	m1 := build(t, srcPath, b1, "20261201T030000Z", "")
	release := filepath.Join(dir, "release")
	publish(t, b1, release)

	userDB := filepath.Join(dir, "user", "data", "lacuna.db")
	us, err := store.Open(ctx, userDB)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, us, `INSERT INTO items(id, kind, title) VALUES ('url:local', 'post', 'crawled locally')`)
	us.Close()
	_, err = Update(ctx, UpdateOptions{DB: userDB, Source: DirSource(release)})
	if !errors.Is(err, ErrLocalDatabase) {
		t.Fatalf("update of a local database: %v, want ErrLocalDatabase", err)
	}
	res, err := Update(ctx, UpdateOptions{DB: userDB, Source: DirSource(release), ReplaceLocal: true})
	if err != nil || res.Mode != "full" || hashOf(t, userDB) != m1.ContentHash {
		t.Fatalf("update with ReplaceLocal: %+v %v", res, err)
	}
	// An empty database (created by lacuna serve before any data) is replaced without asking.
	empty := filepath.Join(dir, "empty", "data", "lacuna.db")
	es, err := store.Open(ctx, empty)
	if err != nil {
		t.Fatal(err)
	}
	es.Close()
	if res, err := Update(ctx, UpdateOptions{DB: empty, Source: DirSource(release)}); err != nil || res.Mode != "full" {
		t.Fatalf("update of an empty database: %+v %v", res, err)
	}
}

// Retention: items older than MaxItemAge go, except problem-addressing ones up to
// LinkedItemAge and community-linked ones; the size guard prunes further and fails at
// MinItemAge.
func TestRetentionAndSizeGuard(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "pipeline.db")
	st := pipelineDB(t, srcPath)
	d50 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix() - 50*86400
	exec(t, st,
		fmt.Sprintf(`INSERT INTO items(id, kind, title, summary, published_at, first_seen_at) VALUES
			('arxiv:2610.00001', 'paper', 'Addresses a problem', 'x', %d, %d),
			('arxiv:2610.00002', 'paper', 'Only mentions one', 'y', %d, %d),
			('arxiv:2610.00003', 'paper', 'Cited by the problem source', 'z', %d, %d)`, d50, d50, d50, d50, d50, d50),
		`INSERT INTO edges VALUES ('arxiv:2610.00001', 'erdos:1', 'addresses', 0.8, 'embed', 1),
			('arxiv:2610.00002', 'erdos:1', 'mentions', 0.66, 'embed', 1),
			('arxiv:2610.00003', 'lts:2', 'mentions', 1, 'citation', 1)`)
	st.Close()
	now := func() time.Time { return time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC) }
	m, err := Build(ctx, BuildOptions{Source: srcPath, OutDir: filepath.Join(dir, "a"), Version: "20261202T030000Z", Level: 1,
		MaxItemAge: 40 * 24 * time.Hour, LinkedItemAge: 90 * 24 * time.Hour, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	// Pruned: the 400-day paper without community edge and the 50-day mention-only paper.
	if m.Pruned["items"] != 2 || m.Tables["items"] != 5 || m.ItemAgeDays != 40 {
		t.Fatalf("pruned %v, items %d, age %v", m.Pruned, m.Tables["items"], m.ItemAgeDays)
	}
	// A limit no build can meet: the guard steps down to MinItemAge and fails.
	var steps []string
	_, err = Build(ctx, BuildOptions{Source: srcPath, OutDir: filepath.Join(dir, "b"), Version: "20261202T030000Z", Level: 1,
		MaxItemAge: 60 * 24 * time.Hour, MaxBytes: 1, MinItemAge: 30 * 24 * time.Hour, Now: now,
		Logf: func(f string, a ...any) {
			if strings.HasPrefix(f, "size guard") {
				steps = append(steps, fmt.Sprintf(f, a...))
			}
		}})
	if err == nil || !strings.Contains(err.Error(), "even with feed items limited to 30 days") || len(steps) != 3 {
		t.Fatalf("size guard: %v, steps %q", err, steps)
	}
	// A limit between the sizes with and without the 50-day items: one step down suffices.
	big, err := Build(ctx, BuildOptions{Source: srcPath, OutDir: filepath.Join(dir, "c"), Version: "20261202T030000Z", Level: 1,
		MaxItemAge: 60 * 24 * time.Hour, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	small, err := Build(ctx, BuildOptions{Source: srcPath, OutDir: filepath.Join(dir, "e"), Version: "20261202T030000Z", Level: 1,
		MaxItemAge: 48 * 24 * time.Hour, Now: now})
	if err != nil || small.Full.Size+100 > big.Full.Size {
		t.Fatalf("fixture: 48-day build %d bytes vs 60-day %d (%v)", small.Full.Size, big.Full.Size, err)
	}
	m, err = Build(ctx, BuildOptions{Source: srcPath, OutDir: filepath.Join(dir, "d"), Version: "20261202T030000Z", Level: 1,
		MaxItemAge: 60 * 24 * time.Hour, MaxBytes: (small.Full.Size + big.Full.Size) / 2, Now: now})
	if err != nil || m.ItemAgeDays != 48 || m.Full.Size >= big.Full.Size || m.Tables["items"] != 3 {
		t.Fatalf("guarded build: %v age %v size %d (unguarded %d) items %d", err, m.ItemAgeDays, m.Full.Size, big.Full.Size, m.Tables["items"])
	}
}
