package web

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/glarizza/snitchlist/internal/privacy"
)

// userFlags is the small per-user state the privacy UI needs.
type userFlags struct {
	ID           int
	DisplayName  string
	OptedOut     bool
	HideFromLB   bool
	NoticeAcked  bool
	IsAdminSeerr bool
}

func (a *App) loadFlags(sess Session) (userFlags, error) {
	var f userFlags
	var opted, hideLB, isAdmin int
	var notice string
	err := a.DB.QueryRow(`
		SELECT id, COALESCE(NULLIF(display_name_override,''), display_name), opted_out, hide_from_leaderboards,
		       COALESCE(notice_ack_at,''), is_admin
		FROM users WHERE id = ?`, sess.UserID).
		Scan(&f.ID, &f.DisplayName, &opted, &hideLB, &notice, &isAdmin)
	if err != nil {
		return f, err
	}
	f.OptedOut = opted == 1
	f.HideFromLB = hideLB == 1
	f.NoticeAcked = notice != ""
	f.IsAdminSeerr = isAdmin == 1
	return f, nil
}

// isAdmin reports whether the session user may perform admin actions:
// declared by Plex identity (username list or id list, spec 20261214 WS1),
// or by the DB flags (game admin promoted in UI; Seerr admin bit while
// Seerr is configured).
func (a *App) isAdmin(sess Session) bool {
	var plexName string
	var plexID sql.NullInt64
	_ = a.DB.QueryRow(`SELECT COALESCE(plex_username, ''), plex_id
		FROM users WHERE id = ?`, sess.UserID).Scan(&plexName, &plexID)
	for _, name := range a.AdminPlexUsernames {
		if strings.EqualFold(name, plexName) {
			return true
		}
	}
	for _, id := range a.AdminPlexIDs {
		if plexID.Valid && plexID.Int64 == id {
			return true
		}
	}
	var n int
	_ = a.DB.QueryRow(`SELECT count(*) FROM users WHERE id = ? AND (is_admin = 1 OR is_game_admin = 1)`, sess.UserID).Scan(&n)
	return n == 1
}

// userBaseName reads a user's ingested display name (for the pending page).
func (a *App) userBaseName(r *http.Request, userID int) string {
	var name string
	_ = a.DB.QueryRowContext(r.Context(), `SELECT display_name FROM users WHERE id = ?`, userID).Scan(&name)
	return name
}

// blockedForOptOut renders the OPTED_OUT_CAN_PLAY gate. Returns true when
// the request should stop here.
func (a *App) blockedForOptOut(w http.ResponseWriter, r *http.Request, f userFlags) bool {
	if f.OptedOut && !a.OptedOutCanPlay {
		http.Error(w, "You've opted out of the game. Re-enable it in Settings to play.", http.StatusForbidden)
		return true
	}
	return false
}

func (a *App) handleNotice(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	f, err := a.loadFlags(sess)
	if err != nil {
		http.Error(w, "user not found", http.StatusInternalServerError)
		return
	}
	if f.NoticeAcked {
		http.Redirect(w, r, "/play", http.StatusFound)
		return
	}
	a.render(w, r, "notice.html", map[string]any{"CSRFToken": sess.CSRFToken, "Name": f.DisplayName})
}

func (a *App) handleNoticeAck(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if err := a.Privacy.AckNotice(r.Context(), sess.UserID); err != nil {
		a.Log.Error("notice ack", "error", err)
	}
	http.Redirect(w, r, "/play", http.StatusFound)
}

func (a *App) handleNoticeOptOut(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if err := a.Privacy.OptOut(r.Context(), sess.UserID, sess.UserID, "first-login notice"); err != nil {
		a.Log.Error("notice opt-out", "error", err)
	}
	http.Redirect(w, r, "/settings", http.StatusFound)
}

type settingsView struct {
	CSRFToken   string
	Name        string
	OptedOut    bool
	HideFromLB  bool
	CanPlay     bool
	IsAdmin     bool
	RequestsURL string
}

func (a *App) handleSettings(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	f, err := a.loadFlags(sess)
	if err != nil {
		http.Error(w, "user not found", http.StatusInternalServerError)
		return
	}
	a.render(w, r, "settings.html", settingsView{
		CSRFToken: sess.CSRFToken, Name: f.DisplayName,
		OptedOut: f.OptedOut, HideFromLB: f.HideFromLB,
		CanPlay: !f.OptedOut || a.OptedOutCanPlay,
		IsAdmin: a.isAdmin(sess),
	})
}

