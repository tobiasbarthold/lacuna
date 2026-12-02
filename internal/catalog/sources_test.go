package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// testEnv serves routes (path or path?query -> body) from a local server.
func testEnv(t *testing.T, routes map[string][]byte) (Env, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := routes[r.URL.Path+"?"+r.URL.RawQuery]; ok {
			w.Write(b)
			return
		}
		if b, ok := routes[r.URL.Path]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	c := httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond, MaxRetries: 1, MaxBackoff: time.Millisecond})
	now := func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	return Env{HTTP: c, Now: now}, srv.URL
}

func byID(ps []model.Problem) map[string]model.Problem {
	m := map[string]model.Problem{}
	for _, p := range ps {
		m[p.ID] = p
	}
	return m
}

func TestLeftToSolve(t *testing.T) {
	env, base := testEnv(t, map[string][]byte{
		"/api/problems?limit=5&offset=0":   fixture(t, "lts_page0.json"),
		"/api/problems?limit=5&offset=5":   fixture(t, "lts_page1.json"),
		"/api/problems/Erdos20.erdos_20":   fixture(t, "lts_detail_erdos20.json"),
		"/api/physics":                     fixture(t, "lts_physics_empty.json"),
		"/api/problems?limit=5&offset=100": []byte(`{"total":10,"items":[]}`),
	})
	s := NewLeftToSolve(env)
	s.base, s.pageSize = base, 5
	recs, err := s.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 10 {
		t.Fatalf("got %d records, want 10", len(recs))
	}
	m := byID(recs)
	e := m["lts:Erdos20.erdos_20"]
	if e.LeanName != "Erdos20.erdos_20" || e.Status != model.StatusOpen || e.PrizeUSD != 1000 || e.License != model.LicenseApache2 ||
		e.Meta["erdos"] != 20 || e.Meta["upstream_url"] != "https://www.erdosproblems.com/20" || e.Difficulty != "79" {
		t.Errorf("erdos record: %+v", e)
	}
	if e.Meta["lts_fame"] != 77.0 || !strings.HasPrefix(e.Statement, "Is it true that") {
		t.Errorf("detail not applied: %+v", e.Meta)
	}
	if e.SourceURL != ltsBase+"/p/Erdos20.erdos_20" {
		t.Errorf("source url %s", e.SourceURL)
	}
	var known, unformalized model.Problem
	for _, r := range recs {
		if r.Meta["lts_kind"] == "known" {
			known = r
		}
		if r.Meta["lts_kind"] == "unformalized" && strings.HasPrefix(r.ID, "lts:mo-") {
			unformalized = r
		}
	}
	if known.Status != model.StatusSolved || known.License != model.LicenseStackExchange ||
		!strings.HasPrefix(known.Meta["upstream_url"].(string), "https://mathoverflow.net/questions/") {
		t.Errorf("MathOverflow known: %+v", known)
	}
	if unformalized.Status != model.StatusOpen {
		t.Errorf("unformalized: %+v", unformalized)
	}
	opg := m["lts:opg-shannon-capacity-of-the-seven-cycle"]
	if opg.License != model.LicenseLinkOnly || opg.Statement != "" || opg.Title == "" {
		t.Errorf("Open Problem Garden item must be link-only: %+v", opg)
	}
	if wp := m["lts:wp-hodge-conjecture"]; wp.License != model.LicenseCCBYSA || !strings.Contains(wp.Attribution, "Wikipedia") {
		t.Errorf("wikipedia item: %+v", wp)
	}
	if len(m["lts:aist-protein"].Fields) != 0 {
		t.Error("biology-only record must have no field")
	}
	if np := m["lts:ComplexityTheory.P_ne_NP"]; np.Fields[0] != model.FieldMath || np.LeanName == "" {
		t.Errorf("P vs NP: %+v", np)
	}
}

