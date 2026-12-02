// Package inuse marks a snapshot database as open by a running Lacuna process, so that
// `lacuna update` can tell the user to stop it instead of failing halfway through the swap.
//
// Windows cannot rename over or delete a file another process has open without
// FILE_SHARE_DELETE, which SQLite never grants. Each process that keeps the snapshot open
// (`lacuna serve`, `lacuna mcp`, the desktop app) holds "<db>.inuse-<pid>" open without that
// share flag; Busy tries to delete every marker: a stale one (crashed process) goes away, a
// held one refuses. On other systems the swap works while the file is open (the old inode
// lives on), so markers are not needed and Busy reports nothing.
package inuse

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Marker returns the marker path of this process for db.
func Marker(db string) string { return fmt.Sprintf("%s.inuse-%d", db, os.Getpid()) }

// ErrBusy is returned (wrapped) by Check when other processes hold the database.
var ErrBusy = errors.New("the snapshot database is in use")

// Check returns an error wrapping ErrBusy that names the processes holding db.
func Check(db string) error {
	pids := Busy(db)
	if len(pids) == 0 {
		return nil
	}
	return fmt.Errorf("%w by a running Lacuna (process %s: `lacuna serve`, `lacuna mcp` started by an AI client, or the desktop app). "+
		"Windows cannot replace a file that is open: stop it (for MCP: quit the AI client), run `lacuna update` again, then restart it",
		ErrBusy, strings.Join(pids, ", "))
}

// Busy lists the pids whose markers for db are held open (Windows; nil elsewhere). Stale
// markers are removed.
func Busy(db string) []string {
	if !needed {
		return nil
	}
	matches, _ := filepath.Glob(db + ".inuse-*")
	own := Marker(db)
	var pids []string
	for _, m := range matches {
		if m == own {
			continue
		}
		if err := os.Remove(m); err != nil && !os.IsNotExist(err) {
			pids = append(pids, strings.TrimPrefix(m, db+".inuse-"))
		}
	}
	sort.Strings(pids)
	return pids
}

// Hold creates and holds this process's marker for db until release is called (a no-op
// outside Windows).
func Hold(db string) (release func(), err error) {
	if !needed {
		return func() {}, nil
	}
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		return func() {}, err
	}
	p := Marker(db)
	f, err := openExclusive(p)
	if err != nil {
		return func() {}, err
	}
	return func() {
		f.Close()
		os.Remove(p)
	}, nil
}
