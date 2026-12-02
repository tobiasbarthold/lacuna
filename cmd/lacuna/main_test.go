package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestVersionAndStubs(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"version"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "lacuna ") {
		t.Fatalf("version: code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	for _, c := range []string{"serve", "mcp", "link", "rank", "update", "snapshot"} {
		out.Reset()
		if code := run(context.Background(), []string{c}, &out, &errb); code != 0 || !strings.Contains(out.String(), "not implemented yet") {
			t.Errorf("%s: code=%d out=%q", c, code, out.String())
		}
	}
	if code := run(context.Background(), []string{"bogus"}, &out, &errb); code != 2 {
		t.Errorf("unknown command exit %d", code)
	}
	if code := run(context.Background(), []string{"crawl", "--sources", "nope", "--data-dir", t.TempDir()}, &out, &errb); code != 1 ||
		!strings.Contains(errb.String(), "unknown source") {
		t.Errorf("bad source: code=%d err=%q", code, errb.String())
	}
	errb.Reset()
	if code := run(context.Background(), []string{"crawl", "--catalog", "--sources", "arxiv", "--data-dir", t.TempDir()}, &out, &errb); code != 1 ||
		!strings.Contains(errb.String(), "unknown catalog source") {
		t.Errorf("feed source with --catalog: code=%d err=%q", code, errb.String())
	}
	errb.Reset()
	if code := run(context.Background(), []string{"crawl", "--catalog", "--extractor", "llm", "--data-dir", t.TempDir()}, &out, &errb); code != 1 ||
		!strings.Contains(errb.String(), "no LLM backend") {
		t.Errorf("llm extractor without backend: code=%d err=%q", code, errb.String())
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Time{
		"":                     {},
		"2026-11-30":           time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
		"2026-11-30T10:00:00Z": time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
		"48h":                  now.Add(-48 * time.Hour),
		"7d":                   now.AddDate(0, 0, -7),
	}
	for in, want := range cases {
		got, err := parseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := parseSince("yesterday", now); err == nil {
		t.Error("expected error")
	}
}