func TestLeftToSolvePhysicsAppears(t *testing.T) {
	env, base := testEnv(t, map[string][]byte{
		"/api/problems?limit=200&offset=0": []byte(`{"total":0,"items":[]}`),
		"/api/physics": []byte(`{"count":1,"problems":[{"id":"warp-1","title":"Positive-energy warp drive",
			"statement":"Is there a warp-drive spacetime satisfying the weak energy condition?","status":"open"}]}`),
	})
	s := NewLeftToSolve(env)
	s.base = base
	recs, err := s.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].ID != "lts:physics/warp-1" || recs[0].Fields[0] != model.FieldPhysics ||
		recs[0].Status != model.StatusOpen || recs[0].SourceURL != ltsBase+"/physics/p/warp-1" {
		t.Fatalf("physics: %+v", recs)
	}
}

func TestFormalConjecturesTarball(t *testing.T) {
	recs, err := ParseFormalConjecturesTarball(strings.NewReader(string(fixture(t, "fc_trimmed.tar.gz"))))
	if err != nil {
		t.Fatal(err)
	}
	m := byID(recs)
	main := m["fc:Erdos20.erdos_20"]
	if main.Title != "Erdős Problem 20" || main.Status != model.StatusOpen || main.License != model.LicenseApache2 ||
		!strings.HasPrefix(main.Statement, "Is it true that $f(n,k) < c_k^n$") || main.Meta["erdos"] != 20 {
		t.Errorf("erdos_20: %+v", main)
	}
	if !strings.Contains(main.SourceURL, "/blob/339eb89fa3ccad70e71e864ec31b33ec5810345e/FormalConjectures/ErdosProblems/20.lean#L") {
		t.Errorf("source url %s", main.SourceURL)
	}
	if len(main.Fields) != 1 || main.Fields[0] != model.FieldMath || main.Tags[0] != "MSC 05" || main.Meta["question"] != true {
		t.Errorf("fields/tags: %v %v", main.Fields, main.Tags)
	}
	if w, _ := main.Meta["wikipedia"].([]string); len(w) != 1 || !strings.Contains(w[0], "Sunflower") {
		t.Errorf("wikipedia ref: %v", main.Meta["wikipedia"])
	}
	v := m["fc:Erdos20.erdos_20.variants.erdos_rado_bound"]
	if v.Status != model.StatusSolved || v.Title != "Erdős Problem 20 (variants.erdos_rado_bound)" || v.Meta["formal_proof"] == nil {
		t.Errorf("variant: %+v", v)
	}
	if _, ok := m["fc:Erdos20.f_0_1"]; ok {
		t.Error("category test statements must be skipped")
	}
	a := m["fc:AgrawalConjecture.agrawal_conjecture"]
	if a.Title != "Agrawal's Primality Conjecture" || a.Tags[0] != "MSC 11" {
		t.Errorf("agrawal: %+v", a)
	}
	for _, r := range recs {
		if strings.Contains(r.Meta["fc_file"].(string), "FormalConjecturesUtil") {
			t.Errorf("util file parsed: %s", r.ID)
		}
		if r.Title == "" || r.LeanName == "" {
			t.Errorf("incomplete record %+v", r)
		}
	}
	if len(recs) < 4 {
		t.Errorf("only %d records", len(recs))
	}
}

func TestParseLeanFileShapes(t *testing.T) {
	src := `/-!
# Some Conjectures
* [Wikipedia](https://en.wikipedia.org/wiki/Some_conjecture)
-/
namespace Outer
section
/-- First statement. -/
@[category research open, AMS 81 92]
theorem first : True := by
  sorry
end
namespace Inner
/--
**Named one.** text
-/
@[category research solved,
  AMS 92]
lemma second : True := by sorry
end Inner
/-- Not a problem. -/
@[category textbook, AMS 5]
theorem third : True := by sorry
/-- orphan docstring -/
def helper := 1
@[category research open, AMS 68] theorem _root_.Rooted.fourth : True := by sorry
end Outer
`
	recs := ParseLeanFile("FormalConjectures/Other/X.lean", src, "abc")
	m := byID(recs)
	if len(recs) != 3 {
		t.Fatalf("got %d: %+v", len(recs), recs)
	}
	f := m["fc:Outer.first"]
	if f.Statement != "First statement." || len(f.Fields) != 1 || f.Fields[0] != model.FieldPhysics {
		t.Errorf("first: %+v", f)
	}
	if s := m["fc:Outer.Inner.second"]; s.Title != "Named one" || s.Fields != nil || s.Status != model.StatusSolved {
		t.Errorf("second (biology only, solved): %+v", s)
	}
	if r := m["fc:Rooted.fourth"]; r.Statement != "" || r.Title != "Some Conjectures (_root_.Rooted.fourth)" {
		t.Errorf("rooted: %+v", r)
	}
}

