// Package version holds the GoLLM-API version, following the
// gopencode pattern: the git tag is the single source of truth
// and release builds inject it at build time via ldflags
// (-X app/internal/version.Version=<version>, without leading v).
// A local build without those flags prints "dev".
package version

var Version = "dev"

// String returns the version with a leading v for releases
// ("v0.1.0"), or "dev" for local builds.
func String() string {
	if Version == "" || Version == "dev" {
		return "dev"
	}
	return "v" + Version
}
