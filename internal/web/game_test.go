package web

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/glarizza/seerr-guess-who/internal/game"
	"github.com/glarizza/seerr-guess-who/internal/plexauth"
	"github.com/glarizza/seerr-guess-who/internal/privacy"
	"github.com/glarizza/seerr-guess-who/internal/seerr"
)

// gameWorld seeds a logged-in player and a small eligible pool.
func gameWorld(t *testing.T) (*App, *sql.DB, int, string) {
	t.Helper()
	db := openWebTestDB(t)
	// players: 1 = answer-holder Alice, 2 = the logged-in player Bob,
	// 3 Carol, 4 Dave.
	for _, u := range []struct {
		id    int
		name  string
		count int
	}{{1, "Alice", 50}, {2, "Bob", 5}, {3, "Carol", 10}, {4, "Dave", 5}} {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, request_count, synced_at)
			VALUES (?, ?, ?, '2026-12-11T00:00:00Z')`, u.id, u.name, u.count); err != nil {
			t.Fatal(err)
		}
	}
	for i, m := range []struct {
		tmdb  int
		title string
		by    int
	}{{101, "Dune", 1}, {102, "Severance", 3}, {103, "Bear", 4}} {
		res, err := db.Exec(`INSERT INTO media (tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, 'movie', ?, 2021, '2026-12-11T00:00:00Z')`, m.tmdb, m.title)
		if err != nil {
			t.Fatal(err)
		}
		mediaID, _ := res.LastInsertId()
		if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
			VALUES (?, ?, ?, 2, ?, '2026-12-11T00:00:00Z')`,
			1000+i, mediaID, m.by,
			time.Date(2026, time.January+time.Month(i), 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	app, err := NewApp(db, &stubPlex{}, "http://localhost:8080", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Game = &game.Game{DB: db, Rand: rand.New(rand.NewSource(9))}
	app.Privacy = &privacy.Service{DB: db}
	app.OptedOutCanPlay = true
	app.Sets = &game.Sets{DB: db, Game: app.Game}
	sess, err := app.Sessions.Create(t.Context(), 2) // Bob plays
	if err != nil {
		t.Fatal(err)
	}
	return app, db, sess.UserID, sess.Token
}

// do performs a request with the session cookie and (like htmx) the CSRF
// header derived from the session.
func do(app *App, method, path, token string, form url.Values) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-session", Value: token})
		if sess, err := app.Sessions.Lookup(context.Background(), token); err == nil {
			req.Header.Set("X-CSRF-Token", sess.CSRFToken)
		}
	}
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	return w
}

// doNoCSRF is for CSRF-enforcement tests.
func doNoCSRF(app *App, method, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: token})
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	return w
}

func TestPlayRequiresLogin(t *testing.T) {
	app, _, _, _ := gameWorld(t)
	w := do(app, http.MethodGet, "/play", "", nil)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/" {
		t.Errorf("anonymous /play = %d %q", w.Code, w.Header().Get("Location"))
	}
}

func TestRoundFragmentAndAntiCheat(t *testing.T) {
	app, db, _, token := gameWorld(t)
	sess, _ := app.Sessions.Lookup(t.Context(), token)

	w := do(app, http.MethodPost, "/round", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /round = %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, "Who requested this?") {
		t.Errorf("round fragment missing prompt: %s", body)
	}
	// Anti-cheat (design doc §13): no answer marker in the fragment.
	for _, leak := range []string{"answer_user_id", "answer-user", "data-correct", "AnswerUserID", "correct"} {
		if strings.Contains(body, leak) {
			t.Errorf("round fragment leaks %q:\n%s", leak, body)
		}
	}
	// Bob's own request (Severance is Carol's; Dune is Alice's; Bob has no
	// requests) — every displayed title must not be Bob's. Bob has none,
	// but verify the option set includes names, not ids.
	if !strings.Contains(body, "Alice") && !strings.Contains(body, "Carol") {
		t.Errorf("options missing names: %s", body)
	}
	_ = db
	_ = sess
}

