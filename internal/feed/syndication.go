package feed

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"
)

// entry is a format-neutral RSS 2.0 / Atom / RSS 1.0 entry.
type entry struct {
	ID         string
	Title      string
	Link       string
	Summary    string // raw (may contain HTML)
	Content    string // raw full content if present
	Published  time.Time
	Updated    time.Time
	Categories []string
	Authors    []string
	Rights     string
	Extra      map[string]string // namespaced simple elements, e.g. "announce_type"
}

type xmlText struct {
	Text string `xml:",chardata"`
	Type string `xml:"type,attr"`
}

type xmlLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
	Text string `xml:",chardata"`
}

type xmlCategory struct {
	Term string `xml:"term,attr"`
	Text string `xml:",chardata"`
}

type xmlAuthor struct {
	Name string `xml:"name"`
}

type xmlItem struct {
	// RSS
	Title       string        `xml:"title"`
	Links       []xmlLink     `xml:"link"`
	Description string        `xml:"description"`
	Encoded     string        `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
	PubDate     string        `xml:"pubDate"`
	GUID        string        `xml:"guid"`
	Categories  []xmlCategory `xml:"category"`
	Creators    []string      `xml:"http://purl.org/dc/elements/1.1/ creator"`
	DCDate      string        `xml:"http://purl.org/dc/elements/1.1/ date"`
	Rights      string        `xml:"http://purl.org/dc/elements/1.1/ rights"`
	// Atom
	ID        string      `xml:"id"`
	Summary   xmlText     `xml:"summary"`
	Content   xmlText     `xml:"content"`
	Published string      `xml:"published"`
	Updated   string      `xml:"updated"`
	Authors   []xmlAuthor `xml:"author"`
	// arXiv extensions
	AnnounceType string `xml:"http://arxiv.org/schemas/atom announce_type"`
}

type xmlFeed struct {
	XMLName xml.Name
	Entries []xmlItem `xml:"entry"` // Atom
	Channel struct {  // RSS 2.0
		Items []xmlItem `xml:"item"`
	} `xml:"channel"`
	Items []xmlItem `xml:"item"` // RSS 1.0 (RDF)
}

// parseSyndication parses RSS 2.0, RSS 1.0 or Atom.
func parseSyndication(body []byte) ([]entry, error) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		return input, nil // feeds we read are UTF-8 (or ASCII-compatible)
	}
	var f xmlFeed
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("parse feed: %w", err)
	}
	items := f.Entries
	if len(items) == 0 {
		items = f.Channel.Items
	}
	if len(items) == 0 {
		items = f.Items
	}
	out := make([]entry, 0, len(items))
	for _, x := range items {
		e := entry{
			ID:      strings.TrimSpace(firstNonEmpty(x.ID, x.GUID)),
			Title:   CleanText(x.Title),
			Summary: firstNonEmpty(x.Summary.Text, x.Description),
			Content: firstNonEmpty(x.Content.Text, x.Encoded),
			Rights:  strings.TrimSpace(x.Rights),
			Extra:   map[string]string{},
		}
		e.Link = pickLink(x.Links)
		if e.Link == "" && strings.HasPrefix(e.ID, "http") {
			e.Link = e.ID
		}
		e.Published = parseTime(firstNonEmpty(x.Published, x.PubDate, x.DCDate))
		e.Updated = parseTime(x.Updated)
		if e.Published.IsZero() {
			e.Published = e.Updated
		}
		for _, c := range x.Categories {
			if t := strings.TrimSpace(firstNonEmpty(c.Term, c.Text)); t != "" {
				e.Categories = append(e.Categories, t)
			}
		}
		for _, a := range x.Authors {
			if n := strings.TrimSpace(a.Name); n != "" {
				e.Authors = append(e.Authors, n)
			}
		}
		for _, c := range x.Creators {
			for _, n := range strings.Split(c, ",") {
				if n = strings.TrimSpace(n); n != "" {
					e.Authors = append(e.Authors, n)
				}
			}
		}
		if x.AnnounceType != "" {
			e.Extra["announce_type"] = strings.TrimSpace(x.AnnounceType)
		}
		out = append(out, e)
	}
	return out, nil
}

func pickLink(ls []xmlLink) string {
	var fallback string
	for _, l := range ls {
		href := strings.TrimSpace(firstNonEmpty(l.Href, l.Text))
		if href == "" {
			continue
		}
		if l.Rel == "" || l.Rel == "alternate" {
			return href
		}
		if fallback == "" && l.Rel != "self" && l.Rel != "enclosure" {
			fallback = href
		}
	}
	return fallback
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

var timeLayouts = []string{
	time.RFC3339Nano, time.RFC3339, time.RFC1123Z, time.RFC1123, "Mon, 2 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05 MST", "Mon, 02 Jan 2006 15:04:05 Z", "2 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04 -0700", "2006-01-02T15:04:05", "2006-01-02T15:04:05.000Z", "2006-01-02 15:04:05",
	"2006-01-02", "Mon, 02 Jan 2006", "January 2, 2006",
}

// parseTime parses the date formats seen in feeds and APIs; zero on failure.
func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
