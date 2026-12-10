// Package version holds build metadata injected at link time via -ldflags.
package version

import "fmt"

var (
	// Version is the semantic version of this build.
	Version = "0.0.0-dev"
	// Commit is the git commit the build was made from.
	Commit = "none"
	// Date is the build timestamp (RFC 3339).
	Date = "unknown"
)

// String renders the full version line printed by `portal version`.
func String() string {
	return fmt.Sprintf("portal %s (%s, built %s)", Version, Commit, Date)
}
