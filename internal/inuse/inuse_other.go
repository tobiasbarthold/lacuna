//go:build !windows

package inuse

import "os"

const needed = false

func openExclusive(p string) (*os.File, error) { return os.Create(p) }
