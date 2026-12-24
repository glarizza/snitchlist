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

// Open opens (creating if absent) the log file in dir for appending. It
// never truncates: an existing file — the normal case on every deploy —
// keeps its history and receives new lines after the old ones.
func Open(dir string) (*os.File, error) {
	if dir == "" {
		return nil, fmt.Errorf("logfile: empty directory")
	}
	path := filepath.Join(dir, Name)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return nil, fmt.Errorf("logfile: open %s: %w", path, err)
	}
	return f, nil
}
