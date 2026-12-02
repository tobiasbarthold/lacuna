package catalog

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

const opgBase = "https://www.openproblemgarden.org"

// OPGCategories are the Open Problem Garden subject indexes (slug -> subject name).
var OPGCategories = [][2]string{
	{"algebra", "Algebra"}, {"analysis", "Analysis"}, {"combinatorics", "Combinatorics"}, {"geometry", "Geometry"},
	{"graph_theory", "Graph Theory"}, {"group_theory", "Group Theory"}, {"logic", "Logic"},
	{"number_theory_0", "Number Theory"}, {"pdes", "PDEs"}, {"probability", "Probability"},
	{"theoretical_computer_science", "Theoretical Computer Science"}, {"topology", "Topology"}, {"unsorted", "Unsorted"},
}

// OPG lists Open Problem Garden problems link-only: no license is stated on the site, so
// only title, URL, subject and importance are stored (no statement text). It walks the
// category index pages, honouring the site's Crawl-Delay of 10 s.
type OPG struct {
	env      Env
	base     string
	maxPages int // per category
}

// NewOPG returns the Open Problem Garden source.
func NewOPG(env Env) *OPG { return &OPG{env: env, base: opgBase, maxPages: 20} }

func (s *OPG) Name() string   { return "openproblemgarden" }
func (s *OPG) Snapshot() bool { return true }

// Fetch walks every category index (page 0..last) and merges rows by problem slug.
func (s *OPG) Fetch(ctx context.Context) ([]model.Problem, error) {
	bySlug := map[string]*model.Problem{}
	var order []string
	var errs []error
	for _, c := range OPGCategories {
		for page := 0; page < s.maxPages; page++ {
			u := fmt.Sprintf("%s/category/%s", s.base, c[0])
			if page > 0 {
				u += "?page=" + strconv.Itoa(page)
			}
			resp, err := s.env.HTTP.Get(ctx, u, httpx.WithTTL(6*24*time.Hour))
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				errs = append(errs, err)
				break
			}
			rows, last := ParseOPGCategory(string(resp.Body), c[1])
			for _, r := range rows {
				if old, ok := bySlug[r.ID]; ok {
					old.Tags = appendUnique(old.Tags, r.Tags...)
					continue
				}
				r := r
				bySlug[r.ID] = &r
				order = append(order, r.ID)
			}
			if page >= last {
				break
			}
		}
	}
	out := make([]model.Problem, 0, len(order))
	for _, id := range order {
		out = append(out, *bySlug[id])
	}
	if len(errs) > 0 {
		if len(out) == 0 {
			return nil, errors.Join(errs...)
		}
		return out, &PartialError{Source: s.Name(), Errs: errs}
	}
	return out, nil
}

var (
	reOPGRow   = regexp.MustCompile(`(?s)<tr class="(?:odd|even)">(.*?)</tr>`)
	reOPGTitle = regexp.MustCompile(`href="/op/([^"?#]+)"[^>]*>([^<]*)</a>`)
	reOPGStars = regexp.MustCompile(`stars1-value">\s*([^<]*?)\s*<`)
	reOPGAuth  = regexp.MustCompile(`(?s)last-names-value">(.*?)</td>`)
	reOPGLast  = regexp.MustCompile(`\?page=(\d+)"[^>]*class="pager-last|class="pager-last[^"]*"[^>]*href="[^"]*\?page=(\d+)"`)
	reOPGPage  = regexp.MustCompile(`\?page=(\d+)"`)
	// SEO spam that has been posted as "problems" (game-currency generators etc.).
	reOPGSpam = regexp.MustCompile(`(?i)cheat|\bhacks?\b|v-?bucks|robux|\bapk\b|no human|no survey|verification|unlimited|` +
		`generator.*(free|working|20\d\d)|free.*(coins|gems|diamonds|spins|generator)|\bios\b|android|\b20[12]\d\b|` +
		`casino|viagra|\bloans?\b|betting|^\s*(hello|test)\s*$`)
)

var opgImportance = map[int]string{1: "Low", 2: "Medium", 3: "High", 4: "Outstanding"}

// ParseOPGCategory parses one category index page into link-only records and returns
// the last page index (0-based) from the pager.
func ParseOPGCategory(page, subject string) (recs []model.Problem, lastPage int) {
	for _, m := range reOPGLast.FindAllStringSubmatch(page, -1) {
		for _, g := range m[1:] {
			if n, err := strconv.Atoi(g); err == nil && n > lastPage {
				lastPage = n
			}
		}
	}
	if lastPage == 0 {
		for _, m := range reOPGPage.FindAllStringSubmatch(page, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil && n > lastPage {
				lastPage = n
			}
		}
	}
	for _, row := range reOPGRow.FindAllStringSubmatch(page, -1) {
		tm := reOPGTitle.FindStringSubmatch(row[1])
		if tm == nil {
			continue
		}
		slugID := tm[1]
		title := feed.CleanText(tm[2])
		if title == "" || isOPGSpam(slugID, title) {
			continue
		}
		p := model.Problem{
			ID:          "opg:" + slugID,
			Title:       title,
			Fields:      withAI([]model.Field{model.FieldMath}, title),
			Tags:        []string{subject},
			Status:      model.StatusOpen,
			Source:      "openproblemgarden",
			SourceURL:   opgBase + "/op/" + slugID,
			License:     model.LicenseLinkOnly,
			Attribution: "Open Problem Garden (openproblemgarden.org); no license stated, link only",
		}
		if sm := reOPGStars.FindStringSubmatch(row[1]); sm != nil {
			if n := utf8.RuneCountInString(sm[1]); n > 0 {
				p.SetMeta("opg_importance", n)
				if s, ok := opgImportance[n]; ok {
					p.Difficulty = "" // importance is not difficulty; kept in meta
					p.SetMeta("opg_importance_label", s)
				}
			}
		}
		if am := reOPGAuth.FindStringSubmatch(row[1]); am != nil {
			if a := feed.StripHTML(am[1]); a != "" {
				p.SetMeta("opg_authors", a)
			}
		}
		recs = append(recs, p)
	}
	return recs, lastPage
}

func isOPGSpam(slugID, title string) bool {
	return reOPGSpam.MatchString(title) || reOPGSpam.MatchString(strings.ReplaceAll(slugID, "_", " "))
}

func appendUnique(xs []string, add ...string) []string {
	for _, a := range add {
		found := false
		for _, x := range xs {
			if x == a {
				found = true
				break
			}
		}
		if !found {
			xs = append(xs, a)
		}
	}
	return xs
}