func (a *App) handleSettingsPost(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	action := r.PostFormValue("action")
	var err error
	switch action {
	case "optout":
		err = a.Privacy.OptOut(r.Context(), sess.UserID, sess.UserID, "settings")
	case "optin":
		err = a.Privacy.OptIn(r.Context(), sess.UserID, sess.UserID, "settings")
	case "leaderboard_show":
		_, err = a.DB.ExecContext(r.Context(),
			`UPDATE users SET hide_from_leaderboards = 0 WHERE id = ?`, sess.UserID)
	case "leaderboard_hide":
		_, err = a.DB.ExecContext(r.Context(),
			`UPDATE users SET hide_from_leaderboards = 1 WHERE id = ?`, sess.UserID)
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
		return
	}
	if err != nil {
		a.Log.Error("settings", "action", action, "error", err)
		http.Error(w, "could not update settings", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings", http.StatusFound)
}

type myRequestRow struct {
	RequestID int
	MediaID   int
	Title     string
	Year      int
	MediaType string
	Status    int
	Is4K      bool
	CreatedAt string
	Hidden    bool
}

func (a *App) handleMyRequests(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	rows, err := a.DB.QueryContext(r.Context(), `
		SELECT r.id, r.media_id, m.title, COALESCE(m.year,0), m.media_type, r.status, r.is_4k, r.created_at,
		       EXISTS(SELECT 1 FROM hidden_media h WHERE h.media_id = r.media_id)
		FROM requests r JOIN media m ON m.id = r.media_id
		WHERE r.requested_by = ? AND r.deleted = 0
		ORDER BY r.created_at DESC`, sess.UserID)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	var list []myRequestRow
	for rows.Next() {
		var row myRequestRow
		var is4k, hidden int
		if err := rows.Scan(&row.RequestID, &row.MediaID, &row.Title, &row.Year,
			&row.MediaType, &row.Status, &is4k, &row.CreatedAt, &hidden); err != nil {
			a.Log.Error("my requests scan", "error", err)
			continue
		}
		row.Is4K = is4k == 1
		row.Hidden = hidden == 1
		list = append(list, row)
	}
	a.render(w, r, "myrequests.html", map[string]any{
		"CSRFToken": sess.CSRFToken, "Requests": list,
	})
}

func (a *App) handleHideMedia(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	mediaID, err := strconv.Atoi(r.PostFormValue("media_id"))
	if err != nil {
		http.Error(w, "bad media id", http.StatusBadRequest)
		return
	}
	// Only the requester (or an admin) may hide a title.
	if !a.mayTouchMedia(r, sess.UserID, mediaID) {
		http.Error(w, "not your request", http.StatusForbidden)
		return
	}
	if err := a.Privacy.HideMedia(r.Context(), sess.UserID, mediaID, "requester", "self"); err != nil {
		a.Log.Error("hide media", "error", err)
	}
	http.Redirect(w, r, "/me/requests", http.StatusFound)
}

func (a *App) handleUnhideMedia(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	mediaID, err := strconv.Atoi(r.PostFormValue("media_id"))
	if err != nil {
		http.Error(w, "bad media id", http.StatusBadRequest)
		return
	}
	if !a.mayTouchMedia(r, sess.UserID, mediaID) {
		http.Error(w, "not your request", http.StatusForbidden)
		return
	}
	if err := a.Privacy.UnhideMedia(r.Context(), sess.UserID, mediaID, "self"); err != nil {
		a.Log.Error("unhide media", "error", err)
	}
	http.Redirect(w, r, "/me/requests", http.StatusFound)
}

// mayTouchMedia: the user requested the media, or is an admin.
func (a *App) mayTouchMedia(r *http.Request, userID, mediaID int) bool {
	var n int
	_ = a.DB.QueryRowContext(r.Context(), `
		SELECT count(*) FROM requests
		WHERE media_id = ? AND requested_by = ? AND deleted = 0`, mediaID, userID).Scan(&n)
	if n > 0 {
		return true
	}
	sess, _ := sessionFrom(r.Context())
	return a.isAdmin(sess)
}

func (a *App) handleExport(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	data, err := a.Privacy.ExportData(r.Context(), sess.UserID)
	if err != nil {
		if errors.Is(err, privacy.ErrNotFound) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		a.Log.Error("export", "error", err)
		http.Error(w, "export failed", http.StatusInternalServerError)
		return
	}
	_ = a.Privacy
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="snitchlist-export-%d.json"`, sess.UserID))
	_ = json.NewEncoder(w).Encode(data)
}

func (a *App) handleDeleteData(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if err := a.Privacy.DeleteMyData(r.Context(), sess.UserID, "user asked"); err != nil {
		a.Log.Error("delete data", "error", err)
		http.Error(w, "delete failed", http.StatusInternalServerError)
		return
	}
	// Sessions were deleted → log out.
	http.SetCookie(w, clearedSessionCookie(a.AppURL))
	http.Redirect(w, r, "/", http.StatusFound)
}
