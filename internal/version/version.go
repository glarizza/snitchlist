// Package version holds the build-stamp fields and the helpers that format
// them.
//
// The vars default to "unset"-style sentinels so that a source-built binary
// (`go build` with no -ldflags) honestly reports that it is NOT a stamped
// build, rather than lying with a zero/empty value.
//
// At local or release build time the values are injected with -ldflags -X
// (see the Makefile / Dockerfile / phase-2 goreleaser):
//
//	go build -ldflags "-X github.com/glarizza/snitchlist/internal/version.Version=<semver from VERSION> \
//	                    -X github.com/glarizza/snitchlist/internal/version.GitCommit=ede14e2 \
//	                    -X github.com/glarizza/snitchlist/internal/version.GitBranch=main \
//	                    -X github.com/glarizza/snitchlist/internal/version.BuildDate=2026-12-12T18:03:11Z \
//	                    -X github.com/glarizza/snitchlist/internal/version.Build=dev"
//
// Design doc: ai-specs/20261212-snitchlist-versioning.md.
package version

import (
	"fmt"
	"log/slog"
)

// Stamp-able fields. Overwritten by -ldflags -X at build time.
var (
	Version   = "dev"     // semver (VERSION file); "dev" when source-built
	GitCommit = "unknown" // git --short hash; "unknown" when source-built
	GitBranch = "unknown" // branch HEAD was built from; "unknown" when source-built
	BuildDate = ""        // RFC3339 build time; "" when source-built
	Build     = "source"  // "source" | "dev" (make/docker via make) | "release" (goreleaser/CI)
)

// LogStamp returns the build-identity attributes attached to every app-log
// record so errors can be correlated with the binary that produced them
// (spec 20261225-log-version-stamp.md). The access log stamps the same two
// fields in the logging middleware instead; branch and mode stay out by
// design (prod is always main/tag). Returned as []any so callers can spread
// it straight into slog's variadic With/Info arguments.
func LogStamp() []any {
	return []any{
		slog.String("version", Version),
		slog.String("commit", GitCommit),
	}
}

// Stamped reports whether this binary carries a real version stamp (its
// semantic VERSION was not left at the default "dev"). A `make build` binary
// IS stamped; a bare `go build` is not. Stamped() does NOT distinguish a
// release from a local build; that is the job of Build / stampNote().
func Stamped() bool { return Version != "dev" }

// builtString is BuildDate, or the sentinel "un-stamped" when it was not
// injected at build time.
func builtString() string {
	if BuildDate == "" {
		return "un-stamped"
	}
	return BuildDate
}

// stampNote classifies the build by its mode (same mapping as ggt).
func stampNote() string {
	switch Build {
	case "release":
		return "release"
	case "dev":
		return "local build"
	default:
		// "source" or an un-injected mode var. If a version/commit stamp got
		// injected but the mode did not, say so honestly rather than claiming
		// "release".
		if Stamped() {
			return "stamped (unmarked mode)"
		}
		return "source (un-stamped)"
	}
}

// Short is the one-line identity, used by the startup log line and the
// /healthz JSON. Dev builds carry the branch; releases stay clean.
func Short() string {
	if Build == "release" {
		return fmt.Sprintf("snitchlist %s (commit %s, built %s, release)", Version, GitCommit, builtString())
	}
	if Build == "dev" {
		if GitBranch != "" && GitBranch != "unknown" {
			return fmt.Sprintf("snitchlist %s (commit %s, branch %s, built %s, local build)",
				Version, GitCommit, GitBranch, builtString())
		}
		return fmt.Sprintf("snitchlist %s (commit %s, built %s, local build)",
			Version, GitCommit, builtString())
	}
	return fmt.Sprintf("snitchlist %s (commit %s, %s)", Version, GitCommit, builtString())
}

// Footer is the UI identity line shown in the page footer and on Settings
// (design doc §2.4). Release builds show a clean version; dev builds show
// the developer info (branch @ commit, build date).
func Footer() string {
	switch Build {
	case "release":
		return fmt.Sprintf("SnitchList v%s · release", Version)
	case "dev":
		s := fmt.Sprintf("SnitchList v%s · dev build", Version)
		if GitBranch != "" && GitBranch != "unknown" {
			s += fmt.Sprintf(" · branch %s @ %s", GitBranch, GitCommit)
		} else {
			s += fmt.Sprintf(" · commit %s", GitCommit)
		}
		if BuildDate != "" {
			s += " · " + BuildDate
		}
		return s
	default:
		if Stamped() {
			return fmt.Sprintf("SnitchList v%s · %s", Version, stampNote())
		}
		return "SnitchList · dev (un-stamped)"
	}
}

// Lines is the rich multi-line identity for debugging (kept from the ggt
// pattern; no CLI subcommand consumes it — SnitchList is a server). The
// caller supplies runtime-derived values so this package stays free of an
// import on `runtime` and tests can assert exact formatting.
func Lines(goVersion, goos, goarch string) []string {
	lines := []string{
		"snitchlist " + Version,
		"  commit:   " + GitCommit,
	}
	if GitBranch != "" && GitBranch != "unknown" {
		lines = append(lines, "  branch:   "+GitBranch)
	}
	lines = append(lines,
		"  built:    "+builtString(),
		"  go:       "+goVersion,
		"  platform: "+goos+"/"+goarch,
		"  build:    "+stampNote(),
	)
	return lines
}
