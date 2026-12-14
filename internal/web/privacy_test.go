package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func newSession(t *testing.T, app *App, userID int) string {
	t.Helper()
	sess, err := app.Sessions.Create(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return sess.Token
}

func TestNoticeFlow(t *testing.T) {
	app, db, _, token := gameWorld(t)
	// Bob (2) has no notice ack yet → /play redirects to /notice.
	w := do(app, http.MethodGet, "/play", token, nil)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/notice" {
		t.Fatalf("play = %d %q", w.Code, w.Header().Get("Location"))
	}
	w = do(app, http.MethodGet, "/notice", token, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Opt me out") {
		t.Errorf("notice page = %d", w.Code)
	}
	// Ack.
	w = do(app, http.MethodPost, "/notice/ack", token, nil)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/play" {
		t.Errorf("ack = %d %q", w.Code, w.Header().Get("Location"))
	}
	var acked int
	db.QueryRow(`SELECT count(*) FROM users WHERE id=2 AND notice_ack_at IS NOT NULL`).Scan(&acked)
	if acked != 1 {
		t.Error("notice not acked")
	}
	// Opt-out via notice.
	w = do(app, http.MethodPost, "/notice/optout", newSession(t, app, 3), nil)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/settings" {
		t.Errorf("notice optout = %d %q", w.Code, w.Header().Get("Location"))
	}
	var opted int
	db.QueryRow(`SELECT opted_out FROM users WHERE id=3`).Scan(&opted)
	if opted != 1 {
		t.Error("notice opt-out did not set flag")
	}
}

func TestNoticeRedirectsWhenAcked(t *testing.T) {
	app, db, _, token := gameWorld(t)
	if _, err := db.Exec(`UPDATE users SET notice_ack_at='2026-12-11T00:00:00Z' WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodGet, "/notice", token, nil)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/play" {
		t.Errorf("acked notice = %d %q", w.Code, w.Header().Get("Location"))
	}
}

func TestSettingsToggles(t *testing.T) {
	app, db, _, token := gameWorld(t)
	if _, err := db.Exec(`UPDATE users SET notice_ack_at='2026-12-11T00:00:00Z' WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodGet, "/settings", token, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Opt me out") {
		t.Errorf("settings = %d", w.Code)
	}
	w = do(app, http.MethodPost, "/settings", token, url.Values{"action": {"optout"}})
	if w.Code != http.StatusFound {
		t.Fatalf("optout = %d", w.Code)
	}
	var opted int
	db.QueryRow(`SELECT opted_out FROM users WHERE id=2`).Scan(&opted)
	if opted != 1 {
		t.Error("opt-out not applied")
	}
	w = do(app, http.MethodPost, "/settings", token, url.Values{"action": {"optin"}})
	db.QueryRow(`SELECT opted_out FROM users WHERE id=2`).Scan(&opted)
	if opted != 0 || w.Code != http.StatusFound {
		t.Error("opt-in not applied")
	}
	w = do(app, http.MethodPost, "/settings", token, url.Values{"action": {"leaderboard_hide"}})
	var hide int
	db.QueryRow(`SELECT hide_from_leaderboards FROM users WHERE id=2`).Scan(&hide)
	if hide != 1 || w.Code != http.StatusFound {
		t.Error("leaderboard hide not applied")
	}
	w = do(app, http.MethodPost, "/settings", token, url.Values{"action": {"bogus"}})
	if w.Code != http.StatusBadRequest {
		t.Errorf("bogus action = %d", w.Code)
	}
}

