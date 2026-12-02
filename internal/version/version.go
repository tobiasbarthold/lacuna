// Package version holds build metadata, set via -ldflags at build time.
package version

// Version is the Lacuna release version. Overridden with
// -ldflags "-X github.com/tobiasbarthold/lacuna/internal/version.Version=v1.2.3".
var Version = "0.0.0-dev"

// Commit is the git commit the binary was built from (optional).
var Commit = ""

// RepoURL is the public home of the project, used in the User-Agent.
const RepoURL = "https://github.com/tobiasbarthold/lacuna"

// UserAgent returns the identifying User-Agent for all outgoing HTTP requests.
func UserAgent() string {
	return "lacuna/" + Version + " (+" + RepoURL + ")"
}
