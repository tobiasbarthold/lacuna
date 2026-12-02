package store

import (
	"fmt"
	"path/filepath"
	"strings"
)

// FileURI returns the SQLite URI filename of path with an optional query ("mode=ro&…"):
// the path is percent-escaped where SQLite's URI parser would misread it ('%', '?', '#',
// spaces and control bytes), uses forward slashes, and gets an empty authority when it is
// absolute ("file:///home/u/x.db", "file:///C:/Users/u/x.db", "file:////server/share/x.db"),
// so a data directory like "~/data #1" or "C:\Users\a?b" opens the right file.
func FileURI(path, query string) string {
	p := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" && !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/x → /C:/x (SQLite drops the slash before a drive letter on Windows)
	}
	var b strings.Builder
	b.WriteString("file:")
	if strings.HasPrefix(p, "/") {
		b.WriteString("//")
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '%' || c == '?' || c == '#' || c == ' ' || c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, "%%%02X", c)
		default:
			b.WriteByte(c)
		}
	}
	if query != "" {
		b.WriteString("?" + query)
	}
	return b.String()
}