func TestGuessFlowAndReveal(t *testing.T) {
	app, db, playerID, token := gameWorld(t)

	// Create a round directly through the game engine so we know the answer.
	g := app.Game
	round, err := g.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}

	// Wrong guess: NOT revealed — retry fragment with attempts left.
	var wrongID int
	for _, o := range round.Options {
		if o.UserID != round.AnswerUserID {
			wrongID = o.UserID
			break
		}
	}
	w := do(app, http.MethodPost, fmt.Sprintf("/round/%d/guess", round.ID), token,
		url.Values{"user_id": {strconv.Itoa(wrongID)}})
	if w.Code != http.StatusOK {
		t.Fatalf("guess = %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Not quite") || !strings.Contains(body, "guesses left") {
		t.Errorf("retry fragment missing retry status: %s", body)
	}
	if strings.Contains(body, "Next") {
		t.Error("retry fragment must not offer Next — round isn't final")
	}
	// The wrong guess is ruled out of the remaining options.
	if strings.Contains(body, fmt.Sprintf(`"user_id": %d`, wrongID)) {
		t.Error("wrong guess still offered")
	}

	// Exhaust remaining guesses wrong → final reveal with the answer.
	finalized := false
	for !finalized {
		var remaining []int
		for _, o := range round.Options {
			if o.UserID != round.AnswerUserID {
				remaining = append(remaining, o.UserID)
			}
		}
		for _, id := range remaining {
			w = do(app, http.MethodPost, fmt.Sprintf("/round/%d/guess", round.ID), token,
				url.Values{"user_id": {strconv.Itoa(id)}})
			if w.Code == http.StatusOK && strings.Contains(w.Body.String(), "Next") {
				finalized = true
				break
			}
			if w.Code == http.StatusConflict {
				break // already finalized
			}
		}
		if !finalized {
			break
		}
	}
	if !finalized {
		t.Fatal("round never finalized after exhausting guesses")
	}
	if !strings.Contains(w.Body.String(), "Next") {
		t.Error("final reveal missing Next")
	}
	// Further guesses rejected.
	w = do(app, http.MethodPost, fmt.Sprintf("/round/%d/guess", round.ID), token,
		url.Values{"user_id": {strconv.Itoa(wrongID)}})
	if w.Code != http.StatusConflict {
		t.Errorf("post-final guess = %d, want 409", w.Code)
	}

	// Fresh round, correct guess → 100 points, streak 1.
	round2, err := g.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	w = do(app, http.MethodPost, fmt.Sprintf("/round/%d/guess", round2.ID), token,
		url.Values{"user_id": {strconv.Itoa(round2.AnswerUserID)}})
	if w.Code != http.StatusOK {
		t.Fatalf("correct guess = %d", w.Code)
	}
	body = w.Body.String()
	if !strings.Contains(body, "Correct") || !strings.Contains(body, "+100 pts") {
		t.Errorf("correct reveal = %s", body)
	}
	// The answer's name appears only now.
	var name string
	if err := db.QueryRow(`SELECT display_name FROM users WHERE id = ?`, round2.AnswerUserID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, name) {
		t.Errorf("reveal missing answer name %q: %s", name, body)
	}
	// Playtest feedback: the reveal must keep showing what was guessed about.
	if !strings.Contains(body, "<h2>") || !strings.Contains(body, "poster") && !strings.Contains(body, "titlecard") {
		t.Errorf("reveal missing media details: %s", body)
	}
	_ = playerID
}

