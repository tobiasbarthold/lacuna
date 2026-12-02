package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The asset handler without a webview: host rewrite, script injection, desktop endpoints.
func TestAssetHandler(t *testing.T) {
	dir := t.TempDir()
	a := newApp(dir, true, t.Logf)
	a.initServer(context.Background())
	if a.srvErr != nil {
		t.Fatal(a.srvErr)
	}
	defer a.shutdown(context.Background())

	get := func(path, host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w
	}
	// macOS/Linux webviews send Host "wails", Windows "wails.localhost".
	for _, host := range []string{"wails", "wails.localhost"} {
		w := get("/", host)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `<script src="/desktop.js"></script>`) {
			t.Fatalf("index via %s: %d, injected=%v", host, w.Code, strings.Contains(w.Body.String(), "desktop.js"))
		}
		if w.Header().Get("Content-Security-Policy") == "" {
			t.Error("CSP header lost")
		}
	}
	if w := get("/desktop.js", "wails"); w.Code != 200 || !strings.Contains(w.Body.String(), "BrowserOpenURL") {
		t.Fatalf("desktop.js: %d", w.Code)
	}
	if w := get("/api/status", "wails"); w.Code != http.StatusOK && w.Code != http.StatusServiceUnavailable {
		t.Fatalf("/api/status: %d %s", w.Code, w.Body)
	}
	if w := get("/app.css", "wails"); w.Code != 200 {
		t.Fatalf("app.css: %d", w.Code)
	}

	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "wails://wails")
		r.Header.Set("X-Lacuna", "1")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Host = "wails"
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		return w
	}
	if w := post("/desktop/save", `{"url":"/api/watchlist"}`); w.Code != http.StatusBadRequest {
		t.Errorf("save of a non-export URL: %d", w.Code)
	}
	if w := post("/desktop/save", `not json`); w.Code != http.StatusBadRequest {
		t.Errorf("save with bad body: %d", w.Code)
	}
	// Writes from the webview origin reach the server (same-origin check passes).
	if w := post("/api/prefs", `{"theme":"dark"}`); w.Code != http.StatusOK {
		t.Errorf("POST from wails://wails forbidden: %s", w.Body)
	}

	// While the snapshot is being swapped the handler answers 503 instead of crashing.
	_ = a.closeServer()
	if w := get("/", "wails"); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "being updated") {
		t.Fatalf("closed server: %d", w.Code)
	}
	a.initServer(context.Background())
	if w := get("/", "wails"); w.Code != http.StatusOK {
		t.Fatalf("reopened server: %d", w.Code)
	}
}

func TestSettingsDefault(t *testing.T) {
	a := newApp(t.TempDir(), false, t.Logf)
	if !a.settings.UpdateOnStart {
		t.Fatal("update on start should default to on")
	}
	a.settings.UpdateOnStart = false
	a.saveSettings()
	if b := newApp(a.dir, false, t.Logf); b.settings.UpdateOnStart {
		t.Fatal("setting not persisted")
	}
}
