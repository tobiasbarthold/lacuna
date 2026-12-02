package model

import (
	"testing"
	"time"
)

func TestMerge(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := Item{ID: "url:1", Kind: KindPost, Title: "Post", URL: "https://blog/x", PublishedAt: t1.Add(time.Hour),
		Fields: []Field{FieldAI}, Tags: []string{"b"}, Sources: []SourceRef{{Source: "labs", Ref: "x"}},
		Signals: map[string]float64{"hn_points": 1}}
	b := Item{ID: "arxiv:1", Kind: KindPaper, Title: "Paper", Summary: "longer summary", URL: "https://arxiv.org/abs/1",
		PublishedAt: t1, Fields: []Field{FieldPhysics, FieldAI}, Tags: []string{"a", "b"},
		Sources: []SourceRef{{Source: "arxiv", Ref: "1"}, {Source: "labs", Ref: "x"}}, Signals: map[string]float64{"hn_points": 5}}
	a.Merge(b)
	if a.Kind != KindPaper || a.URL != "https://arxiv.org/abs/1" || a.Title != "Paper" || a.Summary != "longer summary" {
		t.Errorf("primary kind fields: %+v", a)
	}
	if !a.PublishedAt.Equal(t1) || len(a.Fields) != 2 || a.Fields[0] != FieldAI || len(a.Tags) != 2 {
		t.Errorf("union/earliest: %+v", a)
	}
	if len(a.Sources) != 2 || a.Signals["hn_points"] != 5 || len(a.Aliases) != 1 || a.Aliases[0] != "arxiv:1" {
		t.Errorf("sources/signals/aliases: %+v", a)
	}
	if IDPriority("arxiv:1") <= IDPriority("gh:a/b") || !IsStrongID("hf:model/x") || IsStrongID("url:abc") {
		t.Error("id priority")
	}
}
