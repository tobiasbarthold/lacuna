package main

import (
	"context"
	"fmt"
	"io"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tobiasbarthold/lacuna/internal/mcpserver"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/server"
	"github.com/tobiasbarthold/lacuna/internal/version"
)

func init() {
	register("mcp", "run the stdio MCP server for agents (Claude Code, opencode, Claude Desktop …; docs/mcp.md)", runMCP)
}

// mcpTransport is the transport of `lacuna mcp` (tests swap it).
var mcpTransport = func() mcp.Transport { return &mcp.StdioTransport{} }

func runMCP(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("mcp", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	dbPath := fs.String("db", "", "snapshot database (default <data-dir>/data/lacuna.db)")
	lf := addLLMFlags(fs)
	verbose := fs.Bool("v", false, "log to stderr (stdout carries the MCP protocol)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	dir, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	logf := func(string, ...any) {}
	if *verbose {
		logf = log.New(stderr, "lacuna mcp: ", log.LstdFlags).Printf
	}
	opt := server.Options{DataDir: dir, SnapshotPath: *dbPath, Logf: logf}
	if b, err := openLLM(ctx, dir, *lf); err != nil {
		fmt.Fprintf(stderr, "lacuna mcp: idea expansion disabled: %v\n", err)
	} else if b != nil {
		opt.Expander = &llmExpander{b}
	}
	api, err := server.New(ctx, opt)
	if err != nil {
		return err
	}
	defer api.Close()
	logf("serving %s over stdio", dir)
	return mcpserver.New(api, version.Version).Run(ctx, mcpTransport())
}
