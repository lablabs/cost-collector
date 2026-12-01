// Package version holds build metadata. The build sets the values with -ldflags.
package version

// These values are set at build time:
//
//	-ldflags "-X github.com/lablabs/cost-collector/internal/version.Version=v1.2.3"
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// String returns a one-line description of the build.
func String() string {
	return Version + " (commit " + Commit + ", built " + Date + ")"
}
