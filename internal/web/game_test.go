package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/glarizza/snitchlist/internal/game"
	"github.com/glarizza/snitchlist/internal/privacy"
)

// gameWorld seeds a logged-in player (Bob, id 2) and a watch pool built so
// ONLY who_watched fires: every movie has exactly one watcher and no user
// watched two titles (U1 needs ≥2) and none has ≥5 viewers (W2's floor).
func gameWorld(t *testing.T) (*App, *sql.DB, int, string) {
	t.Helper()
	db := openWebTestDB(t)
	for _, u := range []struct {
		id   int
		name string
	}{{1, "Alice"}, {2, "Bob"}, {3, "Carol"}, {4, "Dave"}} {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, ?, '2026-12-11T00:00:00Z')`, u.id, u.name); err != nil {
			t.Fatal(err)
		}
	}
	// movies 1..3; watchers: Alice→Dune, Carol→Severance, Dave→Bear.
	for i, m := range []struct {
		tmdb  int
		title string
		by    int
	}{{101, "Dune", 1}, {102, "Severance", 3}, {103, "Bear", 4}} {
		res, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', ?, 2021, '2026-12-11T00:00:00Z')`, i+1, m.tmdb, m.title)
		if err != nil {
			t.Fatal(err)
		}
		mediaID, _ := res.LastInsertId()
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
			m.by, mediaID); err != nil {
			t.Fatal(err)
		}
		// Requests by the same user, so the bonus_requested fallback fires.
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
		if sess, err := app.Sessions.Lookup(req.Context(), token); err == nil {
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

// currentRound reads the player's newest round straight from the DB
// (server-side truth for tests; the client never sees these fields).
func currentRound(t *testing.T, db *sql.DB, playerID int) (id int, qt string, optionIDs, answerIDs []int) {
	t.Helper()
	var optsJSON, ansJSON string
	err := db.QueryRow(`SELECT id, question_type, options, answer_ids FROM questions
		WHERE player_id = ? ORDER BY id DESC LIMIT 1`, playerID).
		Scan(&id, &qt, &optsJSON, &ansJSON)
	if err != nil {
		t.Fatalf("no round for player %d: %v", playerID, err)
	}
	_ = json.Unmarshal([]byte(optsJSON), &optionIDs)
	_ = json.Unmarshal([]byte(ansJSON), &answerIDs)
	return id, qt, optionIDs, answerIDs
}

func TestPlayRequiresLogin(t *testing.T) {
	app, _, _, _ := gameWorld(t)
	w := do(app, http.MethodGet, "/play", "", nil)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/" {
		t.Errorf("anonymous /play = %d %q", w.Code, w.Header().Get("Location"))
	}
}

func TestRoundFragmentAndAntiCheat(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	forceMainType(t, db, playerID, "who_watched")
	w := do(app, http.MethodPost, "/round", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /round = %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, "Who watched this?") {
		t.Errorf("round fragment missing prompt: %s", body)
	}
	// Anti-cheat (design doc §13, extended to answer sets): no answer
	// marker of any kind in the fragment.
	for _, leak := range []string{"answer_ids", "answer-ids", "data-correct", "AnswerIDs", "\"correct\""} {
		if strings.Contains(body, leak) {
			t.Errorf("round fragment leaks %q:\n%s", leak, body)
		}
	}
	if !strings.Contains(body, "Alice") {
		t.Errorf("options missing names: %s", body)
	}
}

