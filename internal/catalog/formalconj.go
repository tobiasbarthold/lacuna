package catalog

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

const (
	fcRepo    = "https://github.com/google-deepmind/formal-conjectures"
	fcTarball = "https://codeload.github.com/google-deepmind/formal-conjectures/tar.gz/refs/heads/main"
	fcAttrib  = "google-deepmind/formal-conjectures (Copyright 2025 The Formal Conjectures Authors), Apache-2.0"
)

// FormalConjectures reads google-deepmind/formal-conjectures from one cached repo
// tarball and extracts every `@[category research open|solved]` statement from the
// .lean sources with a small regex parser (no Lean toolchain).
type FormalConjectures struct {
	env Env
	url string
}

// NewFormalConjectures returns the formal-conjectures source.
func NewFormalConjectures(env Env) *FormalConjectures {
	return &FormalConjectures{env: env, url: fcTarball}
}

func (s *FormalConjectures) Name() string   { return "formal-conjectures" }
func (s *FormalConjectures) Snapshot() bool { return true }

// Fetch downloads the tarball (one request, cached 20 h) and parses it.
func (s *FormalConjectures) Fetch(ctx context.Context) ([]model.Problem, error) {
	resp, err := s.env.HTTP.Get(ctx, s.url, httpx.WithTTL(20*time.Hour))
	if err != nil {
		return nil, err
	}
	recs, err := ParseFormalConjecturesTarball(bytes.NewReader(resp.Body))
	if err != nil {
		return recs, err
	}
	if len(recs) == 0 {
		return nil, errors.New("formal-conjectures: no research statements found in tarball")
	}
	return recs, nil
}

