package version

import "testing"

// withStamp sets the stamp-able vars for a test and restores them after.
func withStamp(t *testing.T, ver, commit, branch, date, build string) {
	t.Helper()
	ov, oc, ob, od, om := Version, GitCommit, GitBranch, BuildDate, Build
	Version, GitCommit, GitBranch, BuildDate, Build = ver, commit, branch, date, build
	t.Cleanup(func() { Version, GitCommit, GitBranch, BuildDate, Build = ov, oc, ob, od, om })
}

func TestStamped(t *testing.T) {
	withStamp(t, "dev", "unknown", "unknown", "", "source")
	if Stamped() {
		t.Error("source build must report unstamped")
	}
	withStamp(t, "0.1.0", "ede14e2", "main", "2026-12-12T18:03:11Z", "dev")
	if !Stamped() {
		t.Error("stamped build must report stamped")
	}
}

func TestShortSource(t *testing.T) {
	withStamp(t, "dev", "unknown", "unknown", "", "source")
	want := "snitchlist dev (commit unknown, un-stamped)"
	if got := Short(); got != want {
		t.Errorf("Short() = %q, want %q", got, want)
	}
}

func TestShortDevIncludesBranch(t *testing.T) {
	withStamp(t, "0.1.0", "ede14e2", "main", "2026-12-12T18:03:11Z", "dev")
	want := "snitchlist 0.1.0 (commit ede14e2, branch main, built 2026-12-12T18:03:11Z, local build)"
	if got := Short(); got != want {
		t.Errorf("Short() = %q, want %q", got, want)
	}
}

func TestShortDevNoBranch(t *testing.T) {
	// git unavailable at build time: branch is "unknown" and is omitted.
	withStamp(t, "0.1.0", "unknown", "unknown", "2026-12-12T18:03:11Z", "dev")
	want := "snitchlist 0.1.0 (commit unknown, built 2026-12-12T18:03:11Z, local build)"
	if got := Short(); got != want {
		t.Errorf("Short() = %q, want %q", got, want)
	}
}

func TestShortRelease(t *testing.T) {
	withStamp(t, "0.1.0", "ede14e2", "HEAD", "2026-12-12T18:03:11Z", "release")
	want := "snitchlist 0.1.0 (commit ede14e2, built 2026-12-12T18:03:11Z, release)"
	if got := Short(); got != want {
		t.Errorf("Short() = %q, want %q", got, want)
	}
}

func TestFooterSource(t *testing.T) {
	withStamp(t, "dev", "unknown", "unknown", "", "source")
	want := "SnitchList · dev (un-stamped)"
	if got := Footer(); got != want {
		t.Errorf("Footer() = %q, want %q", got, want)
	}
}

func TestFooterDev(t *testing.T) {
	withStamp(t, "0.1.0", "ede14e2", "main", "2026-12-12T18:03:11Z", "dev")
	want := "SnitchList v0.1.0 · dev build · branch main @ ede14e2 · 2026-12-12T18:03:11Z"
	if got := Footer(); got != want {
		t.Errorf("Footer() = %q, want %q", got, want)
	}
}

func TestFooterDevNoDate(t *testing.T) {
	// Stamped version+commit but no date (e.g. hand-rolled ldflags): the
	// date segment is omitted rather than printed empty.
	withStamp(t, "0.1.0", "ede14e2", "main", "", "dev")
	want := "SnitchList v0.1.0 · dev build · branch main @ ede14e2"
	if got := Footer(); got != want {
		t.Errorf("Footer() = %q, want %q", got, want)
	}
}

func TestFooterRelease(t *testing.T) {
	withStamp(t, "0.1.0", "ede14e2", "HEAD", "2026-12-12T18:03:11Z", "release")
	want := "SnitchList v0.1.0 · release"
	if got := Footer(); got != want {
		t.Errorf("Footer() = %q, want %q", got, want)
	}
}

func TestLinesAllModes(t *testing.T) {
	withStamp(t, "0.1.0", "ede14e2", "main", "2026-12-12T18:03:11Z", "dev")
	lines := Lines("go1.26.12", "linux", "arm64")
	if len(lines) != 7 {
		t.Fatalf("Lines() returned %d lines: %v", len(lines), lines)
	}
	for i, want := range []string{
		"snitchlist 0.1.0",
		"  commit:   ede14e2",
		"  branch:   main",
		"  built:    2026-12-12T18:03:11Z",
		"  go:       go1.26.12",
		"  platform: linux/arm64",
		"  build:    local build",
	} {
		if lines[i] != want {
			t.Errorf("line %d = %q, want %q", i, lines[i], want)
		}
	}

	withStamp(t, "dev", "unknown", "unknown", "", "source")
	lines = Lines("go1.26.12", "darwin", "amd64")
	if lines[0] != "snitchlist dev" || lines[len(lines)-1] != "  build:    source (un-stamped)" {
		t.Errorf("source Lines() = %v", lines)
	}
}