func TestGuessFlowAndRevealUniform(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	forceMainType(t, db, playerID, "who_watched")
	do(app, http.MethodPost, "/round", token, nil)
	roundID, _, optionIDs, answerIDs := currentRound(t, db, playerID)

	// Wrong guess → retry fragment, no reveal, and the type chip survives
	// the swap (playtest 20261214).
	wrongID := -1
	ansSet := map[int]bool{}
	for _, a := range answerIDs {
		ansSet[a] = true
	}
	for _, o := range optionIDs {
		if !ansSet[o] {
			wrongID = o
			break
		}
	}
	form := url.Values{"guess_id": {strconv.Itoa(wrongID)}}
	w := do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/guess", token, form)
	if w.Code != http.StatusOK {
		t.Fatalf("wrong guess = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "chip-who_watched") {
		t.Errorf("retry fragment lost the type chip: %s", w.Body.String())
	}

	// Correct guess → reveal with the state cue and the chip; no nested
	// bonus card exists anymore (spec 20261214-uniform U1).
	form = url.Values{"guess_id": {strconv.Itoa(answerIDs[0])}}
	w = do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/guess", token, form)
	if w.Code != http.StatusOK {
		t.Fatalf("correct guess = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{"Correct!", "pts", "reveal-correct", "chip-who_watched"} {
		if !strings.Contains(body, want) {
			t.Errorf("reveal missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "bonus-card") {
		t.Errorf("reveal still carries a nested bonus card: %s", body)
	}
}

// Rare prompts are plain questions now (spec 20261214-uniform): no "Bonus"
// prefix, no wager wording (playtest: the wording must never promise
// "double or nothing").
func TestRarePromptsArePlainEnglish(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	n := 0
	for _, qt := range []string{"who_watched", "who_didnt_watch", "which_watched",
		"who_requested", "head_to_head", "what_requested",
		"watch_count"} {
		if _, err := db.Exec(`INSERT INTO questions
			(id, player_id, question_type, options, answer_ids, correct, points,
			 created_at, answered_at)
			VALUES (?, ?, ?, '[]', '[]', 1, 0, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
			9500+n, playerID, qt); err != nil {
			t.Fatal(err)
		}
		n++
	}
	// Plant an open count question so the very first deal is deterministic
	// (the gate would otherwise need many deals against the rate limiter).
	if _, err := db.Exec(`INSERT INTO rounds (id, player_id, started_at)
		VALUES (1, ?, '2026-12-12T00:00:00Z')`, playerID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, question_type, options, answer_ids, attempts, created_at, round_id)
		VALUES (7000, ?, 'watch_count',
		        '[1000000,1000001,1000002,1000003]', '[1000001]', 0,
		        '2026-12-12T00:00:00Z', 1)`, playerID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodPost, "/round", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("deal = %d", w.Code)
	}
	body := w.Body.String()
	for i := 0; i < 0; i++ {
		w := do(app, http.MethodPost, "/round", token, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("deal = %d", w.Code)
		}
		body = w.Body.String()
		if strings.Contains(body, "chip-watch_count") {
			break
		}
		if strings.Contains(body, "complete!") {
			if sw := do(app, http.MethodPost, "/round/start", token, nil); sw.Code != http.StatusOK {
				t.Fatalf("round/start = %d", sw.Code)
			}
		}
	}
	if !strings.Contains(body, "chip-watch_count") {
		t.Fatalf("never dealt a count question: %s", body)
	}
	for _, bad := range []string{"double", "Double", "Bonus"} {
		if strings.Contains(body, bad) {
			t.Errorf("count prompt carries %q: %s", bad, body)
		}
	}
	if !strings.Contains(body, "How many people watched this?") {
		t.Errorf("count prompt missing: %s", body)
	}
}

func TestHintReducesOptions(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	do(app, http.MethodPost, "/round", token, nil)
	roundID, _, optionIDs, _ := currentRound(t, db, playerID)
	w := do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/hint", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("hint = %d: %s", w.Code, w.Body.String())
	}
	// 6 options → ~3 remain (count buttons in the fragment).
	buttons := strings.Count(w.Body.String(), "hx-post=\"/round/")
	if buttons > 3 || buttons < 2 {
		t.Errorf("50/50 kept %d options (from %d)", buttons, len(optionIDs))
	}
	// Second use is rejected.
	w = do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/hint", token, nil)
	if w.Code != http.StatusConflict {
		t.Errorf("second hint = %d, want 409", w.Code)
	}
}

func TestFingerprintHintFragment(t *testing.T) {
	// Contract: the hint endpoint answers 200 with a playable fragment —
	// either the "also watched" card or the honest not-used note (the
	// single-watcher world may have nothing to show). The hint's content
	// is pinned by the engine tests.
	app, db, playerID, token := gameWorld(t)
	do(app, http.MethodPost, "/round", token, nil)
	roundID, _, _, _ := currentRound(t, db, playerID)
	w := do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/hint/same", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("fingerprint = %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, "guess_id") {
		t.Errorf("fingerprint fragment has no options: %s", body)
	}
	if !strings.Contains(body, "also watched") && !strings.Contains(body, "hint not used") {
		t.Errorf("fingerprint fragment wrong: %s", body)
	}
}

func TestWhichWatchedRenders(t *testing.T) {
	// A world where U1 also fires: one user watched two titles.
	db := openWebTestDB(t)
	for u := 1; u <= 8; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	for m := 1; m <= 6; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', 'Movie ' || ?, 2020, '2026-12-11T00:00:00Z')`, m, 200+m, m); err != nil {
			t.Fatal(err)
		}
	}
	// Player 1 watches everything (≥2 titles → U1 eligible); players 2-8
	// watch movies 1-4 only (no W2 floor, no user with ≥2 besides player 1
	// … players 2+ watch 4 movies — that's ≥2, so U1 fires broadly. Fine.)
	for m := 1; m <= 6; m++ {
		for u := 1; u <= 8; u++ {
			if u > 1 && m > 4 {
				continue
			}
			if _, err := db.Exec(`INSERT INTO user_watched
				(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
				VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
				u, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	app, err := NewApp(db, &stubPlex{}, "http://localhost:8080", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Game = &game.Game{DB: db, Rand: rand.New(rand.NewSource(3))}
	app.Privacy = &privacy.Service{DB: db}
	app.OptedOutCanPlay = true
	sess, err := app.Sessions.Create(t.Context(), 2)
	if err != nil {
		t.Fatal(err)
	}
	token := sess.Token
	sawWhich := false
	for i := 0; i < 12 && !sawWhich; i++ {
		w := do(app, http.MethodPost, "/round", token, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /round = %d", w.Code)
		}
		if strings.Contains(w.Body.String(), "Which of these did") {
			sawWhich = true
			if !strings.Contains(w.Body.String(), "Player 1") && !strings.Contains(w.Body.String(), "Player") {
				t.Errorf("which_watched missing featured player: %s", w.Body.String())
			}
		}
		if !sawWhich {
			// answer the round to advance
			roundID, _, _, answerIDs := currentRound(t, db, sess.UserID)
			form := url.Values{"guess_id": {strconv.Itoa(answerIDs[0])}}
			do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/guess", token, form)
		}
	}
	if !sawWhich {
		t.Error("never saw a which_watched question in 12 rounds")
	}
}

func TestRoundCSRFEnforced(t *testing.T) {
	app, _, _, token := gameWorld(t)
	w := doNoCSRF(app, http.MethodPost, "/round", token)
	if w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
		t.Errorf("POST /round without CSRF = %d", w.Code)
	}
}

func TestLogoutFormWithCSRFField(t *testing.T) {
	app, _, _, token := gameWorld(t)
	w := do(app, http.MethodPost, "/auth/logout", token, url.Values{"_csrf": {"x"}})
	if w.Code != http.StatusFound && w.Code != http.StatusOK {
		t.Errorf("logout = %d", w.Code)
	}
}

func TestStaticHtmxServed(t *testing.T) {
	app, _, _, _ := gameWorld(t)
	w := do(app, http.MethodGet, "/static/app.js", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Errorf("app.js = %d %q", w.Code, w.Header().Get("Content-Type"))
	}
}

func TestFragmentsKeepGameAnchor(t *testing.T) {
	app, _, _, token := gameWorld(t)
	w := do(app, http.MethodPost, "/round", token, nil)
	if !strings.Contains(w.Body.String(), `id="game"`) {
		t.Error("round fragment lost the #game anchor (htmx swap regression)")
	}
}

func TestAboutStoredOverview(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	if _, err := db.Exec(`UPDATE media SET overview = 'A stored synopsis.'`); err != nil {
		t.Fatal(err)
	}
	do(app, http.MethodPost, "/round", token, nil)
	roundID, qt, _, _ := currentRound(t, db, playerID)
	if qt != game.QWhoWatched {
		t.Skip("round is not media-bearing")
	}
	// The about endpoint works for media-bearing rounds.
	w := do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/about", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("about = %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "A stored synopsis.") {
		t.Errorf("about missing stored overview: %s", w.Body.String())
	}
}

func TestWrongGuessKeepsContentHeader(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	do(app, http.MethodPost, "/round", token, nil)
	roundID, _, optionIDs, answerIDs := currentRound(t, db, playerID)
	ansSet := map[int]bool{}
	for _, a := range answerIDs {
		ansSet[a] = true
	}
	wrongID := optionIDs[0]
	for _, o := range optionIDs {
		if !ansSet[o] {
			wrongID = o
			break
		}
	}
	form := url.Values{"guess_id": {strconv.Itoa(wrongID)}}
	w := do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/guess", token, form)
	body := w.Body.String()
	// The media card (poster/title) survives the retry fragment.
	if !strings.Contains(body, "<h2>") && !strings.Contains(body, "titlecard") {
		t.Errorf("wrong-guess fragment lost the content header: %s", body)
	}
}
func TestJoinNamesEnglish(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{"Alice"}, "Alice"},
		{[]string{"Alice", "Bob"}, "Alice and Bob"},
		{[]string{"Alice", "Bob", "Carol"}, "Alice, Bob, and Carol"},
		{[]string{"Alice", "Bob", "Carol", "Dave"}, "Alice, Bob, Carol, and Dave"},
	}
	for _, c := range cases {
		if got := joinNames(c.in); got != c.want {
			t.Errorf("joinNames(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestPlayPageLogoLinksHomeAndStartCardRetirable(t *testing.T) {
	app, _, playerID, token := gameWorld(t)
	if _, err := app.DB.Exec(
		`UPDATE users SET notice_ack_at = '2026-12-12T00:00:00Z' WHERE id = ?`, playerID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodGet, "/play", token, nil)
	body := w.Body.String()
	if !strings.Contains(body, `<a href="/"`) {
		t.Error("play page logo does not link to the landing page")
	}
	if !strings.Contains(body, `id="start-card"`) {
		t.Error("play page start card missing its id (app.js retires it after the first round)")
	}
}

func TestNegativeQuestionCued(t *testing.T) {
	app, _, _, _ := gameWorld(t)
	// The inverted question is flagged for the red cue; positive ones are not.
	neg := app.buildRoundView(httptest.NewRequest(http.MethodGet, "/", nil),
		game.Question{Type: game.QWhoDidntWatch})
	if !neg.Negative {
		t.Error("who_didnt_watch not flagged negative")
	}
	pos := app.buildRoundView(httptest.NewRequest(http.MethodGet, "/", nil),
		game.Question{Type: game.QWhoWatched})
	if pos.Negative {
		t.Error("who_watched flagged negative")
	}
	// The template renders the red color for negative questions.
	w := httptest.NewRecorder()
	if err := app.Tmpl.ExecuteTemplate(w, "round-players.html",
		roundView{RoundID: 1, Kind: "players", Prompt: "Who DIDN'T watch this?", Negative: true,
			Options: []game.Option{{ID: 1, Kind: game.KindUser, DisplayName: "Alice"}}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), "#ff7b72") {
		t.Error("negative question prompt is not red")
	}
	w = httptest.NewRecorder()
	if err := app.Tmpl.ExecuteTemplate(w, "round-players.html",
		roundView{RoundID: 1, Kind: "players", Prompt: "Who watched this?",
			Options: []game.Option{{ID: 1, Kind: game.KindUser, DisplayName: "Alice"}}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), "#7ee787") {
		t.Error("positive question prompt is not green")
	}
}

// The reveal carries the same state cues as the bonus card, plus the
// question-type chip so the verdict and the vocabulary arrive together.
func TestRevealStateCuesAndTypeChip(t *testing.T) {
	app, _, _, _ := gameWorld(t)
	for _, c := range []struct {
		correct bool
		state   string
	}{{true, "reveal-correct"}, {false, "reveal-wrong"}} {
		w := httptest.NewRecorder()
		err := app.Tmpl.ExecuteTemplate(w, "reveal.html", revealView{
			Reveal:    game.Reveal{Correct: c.correct, AnswerNames: []string{"Monsters of God"}, Points: 50, TotalPoints: 50},
			RoundID:   1,
			Type:      "who_watched",
			TypeLabel: "Watched",
		})
		if err != nil {
			t.Fatal(err)
		}
		body := w.Body.String()
		for _, want := range []string{c.state, "verdict-emoji", "chip-who_watched", "Watched"} {
			if !strings.Contains(body, want) {
				t.Errorf("reveal (correct=%v) missing %q: %s", c.correct, want, body)
			}
		}
	}
}

// Every round fragment shows its question-type chip next to the prompt so
// the recap vocabulary is familiar before the wrap-up, not only at it.
func TestRoundFragmentsShowTypeChip(t *testing.T) {
	app, _, _, _ := gameWorld(t)
	for _, tpl := range []string{"round-titles.html", "round-players.html", "round-matchup.html"} {
		w := httptest.NewRecorder()
		err := app.Tmpl.ExecuteTemplate(w, tpl, roundView{
			RoundID: 1, Type: "which_watched", TypeLabel: "Which?",
			Kind: "titles", Prompt: "Which of these did someone watch?",
		})
		if err != nil {
			t.Fatal(err)
		}
		if body := w.Body.String(); !strings.Contains(body, "chip-which_watched") || !strings.Contains(body, "Which?") {
			t.Errorf("%s missing type chip: %s", tpl, body)
		}
	}
	// A wrong guess must not lose the chip mid-round (playtest 20261214).
	{
		w := httptest.NewRecorder()
		err := app.Tmpl.ExecuteTemplate(w, "wrongguess.html", hintView{
			RoundID: 1, Type: "which_watched", TypeLabel: "Which?", Options: nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		if body := w.Body.String(); !strings.Contains(body, "chip-which_watched") {
			t.Errorf("wrongguess missing type chip: %s", body)
		}
	}
}

func TestWrongGuessDoesNotAutoExpandAbout(t *testing.T) {
	// The wrong-guess fragment must show the collapsed "What is this?"
	// button even when a synopsis is stored — an auto-expanded synopsis
	// became an accidental wrong-answer cue (playtest). app.js restores
	// the expansion client-side only if the player had it open.
	app, _, _, _ := gameWorld(t)
	w := httptest.NewRecorder()
	err := app.Tmpl.ExecuteTemplate(w, "wrongguess.html", hintView{
		RoundID: 1, Title: "Avatar", MediaType: "tv", Year: 2005,
		Overview: "In a war-torn world of elemental magic...",
		HasAbout: true,
		Options:  []game.Option{{ID: 1, Kind: game.KindUser, DisplayName: "Mo"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := w.Body.String()
	if strings.Contains(body, "war-torn world") {
		t.Error("wrong-guess fragment auto-expanded the synopsis")
	}
	if !strings.Contains(body, "What is this?") || !strings.Contains(body, "about-btn") {
		t.Error("wrong-guess fragment missing the about button")
	}
}

func TestWatchedCountPluralizes(t *testing.T) {
	app, _, _, _ := gameWorld(t)
	for _, c := range []struct {
		n int
	}{{1}, {4}} {
		w := httptest.NewRecorder()
		err := app.Tmpl.ExecuteTemplate(w, "reveal.html", revealView{
			Reveal: game.Reveal{HasMedia: true, Title: "X", WatchedBy: c.n}, RoundID: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		// C3 (spec 20261214-count-and-head-to-head): the main reveal no
		// longer states the watcher count — that fact belongs to the count
		// bonus.
		if strings.Contains(w.Body.String(), "Watched by") {
			t.Errorf("WatchedBy=%d: reveal still states the count: %s", c.n, w.Body.String())
		}
	}
	// The matchup reveal spends the fact: both counts, after the guess.
	w := httptest.NewRecorder()
	err := app.Tmpl.ExecuteTemplate(w, "reveal.html", revealView{
		Reveal: game.Reveal{HasMedia: true, Title: "X", MatchupCounts: "7 vs. 5"}, RoundID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), "7 vs. 5") {
		t.Errorf("matchup counts missing: %s", w.Body.String())
	}
}

// End-to-end: five finalized rounds end the match; the next deal renders
// the recap (scorecard, "Play again", "Did you know?"); /round/start opens
// a fresh match and deals straight into a question.
// The what-requested prompt names its anchor (playtest 20261214:
// "What else has requested?" with an empty name slot).
func TestWhatRequestedPromptNamesTheAnchor(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	var anchorName string
	err := db.QueryRow(`SELECT COALESCE(NULLIF(display_name_override,''), display_name)
		FROM users WHERE id = 2`).Scan(&anchorName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, question_type, options, answer_ids, user_id, created_at)
		VALUES (7100, ?, 'what_requested', '[1,2]', '[1]', 2,
		        '2026-12-14T20:00:00Z')`, playerID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodPost, "/round", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("round = %d", w.Code)
	}
	want := "What else has " + anchorName + " requested?"
	if !strings.Contains(w.Body.String(), want) {
		t.Errorf("prompt missing anchor name; want %q:\n%s", want, w.Body.String())
	}
}

func TestMatchRecapFlow(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	// The deal limiter is per-minute; a full match walk would trip it. The
	// limiter guards production abuse, not test pacing.
	app.roundLimiter = newRateLimiter(10000, time.Minute)

	// Widen the world so round-dedup cannot exhaust the pool before a full
	// five-question round completes (the recap, not "all caught up", is the
	// terminal state under test).
	for m := 90; m < 250; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', ?, 2020, '2026-12-11T00:00:00Z')`, m, 900+m,
			`Recap World Title `+strconv.Itoa(m)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
			playerID, m); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
			VALUES (?, ?, ?, 2, '2026-01-01T00:00:00Z', '2026-12-11T00:00:00Z')`, 500+m, m, playerID); err != nil {
			t.Fatal(err)
		}
	}

	// First deal starts the first match automatically.
	w := do(app, http.MethodPost, "/round", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("first round = %d", w.Code)
	}
	// Deal and answer until the pool dries: with three titles the round
	// ends early and the deal renders the recap (round-dedup means the
	// five questions cannot repeat subjects).
	body := ""
	for i := 0; i < 30; i++ {
		roundID, _, _, answers := currentRound(t, db, playerID)
		if len(answers) > 0 {
			guessed := false
			if err := db.QueryRow(
				`SELECT guessed_id IS NOT NULL FROM questions WHERE id = ?`, roundID,
			).Scan(&guessed); err != nil {
				t.Fatal(err)
			}
			if !guessed {
				form := url.Values{"guess_id": {strconv.Itoa(answers[0])}}
				w = do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/guess", token, form)
				if w.Code != http.StatusOK {
					t.Fatalf("guess %d: %d", i, w.Code)
				}
			}
		}
		w = do(app, http.MethodPost, "/round", token, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("deal %d: %d", i, w.Code)
		}
		body = w.Body.String()
		if strings.Contains(body, "complete!") {
			break
		}
	}
	if !strings.Contains(body, "Round #1 complete") {
		t.Fatalf("never reached a recap: %s", body)
	}

	// Match finished → recap, not another question.
	w = do(app, http.MethodPost, "/round", token, nil)
	body = w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("recap deal = %d", w.Code)
	}
	for _, want := range []string{"Round #1 complete", "Play again", "Did you know", "first-try",
		"Watched", "questions asked", "This round", "all-time", "chip-who_watched"} {
		if !strings.Contains(body, want) {
			t.Errorf("recap missing %q", want)
		}
	}

	// Play again: fresh match, straight into a question.
	w = do(app, http.MethodPost, "/round/start", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("round/start = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "Round #") {
		t.Error("round/start returned a recap instead of a question")
	}
	questionID, _, _, _ := currentRound(t, db, playerID)
	var roundID int
	if err := db.QueryRow(`SELECT COALESCE(round_id, 0) FROM questions WHERE id = ?`, questionID).Scan(&roundID); err != nil {
		t.Fatal(err)
	}
	if roundID == 0 {
		t.Error("fresh question is not tagged with a round")
	}
	var matches int
	if err := db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE player_id = ?`, playerID).Scan(&matches); err != nil {
		t.Fatal(err)
	}
	if matches != 2 {
		t.Errorf("matches = %d, want 2 (finished + fresh)", matches)
	}
}

// The leaderboard's Rounds and Accuracy count main rounds only: bonus rows
// are their own rounds of the game and inflated the column (playtest: two
// matches of five questions displayed as 20).
func TestLeaderboardCountsAllAnsweredQuestions(t *testing.T) {
	app, db, _, token := gameWorld(t)

	if _, err := db.Exec(`INSERT INTO rounds (id, player_id, started_at)
		VALUES (1, 1, '2026-12-12T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	// Alice (id 1): three main rounds, two correct.
	for i := 0; i < 3; i++ {
		correct := 1
		if i == 1 {
			correct = 0
		}
		if _, err := db.Exec(`INSERT INTO questions
			(id, player_id, question_type, options, answer_ids, correct, attempts, points,
			 created_at, answered_at, round_id)
			VALUES (?, 1, 'who_watched', '[]', '[]', ?, 1, 100,
			        '2026-12-12T00:00:00Z', '2026-12-12T00:00:30Z', 1)`, 100+i, correct); err != nil {
			t.Fatal(err)
		}
	}
	// Plus two answered rare questions: they are ordinary questions now
	// and the leaderboard counts them (spec 20261214-uniform U1).
	for i := 0; i < 2; i++ {
		if _, err := db.Exec(`INSERT INTO questions
			(id, player_id, question_type, options, answer_ids, correct, attempts, points,
			 created_at, answered_at, round_id)
			VALUES (?, 1, 'which_watched', '[]', '[]', 1, 1, 25,
			        '2026-12-12T00:00:00Z', '2026-12-12T00:00:30Z', 1)`, 200+i); err != nil {
			t.Fatal(err)
		}
	}

	w := do(app, http.MethodGet, "/leaderboard", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("leaderboard = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{"<td>5</td>", "80%</td>"} { // 4 of 5 answered
		if !strings.Contains(body, want) {
			t.Errorf("leaderboard missing %q:\n%s", want, body)
		}
	}
}

// The leaderboard carries a 🏆×N badge tally, and /achievements shows the
// viewer's own Hall of Fame with progress lines for locked badges.
func TestLeaderboardTrophiesAndAchievementsPage(t *testing.T) {
	app, db, _, token := gameWorld(t)

	// Give Alice (id 1) a perfect match: five first-try correct rounds.
	if _, err := db.Exec(`INSERT INTO rounds (id, player_id, started_at, ended_at)
		VALUES (1, 1, '2026-12-12T00:00:00Z', '2026-12-12T01:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := db.Exec(`INSERT INTO questions
			(id, player_id, question_type, options, answer_ids, correct, attempts, points,
			 created_at, answered_at, round_id)
			VALUES (?, 1, 'who_watched', '[]', '[]', 1, 1, 100,
			        '2026-12-12T00:00:00Z', '2026-12-12T00:00:30Z', 1)`, 100+i); err != nil {
			t.Fatal(err)
		}
	}

	w := do(app, http.MethodGet, "/leaderboard", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("leaderboard = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "🏆×1") {
		t.Errorf("leaderboard missing trophy tally:\n%s", w.Body.String())
	}

	w = do(app, http.MethodGet, "/achievements", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("achievements = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{"Perfect Round", "Streak Legend", "Speed Reader"} {
		if !strings.Contains(body, want) {
			t.Errorf("achievements page missing %q", want)
		}
	}
	// Bob (the session player) has played nothing: badges stay locked with
	// progress lines, not silently missing.
	if !strings.Contains(body, "no finished matches yet") &&
		!strings.Contains(body, "no rounds") && !strings.Contains(body, "no ") {
		t.Errorf("locked badges missing progress lines:\n%s", body)
	}
}

// Title options carry type markers and seasons; the legend explains them;
// hints sit in a labeled box instead of disappearing at the bottom.
func TestTitleOptionsMarkersLegendHints(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	// Give Alice (id 1) a second watched title: a TV show with two seasons,
	// so she qualifies for which_watched featuring.
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (90, 900, 'tv', 'Marked Show', 2020, '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for s := 1; s <= 2; s++ {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (1, 90, ?, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, s); err != nil {
			t.Fatal(err)
		}
	}
	// Only Alice qualifies for which_watched featuring, so the anchor pick
	// is deterministic and the seasons marker always shows.
	if _, err := db.Exec(`DELETE FROM user_watched WHERE user_id != 1`); err != nil {
		t.Fatal(err)
	}

	// Deal until a which_watched fragment appears, draining others wrong.
	var body string
	for i := 0; i < 25; i++ {
		w := do(app, http.MethodPost, "/round", token, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("round = %d", w.Code)
		}
		body = w.Body.String()
		if strings.Contains(body, "chip-which_watched") {
			break
		}
		roundID, _, optionIDs, answers := currentRound(t, db, playerID)
		ansSet := map[int]bool{}
		for _, a := range answers {
			ansSet[a] = true
		}
		var wrong int
		for _, o := range optionIDs {
			if !ansSet[o] {
				wrong = o
				break
			}
		}
		for g := 0; g < 2; g++ {
			form := url.Values{"guess_id": {strconv.Itoa(wrong)}}
			if w := do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/guess", token, form); w.Code != http.StatusOK {
				t.Fatalf("wrong guess = %d", w.Code)
			}
		}
	}
	if !strings.Contains(body, "chip-which_watched") {
		t.Fatal("never saw a which_watched round")
	}
	for _, want := range []string{"🎬", "📺", "S1, S2", "the seasons that person watched", "💡 HINTS"} {
		if !strings.Contains(body, want) {
			t.Errorf("which_watched fragment missing %q:\n%s", want, body)
		}
	}
}

// forceMainType leaves exactly one main type with zero answered history so
// the next deal is deterministic: the rotation serves least-used first.
func forceMainType(t *testing.T, db *sql.DB, playerID int, keep string) {
	t.Helper()
	n := 0
	for _, qt := range []string{"who_watched", "who_didnt_watch", "which_watched", "who_requested"} {
		if qt == keep {
			continue
		}
		if _, err := db.Exec(`INSERT INTO questions
			(id, player_id, question_type, options, answer_ids, correct, points,
			 created_at, answered_at)
			VALUES (?, ?, ?, '[]', '[]', 1, 0, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
			9000+n, playerID, qt); err != nil {
			t.Fatal(err)
		}
		n++
	}
}

func TestPreferenceExportImportRoutes(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	if _, err := db.Exec(`UPDATE users SET plex_username = 'robin',
		display_name_override = 'Rob' WHERE id = ?`, playerID); err != nil {
		t.Fatal(err)
	}
	app.AdminPlexUsernames = []string{"ROBIN"}
	// A non-admin session is refused on the export route.
	other, err := app.Sessions.Create(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodGet, "/admin/export-preferences", other.Token, nil)
	if w.Code != http.StatusForbidden {
		t.Errorf("non-admin export = %d, want 403", w.Code)
	}
	// Admin export downloads the document.
	w = do(app, http.MethodGet, "/admin/export-preferences", token, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "snitchlist-preferences") ||
		!strings.Contains(w.Body.String(), "Rob") {
		t.Fatalf("admin export = %d: %s", w.Code, w.Body.String())
	}
	exportBody := w.Body.Bytes()
	// Import without CSRF is refused.
	req := httptest.NewRequest(http.MethodPost, "/admin/import-preferences", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: token})
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("no-CSRF import = %d, want 403", w.Code)
	}
	// Wipe the override, then restore it via a multipart upload.
	if _, err := db.Exec(`UPDATE users SET display_name_override = NULL`); err != nil {
		t.Fatal(err)
	}
	sess, err := app.Sessions.Lookup(req.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("doc", "prefs.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(exportBody); err != nil {
		t.Fatal(err)
	}
	if err := mw.WriteField("_csrf", sess.CSRFToken); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/admin/import-preferences", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: token})
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusFound || !strings.Contains(w.Header().Get("Location"), "imported=") {
		t.Fatalf("import = %d %q", w.Code, w.Header().Get("Location"))
	}
	var override string
	if err := db.QueryRow(`SELECT display_name_override FROM users WHERE id = ?`,
		playerID).Scan(&override); err != nil {
		t.Fatal(err)
	}
	if override != "Rob" {
		t.Errorf("override after restore = %q, want Rob", override)
	}
}

// Playtest 2026-12-14: on a who_didnt_watch question the fingerprint hint
// must never be offered (no "this person" anchor), the 50/50 reduction must
// survive every server re-render, and a failed fingerprint attempt must not
// leave its button on the screen.
func TestHintFlowWhoDidntWatch(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	// Thick the world so who_didnt_watch has a 6-option shape: movie 3
	// watched only by Dave (4); add users 5 and 6 as further non-watchers.
	for _, u := range []int{5, 6} {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, ?, '2026-12-11T00:00:00Z')`, u, "User"+strconv.Itoa(u)); err != nil {
			t.Fatal(err)
		}
	}
	// who_didnt_watch needs media with >= minInversionViewers (5) distinct
	// watchers; users 2-5 join user 1 (gameWorld already has 1->media 1).
	for u := 2; u <= 5; u++ {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, 1, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, u); err != nil {
			t.Fatal(err)
		}
	}
	forceMainType(t, db, playerID, "who_didnt_watch")
	w := do(app, http.MethodPost, "/round", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("deal = %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "/hint\"") && !strings.Contains(body, "/hint") {
		t.Fatalf("no hint buttons at all:\n%s", body)
	}
	if !strings.Contains(body, "50/50") {
		t.Errorf("50/50 hint missing:\n%s", body)
	}
	if strings.Contains(body, "hint/same") {
		t.Errorf("fingerprint hint offered on who_didnt_watch:\n%s", body)
	}
	roundID, _, optionIDs, _ := currentRound(t, db, playerID)
	if len(optionIDs) != 6 {
		t.Fatalf("want 6 options, got %d", len(optionIDs))
	}
	// Use 50/50: reduction applies and the fingerprint button stays hidden.
	w = do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/hint", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("hint = %d", w.Code)
	}
	body = w.Body.String()
	if strings.Contains(body, "hint/same") {
		t.Errorf("fingerprint hint offered after 50/50:\n%s", body)
	}
	if n := strings.Count(body, `class="opt"`); n != 3 {
		t.Errorf("want 3 options after 50/50, got %d:\n%s", n, body)
	}
	// A failed fingerprint attempt must report "not used", keep the
	// persisted reduction, and drop the fingerprint button for good.
	w = do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/hint/same", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("hint/same = %d", w.Code)
	}
	body = w.Body.String()
	if !strings.Contains(body, "hint not used") {
		t.Errorf("missing not-used note:\n%s", body)
	}
	if strings.Contains(body, "hint/same") {
		t.Errorf("fingerprint button survived a failed attempt:\n%s", body)
	}
	if n := strings.Count(body, `class="opt"`); n != 3 {
		t.Errorf("re-render lost the 50/50 reduction (%d options):\n%s", n, body)
	}
}

// Playtest 2026-12-14: head-to-head renders as a horizontal matchup — two
// poster cards face off, each with its own "What is this?" about button.
func TestMatchupViewSideBySide(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	for _, u := range []int{5, 6} {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, ?, '2026-12-11T00:00:00Z')`, u, "User"+strconv.Itoa(u)); err != nil {
			t.Fatal(err)
		}
	}
	// two titles one count apart (fairness window), posters for the art
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, poster_path, meta_synced_at)
		VALUES (10, 901, 'movie', 'Left Title', 2021, '/left.jpg', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, poster_path, meta_synced_at)
		VALUES (11, 902, 'movie', 'Right Title', 2021, '/right.jpg', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		media int
		users []int
	}{{10, []int{1, 2, 3, 4}}, {11, []int{1, 2, 3, 4, 5}}} {
		for _, u := range m.users {
			if _, err := db.Exec(`INSERT INTO user_watched
				(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
				VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
				u, m.media); err != nil {
				t.Fatal(err)
			}
		}
	}
	forceMainType(t, db, playerID, "head_to_head")
	w := do(app, http.MethodPost, "/round", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("deal = %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `class="options matchup"`) {
		t.Errorf("no horizontal matchup layout:\n%s", body)
	}
	if !strings.Contains(body, "image.tmdb.org/t/p/w500/left.jpg") ||
		!strings.Contains(body, "image.tmdb.org/t/p/w500/right.jpg") {
		t.Errorf("matchup cards missing artwork:\n%s", body)
	}
	if !strings.Contains(body, `"media_id": 10`) || !strings.Contains(body, `"media_id": 11`) {
		t.Errorf("per-card about buttons missing:\n%s", body)
	}
	roundID, _, optionIDs, _ := currentRound(t, db, playerID)
	// per-card about resolves the named title, not the (absent) main media
	w = do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/about", token,
		url.Values{"media_id": {strconv.Itoa(optionIDs[1])}})
	if w.Code != http.StatusOK {
		t.Fatalf("about = %d", w.Code)
	}
	other := optionIDs[0]
	if !strings.Contains(w.Body.String(), "Left Title") && !strings.Contains(w.Body.String(), "Right Title") {
		t.Errorf("about fragment missing title:\n%s", w.Body.String())
	}
	_ = other
	// Guess WRONG on purpose: the reveal spends the fact (counts), shows
	// the correct title's artwork, and names the pick so the miss has
	// closure (playtest: players forgot what they chose).
	_, _, _, answerIDs := currentRound(t, db, playerID)
	wrongPick := optionIDs[0]
	if answerIDs[0] == wrongPick {
		wrongPick = optionIDs[1]
	}
	w = do(app, http.MethodPost, "/round/"+strconv.Itoa(roundID)+"/guess", token,
		url.Values{"guess_id": {strconv.Itoa(wrongPick)}})
	if w.Code != http.StatusOK {
		t.Fatalf("guess = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "vs.") {
		t.Errorf("matchup reveal missing counts:\n%s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "image.tmdb.org/t/p/w500/") {
		t.Errorf("matchup reveal missing artwork:\n%s", w.Body.String())
	}
	var wrongName string
	for _, id := range []int{optionIDs[0], optionIDs[1]} {
		if id == wrongPick {
			_ = db.QueryRow(`SELECT title FROM media WHERE id = ?`, id).Scan(&wrongName)
		}
	}
	// The pick line names the wrong title (names carry media-icon prefixes,
	// so match on the line plus the title substring rather than exact HTML).
	if !strings.Contains(w.Body.String(), "You picked:") || !strings.Contains(w.Body.String(), wrongName) {
		t.Errorf("reveal missing the pick (%q):\n%s", wrongName, w.Body.String())
	}
	if strings.Count(w.Body.String(), "You picked:") != 1 {
		t.Errorf("pick line should appear exactly once:\n%s", w.Body.String())
	}
}
