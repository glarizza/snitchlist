// Package web holds HTTP handlers for the app.
package web

import (
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/glarizza/snitchlist/internal/store"
	"github.com/glarizza/snitchlist/internal/version"
)

// Healthz reports liveness and sync status.
// 200 when the DB is usable and a sync has succeeded at least once;
// 503 otherwise. Never exposes secrets.
func Healthz(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		type counts struct {
			Users    int `json:"users"`
			Requests int `json:"requests"`
			Media    int `json:"media"`
		}
		resp := struct {
			OK          bool    `json:"ok"`
			Reason      string  `json:"reason,omitempty"`
			Version     string  `json:"version"`
			LastSyncOK  string  `json:"lastSyncOkAt,omitempty"`
			LastAttempt string  `json:"lastSyncAttemptAt,omitempty"`
			Counts      *counts `json:"counts,omitempty"`
		}{Version: version.Short()}

		if err := db.PingContext(r.Context()); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			resp.OK, resp.Reason = false, "database unavailable"
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		lastOK, err := store.GetSetting(db, "last_sync_ok_at")
		if err != nil || lastOK == "" {
			w.WriteHeader(http.StatusServiceUnavailable)
			resp.OK, resp.Reason = false, "no successful sync yet"
			resp.LastAttempt, _ = store.GetSetting(db, "last_sync_attempt_at")
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		resp.OK, resp.LastSyncOK = true, lastOK
		// Live counts (not the sync's "added this pass" numbers).
		c := counts{}
		_ = db.QueryRowContext(r.Context(), `SELECT count(*) FROM users WHERE deleted = 0`).Scan(&c.Users)
		_ = db.QueryRowContext(r.Context(), `SELECT count(*) FROM requests WHERE deleted = 0`).Scan(&c.Requests)
		_ = db.QueryRowContext(r.Context(), `SELECT count(*) FROM eligible_media`).Scan(&c.Media)
		resp.Counts = &c
		_ = json.NewEncoder(w).Encode(resp)
	}
}
