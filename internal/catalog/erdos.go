package catalog

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

const erdosYAML = "https://raw.githubusercontent.com/teorth/erdosproblems/main/data/problems.yaml"

// Erdos reads teorth/erdosproblems data/problems.yaml (metadata only: status, prize,
// tags, OEIS links). Problem statements stay on erdosproblems.com (no license stated),
// so records link there and carry no statement text.
type Erdos struct {
	env Env
	url string
}

// NewErdos returns the erdosproblems source.
func NewErdos(env Env) *Erdos { return &Erdos{env: env, url: erdosYAML} }

func (s *Erdos) Name() string   { return "erdosproblems" }
func (s *Erdos) Snapshot() bool { return true }

// Fetch downloads problems.yaml (one request, cached 20 h) and parses it.
func (s *Erdos) Fetch(ctx context.Context) ([]model.Problem, error) {
	resp, err := s.env.HTTP.Get(ctx, s.url, httpx.WithTTL(20*time.Hour))
	if err != nil {
		return nil, err
	}
	recs := ParseErdosYAML(string(resp.Body))
	if len(recs) == 0 {
		return nil, errors.New("erdosproblems: no problems parsed")
	}
	return recs, nil
}

// erdosEntry is the subset of a problems.yaml record Lacuna uses.
type erdosEntry struct {
	number, prize, informal, status, formal, formalURL, comments string
	oeis, tags                                                   []string
	posts                                                        int
}

// ParseErdosYAML parses the regular YAML of teorth/erdosproblems without a YAML library:
// a top-level list of maps with scalar, flow-list and one-level nested map values
// (quoted scalars may wrap lines; block scalars ">-" are skipped).
func ParseErdosYAML(src string) []model.Problem {
	var entries []erdosEntry
	var cur *erdosEntry
	parent := ""
	lines := strings.Split(src, "\n")
	for i := 0; i < len(lines); i++ {
		raw := strings.TrimRight(lines[i], " \r")
		if strings.TrimSpace(raw) == "" || strings.HasPrefix(strings.TrimSpace(raw), "#") {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " "))
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "- ") && indent == 0 {
			entries = append(entries, erdosEntry{})
			cur = &entries[len(entries)-1]
			line = strings.TrimSpace(line[2:])
			indent = 2
			parent = ""
		}
		if cur == nil {
			continue
		}
		k := strings.Index(line, ":")
		if k < 0 {
			continue
		}
		key, val := strings.TrimSpace(line[:k]), strings.TrimSpace(line[k+1:])
		// quoted scalar continued on following lines
		if strings.HasPrefix(val, `"`) && !closedQuote(val) {
			for i+1 < len(lines) {
				i++
				val += " " + strings.TrimSpace(lines[i])
				if closedQuote(val) {
					break
				}
			}
		}
		if val == ">-" || val == ">" || val == "|" || val == "|-" {
			for i+1 < len(lines) {
				next := lines[i+1]
				ni := len(next) - len(strings.TrimLeft(next, " "))
				if strings.TrimSpace(next) != "" && ni <= indent {
					break
				}
				i++
			}
			continue
		}
		if indent <= 2 {
			parent = ""
			if val == "" {
				parent = key // nested map follows
				continue
			}
			switch key {
			case "number":
				cur.number = unquote(val)
			case "prize":
				cur.prize = unquote(val)
			case "oeis":
				cur.oeis = flowList(val)
			case "tags":
				cur.tags = flowList(val)
			case "comments":
				cur.comments = unquote(val)
			}
			continue
		}
		switch parent + "." + key {
		case "informal_status.state":
			cur.informal = unquote(val)
		case "status.state":
			cur.status = unquote(val)
		case "formal_status.state":
			cur.formal = unquote(val)
		case "formal_status.url":
			cur.formalURL = unquote(val)
		case "forum.posts":
			cur.posts, _ = strconv.Atoi(unquote(val))
		}
	}
	out := make([]model.Problem, 0, len(entries))
	for _, e := range entries {
		if p, ok := erdosRecord(e); ok {
			out = append(out, p)
		}
	}
	return dedupeRecords(out)
}

func closedQuote(v string) bool {
	if len(v) < 2 {
		return false
	}
	body := v[1:]
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '\\':
			i++
		case '"':
			return true
		}
	}
	return false
}

func unquote(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, `"`) {
		if s, err := strconv.Unquote(v); err == nil {
			return s
		}
		return strings.Trim(v, `"`)
	}
	if strings.HasPrefix(v, `'`) && strings.HasSuffix(v, `'`) && len(v) >= 2 {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

// flowList parses ["a", "b"] (quoted or plain items without commas inside quotes).
func flowList(v string) []string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		if v == "" {
			return nil
		}
		return []string{unquote(v)}
	}
	var out []string
	var cur strings.Builder
	inQ := false
	for _, r := range v[1 : len(v)-1] {
		switch {
		case r == '"':
			inQ = !inQ
			cur.WriteRune(r)
		case r == ',' && !inQ:
			if s := unquote(cur.String()); s != "" {
				out = append(out, s)
			}
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if s := unquote(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

// erdosStatus maps informal_status.state to a problem status.
func erdosStatus(s string) model.ProblemStatus {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "open", "falsifiable", "verifiable":
		return model.StatusOpen
	case "proved", "disproved", "solved", "independent":
		return model.StatusSolved
	case "not provable", "not disprovable", "decidable":
		return model.StatusPartial
	case "":
		return model.StatusUnknown
	}
	if strings.HasPrefix(s, "open") {
		return model.StatusOpen
	}
	if strings.HasPrefix(s, "proved") || strings.HasPrefix(s, "disproved") || strings.HasPrefix(s, "solved") {
		return model.StatusSolved
	}
	return model.StatusUnknown
}

func erdosRecord(e erdosEntry) (model.Problem, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(e.number))
	if err != nil || n <= 0 {
		return model.Problem{}, false
	}
	st := e.informal
	if st == "" {
		st = e.status
	}
	p := model.Problem{
		ID:          fmt.Sprintf("erdos:%d", n),
		Title:       fmt.Sprintf("Erdős Problem %d", n),
		Status:      erdosStatus(st),
		Source:      "erdosproblems",
		SourceURL:   fmt.Sprintf("https://www.erdosproblems.com/%d", n),
		License:     model.LicenseApache2,
		Attribution: "Metadata from teorth/erdosproblems (Apache-2.0); statement at erdosproblems.com (link only)",
		Tags:        append([]string{}, e.tags...),
	}
	p.Prize, p.PrizeUSD = parsePrize(e.prize)
	if e.comments != "" {
		p.Statement = "" // comments are short labels ("sunflower conjecture"), used as tags
		p.Tags = append(p.Tags, e.comments)
	}
	fs := []model.Field{model.FieldMath}
	p.Fields = withAI(fs, strings.Join(e.tags, " "))
	p.SetMeta("erdos", n)
	p.SetMeta("erdos_status", e.status)
	if e.formal != "" {
		p.SetMeta("formal_status", e.formal)
	}
	if e.formalURL != "" {
		p.SetMeta("formal_proof", e.formalURL)
	}
	var oeis []string
	for _, a := range e.oeis {
		if strings.HasPrefix(a, "A") && len(a) == 7 {
			oeis = append(oeis, "https://oeis.org/"+a)
		}
	}
	if len(oeis) > 0 {
		p.SetMeta("oeis", oeis)
	}
	if e.posts > 0 {
		p.SetMeta("forum_posts", e.posts)
	}
	return p, true
}
