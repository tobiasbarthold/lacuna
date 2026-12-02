// Package server is Lacuna's local web UI: a JSON API over the read-only snapshot DB plus a
// separate user DB for local-only data (watchlist, notes, prefs, star/hide feedback), and the
// embedded static UI from package web. It listens on 127.0.0.1 only.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/contrib"
	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/idea"
	"github.com/tobiasbarthold/lacuna/internal/inuse"
	"github.com/tobiasbarthold/lacuna/internal/llm"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/store"
	"github.com/tobiasbarthold/lacuna/internal/version"
	"github.com/tobiasbarthold/lacuna/web"
)

// Encoder embeds query text (an *embed.Model).
type Encoder interface {
	Encode(text string) []float32
}

// Options configure a Server. Only DataDir is required.
type Options struct {
	DataDir      string
	SnapshotPath string // default paths.SnapshotDB(DataDir)
	UserDBPath   string // default paths.UserDB(DataDir)
	// LoadEncoder returns the query encoder for semantic search, idea search and "For you"
	// (default: embed.LoadDefault, which downloads the model once if it is missing).
	LoadEncoder func(ctx context.Context) (Encoder, error)
	// Expander optionally expands ideas into sub-queries (LLM backends, package F). A fixed
	// expander cannot be changed from the UI.
	Expander idea.Expander
	// LLM builds the idea expander from the saved choice (user DB prefs) and the environment, like
	// `lacuna llm`, and lets the UI change it at runtime (GET/POST /api/llm; ignored with Expander).
	LLM bool
	// NewLLMBackend builds a backend (tests; default llm.New). Getenv reads the environment
	// (tests; default os.Getenv).
	NewLLMBackend func(llm.Config) (llm.Backend, error)
	Getenv        func(string) string
	// GitHub configures logins and contributions from the UI (default github.com).
	GitHub GitHubOptions
	// Static overrides the embedded UI files (tests).
	Static fs.FS
	Now    func() time.Time
	Logf   func(format string, args ...any)
}

// Server serves the API and UI.
type Server struct {
	opt  Options
	user *store.Store
	mux  *http.ServeMux

	mu        sync.Mutex
	snap      *snapshot
	snapErr   error
	lastCheck time.Time
	loading   bool
	closed    bool
	walSeen   string    // WAL state waiting for the quiet period
	walSince  time.Time // when walSeen was first observed
	walFirst  time.Time // first unseen WAL change of the current write burst
	retired   []*snapshot
	clock     func() time.Time

	encMu  sync.Mutex
	enc    Encoder
	encErr error
	encAt  time.Time

	expMu  sync.RWMutex
	exp    idea.Expander
	expCfg llm.Config
	expErr string

	ghMu  sync.Mutex
	login *loginState

	release func() // drops the in-use marker of the snapshot (Windows, internal/inuse)
}

// New opens the user DB and the snapshot (if present) and returns the server.
func New(ctx context.Context, opt Options) (*Server, error) {
	if opt.DataDir == "" {
		return nil, errors.New("server: no data dir")
	}
	if opt.SnapshotPath == "" {
		opt.SnapshotPath = paths.SnapshotDB(opt.DataDir)
	}
	if opt.UserDBPath == "" {
		opt.UserDBPath = paths.UserDB(opt.DataDir)
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	if opt.LoadEncoder == nil {
		dir := opt.DataDir
		opt.LoadEncoder = func(ctx context.Context) (Encoder, error) {
			return embed.LoadDefault(ctx, nil, dir, "")
		}
	}
	if opt.Static == nil {
		opt.Static = web.FS
	}
	user, err := store.Open(ctx, opt.UserDBPath)
	if err != nil {
		return nil, fmt.Errorf("user db: %w", err)
	}
	s := &Server{opt: opt, user: user, clock: time.Now}
	// Windows: tell `lacuna update` that this process has the snapshot open.
	if s.release, err = inuse.Hold(opt.SnapshotPath); err != nil {
		opt.Logf("serve: in-use marker: %v", err)
	}
	if opt.Expander != nil {
		s.exp = opt.Expander
	} else if opt.LLM {
		s.applyLLM(ctx)
	}
	s.reload(ctx, true)
	s.routes()
	return s, nil
}

// Close closes the databases.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.release != nil {
		s.release()
		s.release = nil
	}
	s.ghMu.Lock()
	if s.login != nil && s.login.cancel != nil {
		s.login.cancel()
	}
	s.ghMu.Unlock()
	if s.snap != nil {
		s.snap.close()
		s.snap = nil
	}
	for _, r := range s.retired {
		r.close()
	}
	s.retired = nil
	return s.user.Close()
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !localHost(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if msg := apiAllowed(r); msg != "" {
			writeErr(w, http.StatusForbidden, msg)
			return
		}
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// Cross-site requests cannot send JSON without a CORS preflight, which we never answer.
		if o := r.Header.Get("Origin"); o != "" && !sameOrigin(o, r.Host) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
			return
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.mux.ServeHTTP(w, r)
}