func TestHintReducesOptions(t *testing.T) {
	app, _, playerID, token := gameWorld(t)
	round, err := app.Game.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	if len(round.Options) <= 2 {
		t.Skip("need >2 options to test hint")
	}
	w := do(app, http.MethodPost, fmt.Sprintf("/round/%d/hint", round.ID), token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("hint = %d", w.Code)
	}
	if n := strings.Count(w.Body.String(), "class=\"opt\""); n != 2 {
		t.Errorf("hint options = %d, want 2:\n%s", n, w.Body.String())
	}
	// The fingerprint hint remains available after using fifty.
	if !strings.Contains(w.Body.String(), "/hint/same") {
		t.Error("fingerprint hint button missing after fifty")
	}
	// Hinted correct guess: 100 × (1 − 2/N) on this round's option count.
	want := int(float64(100) * (1 - 2.0/float64(len(round.Options))))
	w = do(app, http.MethodPost, fmt.Sprintf("/round/%d/guess", round.ID), token,
		url.Values{"user_id": {strconv.Itoa(round.AnswerUserID)}})
	if !strings.Contains(w.Body.String(), fmt.Sprintf("+%d pts", want)) {
		t.Errorf("hinted score: want +%d, got %s", want, w.Body.String())
	}
}

func TestFingerprintHintFragment(t *testing.T) {
	app, _, playerID, token := gameWorld(t)
	round, err := app.Game.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodPost, fmt.Sprintf("/round/%d/hint/same", round.ID), token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("fingerprint hint = %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	// gameWorld users each have one title, so expect the not-consumed note —
	// or, if the answer user somehow has two, the fingerprint card.
	if !strings.Contains(body, "fhint") {
		t.Errorf("fragment missing fingerprint card/note:\n%s", body)
	}
	// Options must still be offered.
	if strings.Count(body, "class=\"opt\"") == 0 {
		t.Error("fingerprint fragment missing options")
	}
}

func TestRoundCSRFEnforced(t *testing.T) {
	app, _, _, token := gameWorld(t)
	w := doNoCSRF(app, http.MethodPost, "/round", token)
	if w.Code != http.StatusForbidden {
		t.Errorf("round without CSRF = %d, want 403", w.Code)
	}
}

func TestLogoutFormWithCSRFField(t *testing.T) {
	app, _, _, token := gameWorld(t)
	sess, _ := app.Sessions.Lookup(t.Context(), token)
	w := do(app, http.MethodPost, "/auth/logout", token, url.Values{"_csrf": {sess.CSRFToken}})
	if w.Code != http.StatusFound {
		t.Errorf("logout = %d", w.Code)
	}
	if _, err := app.Sessions.Lookup(t.Context(), token); err != game.ErrNoRounds && err == nil {
		t.Error("session survived logout")
	}
}

func TestStaticHtmxServed(t *testing.T) {
	app, _, _, _ := gameWorld(t)
	w := do(app, http.MethodGet, "/static/htmx.min.js", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Errorf("htmx asset = %d %q", w.Code, w.Header().Get("Content-Type"))
	}
}

// Regression: every fragment that replaces #game must carry id="game", or
// the next hx-target="#game" lookup fails silently in the browser.
func TestFragmentsKeepGameAnchor(t *testing.T) {
	app, _, playerID, token := gameWorld(t)

	w := do(app, http.MethodPost, "/round", token, nil)
	if !strings.Contains(w.Body.String(), `id="game"`) {
		t.Error("round fragment missing id=\"game\"")
	}
	// Guess buttons must swap into #game, not into themselves.
	if !strings.Contains(w.Body.String(), `hx-target="#game"`) {
		t.Error("round options missing hx-target=#game")
	}

	round, err := app.Game.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	w = do(app, http.MethodPost, "/round/"+strconv.Itoa(round.ID)+"/guess", token,
		url.Values{"user_id": {strconv.Itoa(round.AnswerUserID)}})
	if !strings.Contains(w.Body.String(), `id="game"`) {
		t.Error("reveal fragment missing id=\"game\"")
	}
	if !strings.Contains(w.Body.String(), `hx-post="/round"`) {
		t.Error("reveal missing Next button")
	}
}

var _ = plexauth.ProductName

func TestAboutStoredOverview(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	round, err := app.Game.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE media SET overview = 'A test synopsis.' WHERE id = ?`, round.MediaID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodPost, fmt.Sprintf("/round/%d/about", round.ID), token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("about = %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "A test synopsis.") {
		t.Errorf("stored overview missing: %s", body)
	}
	if !strings.Contains(body, "themoviedb.org") {
		t.Error("TMDB link missing")
	}
	// No requester info may leak (D13-adjacent: about is about the title).
	if strings.Contains(body, "answer") {
		t.Errorf("about leaks answer marker: %s", body)
	}
}

func TestAboutLiveFetchFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"title":"Dune","overview":"Spice. It expands consciousness."}`))
	}))
	defer srv.Close()
	app, db, playerID, token := gameWorld(t)
	app.Seerr = seerr.New(srv.URL, "k")
	round, err := app.Game.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE media SET overview = NULL WHERE id = ?`, round.MediaID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodPost, fmt.Sprintf("/round/%d/about", round.ID), token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("about = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "expands consciousness") {
		t.Errorf("live overview missing: %s", w.Body.String())
	}
	// Stored for next time.
	var overview string
	if err := db.QueryRow(`SELECT overview FROM media WHERE id = ?`, round.MediaID).Scan(&overview); err != nil {
		t.Fatal(err)
	}
	if overview == "" {
		t.Error("live-fetched overview not stored")
	}
}

func TestAboutNoDataFallback(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	round, err := app.Game.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE media SET overview = NULL WHERE id = ?`, round.MediaID); err != nil {
		t.Fatal(err)
	}
	// No Seerr client → no live fetch; expect the graceful note + TMDB link.
	w := do(app, http.MethodPost, fmt.Sprintf("/round/%d/about", round.ID), token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("about = %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "No synopsis") || !strings.Contains(body, "themoviedb.org") {
		t.Errorf("fallback = %s", body)
	}
}

