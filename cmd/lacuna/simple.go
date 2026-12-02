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

}
