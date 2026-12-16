package logfile

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The deploy case: the file already exists when the container starts. The
// second open must append, never stomp.
func TestAppendAcrossReopens(t *testing.T) {
	dir := t.TempDir()
	f1, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f1, "first deploy line\n"); err != nil {
		t.Fatal(err)
	}
	f1.Close()
	f2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f2, "second deploy line\n"); err != nil {
		t.Fatal(err)
	}
	f2.Close()
	b, err := os.ReadFile(filepath.Join(dir, Name))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.Contains(got, "first deploy line") || !strings.Contains(got, "second deploy line") {
		t.Fatalf("history not preserved across reopen: %q", got)
	}
	if !strings.HasPrefix(got, "first deploy line") {
		t.Error("old history was reordered or truncated")
	}
}

func TestCreateOnMissing(t *testing.T) {
	dir := t.TempDir()
	f, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := os.Stat(filepath.Join(dir, Name)); err != nil {
		t.Errorf("file not created: %v", err)
	}
}

func TestUnwritableDirErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if _, err := Open(dir); err == nil {
		t.Fatal("want error opening in unwritable dir")
	}
}
