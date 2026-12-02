package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/idea"
	"github.com/tobiasbarthold/lacuna/internal/llm"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/server"
	"github.com/tobiasbarthold/lacuna/internal/snapshot"
	"github.com/tobiasbarthold/lacuna/internal/store"
	"github.com/tobiasbarthold/lacuna/internal/version"
)

//go:embed desktop.js
var desktopJS []byte

// staleAfter: on start, a snapshot older than this is updated in the background (if enabled).
const staleAfter = 20 * time.Hour

// app owns the in-process server and the desktop-only behaviour (menu, updates, file saving).
type app struct {
	dir     string
	offline bool
	logf    func(string, ...any)

	ctx      context.Context
	domOnce  sync.Once
	updating atomic.Bool

	mu     sync.RWMutex // write-locked while the snapshot file is swapped (Windows cannot rename open files)
	srv    *server.Server
	srvErr error

	expOnce  sync.Once
	expander idea.Expander

	settings settings
}

// settings are desktop-only preferences in <data-dir>/desktop.json.
type settings struct {
	UpdateOnStart bool `json:"update_on_start"`
}

func newApp(dir string, offline bool, logf func(string, ...any)) *app {
	a := &app{dir: dir, offline: offline, logf: logf, settings: settings{UpdateOnStart: true}}
	if b, err := os.ReadFile(a.settingsPath()); err == nil {
		_ = json.Unmarshal(b, &a.settings)
	}
	return a
}

func (a *app) settingsPath() string { return filepath.Join(a.dir, "desktop.json") }

func (a *app) saveSettings() {
	b, _ := json.MarshalIndent(a.settings, "", "  ")
	if err := os.WriteFile(a.settingsPath(), b, 0o644); err != nil {
		a.logf("settings: %v", err)
	}
}

// initServer (re)creates the in-process server on the data dir.
func (a *app) initServer(ctx context.Context) {
	opt := server.Options{DataDir: a.dir, Logf: a.logf, Expander: a.llmExpander(ctx)}
	srv, err := server.New(ctx, opt)
	if err != nil {
		a.logf("server: %v", err)
	}
	a.mu.Lock()
	a.srv, a.srvErr = srv, err
	a.mu.Unlock()
}

// closeServer releases the snapshot and user DB handles (snapshot.UpdateOptions.BeforeSwap).
func (a *app) closeServer() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.srv != nil {
		_ = a.srv.Close()
		a.srv, a.srvErr = nil, errors.New("the data is being updated")
	}
	return nil
}

// llmExpander returns the configured LLM idea expander (saved choice, then environment, as in
// `lacuna serve`) or nil: Lacuna works without an LLM.
func (a *app) llmExpander(ctx context.Context) idea.Expander {
	a.expOnce.Do(func() {
		var c llm.Config
		if _, err := os.Stat(paths.UserDB(a.dir)); err == nil {
			if st, err := store.Open(ctx, paths.UserDB(a.dir)); err == nil {
				c, _ = llm.FromPrefs(ctx, st.DB)
				st.Close()
			}
		}
		c, err := llm.FromEnv(c, nil)
		if err != nil || !c.Enabled() {
			return
		}
		b, err := llm.New(c)
		if err != nil {
			a.logf("llm: %v", err)
			return
		}
		if st, err := store.Open(ctx, paths.UserDB(a.dir)); err == nil {
			b = &llm.Cached{Backend: b, DB: st.DB} // kept open for the process lifetime
		}
		a.expander = &llm.Expander{B: b}
		a.logf("llm: idea expansion via %s", b.Name())
	})
	return a.expander
}