// ClientHeader is the request header every API call of the UI (and of the MCP server)
// carries. A cross-site page can only send it after a CORS preflight, which the server never
// answers.
const ClientHeader = "X-Lacuna"

// apiAllowed rejects cross-site API requests ("" = allowed). The Host check stops DNS
// rebinding and the JSON/Origin checks protect POSTs; GETs have side effects too (an idea
// search may call the user's LLM backend or download the embedding model), so any page
// the user visits must not be able to trigger them with <img src=…>: browsers label such
// requests Sec-Fetch-Site cross-site/same-site (another localhost port is same-site), and
// without the client header only side-effect-free downloads (the export) and the status
// pass, for browsers that send no Sec-Fetch-Site.
func apiAllowed(r *http.Request) string {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return "cross-site API request refused"
	}
	if r.Header.Get(ClientHeader) != "" {
		return ""
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		switch r.URL.Path {
		case "/api/export", "/api/status":
			return ""
		}
	}
	return "missing " + ClientHeader + " header (API calls come from the Lacuna UI or MCP server)"
}

// localHost accepts loopback hosts only (defence against DNS rebinding).
func localHost(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.Trim(h, "[]")
	if h == "localhost" || h == "wails.localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func sameOrigin(origin, host string) bool {
	o := strings.TrimPrefix(strings.TrimPrefix(origin, "http://"), "https://")
	return o == host || origin == "wails://wails" || localHost(o)
}

// Reload timing (M8): a replaced main file (lacuna update) is picked up at the next check; WAL
// changes (a local crawl/link writing into the DB) only once the WAL has been quiet for
// walQuiet, or at most every walMaxDelay while writes continue, because each reload rebuilds
// the in-memory indexes.
const (
	checkEvery  = 3 * time.Second
	walQuiet    = 10 * time.Second
	walMaxDelay = 2 * time.Minute
)

// needReload decides (under s.mu) whether the snapshot on disk should be (re)opened now.
func (s *Server) needReload(now time.Time, force bool) (bool, fileState) {
	if !force && now.Sub(s.lastCheck) < checkEvery {
		return false, fileState{}
	}
	s.lastCheck = now
	sig := fileSig(s.opt.SnapshotPath)
	switch {
	case force || s.snap == nil || sig.main == "" || sig.main != s.snap.sig.main:
		return sig.main != "" || s.snap != nil || force, sig
	case sig.wal == s.snap.sig.wal:
		s.walSeen = ""
		return false, sig
	}
	// only the WAL changed: wait until it is quiet (or the delay cap is reached)
	if sig.wal != s.walSeen {
		if s.walSeen == "" {
			s.walFirst = now
		}
		s.walSeen, s.walSince = sig.wal, now
	}
	if now.Sub(s.walSince) >= walQuiet || now.Sub(s.walFirst) >= walMaxDelay {
		s.walSeen = ""
		return true, sig
	}
	return false, sig
}

// reload (re)opens the snapshot when the file changed. The indexes are built without holding
// s.mu, so requests keep using the previous snapshot meanwhile.
func (s *Server) reload(ctx context.Context, force bool) {
	s.mu.Lock()
	ok, sig := s.needReload(s.clock(), force)
	if !ok || (s.loading && !force) {
		s.mu.Unlock()
		return
	}
	if sig.main == "" {
		if s.snap != nil {
			s.retire(s.snap)
			s.snap = nil
		}
		s.snapErr = errNoSnapshot
		s.mu.Unlock()
		return
	}
	s.loading = true
	s.mu.Unlock()

	start := time.Now()
	sn, err := openSnapshot(ctx, s.opt.SnapshotPath)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.loading = false
	if err != nil {
		s.opt.Logf("serve: snapshot %s: %v", s.opt.SnapshotPath, err)
		if s.snap == nil {
			s.snapErr = err
		}
		return
	}
	if s.closed {
		sn.close()
		return
	}
	s.opt.Logf("serve: snapshot loaded: %d items, %d problems in %v", len(sn.items), len(sn.problems), time.Since(start).Round(time.Millisecond))
	if s.snap != nil {
		s.retire(s.snap) // in-flight requests may still use it
	}
	s.snap, s.snapErr = sn, nil
}

