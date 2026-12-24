// Package logfile opens the durable copy of the log stream: an append-only
// file whose lifetime is not the container's. The app's stdout stream is
// untouched — docker and the operations console keep reading it — so this
// package exists so a deploy cannot take history with it.
package logfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// Name is the file the sink writes inside LOG_DIR.
const Name = "snitchlist.log"

// AccessName is the dedicated per-request access log inside LOG_DIR
// (hardening design C5). Kept in its own file so scanner volume cannot bury
// application events, and so host-side forensics can grep/tail it directly.
const AccessName = "access.log"

// Open opens (creating if absent) the log file in dir for appending. It
// never truncates: an existing file — the normal case on every deploy —
// keeps its history and receives new lines after the old ones.
func Open(dir string) (*os.File, error) { return openNamed(dir, Name) }

// OpenAccess opens the per-request access log beside the app log.
func OpenAccess(dir string) (*os.File, error) { return openNamed(dir, AccessName) }

func openNamed(dir, name string) (*os.File, error) {
	if dir == "" {
		return nil, fmt.Errorf("logfile: empty directory")
	}
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return nil, fmt.Errorf("logfile: open %s: %w", path, err)
	}
	return f, nil
}
