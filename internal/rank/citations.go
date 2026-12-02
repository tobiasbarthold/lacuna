package rank

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// SignalCitations is the problem signal with the OpenAlex citation count of the problem's
// stating literature (max over its works).
const SignalCitations = "openalex_citations"

var (
	reArxivRef = regexp.MustCompile(`(?i)^https?://(?:www\.|export\.)?arxiv\.org/(?:abs|pdf)/(\d{4}\.\d{4,5})(?:v\d+)?(?:\.pdf)?/?$`)
	reDOIRef   = regexp.MustCompile(`(?i)^https?://(?:dx\.)?doi\.org/(10\.\d{4,9}/\S+)$`)
	reLtsArxiv = regexp.MustCompile(`^lts:arxiv-(\d{4}\.\d{4,5})$`)
	reArxivID  = regexp.MustCompile(`arxiv\.org/(?:abs|pdf)/(\d{4}\.\d{4,5})`)
)

// StatingWorks returns the works that state or discuss a catalog problem, as OpenAlex DOI keys
// (lowercase; arXiv papers by their DataCite DOI 10.48550/arxiv.<id>): the arXiv paper of a
// lefttosolve "arXiv abstracts" entry (lts:arxiv-<id>), and arXiv / DOI links among the
// references of formal-conjectures and Erdős problems.
func StatingWorks(id string, meta map[string]any) []string {
	var out []string
	add := func(k string) {
		k = strings.ToLower(strings.TrimSpace(k))
		for _, o := range out {
			if o == k {
				return
			}
		}
		out = append(out, k)
	}
	if m := reLtsArxiv.FindStringSubmatch(id); m != nil {
		add("10.48550/arxiv." + m[1])
	}
	refs, _ := meta["references"].([]any)
	for _, r := range refs {
		s, _ := r.(string)
		s = strings.TrimSpace(s)
		if m := reArxivRef.FindStringSubmatch(s); m != nil {
			add("10.48550/arxiv." + m[1])
		} else if u, err := url.PathUnescape(s); err == nil {
			if m := reDOIRef.FindStringSubmatch(u); m != nil {
				add(strings.TrimRight(m[1], ".,;)"))
			}
		}
	}
	sort.Strings(out)
	return out
}

// Citations fetches OpenAlex citation counts (keyless; one request per 100 works).
type Citations struct {
	HTTP  *httpx.Client
	Base  string // default https://api.openalex.org/works
	Batch int    // DOIs per request (default 100)
	// MaxAge: stored counts younger than this are reused (default 7 days; citations move slowly).
	MaxAge time.Duration
	// MaxRequests caps the requests of one run (0 = 200): the keyless budget is ~1000/day per IP.
	MaxRequests int
}

// DefaultOpenAlexWorks is the OpenAlex works endpoint.
const DefaultOpenAlexWorks = "https://api.openalex.org/works"

// Fetch returns cited_by_count per DOI key. OpenAlex resolves an arXiv DataCite DOI also when
// the work is merged with its journal version (then the response carries the journal DOI and
// the arXiv id only in its locations).
func (c *Citations) Fetch(ctx context.Context, keys []string) (map[string]float64, int, error) {
	base, batch, maxReq := c.Base, c.Batch, c.MaxRequests
	if base == "" {
		base = DefaultOpenAlexWorks
	}
	if batch <= 0 {
		batch = 100
	}
	if maxReq <= 0 {
		maxReq = 200
	}
	out := map[string]float64{}
	reqs := 0
	var errs []string
	for i := 0; i < len(keys); i += batch {
		if reqs >= maxReq {
			errs = append(errs, fmt.Sprintf("request cap %d reached, %d works left for the next run", maxReq, len(keys)-i))
			break
		}
		part := keys[i:min(i+batch, len(keys))]
		want := map[string]bool{}
		for _, k := range part {
			want[k] = true
		}
		q := url.Values{"filter": {"doi:" + strings.Join(part, "|")}, "per-page": {"200"},
			"select": {"doi,cited_by_count,locations"}}
		reqs++
		resp, err := c.HTTP.Get(ctx, base+"?"+q.Encode(), httpx.WithTTL(20*time.Hour))
		if err != nil {
			errs = append(errs, err.Error())
			if ctx.Err() != nil || len(errs) > 3 {
				break
			}
			continue
		}
		var r struct {
			Results []struct {
				DOI       string  `json:"doi"`
				Cited     float64 `json:"cited_by_count"`
				Locations []struct {
					Landing string `json:"landing_page_url"`
					PDF     string `json:"pdf_url"`
				} `json:"locations"`
			} `json:"results"`
		}
		if err := json.Unmarshal(resp.Body, &r); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		for _, w := range r.Results {
			cand := []string{strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(w.DOI, "https://doi.org/"), "http://doi.org/"))}
			for _, l := range w.Locations {
				for _, u := range []string{l.Landing, l.PDF} {
					if m := reArxivID.FindStringSubmatch(u); m != nil {
						cand = append(cand, "10.48550/arxiv."+m[1])
					}
				}
			}
			for _, k := range cand {
				if want[k] && w.Cited >= out[k] {
					out[k] = w.Cited
				}
			}
		}
	}
	if len(errs) > 0 {
		return out, reqs, fmt.Errorf("openalex: %s", strings.Join(errs, "; "))
	}
	return out, reqs, nil
}

// fetchCitations refreshes the stored OpenAlex citation counts of problems whose stating works
// changed or whose count is older than MaxAge, and returns the problems' current counts.
func fetchCitations(ctx context.Context, st *store.Store, c *Citations, ps []problemRow, now time.Time, logf func(string, ...any)) (map[string]float64, error) {
	maxAge := c.MaxAge
	if maxAge <= 0 {
		maxAge = 7 * 24 * time.Hour
	}
	fresh := map[string]bool{}
	rows, err := st.DB.QueryContext(ctx, `SELECT item_id, MAX(observed_at) FROM signals WHERE name = ? GROUP BY item_id`, SignalCitations)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			rows.Close()
			return nil, err
		}
		fresh[id] = now.Unix()-at < int64(maxAge.Seconds())
	}
	rows.Close()
	works := map[string][]string{}
	var keys []string
	seen := map[string]bool{}
	for _, p := range ps {
		ws := StatingWorks(p.ID, p.Meta)
		if len(ws) == 0 || fresh[p.ID] {
			continue
		}
		works[p.ID] = ws
		for _, k := range ws {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		got, reqs, ferr := c.Fetch(ctx, keys)
		logf("rank: openalex citations: %d works of %d problems, %d found, %d requests", len(keys), len(works), len(got), reqs)
		err := inTx(ctx, st, func(tx *sql.Tx) error {
			ids := make([]string, 0, len(works))
			for id := range works {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				best, ok := 0.0, false
				for _, k := range works[id] {
					if v, has := got[k]; has {
						best, ok = max(best, v), true
					}
				}
				if !ok {
					continue // not resolvable (or not fetched this run): keep any older value
				}
				if err := store.SaveProblemSignals(ctx, tx, id, map[string]float64{SignalCitations: best}, now); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if ferr != nil {
			logf("rank: openalex: %v", ferr)
		}
	}
	return latestProblemSignals(ctx, st, SignalCitations)
}