func TestErdosYAML(t *testing.T) {
	recs := ParseErdosYAML(string(fixture(t, "erdos_problems.yaml")))
	m := byID(recs)
	if len(recs) < 7 {
		t.Fatalf("got %d records", len(recs))
	}
	p3 := m["erdos:3"]
	if p3.Prize != "$5000" || p3.PrizeUSD != 5000 || p3.Status != model.StatusOpen || p3.SourceURL != "https://www.erdosproblems.com/3" {
		t.Errorf("erdos 3: %+v", p3)
	}
	if o, _ := p3.Meta["oeis"].([]string); len(o) != 4 || o[0] != "https://oeis.org/A003002" {
		t.Errorf("oeis: %v", p3.Meta["oeis"])
	}
	if p3.Meta["formal_status"] != "Lean" || !strings.HasPrefix(p3.Meta["formal_proof"].(string), "https://github.com/openai/math") {
		t.Errorf("formal: %v", p3.Meta)
	}
	if m["erdos:1"].Status != model.StatusSolved || m["erdos:1"].PrizeUSD != 500 {
		t.Errorf("erdos 1: %+v", m["erdos:1"])
	}
	if m["erdos:4"].Status != model.StatusSolved {
		t.Errorf("erdos 4 proved: %+v", m["erdos:4"])
	}
	p291 := m["erdos:291"]
	if p291.Status != model.StatusOpen || p291.Prize != "" || p291.Meta["forum_posts"] != 3 {
		t.Errorf("erdos 291 (block scalar note): %+v", p291)
	}
	if p := m["erdos:17"]; len(p.Tags) == 0 || p.Tags[len(p.Tags)-1] != "cluster primes" {
		t.Errorf("comments as tag: %+v", p.Tags)
	}
	if strings.Join(flowList(`["a, b", "c"]`), "|") != "a, b|c" {
		t.Error("flow list with comma in quotes")
	}
}

func wikiRoutes(t *testing.T) map[string][]byte {
	page := func(rev string) []byte {
		return []byte(`<html><script>RLCONF={"wgRevisionId":` + rev + `,"wgCurRevisionId":` + rev + `};</script></html>`)
	}
	return map[string][]byte{
		"/wiki/List_of_unsolved_problems_in_mathematics":                             fixture(t, "wiki_math.html"),
		"/wiki/List_of_unsolved_problems_in_mathematics?oldid=1389144036&action=raw": fixture(t, "wiki_math.wiki"),
		"/wiki/List_of_unsolved_problems_in_physics":                                 page("1387943544"),
		"/wiki/List_of_unsolved_problems_in_physics?oldid=1387943544&action=raw":     fixture(t, "wiki_physics.wiki"),
		"/pv/Hodge_conjecture/daily/20260903/20261201":                               fixture(t, "pageviews_hodge.json"),
		"/pv/Black_hole/daily/20260903/20261201":                                     []byte(`{"items":[{"views":1000},{"views":234}]}`),
	}
}