// ServeHTTP is the webview's asset handler: the shared server plus a few desktop endpoints.
func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The webview origin is wails://wails (macOS, Linux) or http://wails.localhost (Windows). Nothing
	// outside this process can reach this handler, so the server's loopback host check is satisfied here.
	r.Host = "wails.localhost"
	switch r.URL.Path {
	case "/desktop.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(desktopJS)
		return
	case "/desktop/save":
		a.handleSave(w, r)
		return
	case "/desktop/update":
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		go a.runUpdate(true)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.srv == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Lacuna</title><body style="font:15px system-ui;background:#0f1115;color:#d7dae0;padding:3em">
<h2>Lacuna is not ready</h2><p>%s</p><p>Data directory: <code>%s</code></p><p><a style="color:#7c8cff" href="/">Retry</a></p>`,
			html.EscapeString(fmt.Sprint(a.srvErr)), html.EscapeString(a.dir))
		return
	}
	if r.Method == http.MethodGet && (r.URL.Path == "/" || r.URL.Path == "/index.html") {
		rec := httptest.NewRecorder()
		a.srv.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		if rec.Code == http.StatusOK {
			body = bytes.Replace(body, []byte("</head>"), []byte("<script src=\"/desktop.js\"></script>\n</head>"), 1)
		}
		for k, v := range rec.Header() {
			if k != "Content-Length" {
				w.Header()[k] = v
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body)
		return
	}
	a.srv.ServeHTTP(w, r)
}

// handleSave saves an export (context pack) through a native save dialog: webviews do not
// handle <a download> links.
func (a *app) handleSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	u, err := url.Parse(req.URL)
	if err != nil || !strings.HasPrefix(u.Path, "/api/export") {
		http.Error(w, "only /api/export can be saved", http.StatusBadRequest)
		return
	}
	inner := httptest.NewRequest(http.MethodGet, u.RequestURI(), nil)
	inner.Host = "wails.localhost"
	rec := httptest.NewRecorder()
	a.mu.RLock()
	if a.srv == nil {
		a.mu.RUnlock()
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	a.srv.ServeHTTP(rec, inner)
	a.mu.RUnlock()
	if rec.Code != http.StatusOK {
		http.Error(w, strings.TrimSpace(rec.Body.String()), rec.Code)
		return
	}
	name := "lacuna-export"
	if _, params, err := mime.ParseMediaType(rec.Header().Get("Content-Disposition")); err == nil && params["filename"] != "" {
		name = filepath.Base(params["filename"])
	}
	path, err := runtime.SaveFileDialog(a.ctx, runtime.SaveDialogOptions{
		Title: "Save " + name, DefaultFilename: name, CanCreateDirectories: true,
	})
	if err != nil || path == "" {
		w.WriteHeader(http.StatusNoContent) // cancelled
		return
	}
	if err := os.WriteFile(path, rec.Body.Bytes(), 0o644); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.logf("saved %s", path)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"saved": path})
}

func (a *app) startup(ctx context.Context) { a.ctx = ctx }

func (a *app) shutdown(context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.srv != nil {
		_ = a.srv.Close()
		a.srv = nil
	}
}

// domReady runs once after the first page load: first-run download or update on start.
func (a *app) domReady(ctx context.Context) {
	a.domOnce.Do(func() {
		if a.offline {
			return
		}
		st, err := os.Stat(paths.SnapshotDB(a.dir))
		switch {
		case err != nil:
			go func() {
				res, _ := runtime.MessageDialog(ctx, runtime.MessageDialogOptions{
					Type:          runtime.QuestionDialog,
					Title:         "Download the data?",
					Message:       "Lacuna has no data yet. Download the daily snapshot from GitHub now (compressed, under 150 MB)?\n\nYou can also do this later: Data → Update data now.",
					Buttons:       []string{"Download", "Later"},
					DefaultButton: "Download",
					CancelButton:  "Later",
				})
				if res == "Download" || res == "Yes" || res == "Ok" || res == "OK" {
					a.runUpdate(true)
				}
			}()
		case a.settings.UpdateOnStart && time.Since(st.ModTime()) > staleAfter:
			go a.runUpdate(false)
		}
	})
}

// runUpdate downloads the latest snapshot (deltas when possible) and the embedding model.
// interactive: report the result (and errors) in a dialog; otherwise only log.
func (a *app) runUpdate(interactive bool) {
	ctx := a.ctx
	if !a.updating.CompareAndSwap(false, true) {
		if interactive {
			a.info("Update running", "An update is already running.")
		}
		return
	}
	defer a.updating.Store(false)
	a.logf("update: start")
	client := httpx.New(httpx.Options{Logf: a.logf})
	src, err := snapshot.NewSource("", client, "")
	var res snapshot.UpdateResult
	if err == nil {
		_ = os.MkdirAll(filepath.Dir(paths.SnapshotDB(a.dir)), 0o755)
		opt := snapshot.UpdateOptions{
			DB: paths.SnapshotDB(a.dir), Source: src, Logf: a.logf,
			BeforeSwap: a.closeServer,
			AfterSwap:  func() { a.initServer(ctx) },
		}
		res, err = snapshot.Update(ctx, opt)
		// A locally crawled database is only replaced when the user says so (never on the
		// automatic update at start).
		if errors.Is(err, snapshot.ErrLocalDatabase) && interactive {
			answer, _ := runtime.MessageDialog(ctx, runtime.MessageDialogOptions{
				Type:  runtime.QuestionDialog,
				Title: "Replace your local data?",
				Message: "Your data was crawled locally (lacuna crawl), not downloaded as a snapshot. Updating replaces it " +
					"with the daily snapshot and your crawl is lost (watchlist, notes and settings are kept).\n\nDatabase: " + paths.SnapshotDB(a.dir),
				Buttons:       []string{"Replace", "Cancel"},
				DefaultButton: "Cancel",
				CancelButton:  "Cancel",
			})
			if answer != "Replace" && answer != "Yes" && answer != "Ok" && answer != "OK" {
				a.logf("update: kept the locally crawled database")
				return
			}
			opt.ReplaceLocal = true
			res, err = snapshot.Update(ctx, opt)
		}
	}
	if err != nil {
		a.logf("update: %v", err)
		a.mu.RLock()
		down := a.srv == nil
		a.mu.RUnlock()
		if down {
			a.initServer(ctx)
		}
		if interactive {
			_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{
				Type: runtime.ErrorDialog, Title: "Update failed",
				Message: err.Error() + "\n\nDetails: " + filepath.Join(a.dir, "desktop.log"),
			})
		}
		return
	}
	// The embedding model (search by meaning, idea → problems, For you); a no-op when present.
	if _, err := embed.LoadDefault(ctx, client, a.dir, ""); err != nil {
		a.logf("update: embedding model: %v", err)
	}
	a.logf("update: %s → %s (%s, %d bytes, %v)", res.From, res.To, res.Mode, res.Downloaded, res.Duration)
	if res.Mode != "up-to-date" {
		runtime.WindowReloadApp(ctx)
	}
	if interactive {
		msg := "Already at the latest snapshot " + res.To + "."
		if res.Mode != "up-to-date" {
			msg = fmt.Sprintf("Updated to snapshot %s (%s, %.1f MB).", res.To, res.Mode, float64(res.Downloaded)/1e6)
		}
		a.info("Data updated", msg)
	}
}

func (a *app) info(title, msg string) {
	_, _ = runtime.MessageDialog(a.ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: title, Message: msg})
}

func (a *app) secondInstance(options.SecondInstanceData) {
	if a.ctx == nil {
		return
	}
	runtime.WindowUnminimise(a.ctx)
	runtime.WindowShow(a.ctx)
}

func (a *app) menu() *menu.Menu {
	m := menu.NewMenu()
	if goruntime.GOOS == "darwin" {
		m.Append(menu.AppMenu())
		m.Append(menu.EditMenu())
	} else {
		file := m.AddSubmenu("File")
		file.AddText("Quit", keys.CmdOrCtrl("q"), func(*menu.CallbackData) { runtime.Quit(a.ctx) })
	}
	data := m.AddSubmenu("Data")
	data.AddText("Update data now", keys.CmdOrCtrl("u"), func(*menu.CallbackData) { go a.runUpdate(true) })
	data.AddCheckbox("Update on start", a.settings.UpdateOnStart, nil, func(cd *menu.CallbackData) {
		a.settings.UpdateOnStart = cd.MenuItem.Checked
		a.saveSettings()
	})
	data.AddSeparator()
	data.AddText("Open data folder", nil, func(*menu.CallbackData) { openFolder(a.dir) })
	view := m.AddSubmenu("View")
	view.AddText("Reload", keys.CmdOrCtrl("r"), func(*menu.CallbackData) { runtime.WindowReloadApp(a.ctx) })
	view.AddText("Toggle full screen", keys.Key("f11"), func(*menu.CallbackData) {
		if runtime.WindowIsFullscreen(a.ctx) {
			runtime.WindowUnfullscreen(a.ctx)
		} else {
			runtime.WindowFullscreen(a.ctx)
		}
	})
	if goruntime.GOOS == "darwin" {
		m.Append(menu.WindowMenu())
	}
	help := m.AddSubmenu("Help")
	open := func(u string) func(*menu.CallbackData) {
		return func(*menu.CallbackData) { runtime.BrowserOpenURL(a.ctx, u) }
	}
	help.AddText("Lacuna on GitHub", nil, open(version.RepoURL))
	help.AddText("Data sources and licences", nil, open(version.RepoURL+"/blob/main/DATA_SOURCES.md"))
	help.AddText("Use Lacuna from an AI agent (MCP)", nil, open(version.RepoURL+"/blob/main/docs/mcp.md"))
	help.AddText("Suggest a problem or correction", nil, open(version.RepoURL+"/issues/new/choose"))
	return m
}

func openFolder(dir string) {
	var cmd *exec.Cmd
	switch goruntime.GOOS {
	case "darwin":
		cmd = exec.Command("open", dir)
	case "windows":
		cmd = exec.Command("explorer", dir)
	default:
		cmd = exec.Command("xdg-open", dir)
	}
	_ = cmd.Start()
}
