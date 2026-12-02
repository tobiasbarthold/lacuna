package corpus

import (
	"context"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// fakeEnc maps a text to a deterministic unit-ish vector.
type fakeEnc struct{}

func (fakeEnc) Encode(text string) []float32 {
	h := fnv.New32a()
	h.Write([]byte(text))
	v := make([]float32, 8)
	for i := range v {
		v[i] = float32((h.Sum32()>>uint(i*4))&15) / 15
	}
	return v
}

func oaiServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.URL.RawQuery)
		mu.Unlock()
		q := r.URL.Query()
		name := "norecords.xml"
		switch {
		case q.Get("resumptionToken") == "verb%3DListRecords%26set%3Dcs%26skip%3D3":
			name = "page2.xml"
		case q.Get("set") == "cs" && q.Get("metadataPrefix") == "arXivRaw":
			name = "page1.xml"
		}
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/xml")
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

func TestUpdate(t *testing.T) {
	ctx := context.Background()
	srv, reqs := oaiServer(t)
	c, err := Open(ctx, filepath.Join(t.TempDir(), "corpus.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := &Harvester{HTTP: httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond}), Base: srv.URL,
		Sets: []string{"cs", "math"}}
	now := time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC)
	opt := UpdateOptions{Harvester: h, Encoder: fakeEnc{}, Model: "m", Days: 100, ChunkDays: 200, Now: now}
	st, err := Update(ctx, c, opt)
	if err != nil {
		t.Fatal(err)
	}
	// 6 records listed (deleted skipped); stored: the cs.LG paper and the cs.IT/math.IT paper
	// (training mapping: math.IT is math); skipped: old revised paper, biology, cs.CR only.
	if st.Records != 5 || st.Stored != 2 || st.Papers != 2 || !st.Complete {
		t.Fatalf("stats %+v", st)
	}
	today := now.Unix() / day
	if st.Coverage.From != today-100 || st.Coverage.Through != today-AnnounceLagDays {
		t.Fatalf("coverage %+v (today %d)", st.Coverage, today)
	}
	var got []Paper
	if err := c.Range(ctx, "m", 0, today, func(p Paper) error { got = append(got, p); return nil }); err != nil {
		t.Fatal(err)
	}
	v1 := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC).Unix() / day
	if len(got) != 2 || got[0].ID != "arxiv:2611.00001" || got[0].Day != v1 || len(got[0].Fields) != 1 || got[0].Fields[0] != model.FieldAI ||
		got[1].ID != "arxiv:2611.00004" || got[1].Fields[0] != model.FieldMath || len(got[0].Blob) != 5+8 {
		t.Fatalf("papers %+v", got)
	}
	if !strings.Contains(strings.Join(*reqs, "\n"), "from=2026-08-24&metadataPrefix=arXivRaw&set=cs&until=2026-12-02") {
		t.Fatalf("seed request missing: %q", *reqs)
	}
	// Incremental run the next day: only datestamps since the last run (2 days overlap).
	*reqs = nil
	opt.Now = now.Add(24 * time.Hour)
	if st, err = Update(ctx, c, opt); err != nil {
		t.Fatal(err)
	}
	if st.From != "2026-11-30" || st.Until != "2026-12-03" || st.Coverage.From != today+1-100 {
		t.Fatalf("incremental %+v", st)
	}
	if DocText(" Scaling laws\n for x ", " We  study\nit. ") != "Scaling laws for x. We study it." {
		t.Fatal("DocText")
	}
}

// An interrupted seed (time budget) resumes and only then sets the coverage.
func TestUpdateBudgetResumes(t *testing.T) {
	ctx := context.Background()
	srv, reqs := oaiServer(t)
	c, err := Open(ctx, filepath.Join(t.TempDir(), "corpus.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := &Harvester{HTTP: httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond}), Base: srv.URL, Sets: []string{"math"}}
	now := time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC)
	opt := UpdateOptions{Harvester: h, Encoder: fakeEnc{}, Model: "m", Days: 100, ChunkDays: 7, Now: now, Budget: time.Nanosecond}
	st, err := Update(ctx, c, opt)
	if err != nil || st.Complete || len(*reqs) != 1 {
		t.Fatalf("budgeted: %+v %v, %d requests", st, err, len(*reqs))
	}
	if cv, _ := c.Coverage(ctx); cv.Covers(cv.From, cv.From+1) {
		t.Fatalf("coverage before the seed completed: %+v", cv)
	}
	opt.Budget = 0
	if st, err = Update(ctx, c, opt); err != nil || !st.Complete || st.From != "2026-08-28" {
		t.Fatalf("resumed: %+v %v", st, err)
	}
	if !st.Coverage.Covers(now.Unix()/day-90, now.Unix()/day-AnnounceLagDays) {
		t.Fatalf("coverage %+v", st.Coverage)
	}
}
