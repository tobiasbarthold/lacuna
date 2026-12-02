package corpus

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

// DefaultOAI is arXiv's OAI-PMH endpoint (export.arxiv.org disallows robots; this host is the
// documented harvesting interface).
const DefaultOAI = "https://oaipmh.arxiv.org/oai"

// DefaultSets are the OAI sets that contain every category of Lacuna's arXiv RSS groups
// (cs.AI/LG/CL/CV/RO, stat.ML, math.*, math-ph and the physics archives). A record is listed in
// the set of each of its categories, so cross-lists are included.
var DefaultSets = []string{"cs", "math", "physics", "stat"}

// Record is one arXiv paper from OAI-PMH (arXivRaw format).
type Record struct {
	ID         string    // arXiv id without version
	V1         time.Time // date of version 1
	Categories []string  // primary first
	Title      string
	Abstract   string
	License    string
	Datestamp  string
}

// Harvester lists arXiv records by OAI datestamp.
type Harvester struct {
	HTTP *httpx.Client
	Base string // default DefaultOAI
	Sets []string
	Logf func(format string, args ...any)
}

type oaiResponse struct {
	Error *struct {
		Code string `xml:"code,attr"`
		Text string `xml:",chardata"`
	} `xml:"error"`
	Records []struct {
		Header struct {
			Status    string `xml:"status,attr"`
			Datestamp string `xml:"datestamp"`
		} `xml:"header"`
		Raw struct {
			ID       string `xml:"id"`
			Versions []struct {
				Version string `xml:"version,attr"`
				Date    string `xml:"date"`
			} `xml:"version"`
			Title      string `xml:"title"`
			Categories string `xml:"categories"`
			License    string `xml:"license"`
			Abstract   string `xml:"abstract"`
		} `xml:"metadata>arXivRaw"`
	} `xml:"ListRecords>record"`
	Token string `xml:"ListRecords>resumptionToken"`
}

// List calls fn for every record with a datestamp in [from, until] (dates, inclusive) in the
// harvester's sets. Records may repeat across sets; deleted records are skipped.
func (h *Harvester) List(ctx context.Context, from, until time.Time, fn func(Record) error) (pages int, err error) {
	base := h.Base
	if base == "" {
		base = DefaultOAI
	}
	sets := h.Sets
	if sets == nil {
		sets = DefaultSets
	}
	logf := h.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	for _, set := range sets {
		q := url.Values{"verb": {"ListRecords"}, "metadataPrefix": {"arXivRaw"}, "set": {set},
			"from": {from.UTC().Format("2006-01-02")}, "until": {until.UTC().Format("2006-01-02")}}
		n := 0
		for {
			resp, err := h.HTTP.Get(ctx, base+"?"+q.Encode(), httpx.NoCache())
			if err != nil {
				return pages, fmt.Errorf("oai %s: %w", set, err)
			}
			pages++
			var r oaiResponse
			if err := xml.Unmarshal(resp.Body, &r); err != nil {
				return pages, fmt.Errorf("oai %s: %w", set, err)
			}
			if r.Error != nil {
				if r.Error.Code == "noRecordsMatch" {
					break
				}
				return pages, fmt.Errorf("oai %s: %s: %s", set, r.Error.Code, strings.TrimSpace(r.Error.Text))
			}
			for _, x := range r.Records {
				if x.Header.Status == "deleted" || x.Raw.ID == "" {
					continue
				}
				rec := Record{ID: strings.TrimSpace(x.Raw.ID), Categories: strings.Fields(x.Raw.Categories),
					Title: strings.Join(strings.Fields(x.Raw.Title), " "), Abstract: strings.Join(strings.Fields(x.Raw.Abstract), " "),
					License: strings.TrimSpace(x.Raw.License), Datestamp: x.Header.Datestamp}
				for _, v := range x.Raw.Versions {
					if v.Version == "v1" {
						t, err := time.Parse(time.RFC1123, strings.TrimSpace(v.Date))
						if err == nil {
							rec.V1 = t.UTC()
						}
					}
				}
				if rec.V1.IsZero() {
					continue
				}
				n++
				if err := fn(rec); err != nil {
					return pages, err
				}
			}
			tok := strings.TrimSpace(r.Token)
			if tok == "" {
				break
			}
			q = url.Values{"verb": {"ListRecords"}, "resumptionToken": {tok}}
		}
		logf("corpus: oai set %s %s..%s: %d records", set, from.Format("2006-01-02"), until.Format("2006-01-02"), n)
	}
	return pages, nil
}
