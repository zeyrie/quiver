// Package version holds build information for the quiver binaries. Values are set at build time with
// -ldflags "-X github.com/zeyrie/quiver/internal/version.Version=…".
package version

import "fmt"

var (
	// Version is the release version, e.g. "0.1.0". "dev" for local builds.
	Version = "dev"
	// Commit is the git commit the binary was built from.
	Commit = "none"
)

// String returns a one-line description for `--version` output.
func String() string {
	return fmt.Sprintf("%s (%s)", Version, Commit)
}