func TestWikipedia(t *testing.T) {
	env, base := testEnv(t, wikiRoutes(t))
	s := NewWikipedia(env)
	s.base, s.pageviews = base, base+"/pv/"
	recs, err := s.Fetch(context.Background())
	var pe *PartialError
	if err != nil && !errors.As(err, &pe) {
		t.Fatal(err)
	}
	if len(recs) < 30 {
		t.Fatalf("only %d records", len(recs))
	}
	m := byID(recs)
	hodge := m["wiki:List_of_unsolved_problems_in_mathematics#Hodge_conjecture"]
	if hodge.Title != "Hodge conjecture" || hodge.Fields[0] != model.FieldMath || hodge.License != model.LicenseCCBYSA {
		t.Errorf("hodge: %+v", hodge)
	}
	if !strings.Contains(hodge.Attribution, "Wikipedia contributors") || !strings.Contains(hodge.Attribution, "oldid=1389144036") {
		t.Errorf("attribution: %s", hodge.Attribution)
	}
	if v, _ := hodge.Meta["wiki_pageviews_90d"].(float64); v < 1000 {
		t.Errorf("pageviews: %v", hodge.Meta["wiki_pageviews_90d"])
	}
	if strings.Join(hodge.Tags, ">") != "Millennium Prize Problems" {
		t.Errorf("tags: %v", hodge.Tags)
	}
	ct := m["wiki:List_of_unsolved_problems_in_mathematics#Casas-Alvero_conjecture"]
	if ct.Title != "Casas-Alvero conjecture" || strings.Contains(ct.Statement, "<math>") || !strings.Contains(ct.Statement, "$d$") {
		t.Errorf("casas-alvero: %+v", ct)
	}
	if strings.Join(ct.Tags, ">") != "Algebra" {
		t.Errorf("section path tags: %v", ct.Tags)
	}
	for _, r := range recs {
		if strings.Contains(r.Title, "Jacobian") || strings.Contains(r.Statement, "loophole-free") {
			t.Errorf("solved section included: %s", r.ID)
		}
		if strings.Contains(r.Statement, "<ref") || strings.Contains(r.Statement, "{{") || strings.Contains(r.Statement, "doi") {
			t.Errorf("markup left in %s: %s", r.ID, r.Statement)
		}
		for _, tg := range r.Tags {
			if strings.Contains(tg, "Biophysics") {
				t.Errorf("biophysics included: %s", r.ID)
			}
		}
	}
	bh := m["wiki:List_of_unsolved_problems_in_physics#Black_hole"]
	if bh.Title != "Black holes, black hole information paradox, and black hole radiation" || bh.Fields[0] != model.FieldPhysics {
		t.Errorf("black hole: %+v", bh)
	}
	if bh.Meta["wiki_pageviews_90d"] != 1234.0 {
		t.Errorf("black hole pageviews %v", bh.Meta["wiki_pageviews_90d"])
	}
	if sub := m["wiki:List_of_unsolved_problems_in_mathematics#Williamson_conjecture"]; sub.Meta["parent"] == nil {
		t.Errorf("sub-bullet parent: %+v", sub.Meta)
	}
}

func TestOPG(t *testing.T) {
	recs, last := ParseOPGCategory(string(fixture(t, "opg_graph.html")), "Graph Theory")
	if last != 4 || len(recs) != 6 {
		t.Fatalf("graph: last=%d n=%d", last, len(recs))
	}
	rc := recs[1]
	if rc.ID != "opg:reconstruction_conjecture" || rc.Title != "Reconstruction conjecture" || rc.Statement != "" ||
		rc.License != model.LicenseLinkOnly || rc.Meta["opg_importance"] != 4 || rc.SourceURL != opgBase+"/op/reconstruction_conjecture" {
		t.Errorf("row: %+v", rc)
	}
	recs, last = ParseOPGCategory(string(fixture(t, "opg_algebra.html")), "Algebra")
	if last != 5 {
		t.Errorf("algebra last page %d", last)
	}
	var titles []string
	for _, r := range recs {
		titles = append(titles, r.Title)
	}
	got := strings.Join(titles, "|")
	if strings.Contains(strings.ToLower(got), "cheat") || strings.Contains(got, "Hello") || !strings.Contains(got, "Finite Lattice Representation Problem") {
		t.Errorf("spam filter: %s", got)
	}
	if len(recs) != 6 {
		t.Errorf("want the 6 real algebra problems, got %d: %s", len(recs), got)
	}
}

func TestOPGFetchMergesCategories(t *testing.T) {
	page := fixture(t, "opg_graph.html")
	routes := map[string][]byte{}
	for _, c := range OPGCategories {
		routes["/category/"+c[0]+"?"] = []byte(`<html></html>`)
	}
	routes["/category/graph_theory?"] = page
	routes["/category/combinatorics?"] = page
	env, base := testEnv(t, routes)
	s := NewOPG(env)
	s.base = base
	recs, err := s.Fetch(context.Background())
	var pe *PartialError
	if err == nil || !errors.As(err, &pe) {
		t.Fatalf("pages 1-4 are missing: want partial error, got %v", err)
	}
	if len(recs) != 6 || len(recs[0].Tags) != 2 {
		t.Fatalf("merged by slug: %d %+v", len(recs), recs[0].Tags)
	}
}