// retire closes a replaced snapshot after a minute (in-flight requests may still use it); Close
// closes retired ones at once, so no handle survives the server (Windows cannot swap or delete
// an open file). Called with s.mu held.
func (s *Server) retire(old *snapshot) {
	s.retired = append(s.retired, old)
	time.AfterFunc(time.Minute, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for i, r := range s.retired {
			if r == old {
				s.retired = append(s.retired[:i], s.retired[i+1:]...)
				old.close()
				return
			}
		}
	})
}

// snapshot returns the current snapshot or errNoSnapshot.
func (s *Server) snapshot(ctx context.Context) (*snapshot, error) {
	s.reload(ctx, false)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snap == nil {
		if s.snapErr == nil {
			return nil, errNoSnapshot
		}
		return nil, s.snapErr
	}
	return s.snap, nil
}

// encoder loads the query encoder once; failures are retried after a minute.
func (s *Server) encoder(ctx context.Context) (Encoder, error) {
	s.encMu.Lock()
	defer s.encMu.Unlock()
	if s.enc != nil {
		return s.enc, nil
	}
	if s.encErr != nil && time.Since(s.encAt) < time.Minute {
		return nil, s.encErr
	}
	enc, err := s.opt.LoadEncoder(ctx)
	s.encAt = time.Now()
	if err != nil {
		s.encErr = fmt.Errorf("embedding model unavailable: %w", err)
		return nil, s.encErr
	}
	s.enc, s.encErr = enc, nil
	return enc, nil
}

func (s *Server) routes() {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/status", s.handleStatus)
	m.HandleFunc("GET /api/feed", s.handleFeed)
	m.HandleFunc("GET /api/item", s.handleItem)
	m.HandleFunc("GET /api/problems", s.handleProblems)
	m.HandleFunc("GET /api/problem", s.handleProblem)
	m.HandleFunc("GET /api/graph", s.handleGraph)
	m.HandleFunc("GET /api/search", s.handleSearch)
	m.HandleFunc("GET /api/idea", s.handleIdea)
	m.HandleFunc("GET /api/developments", s.handleDevelopments)
	m.HandleFunc("GET /api/foryou", s.handleForYou)
	m.HandleFunc("POST /api/feedback", s.handleFeedback)
	m.HandleFunc("GET /api/watchlist", s.handleWatchlist)
	m.HandleFunc("POST /api/watchlist", s.handleWatch)
	m.HandleFunc("POST /api/watchlist/seen", s.handleSeen)
	m.HandleFunc("POST /api/notes", s.handleNoteSave)
	m.HandleFunc("POST /api/notes/delete", s.handleNoteDelete)
	m.HandleFunc("GET /api/export", s.handleExport)
	m.HandleFunc("GET /api/prefs", s.handlePrefsGet)
	m.HandleFunc("POST /api/prefs", s.handlePrefsSet)
	m.HandleFunc("GET /api/llm", s.handleLLMGet)
	m.HandleFunc("POST /api/llm", s.handleLLMSet)
	m.HandleFunc("POST /api/llm/test", s.handleLLMTest)
	m.HandleFunc("GET /api/github", s.handleGitHubGet)
	m.HandleFunc("POST /api/github/login", s.handleGitHubLogin)
	m.HandleFunc("POST /api/github/logout", s.handleGitHubLogout)
	m.HandleFunc("POST /api/contribute", s.handleContribute)
	m.HandleFunc("POST /api/vote", s.handleVote)
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "unknown API endpoint")
	})
	static := http.FileServer(http.FS(s.opt.Static))
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		static.ServeHTTP(w, r)
	})
	s.mux = m
}

// --- JSON helpers ---

type apiError struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(apiError{Error: msg})
}

// writeDataErr maps snapshot errors: a missing snapshot is 503 with code "no_data" (the UI
// shows the "run lacuna update" state).
func (s *Server) writeDataErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoSnapshot) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(apiError{Error: "No data yet. Run `lacuna update` to download the latest snapshot.", Code: "no_data"})
		return
	}
	s.opt.Logf("serve: %v", err)
	writeErr(w, http.StatusInternalServerError, err.Error())
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	return dec.Decode(v)
}

// --- shared response types ---

