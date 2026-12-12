package store

import (
	"database/sql"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glarizza/seerr-guess-who/migrations"
)

func openTemp(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "sub", "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestOpenAppliesMigrations(t *testing.T) {
	db := openTemp(t)
	for _, table := range []string{"users", "media", "requests", "settings", "schema_migrations"} {
		var n int
		err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("table %s missing", table)
		}
	}
}

func TestMigrationsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	db2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var n int
	if err := db2.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			want++
		}
	}
	if n != want {
		t.Errorf("schema_migrations rows = %d, want %d (no re-apply)", n, want)
	}
}

func TestWALMode(t *testing.T) {
	db := openTemp(t)
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
}

func TestSettings(t *testing.T) {
	db := openTemp(t)
	v, err := GetSetting(db, "nope")
	if err != nil || v != "" {
		t.Errorf("GetSetting missing = (%q, %v)", v, err)
	}
	if err := SetSetting(db, "k", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := SetSetting(db, "k", "v2"); err != nil {
		t.Fatal(err)
	}
	v, err = GetSetting(db, "k")
	if err != nil || v != "v2" {
		t.Errorf("GetSetting = (%q, %v), want v2", v, err)
	}
}

func TestUsersSchemaColumns(t *testing.T) {
	db := openTemp(t)
	rows, err := db.Query(`SELECT name FROM pragma_table_info('users')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols[c] = true
	}
	for _, want := range []string{"id", "plex_id", "display_name", "avatar_url", "email",
		"is_admin", "opted_out", "deleted", "synced_at", "request_count"} {
		if !cols[want] {
			t.Errorf("users.%s missing", want)
		}
	}
}