func TestAboutShowsCredits(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	round, err := app.Game.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE media SET credits = '{"cast":["Alice Person","Bob Person"],"director":"Some Director"}' WHERE id = ?`, round.MediaID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodPost, fmt.Sprintf("/round/%d/about", round.ID), token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("about = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{"Alice Person", "Bob Person", "Some Director"} {
		if !strings.Contains(body, want) {
			t.Errorf("about missing %q:\n%s", want, body)
		}
	}
}

func TestWrongGuessKeepsContentAndAbout(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	round, err := app.Game.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE media SET overview = 'Keep me visible.', credits = '{"cast":["Star A"]}' WHERE id = ?`, round.MediaID); err != nil {
		t.Fatal(err)
	}
	// First wrong guess → retry fragment.
	var wrongID int
	for _, o := range round.Options {
		if o.UserID != round.AnswerUserID {
			wrongID = o.UserID
			break
		}
	}
	w := do(app, http.MethodPost, fmt.Sprintf("/round/%d/guess", round.ID), token,
		url.Values{"user_id": {strconv.Itoa(wrongID)}})
	if w.Code != http.StatusOK {
		t.Fatalf("retry = %d", w.Code)
	}
	body := w.Body.String()
	// Content preserved: poster/title/badge near the top.
	if !strings.Contains(body, round.Title) {
		t.Errorf("retry lost the title: %s", body)
	}
	if !strings.Contains(body, "badge") && !strings.Contains(body, "Movie") && !strings.Contains(body, "TV") {
		t.Error("retry lost the media badge")
	}
	// Synopsis preserved (expanded, since it was available).
	if !strings.Contains(body, "Keep me visible.") {
		t.Errorf("retry lost the synopsis: %s", body)
	}
	if !strings.Contains(body, "Star A") {
		t.Error("retry lost credits")
	}
	// About button lives above the question, not at the bottom — when the
	// synopsis exists it renders expanded instead of behind the button.
	if strings.Contains(body, "What is this?") {
		t.Error("redundant about button when synopsis is expanded")
	}
}
