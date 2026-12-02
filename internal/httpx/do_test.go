package httpx

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDoPostRetriesAndErrors(t *testing.T) {
	var calls atomic.Int32
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Method != http.MethodPost || r.Header.Get("User-Agent") == "" || r.Header.Get("Accept") != "application/json" {
			t.Errorf("bad request %s %q", r.Method, r.Header)
		}
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/fail":
			w.WriteHeader(422)
			io.WriteString(w, `{"message":"Validation Failed"}`)
		case n == 1:
			w.WriteHeader(503)
		default:
			io.WriteString(w, "echo:"+string(b))
		}
	})
	c := New(Options{DefaultInterval: time.Millisecond, IgnoreRobots: true, MaxBackoff: 10 * time.Millisecond})
	resp, err := c.Do(context.Background(), http.MethodPost, srv.URL+"/ok", []byte("a=1"), WithHeader("Accept", "application/json"), Idempotent())
	if err != nil || string(resp.Body) != "echo:a=1" {
		t.Fatalf("Do: %v %v", err, resp)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls %d, want 2 (one retry after 503)", calls.Load())
	}
	// a plain POST is not idempotent: a 503 is returned, not retried (no duplicate issues)
	calls.Store(0)
	resp, err = c.Do(context.Background(), http.MethodPost, srv.URL+"/ok", []byte("a=1"), WithHeader("Accept", "application/json"))
	var se0 *StatusError
	if !errors.As(err, &se0) || se0.Code != 503 || calls.Load() != 1 {
		t.Fatalf("plain POST: want one call and a 503 error, got %v (calls %d)", err, calls.Load())
	}
	resp, err = c.Do(context.Background(), http.MethodPost, srv.URL+"/fail", nil, WithHeader("Accept", "application/json"))
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 422 || resp == nil || !strings.Contains(string(resp.Body), "Validation") {
		t.Fatalf("want 422 StatusError with body, got %v %v", err, resp)
	}
	if !strings.HasPrefix(err.Error(), "POST ") {
		t.Fatalf("error should name the method: %v", err)
	}
}

func TestDownloadFile(t *testing.T) {
	payload := strings.Repeat("lacuna", 100000)
	var calls atomic.Int32
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(502)
			return
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/file", http.StatusFound)
			return
		}
		io.WriteString(w, payload)
	})
	c := New(Options{DefaultInterval: time.Millisecond, IgnoreRobots: true, MaxBackoff: 10 * time.Millisecond})
	dst := filepath.Join(t.TempDir(), "sub", "f.bin")
	n, err := c.DownloadFile(context.Background(), srv.URL+"/redirect", dst)
	if err != nil || n != int64(len(payload)) {
		t.Fatalf("DownloadFile: %v n=%d", err, n)
	}
	b, _ := os.ReadFile(dst)
	if string(b) != payload {
		t.Fatal("content mismatch")
	}
	if _, err := c.DownloadFile(context.Background(), srv.URL+"/missing", dst+"2"); err == nil {
		t.Fatal("want 404 error")
	}
	if _, err := os.Stat(dst + "2"); !os.IsNotExist(err) {
		t.Fatal("failed download must not leave a file")
	}
	entries, _ := os.ReadDir(filepath.Dir(dst))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}
