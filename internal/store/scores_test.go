package store

import (
	"context"
	"testing"
	"time"
)

// ReplaceScores writes only changed rows: unchanged values keep their computed_at (small
// snapshot deltas), changed ones get the new time, absent ones are deleted.
func TestReplaceScoresKeepsUnchanged(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	t1, t2 := time.Unix(1000, 0), time.Unix(2000, 0)
	if err := ReplaceScores(ctx, st.DB, "item", "raw", map[string]float64{"a": 1, "b": 2, "c": 3}, t1); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceScores(ctx, st.DB, "item", "raw", map[string]float64{"a": 1, "b": 5, "d": 4}, t2); err != nil {
		t.Fatal(err)
	}
	rows, err := st.DB.QueryContext(ctx, `SELECT owner_id, value, computed_at FROM scores WHERE scorer = 'raw' ORDER BY owner_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		v  float64
		at int64
	}
	got := map[string]row{}
	for rows.Next() {
		var id string
		var r row
		if err := rows.Scan(&id, &r.v, &r.at); err != nil {
			t.Fatal(err)
		}
		got[id] = r
	}
	want := map[string]row{"a": {1, 1000}, "b": {5, 2000}, "d": {4, 2000}}
	if len(got) != len(want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s = %+v, want %+v", id, got[id], w)
		}
	}
}
