// Package web holds HTTP handlers for the app.
package web

import (
	"database/sql"
	"encoding/json"
	"net/http"

	"github.com/glarizza/seerr-guess-who/internal/store"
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
			LastSyncOK  string  `json:"lastSyncOkAt,omitempty"`
			LastAttempt string  `json:"lastSyncAttemptAt,omitempty"`
			Counts      *counts `json:"counts,omitempty"`
		}{}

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
		if raw, _ := store.GetSetting(db, "last_sync_counts"); raw != "" {
			var c counts
			if json.Unmarshal([]byte(raw), &c) == nil {
				resp.Counts = &c
			}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}
}
