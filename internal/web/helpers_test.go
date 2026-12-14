package web

import (
	"database/sql"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/glarizza/snitchlist/internal/store"
)

// withPinCookie attaches a valid pin-binding cookie so callback tests
// exercise the bound flow (spec ai-specs/20261214-forensic-logging-and-auth-
// hardening.md §approach 4).
func withPinCookie(req *http.Request, app *App, pin int64) *http.Request {
	req.AddCookie(&http.Cookie{Name: pinCookieName, Value: app.pinToken(pin)})
	return req
}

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
