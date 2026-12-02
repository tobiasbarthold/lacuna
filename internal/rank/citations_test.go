package rank

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

func TestStatingWorks(t *testing.T) {
	meta := map[string]any{"references": []any{
		"https://www.erdosproblems.com/10", "https://arxiv.org/abs/2509.00121v2", "http://arxiv.org/pdf/1511.00270.pdf",
		"https://doi.org/10.1007/BF02401841", "https://doi.org/10.1186%2Fs13660-016-1030-3", "https://en.wikipedia.org/wiki/X",
	}}
	got := StatingWorks("erdos:10", meta)
	want := []string{"10.1007/bf02401841", "10.1186/s13660-016-1030-3", "10.48550/arxiv.1511.00270", "10.48550/arxiv.2509.00121"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("StatingWorks = %q, want %q", got, want)
	}
	if got := StatingWorks("lts:arxiv-1801.01878", nil); !reflect.DeepEqual(got, []string{"10.48550/arxiv.1801.01878"}) {
		t.Fatalf("lts arXiv entry: %q", got)
	}
	if got := StatingWorks("lts:mo-1", map[string]any{"references": []any{"https://mathoverflow.net/q/1"}}); got != nil {
		t.Fatalf("no works expected: %q", got)
	}
}

func TestCitationsFetch(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query().Get("filter"))
		// The arXiv DOI of 1801.01878 resolves to its journal version (journal DOI, arXiv id in locations).
		json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{
			{"doi": "https://doi.org/10.1103/physrevd.1", "cited_by_count": 120,
				"locations": []map[string]any{{"landing_page_url": "https://arxiv.org/abs/1801.01878"}}},
			{"doi": "https://doi.org/10.1007/BF02401841", "cited_by_count": 7},
		}})
	}))
	defer srv.Close()
	c := &Citations{HTTP: httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond}), Base: srv.URL, Batch: 2}
	got, reqs, err := c.Fetch(context.Background(), []string{"10.1007/bf02401841", "10.48550/arxiv.1801.01878", "10.48550/arxiv.9999.99999"})
	if err != nil || reqs != 2 {
		t.Fatalf("fetch: %v, %d requests", err, reqs)
	}
	want := map[string]float64{"10.1007/bf02401841": 7, "10.48550/arxiv.1801.01878": 120}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if len(queries) != 2 || queries[0] != "doi:10.1007/bf02401841|10.48550/arxiv.1801.01878" || !strings.HasPrefix(queries[1], "doi:10.48550/arxiv.9999") {
		t.Fatalf("queries %q", queries)
	}
}