func TestMyRequestsHideUnhide(t *testing.T) {
	app, db, _, token := gameWorld(t)
	// Bob has no requests; seed one.
	res, err := db.Exec(`INSERT INTO media (tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (777, 'movie', 'BobPick', 2020, '2026-12-11T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	mediaID, _ := res.LastInsertId()
	if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
		VALUES (7770, ?, 2, 2, '2026-01-01T00:00:00Z', '2026-12-11T00:00:00Z')`, mediaID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodGet, "/me/requests", token, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "BobPick") {
		t.Errorf("my requests = %d", w.Code)
	}
	w = do(app, http.MethodPost, "/me/requests/hide", token,
		url.Values{"media_id": {itoa(int(mediaID))}})
	if w.Code != http.StatusFound {
		t.Fatalf("hide = %d", w.Code)
	}
	var hidden, eligible int
	db.QueryRow(`SELECT count(*) FROM hidden_media WHERE media_id=?`, mediaID).Scan(&hidden)
	db.QueryRow(`SELECT count(*) FROM eligible_media WHERE media_id=?`, mediaID).Scan(&eligible)
	if hidden != 1 || eligible != 0 {
		t.Errorf("hidden=%d eligible=%d, want 1/0", hidden, eligible)
	}
	w = do(app, http.MethodPost, "/me/requests/unhide", token,
		url.Values{"media_id": {itoa(int(mediaID))}})
	if w.Code != http.StatusFound {
		t.Fatalf("unhide = %d", w.Code)
	}
	db.QueryRow(`SELECT count(*) FROM eligible_media WHERE media_id=?`, mediaID).Scan(&eligible)
	if eligible != 1 {
		t.Error("unhide did not restore")
	}
	// Hiding someone else's title is forbidden for non-admins.
	w = do(app, http.MethodPost, "/me/requests/hide", token, url.Values{"media_id": {"1"}})
	if w.Code != http.StatusForbidden {
		t.Errorf("hide others' title = %d, want 403", w.Code)
	}
}

func TestExportEndpoint(t *testing.T) {
	app, _, _, token := gameWorld(t)
	w := do(app, http.MethodGet, "/me/export", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("export = %d", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Error("missing attachment header")
	}
	var data map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatalf("bad JSON: %v", err)
	}
	if _, ok := data["profile"]; !ok {
		t.Error("no profile in export")
	}
	var audits int
	app.DB.QueryRow(`SELECT count(*) FROM audit_log WHERE action='export'`).Scan(&audits)
	if audits != 1 {
		t.Error("export not audited")
	}
}

func TestDeleteDataEndpoint(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	if _, err := db.Exec(`UPDATE users SET opted_out=1 WHERE id=?`, playerID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodPost, "/me/delete", token, nil)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/" {
		t.Errorf("delete = %d %q", w.Code, w.Header().Get("Location"))
	}
	var sessions int
	db.QueryRow(`SELECT count(*) FROM sessions WHERE user_id=?`, playerID).Scan(&sessions)
	if sessions != 0 {
		t.Error("sessions not deleted")
	}
	var opted int
	db.QueryRow(`SELECT opted_out FROM users WHERE id=?`, playerID).Scan(&opted)
	if opted != 1 {
		t.Error("opt-out must survive delete")
	}
	// Cookie cleared.
	var cleared bool
	for _, c := range w.Result().Cookies() {
		if c.Name == "session" || c.Name == "__Host-session" {
			if c.MaxAge < 0 || c.Value == "" {
				cleared = true
			}
		}
	}
	if !cleared {
		t.Error("session cookie not cleared")
	}
}

func TestAdminGate(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	// Non-admin → 403.
	w := do(app, http.MethodGet, "/admin", token, nil)
	if w.Code != http.StatusForbidden {
		t.Errorf("admin as player = %d, want 403", w.Code)
	}
	// Grant admin via the Plex username env list.
	if _, err := db.Exec(`UPDATE users SET plex_username = 'robin' WHERE id = ?`, playerID); err != nil {
		t.Fatal(err)
	}
	app.AdminPlexUsernames = []string{"ROBIN"}
	w = do(app, http.MethodGet, "/admin", token, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Audit log") {
		t.Errorf("admin page = %d", w.Code)
	}
	// On-behalf opt-out of another user, audited with the admin as actor.
	w = do(app, http.MethodPost, "/admin", token, url.Values{
		"action": {"opt_out"}, "user_id": {"1"},
	})
	if w.Code != http.StatusFound {
		t.Fatalf("admin opt_out = %d", w.Code)
	}
	var opted, actor int
	db.QueryRow(`SELECT opted_out FROM users WHERE id=1`).Scan(&opted)
	db.QueryRow(`SELECT actor_id FROM audit_log WHERE action='opt_out' ORDER BY id DESC LIMIT 1`).Scan(&actor)
	if opted != 1 || actor != playerID {
		t.Errorf("on-behalf opt-out: opted=%d actor=%d", opted, actor)
	}
}

