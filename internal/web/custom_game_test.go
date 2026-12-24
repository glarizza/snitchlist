package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Web-layer coverage for the Custom-Game surface (spec 20261218-custom-game):
// the setup endpoint, its CG9 start guard, the CG10 mode chip, and the guard
// that Classic Game is untouched (CG1).

// TestCustomRoundStartDealsCustomMatch verifies the Custom-Game endpoint tags
// the match custom, stores the chosen types + round length, deals a question
// of a chosen type, and renders the CG10 "Custom Game" mode chip.
func TestCustomRoundStartDealsCustomMatch(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	form := url.Values{"types": []string{"who_watched"}, "round_length": []string{"4"}}
	w := do(app, http.MethodPost, "/round/custom", token, form)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /round/custom = %d: %s", w.Code, w.Body.String())
	}
	var mode, customTypes string
	var roundLen int
	err := db.QueryRow(`SELECT mode, COALESCE(custom_types,''), COALESCE(round_length,0)
		FROM rounds WHERE player_id = ? AND ended_at IS NULL
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&mode, &customTypes, &roundLen)
	if err != nil {
		t.Fatalf("no open custom match: %v", err)
	}
	if mode != "custom" {
		t.Errorf("mode = %q, want custom", mode)
	}
	if roundLen != 4 {
		t.Errorf("round_length = %d, want 4", roundLen)
	}
	if !strings.Contains(customTypes, "who_watched") {
		t.Errorf("custom_types = %q, want it to include who_watched", customTypes)
	}
	if !strings.Contains(w.Body.String(), "Custom Game") {
		t.Errorf("fragment missing Custom Game mode chip:\n%s", w.Body.String())
	}
	if _, qt, _, _ := currentRound(t, db, playerID); qt != "who_watched" {
		t.Errorf("dealt type = %q, want who_watched", qt)
	}
}

// TestCustomRoundStartCG9Guard verifies the start guard: a selection whose
// types have no material never begins a match (CG9, "never a dead start").
// gameWorld has no user who watched two titles, so which_watched is empty.
func TestCustomRoundStartCG9Guard(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	form := url.Values{"types": []string{"which_watched"}}
	w := do(app, http.MethodPost, "/round/custom", token, form)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /round/custom = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "None of those question types") {
		t.Errorf("missing CG9 guard message:\n%s", w.Body.String())
	}
	var count int
	_ = db.QueryRow(`SELECT count(*) FROM rounds WHERE player_id = ?`, playerID).Scan(&count)
	if count != 0 {
		t.Errorf("CG9 guard let a match start with no dealable material")
	}
}

func TestCustomRoundStartRequiresAtLeastOneType(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	w := do(app, http.MethodPost, "/round/custom", token, url.Values{})
	if !strings.Contains(w.Body.String(), "Pick at least one question type") {
		t.Errorf("missing no-types message:\n%s", w.Body.String())
	}
	var count int
	_ = db.QueryRow(`SELECT count(*) FROM rounds WHERE player_id = ?`, playerID).Scan(&count)
	if count != 0 {
		t.Errorf("match started despite no types selected")
	}
}

func TestCustomRoundStartValidatesRoundLength(t *testing.T) {
	app, _, _, token := gameWorld(t)
	for _, bad := range []string{"2", "50", "abc"} {
		form := url.Values{"types": []string{"who_watched"}, "round_length": []string{bad}}
		w := do(app, http.MethodPost, "/round/custom", token, form)
		if !strings.Contains(w.Body.String(), "Round length") {
			t.Errorf("round_length=%q: missing validation message:\n%s", bad, w.Body.String())
		}
	}
}

// TestClassicGameStillTaggedClassic guards CG1: the classic entry point is
// unchanged, still tags its match classic, and shows the Classic chip.
func TestClassicGameStillTaggedClassic(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	forceMainType(t, db, playerID, "who_watched")
	w := do(app, http.MethodPost, "/round", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /round = %d", w.Code)
	}
	var mode string
	if err := db.QueryRow(`SELECT mode FROM rounds WHERE player_id = ?
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&mode); err != nil {
		t.Fatalf("no round: %v", err)
	}
	if mode != "classic" {
		t.Errorf("mode = %q, want classic", mode)
	}
	if !strings.Contains(w.Body.String(), "Classic Game") {
		t.Errorf("fragment missing Classic Game mode chip:\n%s", w.Body.String())
	}
}

