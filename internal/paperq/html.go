package paperq

import (
	"context"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// FullText is the part of a paper's arXiv HTML rendering that states open questions.
type FullText struct {
	Sections []Section     // matching sections, best first, text capped
	License  model.License // from the page's "License:" line ("" if absent)
	Raw      string        // the license text as printed
}

// Section is one matching section.
type Section struct {
	Title string
	Text  string
}

// HTMLBase is where arXiv serves HTML renderings (robots.txt: Allow /html, Crawl-delay 15).
var HTMLBase = "https://arxiv.org/html/"

// ErrNoHTML means arXiv has no HTML rendering of the paper (404) – the abstract is used.
var ErrNoHTML = errors.New("no arXiv HTML rendering")

// FetchFullText downloads arxiv.org/html/<id> through the polite client and extracts the
// limitations / future work / open questions / outlook / discussion / conclusion sections.
func FetchFullText(ctx context.Context, c *httpx.Client, arxivID string, maxChars int) (FullText, error) {
	resp, err := c.Get(ctx, HTMLBase+arxivID, httpx.WithHeader("Accept", "text/html"))
	if err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Code == 404 {
			return FullText{}, ErrNoHTML
		}
		return FullText{}, err
	}
	ft := ParseHTML(string(resp.Body), maxChars)
	if len(ft.Sections) == 0 && ft.License == "" {
		return ft, fmt.Errorf("%s: no sections found", arxivID)
	}
	return ft, nil
}

var (
	reSection   = regexp.MustCompile(`(?is)<section\b[^>]*class="[^"]*ltx_(?:section|subsection|appendix|paragraph)[^"]*"[^>]*>`)
	reHeading   = regexp.MustCompile(`(?is)<h[2-6]\b[^>]*class="[^"]*ltx_title[^"]*"[^>]*>(.*?)</h[2-6]>`)
	reMath      = regexp.MustCompile(`(?is)<math\b[^>]*?alttext="([^"]*)"[^>]*>.*?</math>`)
	reDrop      = regexp.MustCompile(`(?is)<(script|style|figure|table|nav|footer|header|cite)\b.*?</(script|style|figure|table|nav|footer|header|cite)>`)
	reTag       = regexp.MustCompile(`(?s)<[^>]+>`)
	reSpace     = regexp.MustCompile(`\s+`)
	reSecNumber = regexp.MustCompile(`^[0-9A-Z]+(\.[0-9]+)*\s+`)
	reLicense   = regexp.MustCompile(`(?is)License:\s*(.{3,120}?)\s*(?:<|arXiv:)`)
)

// section title priorities: lower is better; titles that match none are skipped.
var sectionKinds = []struct {
	re   *regexp.Regexp
	prio int
}{
	{regexp.MustCompile(`(?i)\bopen (problems?|questions?|challenges?|directions?)\b|\bunsolved\b|\bconjectures?\b`), 0},
	{regexp.MustCompile(`(?i)\blimitations?\b|\bfuture (work|research|directions?)\b|\boutlook\b|\bperspectives?\b`), 1},
	{regexp.MustCompile(`(?i)\bdiscussion\b|\bconclusions?\b|\bconcluding\b|\bsummary\b|\bbroader impact\b|\bremarks\b`), 2},
}

// ParseHTML extracts the matching sections and the license from an arXiv (LaTeXML) HTML page.
func ParseHTML(page string, maxChars int) FullText {
	if maxChars <= 0 {
		maxChars = 6000
	}
	var ft FullText
	if m := reLicense.FindStringSubmatch(page); m != nil {
		ft.Raw = strings.TrimSpace(textOf(m[1]))
		ft.License = MapLicense(ft.Raw)
	}
	locs := reSection.FindAllStringIndex(page, -1)
	type cand struct {
		prio  int
		order int
		sec   Section
	}
	var cands []cand
	for i, loc := range locs {
		end := len(page)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		body := page[loc[1]:end]
		h := reHeading.FindStringSubmatchIndex(body)
		if h == nil {
			continue
		}
		title := strings.TrimSpace(reSecNumber.ReplaceAllString(textOf(body[h[2]:h[3]]), ""))
		prio := -1
		for _, k := range sectionKinds {
			if k.re.MatchString(title) {
				prio = k.prio
				break
			}
		}
		if prio < 0 {
			continue
		}
		text := textOf(body[h[1]:])
		if len(text) < 80 {
			continue
		}
		cands = append(cands, cand{prio, i, Section{Title: title, Text: text}})
	}
	// best kinds first, document order within a kind
	for p := 0; p <= 2; p++ {
		for _, c := range cands {
			if c.prio != p {
				continue
			}
			rest := maxChars - totalLen(ft.Sections)
			if rest < 200 {
				return ft
			}
			s := c.sec
			if len(s.Text) > rest {
				s.Text = cutAtSentence(s.Text, rest)
			}
			ft.Sections = append(ft.Sections, s)
		}
	}
	return ft
}

func totalLen(ss []Section) int {
	n := 0
	for _, s := range ss {
		n += len(s.Title) + len(s.Text)
	}
	return n
}

func cutAtSentence(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	if i := strings.LastIndex(s, ". "); i > n/2 {
		return s[:i+1]
	}
	return s + "…"
}

// textOf turns an HTML fragment into plain text (math as its TeX alt text).
func textOf(frag string) string {
	frag = reDrop.ReplaceAllString(frag, " ")
	frag = reMath.ReplaceAllStringFunc(frag, func(m string) string {
		sm := reMath.FindStringSubmatch(m)
		return " $" + html.UnescapeString(sm[1]) + "$ "
	})
	frag = reTag.ReplaceAllString(frag, " ")
	frag = html.UnescapeString(frag)
	return strings.TrimSpace(reSpace.ReplaceAllString(frag, " "))
}

// MapLicense maps arXiv's printed license to a license id.
func MapLicense(raw string) model.License {
	l := strings.ToLower(raw)
	switch {
	case strings.Contains(l, "non-exclusive") || strings.Contains(l, "nonexclusive"):
		return model.LicenseArxivNonExcl
	case strings.Contains(l, "cc0") || strings.Contains(l, "public domain"):
		return model.LicenseCC0
	case strings.Contains(l, "by-nc-sa") || strings.Contains(l, "by nc sa"):
		return "CC-BY-NC-SA-4.0"
	case strings.Contains(l, "by-nc-nd") || strings.Contains(l, "by nc nd"):
		return "CC-BY-NC-ND-4.0"
	case strings.Contains(l, "by-nc") || strings.Contains(l, "by nc"):
		return "CC-BY-NC-4.0"
	case strings.Contains(l, "by-sa") || strings.Contains(l, "by sa"):
		return model.LicenseCCBYSA
	case strings.Contains(l, "cc by") || strings.Contains(l, "cc-by") || strings.Contains(l, "creative commons attribution"):
		return model.LicenseCCBY
	}
	return model.LicenseUnknown
}
