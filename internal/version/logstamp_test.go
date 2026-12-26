package version

import (
	"log/slog"
	"testing"
)

// TestLogStamp pins the log build-identity attrs (spec
// 20261225-log-version-stamp.md): exactly version + commit, carrying the
// stamped values (or the honest sentinels on source builds).
func TestLogStamp(t *testing.T) {
	attrs := LogStamp()
	if len(attrs) != 2 {
		t.Fatalf("LogStamp attrs = %d, want 2", len(attrs))
	}
	got := map[string]string{}
	for _, a := range attrs {
		attr, ok := a.(slog.Attr)
		if !ok {
			t.Fatalf("LogStamp arg %v is not a slog.Attr", a)
		}
		got[attr.Key] = attr.Value.String()
	}
	if got["version"] != Version || got["commit"] != GitCommit {
		t.Errorf("LogStamp = %v, want version=%s commit=%s", got, Version, GitCommit)
	}
}
