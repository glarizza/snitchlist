package web

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/glarizza/seerr-guess-who/internal/store"
)

// insertUser adds a minimal user row so FK references resolve in tests.
func insertUser(t *testing.T, db *sql.DB, id int, name string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO users (id, display_name, synced_at) VALUES (?, ?, '2026-12-11T00:00:00Z')`, id, name)
	if err != nil {
		t.Fatal(err)
	}
}

// openWebTestDB returns a migrated temp database, closed at test end.
func openWebTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
