package web

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/glarizza/snitchlist/internal/privacy"
)

// adminUserRow is one row of the admin user list.
type adminUserRow struct {
	ID             int
	DisplayName    string // effective (override wins)
	BaseName       string // ingested Seerr name
	OptedOut       bool
	IsAdmin        bool // Seerr admin bit or env list
	IsGameAdmin    bool // game-level delegation (D20)
	Deleted        bool
	AccessApproved bool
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
		SELECT id, COALESCE(NULLIF(display_name_override,''), display_name), display_name,
		       opted_out, is_admin, is_game_admin, deleted, access_approved
		FROM users ORDER BY 2`)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	var users []adminUserRow
	for rows.Next() {
		var u adminUserRow
		var opted, isAdmin, isGA, deleted, approved int
		if err := rows.Scan(&u.ID, &u.DisplayName, &u.BaseName, &opted, &isAdmin, &isGA, &deleted, &approved); err != nil {
			a.Log.Error("admin users scan", "error", err)
			continue
		}
		u.OptedOut, u.IsAdmin, u.IsGameAdmin, u.Deleted = opted == 1, isAdmin == 1, isGA == 1, deleted == 1
		u.AccessApproved = approved == 1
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

	imported, _ := strconv.Atoi(r.URL.Query().Get("imported"))
	skipped, _ := strconv.Atoi(r.URL.Query().Get("skipped"))
	a.render(w, r, "admin.html", map[string]any{
		"CSRFToken": sess.CSRFToken,
		"Users":     users,
		"Hidden":    hidden,
		"Audit":     entries,
		"LastSync":  lastOK,
		"LastErr":   lastErr,
		"LastWatch": lastWatch,
		"Imported":  imported,
		"Skipped":   skipped,
	})
}

// handleExportPreferences serves the preference backup document (spec
// 20261214 WS3): preferred names, opt-outs, hiding, game-admin flags,
// access approvals, hidden media — never gameplay data.
func (a *App) handleExportPreferences(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if !a.isAdmin(sess) {
		http.Error(w, "admin only", http.StatusForbidden)
		return
	}
	doc, err := a.Privacy.ExportPreferences(r.Context())
	if err != nil {
		a.Log.Error("export preferences", "error", err)
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}
	body, err := privacy.MarshalPreferences(doc)
	if err != nil {
		a.Log.Error("marshal preferences", "error", err)
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=\"snitchlist-preferences-%s.json\"",
			time.Now().UTC().Format("20060102")))
	_, _ = w.Write(body)
}

// handleImportPreferences merges an uploaded preference document back in:
// the undo button for "I wiped the database and re-typed everyone's names".
func (a *App) handleImportPreferences(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if !a.isAdmin(sess) {
		http.Error(w, "admin only", http.StatusForbidden)
		return
	}
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		http.Error(w, "upload failed", http.StatusBadRequest)
		return
	}
	file, _, err := r.FormFile("doc")
	if err != nil {
		http.Error(w, "missing document", http.StatusBadRequest)
		return
	}
	defer file.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(file, 4<<20))
	if err != nil {
		http.Error(w, "upload failed", http.StatusBadRequest)
		return
	}
	var doc privacy.PreferenceDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		http.Error(w, "not a preferences document", http.StatusBadRequest)
		return
	}
	applied, skipped, err := a.Privacy.ImportPreferences(r.Context(), sess.UserID, &doc)
	if err != nil {
		a.Log.Error("import preferences", "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r,
		fmt.Sprintf("/admin?imported=%d&skipped=%d", applied, skipped),
		http.StatusFound)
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
	case "rename":
		target, terr := strconv.Atoi(r.PostFormValue("user_id"))
		err = terr
		if err == nil {
			err = a.Privacy.RenameUser(r.Context(), sess.UserID, target, r.PostFormValue("name"))
		}
		if err != nil {
			a.Log.Error("admin rename", "error", err)
			http.Error(w, "rename failed", http.StatusInternalServerError)
			return
		}
	case "reset_history":
		scope := r.PostFormValue("scope")
		if scope != "me" && scope != "all" {
			http.Error(w, "bad scope", http.StatusBadRequest)
			return
		}
		target := sess.UserID
		if scope == "all" {
			target = 0
		}
		if err := a.Privacy.ResetGameHistory(r.Context(), sess.UserID, target, "admin screen"); err != nil {
			a.Log.Error("admin reset history", "error", err)
			http.Error(w, "reset failed", http.StatusInternalServerError)
			return
		}
	case "promote_admin", "demote_admin":
		target, terr := strconv.Atoi(r.PostFormValue("user_id"))
		err = terr
		if err == nil {
			err = a.Privacy.SetGameAdmin(r.Context(), sess.UserID, target, err == nil && action == "promote_admin")
		}
		if err != nil {
			a.Log.Error("admin delegation", "error", err)
			http.Error(w, "action failed", http.StatusInternalServerError)
			return
		}
	case "approve":
		target, terr := strconv.Atoi(r.PostFormValue("user_id"))
		err = terr
		if err == nil {
			err = a.Privacy.ApproveUser(r.Context(), sess.UserID, target)
		}
		if err != nil {
			a.Log.Error("admin approve", "error", err)
			http.Error(w, "approve failed", http.StatusInternalServerError)
			return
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