// TestPlayPageShowsBothModes verifies the title-screen surface (CG10): two
// labeled entries with taglines, plus the (hidden) Custom-Game setup card.
func TestPlayPageShowsBothModes(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	if _, err := db.Exec(`UPDATE users SET notice_ack_at = '2026-12-11T00:00:00Z'
		WHERE id = ?`, playerID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodGet, "/play", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /play = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		"Classic Game", "Custom Game", // the two entries
		"custom-setup", "Questions per round", // the setup card
		`name="types"`, // the type selectors
	} {
		if !strings.Contains(body, want) {
			t.Errorf("play page missing %q", want)
		}
	}
}

// The title screen's Classic button must start (or resume) a CLASSIC match.
// It used to post to /round, the mid-match "next question" endpoint, which
// resumes whatever match is open, so an unfinished Custom match came back
// under the Classic button with the Custom chip (playtest feedback 20261223).
func TestClassicStartSupersedesOpenCustomMatch(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	form := url.Values{"types": []string{"who_watched"}, "round_length": []string{"4"}}
	if w := do(app, http.MethodPost, "/round/custom", token, form); w.Code != http.StatusOK {
		t.Fatalf("POST /round/custom = %d", w.Code)
	}
	w := do(app, http.MethodPost, "/round/classic", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /round/classic = %d: %s", w.Code, w.Body.String())
	}
	var mode string
	if err := db.QueryRow(`SELECT mode FROM rounds WHERE player_id = ? AND ended_at IS NULL
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&mode); err != nil {
		t.Fatalf("no open match: %v", err)
	}
	if mode != "classic" {
		t.Errorf("open match mode = %q, want classic", mode)
	}
	var openCustom int
	_ = db.QueryRow(`SELECT count(*) FROM rounds WHERE player_id = ? AND mode = 'custom'
		AND ended_at IS NULL`, playerID).Scan(&openCustom)
	if openCustom != 0 {
		t.Errorf("custom match still open after Classic start")
	}
	body := w.Body.String()
	if !strings.Contains(body, "Classic Game") || strings.Contains(body, "Custom Game") {
		t.Errorf("fragment should carry only the Classic chip:\n%s", body)
	}
}

// After a finished Custom match (no open match), the Classic button starts a
// Classic match and deals into it, rather than showing the Custom recap
// whose "Play again" would continue Custom.
func TestClassicStartAfterFinishedCustomDealsClassic(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	form := url.Values{"types": []string{"who_watched"}, "round_length": []string{"4"}}
	if w := do(app, http.MethodPost, "/round/custom", token, form); w.Code != http.StatusOK {
		t.Fatalf("POST /round/custom = %d", w.Code)
	}
	if _, err := db.Exec(`UPDATE rounds SET ended_at = '2026-12-23T00:00:00Z'
		WHERE player_id = ?`, playerID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodPost, "/round/classic", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /round/classic = %d", w.Code)
	}
	var mode string
	if err := db.QueryRow(`SELECT mode FROM rounds WHERE player_id = ? AND ended_at IS NULL
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&mode); err != nil {
		t.Fatalf("no open match after Classic start: %v", err)
	}
	if mode != "classic" {
		t.Errorf("mode = %q, want classic", mode)
	}
	if !strings.Contains(w.Body.String(), "Classic Game") {
		t.Errorf("want a Classic question, got:\n%s", w.Body.String())
	}
}

// The title screen wires the Classic button to the explicit start endpoint.
func TestPlayPageClassicButtonStartsClassic(t *testing.T) {
	app, db, playerID, token := gameWorld(t)
	if _, err := db.Exec(`UPDATE users SET notice_ack_at = '2026-12-11T00:00:00Z'
		WHERE id = ?`, playerID); err != nil {
		t.Fatal(err)
	}
	body := do(app, http.MethodGet, "/play", token, nil).Body.String()
	if !strings.Contains(body, `hx-post="/round/classic"`) {
		t.Errorf("Classic button does not post to /round/classic")
	}
}
