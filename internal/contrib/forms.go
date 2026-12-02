// Package contrib handles community contributions made through GitHub issues: the issue
// forms (.github/ISSUE_TEMPLATE), parsing and validation of submitted issues, dedupe
// against the catalog and earlier contributions, the JSON files the bot commits to
// contrib/, importing them into the pipeline database, votes from issue reactions, and
// the app side: GitHub login via the OAuth device flow and opening issues / reactions.
package contrib

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Kind is a contribution type (one issue form each).
type Kind string

// Contribution kinds.
const (
	KindProblem    Kind = "new-problem"
	KindLink       Kind = "paper-link"
	KindCorrection Kind = "correction"
	KindVote       Kind = "vote"
)

// Kinds lists all kinds.
var Kinds = []Kind{KindProblem, KindLink, KindCorrection, KindVote}

// Dir is the contrib/ subdirectory of a kind.
func (k Kind) Dir() string {
	switch k {
	case KindProblem:
		return "problems"
	case KindLink:
		return "links"
	case KindCorrection:
		return "corrections"
	case KindVote:
		return "votes"
	}
	return ""
}

// Template is the issue form file name of a kind (.github/ISSUE_TEMPLATE/<name>).
func (k Kind) Template() string { return string(k) + ".yml" }

// TitlePrefix is the default issue title prefix of a kind's form.
func (k Kind) TitlePrefix() string {
	switch k {
	case KindProblem:
		return "[Problem] "
	case KindLink:
		return "[Link] "
	case KindCorrection:
		return "[Correction] "
	case KindVote:
		return "[Vote] "
	}
	return ""
}

// Labels shared by all contributions and set by the bot.
const (
	LabelContribution = "contribution"
	LabelAccepted     = "accepted"
	LabelNeedsFix     = "needs-fix"
	LabelDuplicate    = "duplicate"
	LabelTest         = "test"
)

// Field is one input of an issue form: Label is the heading GitHub renders into the issue
// body ("### <Label>"), ID the form field id (also usable as a ?<id>= query parameter).
type Field struct {
	ID, Label string
}

// Form field definitions; the YAML forms in .github/ISSUE_TEMPLATE use the same ids and
// labels (TestTemplatesMatchForms keeps them in sync).
var (
	ProblemFields = []Field{
		{"title", "Problem title"},
		{"statement", "Statement"},
		{"field", "Field"},
		{"status", "Status"},
		{"source", "Source"},
		{"tags", "Tags"},
		{"prize", "Prize"},
		{"notes", "Notes"},
		{"license", "License"},
	}
	LinkFields = []Field{
		{"paper", "Paper"},
		{"paper_title", "Paper title"},
		{"problem", "Problem"},
		{"relation", "Relation"},
		{"evidence", "Evidence"},
		{"license", "License"},
	}
	CorrectionFields = []Field{
		{"problem", "Problem"},
		{"field", "What is wrong"},
		{"value", "Correct value"},
		{"evidence", "Evidence"},
		{"license", "License"},
	}
	VoteFields = []Field{
		{"target", "Target"},
	}
)

// FieldsOf returns the form fields of kind k.
func FieldsOf(k Kind) []Field {
	switch k {
	case KindProblem:
		return ProblemFields
	case KindLink:
		return LinkFields
	case KindCorrection:
		return CorrectionFields
	case KindVote:
		return VoteFields
	}
	return nil
}

// Allowed values of dropdowns.
var (
	FieldValues      = []string{"ai", "math", "physics"}
	StatusValues     = []string{"open", "partial", "solved", "unknown"}
	RelationValues   = []string{"addresses", "mentions"}
	CorrectableField = []string{"title", "statement", "status", "prize", "source_url", "fields", "tags"}
)

// marker is a hidden line the app puts into issues it opens through the API (labels of
// non-collaborators are dropped by GitHub, so the kind travels in the body).
const markerPrefix = "<!-- lacuna:form="

var reMarker = regexp.MustCompile(`<!-- lacuna:form=([a-z-]+) -->`)

// Marker returns the hidden kind marker line for API-created issues.
func Marker(k Kind) string { return markerPrefix + string(k) + " -->" }

// DetectKind finds the contribution kind of an issue from its labels, body marker or
// title prefix; ok is false for ordinary issues.
func DetectKind(title, body string, labels []string) (Kind, bool) {
	for _, l := range labels {
		for _, k := range Kinds {
			if l == string(k) {
				return k, true
			}
		}
	}
	if m := reMarker.FindStringSubmatch(body); m != nil {
		for _, k := range Kinds {
			if m[1] == string(k) {
				return k, true
			}
		}
	}
	for _, k := range Kinds {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(title)), strings.ToLower(strings.TrimSpace(k.TitlePrefix()))) {
			return k, true
		}
	}
	return "", false
}

var reHeading = regexp.MustCompile(`(?m)^###[ \t]+(.+?)[ \t]*$`)

// ParseBody splits an issue-form body into label → value ("### Label" sections). GitHub's
// "_No response_" placeholder becomes "". Checkbox groups keep their "- [x] ..." lines.
func ParseBody(body string) map[string]string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	out := map[string]string{}
	locs := reHeading.FindAllStringSubmatchIndex(body, -1)
	for i, loc := range locs {
		label := strings.TrimSpace(body[loc[2]:loc[3]])
		end := len(body)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		v := strings.TrimSpace(body[loc[1]:end])
		v = strings.TrimSpace(reMarker.ReplaceAllString(v, ""))
		if v == "_No response_" || v == "None" {
			v = ""
		}
		out[label] = v
	}
	return out
}

// Values maps form field ids to the parsed values of an issue body of kind k.
func Values(k Kind, body string) map[string]string {
	parsed := ParseBody(body)
	out := map[string]string{}
	for _, f := range FieldsOf(k) {
		out[f.ID] = parsed[f.Label]
	}
	return out
}

// RenderBody renders values (by field id) the way GitHub renders a submitted issue form,
// plus the hidden kind marker, so API-created issues parse exactly like web submissions.
func RenderBody(k Kind, values map[string]string) string {
	var b strings.Builder
	b.WriteString(Marker(k) + "\n\n")
	for _, f := range FieldsOf(k) {
		v := strings.TrimSpace(values[f.ID])
		if v == "" {
			v = "_No response_"
		}
		fmt.Fprintf(&b, "### %s\n\n%s\n\n", f.Label, v)
	}
	return strings.TrimSpace(b.String()) + "\n"
}

// NewIssueURL returns a github.com URL that opens kind k's issue form prefilled with
// values (by field id) – the no-login way to contribute from the UI.
func NewIssueURL(repo string, k Kind, title string, values map[string]string) string {
	q := url.Values{}
	q.Set("template", k.Template())
	if title != "" {
		q.Set("title", k.TitlePrefix()+title)
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if values[key] != "" {
			q.Set(key, values[key])
		}
	}
	return "https://github.com/" + repo + "/issues/new?" + q.Encode()
}

// checked reports whether a checkbox group value has its first box ticked.
func checked(v string) bool {
	v = strings.ToLower(v)
	return strings.Contains(v, "- [x]")
}

// splitList splits "a, b; c\nd" into trimmed, lower-cased, de-duplicated items.
func splitList(v string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		p = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), "- ")))
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func oneOf(v string, allowed []string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}
