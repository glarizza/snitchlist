package web

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
)

// adminUserRow is one row of the admin user list.
type adminUserRow struct {
	ID          int
	DisplayName string
	OptedOut    bool
	IsAdmin     bool
	Deleted     bool
}

// adminHiddenRow is one hidden-title row.
type adminHiddenRow struct {
	MediaID   int
	Title     string
	HiddenBy  string
	Scope     string
	CreatedAt string
}

// handleAdmin renders the admin page: users, hidden titles, audit log,
// sync status. Gated by isAdmin.
func (a *App) handleAdmin(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if !a.isAdmin(sess) {
		http.Error(w, "admin only", http.StatusForbidden)
		return
	}
	rows, err := a.DB.QueryContext(r.Context(), `
		SELECT id, display_name, opted_out, is_admin, deleted
		FROM users ORDER BY display_name`)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	var users []adminUserRow
	for rows.Next() {
		var u adminUserRow
		var opted, isAdmin, deleted int
		if err := rows.Scan(&u.ID, &u.DisplayName, &opted, &isAdmin, &deleted); err != nil {
			a.Log.Error("admin users scan", "error", err)
			continue
		}
		u.OptedOut, u.IsAdmin, u.Deleted = opted == 1, isAdmin == 1, deleted == 1
		users = append(users, u)
	}
	hrows, err := a.DB.QueryContext(r.Context(), `
		SELECT h.media_id, COALESCE(m.title,'?'), COALESCE(u.display_name,'?'), h.scope, h.created_at
		FROM hidden_media h
		JOIN media m ON m.id = h.media_id
		JOIN users u ON u.id = h.hidden_by
		ORDER BY h.created_at DESC`)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer hrows.Close()
	var hidden []adminHiddenRow
	for hrows.Next() {
		var h adminHiddenRow
		if err := hrows.Scan(&h.MediaID, &h.Title, &h.HiddenBy, &h.Scope, &h.CreatedAt); err != nil {
			continue
		}
		hidden = append(hidden, h)
	}
	entries, err := a.Privacy.AuditList(r.Context(), 50)
	if err != nil {
		a.Log.Error("audit list", "error", err)
	}
	lastOK, _ := getSetting(r, a.DB, "last_sync_ok_at")
	lastErr, _ := getSetting(r, a.DB, "last_sync_error")
	lastWatch, _ := getSetting(r, a.DB, "last_watch_sync_ok_at")

	a.render(w, r, "admin.html", map[string]any{
		"CSRFToken": sess.CSRFToken,
		"Users":     users,
		"Hidden":    hidden,
		"Audit":     entries,
		"LastSync":  lastOK,
		"LastErr":   lastErr,
		"LastWatch": lastWatch,
	})
}

// handleAdminPost performs admin on-behalf actions: opt_out, opt_in,
// unhide, sync.
func (a *App) handleAdminPost(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if !a.isAdmin(sess) {
		http.Error(w, "admin only", http.StatusForbidden)
		return
	}
	action := r.PostFormValue("action")
	var err error
	switch action {
	case "opt_out", "opt_in":
		target, terr := strconv.Atoi(r.PostFormValue("user_id"))
		err = terr
		if err != nil {
			http.Error(w, "bad user id", http.StatusBadRequest)
			return
		}
		detail := "admin on-behalf"
		var err2 error
		if action == "opt_out" {
			err2 = a.Privacy.OptOut(r.Context(), sess.UserID, target, detail)
		} else {
			err2 = a.Privacy.OptIn(r.Context(), sess.UserID, target, detail)
		}
		if err2 != nil {
			a.Log.Error("admin privacy", "action", action, "error", err2)
			http.Error(w, "action failed", http.StatusInternalServerError)
			return
		}
	case "unhide":
		mediaID, uerr := strconv.Atoi(r.PostFormValue("media_id"))
		err = uerr
		if err != nil {
			http.Error(w, "bad media id", http.StatusBadRequest)
			return
		}
		if err := a.Privacy.UnhideMediaAny(r.Context(), sess.UserID, mediaID, "admin"); err != nil {
			a.Log.Error("admin unhide", "error", err)
		}
	case "sync":
		if a.RunSync != nil {
			go a.RunSync()
		}
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/admin", http.StatusFound)
}

func getSetting(r *http.Request, db *sql.DB, key string) (string, error) {
	var v string
	err := db.QueryRowContext(r.Context(), `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

var _ = fmt.Sprintf
