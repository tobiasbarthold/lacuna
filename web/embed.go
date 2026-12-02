// Package web holds Lacuna's static UI (vanilla ES modules + CSS, no build step), embedded
// into the binary and served by internal/server.
package web

import "embed"

// FS holds index.html, the CSS and the ES modules.
//
//go:embed index.html *.css js
var FS embed.FS
