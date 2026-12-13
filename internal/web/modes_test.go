package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestDailyChallengeFlow(t *testing.T) {
	app, _, bobID, token := gameWorld(t)
	// Bob acks the notice so /play-style gates pass.
	ackNotice(t, app, bobID)

	// Start the daily challenge → redirect to the set page.
	w := do(app, http.MethodGet, "/mode/daily", token, nil)
	if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/set/") {
		t.Fatalf("start daily = %d %q", w.Code, w.Header().Get("Location"))
	}
	setURL := w.Header().Get("Location")

	// Set page renders a round.
	w = do(app, http.MethodGet, setURL, token, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Daily Challenge") {
		t.Fatalf("set page = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "round 1 of") {
		t.Error("no progress header")
	}

	// Two players share the same set for the same day.
	w2 := do(app, http.MethodGet, "/mode/daily", otherToken(t, app), nil)
	if w2.Header().Get("Location") != setURL {
		t.Errorf("second player set = %q, want %q", w2.Header().Get("Location"), setURL)
	}

	// Answer every round; the last reveal links back to the set. The
	// test world's pool is smaller than SetSize, so play until complete.
	for i := 0; i < 50; i++ {
		w := do(app, http.MethodGet, setURL, token, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("round %d page = %d", i, w.Code)
		}
		if strings.Contains(w.Body.String(), "Standings") {
			if i == 0 {
				t.Fatal("set ended before any round was served")
			}
			break
		}
		roundID := extractRoundID(t, w.Body.String())
		answerID := answerOf(t, app, roundID)
		w = do(app, http.MethodPost, "/round/"+itoa(roundID)+"/guess", token,
			url.Values{"user_id": {itoa(answerID)}})
		if w.Code != http.StatusOK {
			t.Fatalf("guess = %d", w.Code)
		}
		if !strings.Contains(w.Body.String(), "href=\""+setURL+"\"") {
			t.Error("reveal does not link back to the set")
		}
	}
	// Now the set is complete: summary + standings.
	w = do(app, http.MethodGet, setURL, token, nil)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "Standings") {
		t.Fatalf("complete page = %d", w.Code)
	}
	if !strings.Contains(body, "pts") {
		t.Error("no score on completion page")
	}
}

func TestModeGates(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	ackNotice(t, app, playerID)
	// Unknown mode.
	w := do(app, http.MethodGet, "/mode/bogus", token, nil)
	if w.Code != http.StatusNotFound {
		t.Errorf("bogus mode = %d", w.Code)
	}
	// Seasonal needs a season param.
	w = do(app, http.MethodGet, "/mode/seasonal", token, nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("seasonless = %d", w.Code)
	}
	w = do(app, http.MethodGet, "/mode/seasonal?season=Nonsense+2026", token, nil)
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad season = %d", w.Code)
	}
	// Opted-out player can still play modes when OPTED_OUT_CAN_PLAY is
	// true (they guess OTHERS' requests); gated when false.
	if err := app.Privacy.OptOut(context.Background(), playerID, playerID, "test"); err != nil {
		t.Fatal(err)
	}
	_ = db
	w = do(app, http.MethodGet, "/mode/daily", token, nil)
	if w.Code != http.StatusFound {
		t.Errorf("opted-out mode start (allowed) = %d, want 302", w.Code)
	}
	app.OptedOutCanPlay = false
	w = do(app, http.MethodGet, "/mode/daily", token, nil)
	if w.Code != http.StatusForbidden {
		t.Errorf("opted-out mode start (gated) = %d, want 403", w.Code)
	}
}

func TestPlayPageOffersModes(t *testing.T) {
	app, _, playerID, token := gameWorld(t)
	ackNotice(t, app, playerID)
	w := do(app, http.MethodGet, "/play", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("play = %d", w.Code)
	}
	for _, want := range []string{"Daily Challenge", "Most Popular Movies",
		"Most Popular TV", "Most Popular Everything", "Seasonal", "Quick play", "Leaderboard"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("play page missing %q", want)
		}
	}
}

func TestLeaderboardPage(t *testing.T) {
	app, _, bobID, token := gameWorld(t)
	ackNotice(t, app, bobID)
	// Play one classic round and answer it.
	w := do(app, http.MethodPost, "/round", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("round = %d", w.Code)
	}
	roundID := extractRoundID(t, w.Body.String())
	answerID := answerOf(t, app, roundID)
	do(app, http.MethodPost, "/round/"+itoa(roundID)+"/guess", token,
		url.Values{"user_id": {itoa(answerID)}})

	w = do(app, http.MethodGet, "/leaderboard", token, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Leaderboard") {
		t.Fatalf("leaderboard = %d", w.Code)
	}
	// Bob appears with points.
	if !strings.Contains(w.Body.String(), "Bob") {
		t.Error("Bob missing from leaderboard")
	}
	// Hiding removes him.
	if _, err := app.DB.Exec(`UPDATE users SET hide_from_leaderboards = 1 WHERE id = ?`, bobID); err != nil {
		t.Fatal(err)
	}
	w = do(app, http.MethodGet, "/leaderboard", token, nil)
	if strings.Contains(w.Body.String(), ">Bob<") {
		t.Error("hidden player still on leaderboard")
	}
}
func ackNotice(t *testing.T, app *App, userID int) {
	t.Helper()
	if _, err := app.DB.Exec(
		`UPDATE users SET notice_ack_at = '2026-12-12T00:00:00Z' WHERE id = ?`, userID); err != nil {
		t.Fatal(err)
	}
}

func otherToken(t *testing.T, app *App) string {
	t.Helper()
	// Alice (1) is another seeded player.
	return newSession(t, app, 1)
}

// extractRoundID pulls the round id out of a guess button's URL.
func extractRoundID(t *testing.T, body string) int {
	t.Helper()
	idx := strings.Index(body, "/round/")
	if idx < 0 {
		t.Fatalf("no round in body:\n%s", body)
	}
	rest := body[idx+len("/round/"):]
	end := strings.IndexAny(rest, "/\"")
	id := 0
	for _, ch := range rest[:end] {
		if ch < '0' || ch > '9' {
			t.Fatalf("bad round id in %q", rest[:end])
		}
		id = id*10 + int(ch-'0')
	}
	return id
}

// answerOf reads the stored answer directly from the DB (tests only).
func answerOf(t *testing.T, app *App, roundID int) int {
	t.Helper()
	var id int
	if err := app.DB.QueryRow(`SELECT answer_user_id FROM rounds WHERE id = ?`, roundID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
