package store

import (
	"database/sql"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glarizza/snitchlist/migrations"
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

// TestRoundsCustomGameColumns pins migration 0027 (spec 20261218-custom-game,
// CG8): a fresh database carries the custom-game columns on rounds with the
// right shape — mode NOT NULL defaulting to 'classic', custom_types and
// round_length nullable with no default.
func TestRoundsCustomGameColumns(t *testing.T) {
	db := openTemp(t)
	type col struct {
		notnull int
		dflt    sql.NullString
	}
	got := map[string]col{}
	rows, err := db.Query(`SELECT name, "notnull", dflt_value FROM pragma_table_info('rounds')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var c col
		if err := rows.Scan(&name, &c.notnull, &c.dflt); err != nil {
			t.Fatal(err)
		}
		got[name] = c
	}
	mode, ok := got["mode"]
	if !ok {
		t.Fatal("rounds.mode missing")
	}
	if mode.notnull != 1 {
		t.Errorf("rounds.mode notnull = %d, want 1", mode.notnull)
	}
	if !mode.dflt.Valid || mode.dflt.String != "'classic'" {
		t.Errorf("rounds.mode default = %v, want 'classic'", mode.dflt)
	}
	for _, name := range []string{"custom_types", "round_length"} {
		c, ok := got[name]
		if !ok {
			t.Errorf("rounds.%s missing", name)
			continue
		}
		if c.notnull != 0 {
			t.Errorf("rounds.%s notnull = %d, want 0", name, c.notnull)
		}
		if c.dflt.Valid {
			t.Errorf("rounds.%s default = %v, want NULL", name, c.dflt)
		}
	}
}

// TestCustomGameMigrationBackfillsExistingRounds pins the CG8 invariant that
// history stays honest: a round that predates the custom-game migration comes
// out mode='classic' with NULL config (SQLite fills existing rows with the
// ADD COLUMN default).
func TestCustomGameMigrationBackfillsExistingRounds(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "backfill.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE rounds (
		id INTEGER PRIMARY KEY, player_id INTEGER, started_at TEXT, ended_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO rounds (id, player_id, started_at)
		VALUES (1, 1, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	body, err := migrations.FS.ReadFile("0027_custom_game.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(body)); err != nil {
		t.Fatal(err)
	}
	var mode string
	var customTypes sql.NullString
	var roundLength sql.NullInt64
	if err := db.QueryRow(`SELECT mode, custom_types, round_length
		FROM rounds WHERE id = 1`).Scan(&mode, &customTypes, &roundLength); err != nil {
		t.Fatal(err)
	}
	if mode != "classic" {
		t.Errorf("existing round mode = %q, want classic", mode)
	}
	if customTypes.Valid || roundLength.Valid {
		t.Errorf("existing round config = (%v, %v), want (NULL, NULL)", customTypes, roundLength)
	}
}