type itemJSON struct {
	ID          string             `json:"id"`
	Kind        string             `json:"kind"`
	Title       string             `json:"title"`
	Summary     string             `json:"summary"`
	URL         string             `json:"url"`
	Date        *time.Time         `json:"date,omitempty"`
	Field       model.Field        `json:"field"`
	Fields      []model.Field      `json:"fields"`
	Tags        []string           `json:"tags"`
	Authors     []string           `json:"authors,omitempty"`
	MoreAuthors int                `json:"more_authors,omitempty"`
	Sources     []string           `json:"sources"`
	License     string             `json:"license"`
	Signals     map[string]float64 `json:"signals,omitempty"`
	Top         float32            `json:"top"`
	Impact      float32            `json:"impact"`
	Feedback    string             `json:"feedback,omitempty"` // star | hide
	Votes       *votesJSON         `json:"votes,omitempty"`
	Why         string             `json:"why,omitempty"` // For you: nearest starred item
	Similarity  float32            `json:"similarity,omitempty"`
}

type problemJSON struct {
	ID         string             `json:"id"`
	Title      string             `json:"title"`
	Statement  string             `json:"statement"`
	Fields     []model.Field      `json:"fields"`
	Status     string             `json:"status"`
	Source     string             `json:"source"`
	SourceURL  string             `json:"source_url"`
	Prize      string             `json:"prize,omitempty"`
	PrizeUSD   float64            `json:"prize_usd,omitempty"`
	Difficulty string             `json:"difficulty,omitempty"`
	LeanName   string             `json:"lean_name,omitempty"`
	Scores     map[string]float32 `json:"scores,omitempty"`
	Watched    bool               `json:"watched,omitempty"`
	Match      *idea.Hit          `json:"match,omitempty"`
	// Community marks text from GitHub contributions: "contributed" (a community problem) or
	// "corrected" (a community correction changed it). Untrusted text, maintainer-reviewed.
	Community string     `json:"community,omitempty"`
	Votes     *votesJSON `json:"votes,omitempty"`
	// Why lists the caller's concepts closest to the problem (idea search with concepts).
	Why []conceptMatch `json:"why,omitempty"`
}

// votesJSON are the community votes (GitHub issue reactions, collected daily; not part of
// the ranking).
type votesJSON struct {
	Up   int `json:"up"`
	Down int `json:"down"`
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"version":   version.Version,
		"data_dir":  s.opt.DataDir,
		"snapshot":  s.opt.SnapshotPath,
		"has_data":  false,
		"expander":  "",
		"watchlist": 0,
	}
	if x := s.ideaExpander(); x != nil {
		out["expander"] = x.Name()
	}
	if tok, _ := contrib.LoadToken(s.opt.DataDir); tok != nil {
		out["github"] = tok.Login
		if out["github"] == "" {
			out["github"] = "logged in"
		}
	}
	var n int
	_ = s.user.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM watchlist`).Scan(&n)
	out["watchlist"] = n
	sn, err := s.snapshot(r.Context())
	if err != nil {
		if !errors.Is(err, errNoSnapshot) {
			out["error"] = err.Error()
		}
		writeJSON(w, out)
		return
	}
	out["has_data"] = len(sn.items) > 0 || len(sn.problems) > 0
	out["items"] = len(sn.items)
	out["problems"] = len(sn.problems)
	out["ref_time"] = unixTime(sn.ref)
	out["built_at"] = sn.builtAt
	out["snapshot_mtime"] = sn.mtime.UTC()
	out["problem_counts"] = sn.counts
	out["watch_new"] = s.watchNew(r.Context(), sn)
	writeJSON(w, out)
}

// watchNew counts the items linked to watched problems that are new since each problem's last visit.
func (s *Server) watchNew(ctx context.Context, sn *snapshot) int {
	rows, err := s.user.DB.QueryContext(ctx, `SELECT owner_id, MAX(added_at, last_seen_at) FROM watchlist WHERE owner_kind = 'problem'`)
	if err != nil {
		return 0
	}
	type w struct {
		id   string
		seen int64
	}
	var ws []w
	for rows.Next() {
		var x w
		if rows.Scan(&x.id, &x.seen) == nil {
			ws = append(ws, x)
		}
	}
	rows.Close()
	n := 0
	for _, x := range ws {
		mv, err := sn.movement(ctx, x.id, x.seen, 1000)
		if err != nil {
			continue
		}
		for _, m := range mv {
			if m.New {
				n++
			}
		}
	}
	return n
}
