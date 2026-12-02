package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestFullDownloads parses complete, locally downloaded source files (offline) when
// LACUNA_CATALOG_DATA names a directory holding fc.tar.gz, problems.yaml, wiki_math.json
// and wiki_phys.json (the MediaWiki parse responses). Skipped otherwise.
func TestFullDownloads(t *testing.T) {
	dir := os.Getenv("LACUNA_CATALOG_DATA")
	if dir == "" {
		t.Skip("LACUNA_CATALOG_DATA not set")
	}
	f, err := os.Open(filepath.Join(dir, "fc.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fc, err := ParseFormalConjecturesTarball(f)
	if err != nil {
		t.Fatal(err)
	}
	open, solved, noField := 0, 0, 0
	for _, r := range fc {
		if r.Status == "open" {
			open++
		} else {
			solved++
		}
		if len(r.Fields) == 0 {
			noField++
		}
	}
	t.Logf("formal-conjectures: %d records (%d open, %d solved, %d biology-only)", len(fc), open, solved, noField)
	y, err := os.ReadFile(filepath.Join(dir, "problems.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	er := ParseErdosYAML(string(y))
	t.Logf("erdosproblems: %d records", len(er))
	recs := append(fc[:len(fc):len(fc)], er...)
	for i, l := range DefaultWikiLists {
		name := []string{"wiki_math.json", "wiki_phys.json"}[i]
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var resp struct {
			Parse struct {
				RevID    int64  `json:"revid"`
				Wikitext string `json:"wikitext"`
			} `json:"parse"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			t.Fatal(err)
		}
		w := ParseWikiList(l, resp.Parse.Wikitext, resp.Parse.RevID)
		t.Logf("wikipedia %s: %d records", l.Page, len(w))
		for _, r := range w[:3] {
			t.Logf("  %s | %s", r.ID, r.Title)
		}
		recs = append(recs, w...)
	}
	ps, st := Merge(recs)
	if os.Getenv("LACUNA_CATALOG_VERBOSE") != "" {
		for _, p := range ps {
			srcs := map[string]bool{}
			for _, r := range p.Refs {
				srcs[r.Source] = true
			}
			if srcs["wikipedia"] && len(srcs) > 1 || srcs["formal-conjectures"] && srcs["erdosproblems"] && len(p.Refs) > 2 {
				var ids []string
				for _, r := range p.Refs {
					ids = append(ids, r.ID)
				}
				t.Logf("  %s: %v", p.Title, ids)
			}
		}
	}
	t.Logf("merge: %d problems from %d records, by key %v, cross-source %d", len(ps), st.Records, st.ByKey, st.CrossSource)
}
