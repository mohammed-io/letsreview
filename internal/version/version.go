// Package version holds the release identity of the letsreview binary.
// scripts/release.sh rewrites Version when cutting a release; release builds
// stamp Commit and Date at link time via -ldflags -X.
package version

// Version is the release tag (e.g. "v0.1.0"). A plain `go build .` leaves it
// at the value last written by scripts/release.sh.
var Version = "v0.0.5"

// Commit and Date are injected at link time:
//
//	-ldflags "-X github.com/mohammed-io/letsreview/internal/version.Commit=$GITHUB_SHA \
//	          -X github.com/mohammed-io/letsreview/internal/version.Date=$BUILD_DATE"
//
// scripts/release.sh build stamps both for every release artifact; Commit
// stays empty in unstamped source builds (see versionString in main.go).
var (
	Commit = ""
	Date   = ""
)
