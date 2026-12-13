package web

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/glarizza/seerr-guess-who/internal/store"
)

func doHealth(db *sql.DB) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	Healthz(db)(w, req)
	return w
}

func TestHealthzNoSyncYet(t *testing.T) {
	db := openWebTestDB(t)
	w := doHealth(db)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("code = %d, want 503", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["ok"] != false {
		t.Errorf("body = %s", w.Body.String())
	}
}

func TestHealthzAfterSync(t *testing.T) {
	db := openWebTestDB(t)
	if err := store.SetSetting(db, "last_sync_ok_at", "2026-12-11T21:00:00Z"); err != nil {
		t.Fatal(err)
	}
	// Counts are now LIVE (queried, not read from the sync's report):
	// seed a user + request + eligible media to assert against.
	if _, err := db.Exec(`INSERT INTO users (id, display_name, request_count, deleted, synced_at)
		VALUES (1, 'Alice', 5, 0, '2026-12-11T00:00:00Z')`); err != nil {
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
	w := doHealth(db)
	if w.Code != http.StatusOK {
		t.Errorf("code = %d, want 200", w.Code)
	}
	var resp struct {
		OK     bool `json:"ok"`
		Counts struct {
			Users    int `json:"users"`
			Requests int `json:"requests"`
			Media    int `json:"media"`
		} `json:"counts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Counts.Users != 1 || resp.Counts.Requests != 1 || resp.Counts.Media != 1 {
		t.Errorf("body = %s", w.Body.String())
	}
}

func TestHealthzNeverLeaksEnv(t *testing.T) {
	db := openWebTestDB(t)
	w := doHealth(db)
	for _, secret := range []string{"SEERR", "API_KEY", "api_key"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Errorf("healthz body leaks %q", secret)
		}
	}
}