func TestOptedOutPlayGate(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	app.OptedOutCanPlay = false
	if _, err := db.Exec(`UPDATE users SET opted_out=1, notice_ack_at='2026-12-11T00:00:00Z' WHERE id=?`, playerID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodGet, "/play", token, nil)
	if w.Code != http.StatusForbidden {
		t.Errorf("opted-out play = %d, want 403", w.Code)
	}
	// And with the default (allowed), play proceeds past the notice gate.
	app.OptedOutCanPlay = true
	w = do(app, http.MethodGet, "/play", token, nil)
	if w.Code != http.StatusOK {
		t.Errorf("opted-out-but-allowed play = %d", w.Code)
	}
}

var _ = httptest.NewRecorder

// TestPrivacyNoLeaksAfterOptOut is the design doc §13 privacy suite: after
// Alice opts out, every surface Bob can reach must contain none of her
// identity (name, user id, avatar).
func TestPrivacyNoLeaksAfterOptOut(t *testing.T) {
	app, db, bobID, bobToken := gameWorld(t)
	if _, err := db.Exec(`UPDATE users SET notice_ack_at='2026-12-11T00:00:00Z' WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	// Alice (1) requested Dune; make her eligible-looking, then opt her out.
	var duneMedia int
	if err := db.QueryRow(`SELECT media_id FROM requests WHERE requested_by=1 LIMIT 1`).Scan(&duneMedia); err != nil {
		t.Fatal(err)
	}
	if err := app.Privacy.OptOut(context.Background(), 1, 1, "test"); err != nil {
		t.Fatal(err)
	}
	// Names leak anywhere they appear; the user id is only checked where
	// ids actually render (hx-vals user_id), since "1" otherwise matches
	// CSRF tokens, dates, and ports.
	nameLeaks := []string{"Alice", "alice"}
	idLeaks := []string{`user_id": 1}`, `user_id":1}`}

	checkNames := func(name, body string) {
		t.Helper()
		for _, leak := range nameLeaks {
			if strings.Contains(body, leak) {
				t.Errorf("%s leaks name %q:\n%s", name, leak, body)
			}
		}
	}
	checkIDs := func(name, body string) {
		t.Helper()
		for _, leak := range idLeaks {
			if strings.Contains(body, leak) {
				t.Errorf("%s leaks user id %q:\n%s", name, leak, body)
			}
		}
	}

	// Static pages.
	for _, path := range []string{"/settings", "/me/requests", "/me/export"} {
		w := do(app, http.MethodGet, path, bobToken, nil)
		if w.Code != http.StatusOK {
			t.Errorf("%s = %d", path, w.Code)
			continue
		}
		checkNames(path, w.Body.String())
	}

	// Game surfaces: many rounds to widen coverage (options + reveals).
	for i := 0; i < 12; i++ {
		w := do(app, http.MethodPost, "/round", bobToken, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("round = %d", w.Code)
		}
		checkNames("round", w.Body.String())
		checkIDs("round", w.Body.String())

		// Answer via the engine to produce a reveal through HTTP: read the
		// newest unanswered round's answer set server-side, guess it.
		var roundID int
		var ansJSON string
		err := app.DB.QueryRow(`SELECT id, answer_ids FROM questions
			WHERE player_id = ? AND answered_at IS NULL ORDER BY id DESC LIMIT 1`,
			bobID).Scan(&roundID, &ansJSON)
		if err != nil {
			break // pool exhausted
		}
		var answers []int
		_ = json.Unmarshal([]byte(ansJSON), &answers)
		if len(answers) == 0 {
			break
		}
		w = do(app, http.MethodPost,
			fmt.Sprintf("/round/%d/guess", roundID), bobToken,
			url.Values{"guess_id": {fmtID(answers[0])}})
		if w.Code == http.StatusOK {
			checkNames("reveal", w.Body.String())
			checkIDs("reveal", w.Body.String())
		}
	}
	_ = duneMedia
}

func fmtID(n int) string {
	return strconv.Itoa(n)
}