// ParseFormalConjecturesTarball parses a gzipped tarball of the repository.
func ParseFormalConjecturesTarball(r io.Reader) ([]model.Problem, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("formal-conjectures tarball: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	commit := "main"
	var out []model.Problem
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, fmt.Errorf("formal-conjectures tarball: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			if c := h.PAXRecords["comment"]; len(c) == 40 {
				commit = c // git archive stores the commit id here
			}
			continue
		}
		if h.Typeflag != tar.TypeReg || !strings.HasSuffix(h.Name, ".lean") {
			continue
		}
		// strip the top-level "<repo>-<ref>/" directory
		rel := h.Name
		if i := strings.IndexByte(rel, '/'); i >= 0 {
			rel = rel[i+1:]
		}
		if !strings.HasPrefix(rel, "FormalConjectures/") {
			continue // Util, ForMathlib, Test: no problems
		}
		if h.Size > 4<<20 {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return out, err
		}
		out = append(out, ParseLeanFile(rel, string(b), commit)...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return dedupeRecords(out), nil
}

var (
	reLeanHeading  = regexp.MustCompile(`(?m)^#\s+(.+?)\s*$`)
	reURL          = regexp.MustCompile(`https?://[^\s)\]>]+`)
	reNamespace    = regexp.MustCompile(`^\s*namespace\s+(\S+)`)
	reSection      = regexp.MustCompile(`^\s*(?:@\[[^\]]*\]\s*)?(?:public\s+|private\s+|noncomputable\s+)*section\b\s*(\S*)`)
	reEnd          = regexp.MustCompile(`^\s*end\b\s*(\S*)`)
	reDecl         = regexp.MustCompile(`^\s*(?:(?:private|protected|noncomputable|nonrec|public)\s+)*(?:theorem|lemma|def|abbrev|instance|opaque|axiom)\s+([^\s:({\[]+)`)
	reCategory     = regexp.MustCompile(`category\s+research\s+(open|solved)`)
	reAMS          = regexp.MustCompile(`\bAMS((?:\s+\d+)+)`)
	reFormalProof  = regexp.MustCompile(`formal_proof\s+using\s+\S+\s+at\s+"([^"]+)"`)
	reBoldTitle    = regexp.MustCompile(`^\*\*(.+?)\*\*`)
	reMarkdownLink = regexp.MustCompile(`\[([^\]]*)\]\(([^)]*)\)`)
	reWikiURL      = regexp.MustCompile(`^https?://en\.wikipedia\.org/wiki/([^#?]+)`)
)

type scope struct {
	ns   bool
	name string
}

// ParseLeanFile extracts research statements from one formal-conjectures .lean file.
// rel is the repo-relative path, commit the git ref used for source links.
func ParseLeanFile(rel, src, commit string) []model.Problem {
	lines := strings.Split(src, "\n")
	heading, refs := leanFileDoc(src)
	folder := ""
	if parts := strings.Split(rel, "/"); len(parts) > 2 {
		folder = parts[1]
	}
	var (
		stack []scope
		doc   string
		out   []model.Problem
	)
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trim := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trim, "/--"):
			// docstring: read until "-/"
			var b strings.Builder
			j := i
			for ; j < len(lines); j++ {
				b.WriteString(lines[j])
				b.WriteByte('\n')
				if strings.Contains(strings.TrimPrefix(strings.TrimSpace(lines[j]), "/--"), "-/") {
					break
				}
			}
			d := b.String()
			d = strings.TrimSpace(d)
			d = strings.TrimPrefix(d, "/--")
			if k := strings.LastIndex(d, "-/"); k >= 0 {
				d = d[:k]
			}
			doc = strings.TrimSpace(d)
			i = j
			continue
		case strings.HasPrefix(trim, "/-"):
			// block comment / module doc: skip to its end
			if !strings.Contains(trim[2:], "-/") {
				for j := i + 1; j < len(lines); j++ {
					if strings.Contains(lines[j], "-/") {
						i = j
						break
					}
				}
			}
			continue
		case trim == "" || strings.HasPrefix(trim, "--") || strings.HasPrefix(trim, "set_option") || strings.HasPrefix(trim, "open "):
			continue
		}
		if m := reNamespace.FindStringSubmatch(line); m != nil {
			stack = append(stack, scope{ns: true, name: m[1]})
			doc = ""
			continue
		}
		if m := reEnd.FindStringSubmatch(line); m != nil && !strings.HasPrefix(trim, "end_") {
			name := m[1]
			for len(stack) > 0 {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if name == "" || top.name == name || strings.HasSuffix(top.name, "."+name) || strings.HasSuffix(name, top.name) {
					break
				}
			}
			doc = ""
			continue
		}
		if strings.HasPrefix(trim, "@[") {
			// attribute block, possibly spanning lines
			attr, rest, j := readAttribute(lines, i)
			i = j
			declLine := strings.TrimSpace(rest)
			for declLine == "" && i+1 < len(lines) {
				i++
				declLine = strings.TrimSpace(lines[i])
				if strings.HasPrefix(declLine, "--") {
					declLine = ""
				}
			}
			if sec := reSection.FindStringSubmatch(declLine); sec != nil && !reDecl.MatchString(declLine) {
				stack = append(stack, scope{name: sec[1]})
				doc = ""
				continue
			}
			dm := reDecl.FindStringSubmatch(declLine)
			cm := reCategory.FindStringSubmatch(attr)
			if dm != nil && cm != nil {
				out = append(out, leanRecord(rel, commit, folder, heading, refs, stack, dm[1], doc, attr, cm[1], i+1, len(out)))
			}
			doc = ""
			continue
		}
		if sec := reSection.FindStringSubmatch(line); sec != nil {
			stack = append(stack, scope{name: sec[1]})
			continue
		}
		doc = "" // any other code line separates a docstring from a later declaration
	}
	// The file's Wikipedia references identify its main statement: the first open one that
	// is not a variant/part, else the first open one.
	if w := wikipediaRefs(refs); len(w) > 0 {
		best := -1
		for k, p := range out {
			if p.Status != model.StatusOpen {
				continue
			}
			main := !strings.Contains(p.LeanName, ".variants.") && !strings.Contains(p.LeanName, ".parts.")
			if best < 0 || main && (strings.Contains(out[best].LeanName, ".variants.") || strings.Contains(out[best].LeanName, ".parts.")) {
				best = k
			}
		}
		if best >= 0 {
			out[best].SetMeta("wikipedia", w)
		}
	}
	return out
}

// readAttribute returns the text of the @[...] block starting at line i, the rest of
// the line after the closing bracket, and the index of the line where it closed.
func readAttribute(lines []string, i int) (attr, rest string, end int) {
	depth := 0
	var b strings.Builder
	for j := i; j < len(lines); j++ {
		l := lines[j]
		start := 0
		if j == i {
			start = strings.Index(l, "@[")
		}
		inStr := false
		for k := start; k < len(l); k++ {
			c := l[k]
			if c == '"' {
				inStr = !inStr
			}
			if inStr {
				continue
			}
			switch c {
			case '[':
				depth++
			case ']':
				depth--
				if depth == 0 {
					b.WriteString(l[start:k])
					return b.String(), l[k+1:], j
				}
			}
		}
		b.WriteString(l[start:])
		b.WriteByte(' ')
	}
	return b.String(), "", len(lines) - 1
}

