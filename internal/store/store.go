// Package store opens the SQLite database and runs embedded migrations.
package store

import (
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/glarizza/snitchlist/migrations"
)

// Open opens (creating if needed) the SQLite database at path, applies
// pending migrations, and returns the handle. Callers should keep at most
// one open connection to avoid SQLite locking issues.
func Open(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	// foreign_keys is per-connection; with MaxOpenConns(1) this applies once.
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		db.Close()
		return nil, fmt.Errorf("enable foreign keys: %w", err)
	}
	if _, err := db.Exec("PRAGMA journal_mode = WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("enable WAL: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func migrate(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		name TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		var existing string
		err := db.QueryRow(`SELECT name FROM schema_migrations WHERE name = ?`, name).Scan(&existing)
		if err == nil {
			continue // already applied
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("check migration %s: %w", name, err)
		}
		body, err := migrations.FS.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}
		// Migrations that rebuild a referenced table must follow SQLite's
		// documented 12-step procedure, which needs foreign_keys OFF outside
		// the transaction (the pragma is a no-op inside one). Such migrations
		// begin with an "-- fk:off" marker line; we toggle the pragma around
		// their transaction and verify integrity afterwards.
		fkOff := strings.HasPrefix(strings.TrimSpace(string(body)), "-- fk:off")
		if fkOff {
			if _, err := db.Exec("PRAGMA foreign_keys = OFF"); err != nil {
				return fmt.Errorf("disable foreign keys for %s: %w", name, err)
			}
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", name, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(name, applied_at) VALUES (?, ?)`,
			name, time.Now().UTC().Format(time.RFC3339)); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %s: %w", name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", name, err)
		}
		if fkOff {
			if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
				return fmt.Errorf("re-enable foreign keys for %s: %w", name, err)
			}
			var violations int
			if err := db.QueryRow(
				`SELECT COUNT(*) FROM pragma_foreign_key_check()`).Scan(&violations); err != nil {
				return fmt.Errorf("integrity check after %s: %w", name, err)
			}
			if violations > 0 {
				return fmt.Errorf("migration %s left %d foreign key violations", name, violations)
			}
		}
	}
	return nil
}

// SetSetting stores a key/value pair in the settings table.
func SetSetting(db *sql.DB, key, value string) error {
	_, err := db.Exec(`INSERT INTO settings(key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// GetSetting reads a setting; returns "" and nil when absent.
func GetSetting(db *sql.DB, key string) (string, error) {
	var v string
	err := db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}
