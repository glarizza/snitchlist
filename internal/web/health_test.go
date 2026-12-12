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

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/h.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func doHealth(db *sql.DB) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	Healthz(db)(w, req)
	return w
}

func TestHealthzNoSyncYet(t *testing.T) {
	db := testDB(t)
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
	db := testDB(t)
	if err := store.SetSetting(db, "last_sync_ok_at", "2026-12-11T21:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(db, "last_sync_counts", `{"users":3,"requests":42,"media":40}`); err != nil {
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
	if !resp.OK || resp.Counts.Users != 3 || resp.Counts.Requests != 42 || resp.Counts.Media != 40 {
		t.Errorf("body = %s", w.Body.String())
	}
}

func TestHealthzNeverLeaksEnv(t *testing.T) {
	db := testDB(t)
	w := doHealth(db)
	for _, secret := range []string{"SEERR", "API_KEY", "api_key"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Errorf("healthz body leaks %q", secret)
		}
	}
}