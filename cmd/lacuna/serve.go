package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/idea"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/server"
)

func init() {
	register("serve", "run the web UI on localhost and open the browser", runServe)
}

// newExpander is set by the LLM package (F) to expand ideas into sub-queries; nil = embeddings only.
var newExpander func(dataDir string) (idea.Expander, error)

func runServe(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("serve", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	dbPath := fs.String("db", "", "snapshot database (default <data-dir>/data/lacuna.db)")
	port := fs.Int("port", 7878, "port on 127.0.0.1 (0 = any free port; a busy default falls back to a free one)")
	noBrowser := fs.Bool("no-browser", false, "do not open the browser")
	verbose := fs.Bool("v", false, "log requests and reloads to stderr")
	webDir := fs.String("web-dir", "", "serve the UI from this directory instead of the embedded files (UI development)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	dir, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	logf := func(string, ...any) {}
	if *verbose {
		logf = log.New(stderr, "", log.LstdFlags).Printf
	}
	opt := server.Options{DataDir: dir, SnapshotPath: *dbPath, Logf: logf}
	if *webDir != "" {
		opt.Static = os.DirFS(*webDir)
	}
	if newExpander != nil {
		if x, err := newExpander(dir); err != nil {
			fmt.Fprintf(stderr, "lacuna serve: idea expansion disabled: %v\n", err)
		} else if x != nil {
			opt.Expander = x
		}
	}
	srv, err := server.New(ctx, opt)
	if err != nil {
		return err
	}
	defer srv.Close()
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil && *port != 0 {
		fmt.Fprintf(stderr, "lacuna serve: port %d busy, using a free port\n", *port)
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return err
	}
	url := "http://" + ln.Addr().String() + "/"
	fmt.Fprintf(stdout, "Lacuna is running at %s (data: %s). Press Ctrl+C to stop.\n", url, dir)
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	if !*noBrowser {
		if err := openBrowser(url); err != nil {
			fmt.Fprintf(stderr, "lacuna serve: could not open a browser (%v); open %s yourself\n", err, url)
		}
	}
	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return hs.Shutdown(sctx)
	}
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}
