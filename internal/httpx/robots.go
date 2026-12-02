package httpx

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"
	"time"
)

// robots is a parsed robots.txt group that applies to our user agent.
type robots struct {
	rules      []robotsRule
	crawlDelay time.Duration
}

type robotsRule struct {
	allow   bool
	pattern string
}

// parseRobots parses robots.txt (RFC 9309 plus the common Crawl-delay extension)
// and returns the rules for the most specific group matching agent ("lacuna"),
// falling back to the "*" group.
func parseRobots(body []byte, agent string) *robots {
	agent = strings.ToLower(agent)
	type group struct {
		agents []string
		r      robots
	}
	var groups []*group
	var cur *group
	lastWasAgent := false
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		switch k {
		case "user-agent":
			if cur == nil || !lastWasAgent {
				cur = &group{}
				groups = append(groups, cur)
			}
			cur.agents = append(cur.agents, strings.ToLower(v))
			lastWasAgent = true
			continue
		case "allow", "disallow":
			if cur != nil && v != "" {
				cur.r.rules = append(cur.r.rules, robotsRule{allow: k == "allow", pattern: v})
			}
		case "crawl-delay":
			if cur != nil {
				if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
					cur.r.crawlDelay = time.Duration(f * float64(time.Second))
				}
			}
		}
		lastWasAgent = false
	}
	var star *robots
	var specific *robots
	for _, g := range groups {
		for _, a := range g.agents {
			if a == "*" {
				if star == nil {
					r := g.r
					star = &r
				} else {
					star.rules = append(star.rules, g.r.rules...)
				}
			} else if a != "" && strings.Contains(agent, a) {
				if specific == nil {
					r := g.r
					specific = &r
				} else {
					specific.rules = append(specific.rules, g.r.rules...)
				}
			}
		}
	}
	if specific != nil {
		return specific
	}
	if star != nil {
		return star
	}
	return &robots{}
}

// allowed reports whether path (with query) may be fetched. Longest matching
// pattern wins; on a tie Allow wins. No match means allowed.
func (r *robots) allowed(path string) bool {
	if r == nil {
		return true
	}
	if path == "" {
		path = "/"
	}
	bestLen := -1
	allow := true
	for _, rule := range r.rules {
		if !robotsMatch(rule.pattern, path) {
			continue
		}
		l := len(rule.pattern)
		if l > bestLen || (l == bestLen && rule.allow) {
			bestLen = l
			allow = rule.allow
		}
	}
	return allow
}

// robotsMatch matches a robots.txt path pattern supporting '*' and a trailing '$'.
func robotsMatch(pattern, path string) bool {
	anchored := strings.HasSuffix(pattern, "$")
	if anchored {
		pattern = strings.TrimSuffix(pattern, "$")
	}
	return wildMatch(pattern, path, anchored)
}

func wildMatch(p, s string, anchored bool) bool {
	// Iterative glob match where '*' matches any sequence; without anchoring the
	// pattern only has to match a prefix of s.
	pi, si := 0, 0
	starP, starS := -1, 0
	for si < len(s) {
		if pi == len(p) && !anchored {
			return true
		}
		if pi < len(p) && p[pi] == '*' {
			starP = pi
			starS = si
			pi++
			continue
		}
		if pi < len(p) && p[pi] == s[si] {
			pi++
			si++
			continue
		}
		if starP >= 0 {
			pi = starP + 1
			starS++
			si = starS
			continue
		}
		return false
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}
