package feed

import (
	"crypto/sha1"
	"encoding/hex"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

var (
	// New-style ids (0704.0001 … 2612.00059) and old-style (hep-th/9901001, math.AG/0101001).
	reArxivNew   = regexp.MustCompile(`(?i)(?:^|[^0-9.])(\d{4}\.\d{4,5})(?:v\d+)?(?:$|[^0-9])`)
	reArxivOld   = regexp.MustCompile(`(?i)(?:^|[^a-z-])([a-z-]+(?:\.[a-z]{2})?/\d{7})(?:v\d+)?`)
	reArxivPfx   = regexp.MustCompile(`(?i)^(?:arxiv:|oai:arxiv\.org:)`)
	reArxivClass = regexp.MustCompile(`\.[a-z]{2}/`)
)

// ArxivIDFromString extracts a version-less arXiv id from an "arXiv:…", "oai:arXiv.org:…"
// or bare id string. It does not look inside arbitrary text.
func ArxivIDFromString(s string) (string, bool) {
	s = strings.TrimSpace(reArxivPfx.ReplaceAllString(strings.TrimSpace(s), ""))
	if m := reArxivNew.FindStringSubmatch(s); m != nil && len(s) <= len(m[0])+2 {
		return m[1], true
	}
	if m := reArxivOld.FindStringSubmatch(s); m != nil && strings.HasPrefix(strings.ToLower(s), strings.ToLower(m[1])) {
		// "math.AG/0101001" -> "math/0101001": the subject class is not part of the id.
		return reArxivClass.ReplaceAllString(strings.ToLower(m[1]), "/"), true
	}
	return "", false
}

// arxivHosts are hosts whose /abs/<id>, /pdf/<id>, /html/<id> paths carry an arXiv id.
var arxivHosts = map[string]bool{
	"arxiv.org": true, "export.arxiv.org": true, "alphaxiv.org": true, "ar5iv.labs.arxiv.org": true,
	"ar5iv.org": true, "browse.arxiv.org": true,
}

// ArxivIDFromURL extracts an arXiv id from arxiv.org, alphaxiv, ar5iv and
// huggingface.co/papers URLs. Versions are stripped.
func ArxivIDFromURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	p := strings.TrimSuffix(u.Path, ".pdf")
	switch {
	case arxivHosts[host]:
		for _, pre := range []string{"/abs/", "/pdf/", "/html/", "/overview/", "/format/"} {
			if strings.HasPrefix(p, pre) {
				return ArxivIDFromString(strings.Trim(strings.TrimPrefix(p, pre), "/"))
			}
		}
	case host == "huggingface.co" && strings.HasPrefix(p, "/papers/"):
		return ArxivIDFromString(strings.Trim(strings.TrimPrefix(p, "/papers/"), "/"))
	}
	return "", false
}

// GitHubRepoFromURL returns "owner/repo" (lower-cased) for github.com URLs that
// point at a repository or anything inside it.
func GitHubRepoFromURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	if host != "github.com" {
		return "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	switch strings.ToLower(parts[0]) {
	case "orgs", "users", "topics", "trending", "features", "about", "sponsors", "marketplace", "apps",
		"settings", "notifications", "explore", "collections", "events", "search", "login", "join", "enterprise", "site":
		return "", false
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	return strings.ToLower(parts[0] + "/" + repo), true
}

// HFModelFromURL returns "org/name" for huggingface.co model pages.
func HFModelFromURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	if strings.TrimPrefix(strings.ToLower(u.Host), "www.") != "huggingface.co" {
		return "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return "", false
	}
	switch parts[0] {
	case "papers", "datasets", "spaces", "blog", "docs", "api", "collections", "organizations", "posts", "learn", "models", "settings", "join", "login", "chat", "tasks":
		return "", false
	}
	return parts[0] + "/" + parts[1], true
}

// trackingParams are query parameters that never change the identity of a page.
var trackingParams = map[string]bool{
	"fbclid": true, "gclid": true, "ref": true, "ref_src": true, "ref_url": true, "source": true,
	"mc_cid": true, "mc_eid": true, "igshid": true, "si": true, "spm": true, "_hsenc": true,
	"_hsmi": true, "mkt_tok": true, "cmpid": true, "sc_cid": true, "rss": true, "feed": true, "src": true,
}

// CanonicalURL normalizes a URL for identity comparison: https, lower-case host
// without "www.", no default port, no fragment, no tracking parameters, sorted
// query, no trailing slash. arXiv URLs collapse to https://arxiv.org/abs/<id> and
// GitHub URLs to https://github.com/<owner>/<repo>.
func CanonicalURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if id, ok := ArxivIDFromURL(raw); ok {
		return "https://arxiv.org/abs/" + id
	}
	if repo, ok := GitHubRepoFromURL(raw); ok {
		u, _ := url.Parse(raw)
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) <= 2 || (len(parts) >= 3 && (parts[2] == "tree" || parts[2] == "blob") && len(parts) <= 4) {
			return "https://github.com/" + repo
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	u.Scheme = "https"
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	host = strings.TrimPrefix(host, "m.")
	if port := u.Port(); port != "" && port != "80" && port != "443" {
		host += ":" + port
	}
	u.Host = host
	u.User = nil
	u.Fragment = ""
	u.RawFragment = ""
	q := u.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "utm_") || trackingParams[lk] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := q[k]
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	u.RawQuery = strings.Join(parts, "&")
	u.ForceQuery = false
	p := u.EscapedPath()
	p = strings.TrimSuffix(p, "/")
	for _, idx := range []string{"/index.html", "/index.htm", "/index.php"} {
		p = strings.TrimSuffix(p, idx)
	}
	u.RawPath = ""
	u.Path, _ = url.PathUnescape(p)
	return u.String()
}

// URLKey returns the url:<sha1> id for a URL (after canonicalization).
func URLKey(raw string) string {
	c := CanonicalURL(raw)
	if c == "" {
		return ""
	}
	sum := sha1.Sum([]byte(c))
	return "url:" + hex.EncodeToString(sum[:])
}

// KeyForURL returns the strongest canonical id a URL implies:
// arxiv:<id>, gh:<owner/repo> (repo root or tree/blob pages), hf:model/<org/name>, else url:<sha1>.
func KeyForURL(raw string) string {
	if id, ok := ArxivIDFromURL(raw); ok {
		return "arxiv:" + id
	}
	if repo, ok := GitHubRepoFromURL(raw); ok && CanonicalURL(raw) == "https://github.com/"+repo {
		return "gh:" + repo
	}
	if m, ok := HFModelFromURL(raw); ok {
		return "hf:model/" + m
	}
	return URLKey(raw)
}