// leanFileDoc returns the "# Heading" and the reference URLs of the module doc (/-! ... -/).
func leanFileDoc(src string) (heading string, refs []string) {
	i := strings.Index(src, "/-!")
	if i < 0 {
		return "", nil
	}
	j := strings.Index(src[i:], "-/")
	if j < 0 {
		return "", nil
	}
	doc := src[i+3 : i+j]
	if m := reLeanHeading.FindStringSubmatch(doc); m != nil {
		heading = cleanMarkdown(m[1])
	}
	seen := map[string]bool{}
	for _, u := range reURL.FindAllString(doc, -1) {
		u = strings.TrimRight(u, ".,;")
		if !seen[u] {
			seen[u] = true
			refs = append(refs, u)
		}
	}
	return heading, refs
}

func wikipediaRefs(refs []string) []string {
	var out []string
	for _, u := range refs {
		if reWikiURL.MatchString(u) {
			out = append(out, u)
		}
	}
	return out
}

// cleanMarkdown drops markdown emphasis and turns links into their text.
func cleanMarkdown(s string) string {
	s = reMarkdownLink.ReplaceAllString(s, "$1")
	s = strings.NewReplacer("**", "", "__", "", "`", "").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func leanRecord(rel, commit, folder, heading string, refs []string, stack []scope, name, doc, attr, cat string, line, nth int) model.Problem {
	full := name
	if strings.HasPrefix(full, "_root_.") {
		full = strings.TrimPrefix(full, "_root_.")
	} else {
		var ns []string
		for _, s := range stack {
			if s.ns && s.name != "" {
				ns = append(ns, s.name)
			}
		}
		if len(ns) > 0 {
			full = strings.Join(ns, ".") + "." + full
		}
	}
	stmt := strings.Join(strings.Fields(doc), " ")
	title := ""
	if m := reBoldTitle.FindStringSubmatch(stmt); m != nil {
		title = strings.TrimSuffix(cleanMarkdown(m[1]), ".")
	}
	if title == "" {
		title = heading
		if title == "" {
			title = strings.TrimSuffix(path.Base(rel), ".lean")
		}
		if nth > 0 || strings.Contains(name, ".") {
			// variants and further statements of the same file get the declaration's tail
			short := name
			for _, mark := range []string{".variants.", ".parts."} {
				if k := strings.Index(name, mark); k >= 0 {
					short = name[k+1:]
					break
				}
			}
			title += " (" + short + ")"
		}
	}
	var codes []int
	if m := reAMS.FindStringSubmatch(attr); m != nil {
		for _, f := range strings.Fields(m[1]) {
			if n, err := strconv.Atoi(f); err == nil {
				codes = append(codes, n)
			}
		}
	}
	fs, bioOnly := fieldsFromAMS(codes)
	if len(codes) == 0 {
		fs = []model.Field{model.FieldMath}
	}
	p := model.Problem{
		ID:          "fc:" + full,
		Title:       title,
		Statement:   cleanMarkdown(stmt),
		Source:      "formal-conjectures",
		SourceURL:   fmt.Sprintf("%s/blob/%s/%s#L%d", fcRepo, commit, rel, line),
		License:     model.LicenseApache2,
		Attribution: fcAttrib,
		LeanName:    full,
		Status:      model.StatusOpen,
	}
	if cat == "solved" {
		p.Status = model.StatusSolved
	}
	if !bioOnly {
		p.Fields = withAI(fs, title, stmt)
	}
	for _, c := range codes {
		p.Tags = append(p.Tags, fmt.Sprintf("MSC %02d", c))
	}
	if folder != "" {
		p.Tags = append(p.Tags, folder)
	}
	p.SetMeta("fc_file", rel)
	p.SetMeta("fc_category", "research "+cat)
	if len(refs) > 0 {
		p.SetMeta("references", refs)
	}
	if strings.Contains(attr, "question") {
		p.SetMeta("question", true)
	}
	if m := reFormalProof.FindStringSubmatch(attr); m != nil {
		p.SetMeta("formal_proof", m[1])
	}
	if n, ok := erdosNumberOfLean(full); ok {
		p.SetMeta("erdos", n)
	}
	return p
}
