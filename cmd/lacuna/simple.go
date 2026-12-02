package main

import (
	"context"
	"fmt"
	"io"
	"runtime"

	"github.com/tobiasbarthold/lacuna/internal/version"
)

func init() {
	register("version", "print the version", func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
		fs := newFlagSet("version", stderr, "")
		if err := parseFlags(fs, args); err != nil {
			return err
		}
		v := "lacuna " + version.Version
		if version.Commit != "" {
			v += " (" + version.Commit + ")"
		}
		fmt.Fprintf(stdout, "%s %s/%s %s\n", v, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return nil
	})

	// Commands implemented by later work packages.
	for _, c := range []struct{ name, summary string }{
		{"serve", "run the web UI on localhost and open the browser"},
		{"mcp", "run the stdio MCP server for agents"},
		{"link", "link papers and problems (embeddings, graph, PageRank)"},
		{"rank", "compute rankings"},
		{"update", "download the latest data snapshot"},
		{"snapshot", "build or verify a data snapshot"},
	} {
		name := c.name
		register(name, c.summary, func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			fmt.Fprintf(stdout, "lacuna %s: not implemented yet\n", name)
			return nil
		})
	}
}
