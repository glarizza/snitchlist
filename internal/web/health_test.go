package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/glarizza/snitchlist/internal/store"
)

// doHealth issues GET /healthz; when sess != nil the request carries a valid
// session in context (exactly what withSession injects), exercising the
// verbose payload. Anonymous callers get the minimal one (hardening design
// C1).
func doHealth(t *testing.T, db *sql.DB, sess *Session) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	if sess != nil {
		req = req.WithContext(context.WithValue(req.Context(), ctxSession, *sess))
	}
	w := httptest.NewRecorder()
	Healthz(db)(w, req)
	return w
}

// sessionForUser returns a real session for the seeded user (seedCounts owns
// the user row).
func sessionForUser(t *testing.T, db *sql.DB) *Session {
	t.Helper()
	sess, err := (&Sessions{DB: db}).Create(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	return &sess
}

// seedCounts adds the user plus one request-media triple so live counts are
// assertable (and FK references resolve).
func seedCounts(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT OR IGNORE INTO users (id, display_name, synced_at)
		VALUES (1, 'Alice', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (1, 550, 'movie', 'Movie 550', 2020, '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at, deleted)
		VALUES (10, 1, 1, 2, '2026-03-01T00:00:00Z', '2026-12-11T00:00:00Z', 0)`); err != nil {
		t.Fatal(err)
	}
}

func TestHealthzUnauthenticatedMinimal(t *testing.T) {
	db := openWebTestDB(t)
	if err := store.SetSetting(db, "last_sync_ok_at", "2026-12-11T21:00:00Z"); err != nil {
		t.Fatal(err)
	}
	seedCounts(t, db)
	w := doHealth(t, db, nil)
	if w.Code != http.StatusOK {
		t.Errorf("code = %d, want 200", w.Code)
	}
	// Minimal truth only: no version, no counts, no sync telemetry.
	if body := strings.TrimSpace(w.Body.String()); body != `{"ok":true}` {
		t.Errorf("anonymous body = %s, want {\"ok\":true}", body)
	}
}

func TestHealthzAuthenticatedVerbose(t *testing.T) {
	db := openWebTestDB(t)
	if err := store.SetSetting(db, "last_sync_ok_at", "2026-12-11T21:00:00Z"); err != nil {
		t.Fatal(err)
	}
	seedCounts(t, db)
	sess := sessionForUser(t, db)
	w := doHealth(t, db, sess)
	if w.Code != http.StatusOK {
		t.Errorf("code = %d, want 200", w.Code)
	}
	var resp struct {
		OK         bool   `json:"ok"`
		Version    string `json:"version"`
		LastSyncOK string `json:"lastSyncOkAt"`
		Counts     struct {
			Users    int `json:"users"`
			Requests int `json:"requests"`
			Media    int `json:"media"`
		} `json:"counts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Version == "" || resp.LastSyncOK == "" {
		t.Errorf("session body missing verbose fields: %s", w.Body.String())
	}
	if resp.Counts.Users != 1 || resp.Counts.Requests != 1 || resp.Counts.Media != 1 {
		t.Errorf("counts = %+v", resp.Counts)
	}
}

func TestHealthzNoSyncYet(t *testing.T) {
	db := openWebTestDB(t)
	w := doHealth(t, db, nil)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("code = %d, want 503", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["ok"] != false || resp["reason"] != "no successful sync yet" {
		t.Errorf("body = %s", w.Body.String())
	}
}

func TestHealthzNeverLeaksEnv(t *testing.T) {
	db := openWebTestDB(t)
	w := doHealth(t, db, nil)
	for _, secret := range []string{"SEERR", "API_KEY", "api_key"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Errorf("healthz body leaks %q", secret)
		}
	}
}
