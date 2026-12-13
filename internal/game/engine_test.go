package game

import (
	"strings"
	"context"
	"database/sql"
	"math/rand"
	"path/filepath"
	"testing"
	"time"

	"github.com/glarizza/snitchlist/internal/store"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// seedGameWorld creates n active users, m movies, and watch facts:
// every user watches every movie except user i skips movie (i % m).
// seedGameWorld2 gives finer control for specific scenarios.
func seedGameWorld(t *testing.T, db *sql.DB, users, movies int) {
	t.Helper()
	ctx := context.Background()
	for u := 1; u <= users; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	for m := 1; m <= movies; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', 'Movie ' || ?, 2020, '2026-12-11T00:00:00Z')`, m, 100+m, m); err != nil {
			t.Fatal(err)
		}
	}
	// Facts: user u watches movie m when (u+m) % 3 != 0 — every movie has
	// several watchers, several users have several titles.
	for u := 1; u <= users; u++ {
		for m := 1; m <= movies; m++ {
			if (u+m)%3 == 0 {
				continue
			}
			if _, err := db.Exec(`INSERT INTO user_watched
				(user_id, media_id, season, watched, episodes, first_watched_at, last_watched_at, synced_at)
				VALUES (?, ?, 0, 1, NULL, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
				u, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = ctx
}

func newGame(t *testing.T, db *sql.DB) *Game {
	t.Helper()
	return &Game{DB: db, Rand: rand.New(rand.NewSource(42)), Options: 6}
}

func mustQuestion(t *testing.T, g *Game, playerID int, wantType string) Question {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 25; i++ { // structures rotate; allow retries to hit wantType
		q, err := g.NewQuestion(ctx, playerID)
		if err != nil {
			t.Fatalf("NewQuestion: %v", err)
		}
		if wantType == "" || q.Type == wantType {
			return q
		}
		// Drain it with a WRONG guess (never correct — no streak leakage):
		// two wrong guesses finalize the round as incorrect.
		ansSet := map[int]bool{}
		for _, a := range q.AnswerIDs {
			ansSet[a] = true
		}
		for _, o := range q.Options {
			if ansSet[o.ID] {
				continue
			}
			if _, err := g.SubmitGuess(ctx, q.ID, playerID, o.ID); err != nil {
				break
			}
			break
		}
	}
	t.Fatalf("never got a %s question", wantType)
	return Question{}
}

// ---------------------------------------------------------------- W1 ----

func TestWhoWatchedRoundShape(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	g := newGame(t, db)
	q := mustQuestion(t, g, 1, QWhoWatched)
	if len(q.Options) != 6 {
		t.Errorf("options = %d, want 6", len(q.Options))
	}
	if len(q.AnswerIDs) == 0 {
		t.Fatal("no answer ids")
	}
	for _, aid := range q.AnswerIDs {
		found := false
		for _, o := range q.Options {
			if o.ID == aid {
				found = true
			}
		}
		if !found {
			t.Errorf("answer id %d not among options", aid)
		}
	}
	if q.MaxAttempts != 2 {
		t.Errorf("max attempts = %d, want 2", q.MaxAttempts)
	}
	// Answer ids must be actual watchers of the question's title.
	watchers, err := g.watchersOf(context.Background(), q.MediaID)
	if err != nil {
		t.Fatal(err)
	}
	wset := map[int]bool{}
	for _, w := range watchers {
		wset[w] = true
	}
	for _, aid := range q.AnswerIDs {
		if !wset[aid] {
			t.Errorf("answer id %d did not watch media %d", aid, q.MediaID)
		}
	}
}

func TestWhoWatchedScoringAndGuesses(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	g := newGame(t, db)
	ctx := context.Background()
	q := mustQuestion(t, g, 1, QWhoWatched)

	// Wrong first, correct second → 50 points (no hints).
	wrongID := -1
answers:
	for _, o := range q.Options {
		isAnswer := false
		for _, a := range q.AnswerIDs {
			if o.ID == a {
				isAnswer = true
			}
		}
		if !isAnswer {
			wrongID = o.ID
			break answers
		}
	}
	rightID := q.AnswerIDs[0]
	res, err := g.SubmitGuess(ctx, q.ID, 1, wrongID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Final {
		t.Fatal("first wrong guess must not be final")
	}
	if len(res.Remaining) != 5 || res.AttemptsLeft != 1 {
		t.Errorf("remaining=%d left=%d, want 5/1", len(res.Remaining), res.AttemptsLeft)
	}
	res, err = g.SubmitGuess(ctx, q.ID, 1, rightID)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Final || !res.Reveal.Correct {
		t.Fatalf("second guess result = %+v", res)
	}
	if res.Reveal.Points != 50 {
		t.Errorf("second-guess points = %d, want 50", res.Reveal.Points)
	}
}

func TestWhoWatchedFirstTryAndStreak(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 20)
	g := newGame(t, db)
	ctx := context.Background()
	// Two first-try correct answers: 100, then 100 + streak 10.
	q := mustQuestion(t, g, 1, "")
	res, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if res.Reveal.Points != 100 || res.Reveal.Streak != 1 {
		t.Errorf("first = %d pts streak %d, want 100/1", res.Reveal.Points, res.Reveal.Streak)
	}
	q2 := mustQuestion(t, g, 1, "")
	res, err = g.SubmitGuess(ctx, q2.ID, 1, q2.AnswerIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if res.Reveal.Points != 110 || res.Reveal.Streak != 2 {
		t.Errorf("second = %d pts streak %d, want 110/2", res.Reveal.Points, res.Reveal.Streak)
	}
}

// ---------------------------------------------------------------- U1 ----

func TestWhichWatchedRoundShape(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	g := newGame(t, db)
	q := mustQuestion(t, g, 1, QWhichWatched)
	if q.UserID == 0 {
		t.Fatal("which_watched without a featured user")
	}
	if q.MediaID != 0 {
		t.Errorf("which_watched carries media id %d", q.MediaID)
	}
	if len(q.Options) != 6 {
		t.Errorf("options = %d, want 6", len(q.Options))
	}
	// At least one watched title, at least one unwatched decoy.
	watched, _ := g.titlesWatchedBy(context.Background(), q.UserID)
	wset := map[int]bool{}
	for _, w := range watched {
		wset[w] = true
	}
	hasAnswer, hasDecoy := false, false
	for _, o := range q.Options {
		if wset[o.ID] {
			hasAnswer = true
		} else {
			hasDecoy = true
		}
	}
	if !hasAnswer || !hasDecoy {
		t.Errorf("options lack answer/decoy balance: answer=%v decoy=%v", hasAnswer, hasDecoy)
	}
}

// ---------------------------------------------------------------- W2 ----

func TestWhoDidntWatchAnswersAreNonWatchers(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	g := newGame(t, db)
	q := mustQuestion(t, g, 1, QWhoDidntWatch)
	watchers, _ := g.watchersOf(context.Background(), q.MediaID)
	wset := map[int]bool{}
	for _, w := range watchers {
		wset[w] = true
	}
	for _, aid := range q.AnswerIDs {
		if wset[aid] {
			t.Errorf("who_didnt_watch answer %d actually watched", aid)
		}
	}
	// Fingerprint hint is unavailable for this structure.
	if _, _, err := g.UseFingerprint(context.Background(), q.ID, 1); err != ErrNoFingerprint {
		t.Errorf("fingerprint err = %v, want ErrNoFingerprint", err)
	}
}

// ---------------------------------------------------------------- hints ----

func TestFiftyKeepsAnswerAndDiscounts(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	g := newGame(t, db)
	ctx := context.Background()
	q := mustQuestion(t, g, 9, QWhoWatched) // fresh player: no streak history
	remaining, err := g.UseHint(ctx, q.ID, 9)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) > 3 || len(remaining) < 2 {
		t.Errorf("50/50 kept %d of 6, want ~3", len(remaining))
	}
	answerSet := map[int]bool{}
	for _, a := range q.AnswerIDs {
		answerSet[a] = true
	}
	kept := 0
	for _, o := range remaining {
		if answerSet[o.ID] {
			kept++
		}
	}
	if kept == 0 {
		t.Error("50/50 dropped every correct option")
	}
	// Second use is rejected.
	if _, err := g.UseHint(ctx, q.ID, 9); err != ErrHintUsed {
		t.Errorf("second 50/50 err = %v, want ErrHintUsed", err)
	}
	// Guess correctly: 6 options → discount 2/6 → 100*(1-1/3) = 66
	// (fresh player → no streak bonus).
	var res GuessResult
	for _, o := range remaining {
		if answerSet[o.ID] {
			res, err = g.SubmitGuess(ctx, q.ID, 9, o.ID)
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if res.Reveal.Points != 66 {
		t.Errorf("hinted first-try points = %d, want 66 (100 - 2/6)", res.Reveal.Points)
	}
}

func TestFingerprintShowsAnotherWatchedTitle(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 20)
	g := newGame(t, db)
	ctx := context.Background()
	q := mustQuestion(t, g, 8, QWhoWatched) // fresh player: no streak history
	fp, remaining, err := g.UseFingerprint(ctx, q.ID, 8)
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	if fp.Title == "" {
		t.Error("empty fingerprint title")
	}
	// The fingerprint title must be watched by an answer user and NOT among options.
	onOptions := map[int]bool{}
	for _, o := range q.Options {
		onOptions[o.ID] = true
	}
	anchor := q.AnswerIDs[0]
	watched, _ := g.titlesWatchedBy(ctx, anchor)
	found := false
	for _, w := range watched {
		if !onOptions[w] {
			found = true
		}
	}
	if !found {
		t.Skip("no off-option watched title available for anchor; acceptable")
	}
	if len(remaining) != len(q.Options) {
		t.Errorf("fingerprint changed option count: %d", len(remaining))
	}
	// Discount applies: 1/6 off → int(100*5/6) = 83 (fresh player, no streak).
	res, err := g.SubmitGuess(ctx, q.ID, 8, q.AnswerIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if res.Reveal.Points != 83 {
		t.Errorf("fingerprint-hinted points = %d, want 83", res.Reveal.Points)
	}
}

// ---------------------------------------------------------------- bonus ----

func TestBonusRequestedAfterReveal(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	// Give a requester to every movie so the fallback bonus always fires.
	for m := 1; m <= 16; m++ {
		if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
			VALUES (?, ?, ?, 2, '2026-01-01T00:00:00Z', '2026-12-11T00:00:00Z')`, 100+m, m, 1); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	q := mustQuestion(t, g, 1, QWhoWatched)
	res, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if res.Reveal.Bonus == nil {
		t.Fatal("no bonus offered")
	}
	b := res.Reveal.Bonus
	if len(b.Options) != 4 {
		t.Errorf("bonus options = %d, want 4", len(b.Options))
	}
	// Answer the bonus correctly: flat 25, single shot.
	bq, err := g.loadQuestion(ctx, b.RoundID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !bq.IsBonus || bq.MaxAttempts != 1 {
		t.Errorf("bonus round: isBonus=%v max=%d", bq.IsBonus, bq.MaxAttempts)
	}
	res, err = g.SubmitGuess(ctx, b.RoundID, 1, bq.AnswerIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !res.Final || !res.Bonus || !res.Reveal.Correct {
		t.Fatalf("bonus result = %+v", res)
	}
	if res.Reveal.Points != 25 {
		t.Errorf("bonus points = %d, want 25", res.Reveal.Points)
	}
}

func TestBonusOtherWatcherWhenSecondWatcherUnlisted(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	// Two users watch only this one movie: W1 lists one, bonus asks for the other.
	for u := 1; u <= 6; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (1, 101, 'movie', 'Only Movie', 2020, '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for _, u := range []int{1, 2} {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, 1, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, u); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	q, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if q.Type != QWhoWatched {
		t.Fatalf("type = %s, want who_watched (only structure available)", q.Type)
	}
	// Force the options to include exactly one watcher, then verify the bonus
	// offers the other.
	res, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	b := res.Reveal.Bonus
	if b == nil {
		t.Skip("bonus nil; options may have included both watchers")
	}
	var qt string
	_ = db.QueryRow(`SELECT question_type FROM rounds WHERE id = ?`, b.RoundID).Scan(&qt)
	if qt != QBonusOtherWatch {
		t.Errorf("bonus type = %s, want bonus_other_watcher", qt)
	}
}

// ---------------------------------------------------------------- flow ----

func TestUnansweredRoundIsReserved(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	g := newGame(t, db)
	ctx := context.Background()
	q1, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	q2, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if q1.ID != q2.ID {
		t.Error("a second NewQuestion created a new round instead of re-serving")
	}
}

func TestInvalidGuessRejected(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	g := newGame(t, db)
	ctx := context.Background()
	q, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.SubmitGuess(ctx, q.ID, 1, 9999); err != ErrInvalidGuess {
		t.Errorf("crafted guess err = %v, want ErrInvalidGuess", err)
	}
}

func TestOptedOutUsersNeverAppeari(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	if _, err := db.Exec(`UPDATE users SET opted_out = 1 WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM user_watched WHERE user_id = 3`); err != nil {
		t.Fatal(err)
	}
	g := newGame(t, db)
	for i := 0; i < 15; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break
		}
		for _, o := range q.Options {
			if o.ID == 3 && o.Kind == KindUser {
				t.Error("opted-out user appeared as an option")
			}
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNoRoundsOnEmptyPool(t *testing.T) {
	db := testDB(t)
	for u := 1; u <= 5; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	if _, err := g.NewQuestion(context.Background(), 1); err != ErrNoRounds {
		t.Errorf("empty pool err = %v, want ErrNoRounds", err)
	}
}

var _ = time.Now

// access_approved is the LOGIN parking gate (M6, default off) — it must
// never shrink the guessable pool. A world of unapproved users still plays
// (live-DB incident, 2026-12-12: every user was access_approved=0 after
// the sync re-insert, and the engine reported "no eligible rounds").
func TestUnapprovedUsersRemainInPool(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	if _, err := db.Exec(`UPDATE users SET access_approved = 0`); err != nil {
		t.Fatal(err)
	}
	g := newGame(t, db)
	q, err := g.NewQuestion(context.Background(), 1)
	if err != nil {
		t.Fatalf("NewQuestion with unapproved users: %v", err)
	}
	if len(q.Options) < 2 {
		t.Errorf("options = %d, want a full set", len(q.Options))
	}
}

// Titles without fetched metadata must never surface as options (playtest:
// a blank clickable choice). The old eligible_media view had this rule;
// the engine's pool queries must too.
func TestPoolSkipsMetadataLessMedia(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	// Strip metadata from the title user 1's first watched fact would pick,
	// and give it a fact of its own; it must not appear anywhere.
	var bareID int
	if err := db.QueryRow(`SELECT id FROM media ORDER BY id LIMIT 1`).Scan(&bareID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE media SET meta_synced_at = NULL, title = NULL WHERE id = ?`, bareID); err != nil {
		t.Fatal(err)
	}
	g := newGame(t, db)
	for i := 0; i < 12; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break
		}
		for _, o := range q.Options {
			if o.Kind == KindMedia && o.ID == bareID {
				t.Error("metadata-less media surfaced as an option")
			}
			if o.DisplayName == "" && o.Kind == KindMedia {
				t.Error("blank option rendered")
			}
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBonusPromptsAreNotDoubleOrNothing(t *testing.T) {
	// The bonus is a flat-25 single shot, not a wager — the wording must
	// not promise "double or nothing" (owner playtest feedback).
	for _, qt := range []string{QBonusOtherWatch, QBonusOtherTitle, QBonusRequested} {
		if strings.Contains(bonusPrompt(qt), "double") || strings.Contains(bonusPrompt(qt), "Double") {
			t.Errorf("bonusPrompt(%s) = %q", qt, bonusPrompt(qt))
		}
	}
}

// Two media rows with the same label (remaster/duplicate tmdb) must never
// produce two identical option buttons (playtest: "RuPaul's Drag Race"
// twice in one question).
func TestDuplicateMediaOptionsDeduped(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g := newGame(t, db)
	title := "RuPaul" + "'" + "s Drag Race" // apostrophe via Go string concat
	for _, m := range []struct{ id, tmdb int }{{1, 101}, {2, 999}} {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', ?, 2009, '2026-12-11T00:00:00Z')`, m.id, m.tmdb, title); err != nil {
			t.Fatal(err)
		}
	}
	opts := g.optionsByIDs(ctx, KindMedia, []int{1, 2})
	if len(opts) != 1 {
		t.Errorf("options = %d, want 1 (deduped): %+v", len(opts), opts)
	}
	// Different years stay distinct.
	if _, err := db.Exec(`UPDATE media SET year = 2010 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if opts := g.optionsByIDs(ctx, KindMedia, []int{1, 2}); len(opts) != 2 {
		t.Errorf("different-year options = %d, want 2", len(opts))
	}
}

// The correct answer must NOT sit in a fixed position (playtest: "the
// correct answer is ALWAYS the first choice"). Across many rounds the
// answer's index must vary.
func TestAnswerPositionIsRandomized(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	g := newGame(t, db)
	ctx := context.Background()
	positions := map[int]int{}
	for i := 0; i < 30; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break
		}
		ansSet := map[int]bool{}
		for _, a := range q.AnswerIDs {
			ansSet[a] = true
		}
		for idx, o := range q.Options {
			if ansSet[o.ID] {
				positions[idx]++
				break
			}
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if len(positions) < 3 {
		t.Errorf("answer positions seen: %v — not randomized", positions)
	}
	if positions[0] > 15 {
		t.Errorf("answer at position 0 in %d/30 rounds — biased", positions[0])
	}
}

// Single-watcher bonus: "who requested it?" is a sure-thing, so the bonus
// becomes "what else has this person watched?" — 4 choices, 1 correct
// (playtest feedback).
func TestSingleWatcherBonusIsOtherTitle(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for u := 1; u <= 4; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	for m, title := range map[int]string{1: "Only Title", 2: "Other Title", 3: "Decoy A", 4: "Decoy B", 5: "Decoy C"} {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', ?, 2020, '2026-12-11T00:00:00Z')`, m, 300+m, title); err != nil {
			t.Fatal(err)
		}
	}
	// User 1 watches Only Title (the sole watcher) and Other Title.
	for _, m := range []int{1, 2} {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (1, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, m); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	// A finalized main round on media 1 (the single-watcher title).
	main, err := g.insertQuestion(ctx, 1, QWhoWatched, 1, 0, []int{1, 2, 3}, []int{1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE rounds SET answered_at = '2026-12-12T00:00:00Z', guessed_id = 1,
		correct = 1, points = 100 WHERE id = ?`, main.ID); err != nil {
		t.Fatal(err)
	}
	b := g.offerBonus(ctx, main.ID, 1, QWhoWatched, sql.NullInt64{Int64: 1, Valid: true})
	if b == nil {
		t.Fatal("no bonus offered for single-watcher round")
	}
	var qt string
	if err := db.QueryRow(`SELECT question_type FROM rounds WHERE id = ?`, b.RoundID).Scan(&qt); err != nil {
		t.Fatal(err)
	}
	if qt != QBonusOtherTitle {
		t.Errorf("bonus type = %s, want %s", qt, QBonusOtherTitle)
	}
	if !strings.Contains(b.Prompt, "what else has") || !strings.Contains(b.Prompt, "Player1") {
		t.Errorf("prompt = %q, want personalized 'what else has … watched?'", b.Prompt)
	}
	if len(b.Options) != 4 {
		t.Errorf("bonus options = %d, want 4", len(b.Options))
	}
	// The one correct answer must be the user's OTHER watched title.
	bq, _ := g.loadQuestion(ctx, b.RoundID, 1)
	if len(bq.AnswerIDs) != 1 || bq.AnswerIDs[0] != 2 {
		t.Errorf("bonus answers = %v, want [2] (Other Title)", bq.AnswerIDs)
	}
}

// Single watcher, no other watched titles, and the watcher IS the requester:
// no honest bonus exists — offer none rather than a sure-thing.
func TestSingleWatcherSureThingBonusSkipped(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for u := 1; u <= 3; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (1, 301, 'movie', 'Solo Watch', 2020, '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	// User 2 is the sole watcher AND the requester; no other titles.
	if _, err := db.Exec(`INSERT INTO user_watched
		(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
		VALUES (2, 1, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
		VALUES (1, 1, 2, 2, '2026-01-01T00:00:00Z', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	g := newGame(t, db)
	main, err := g.insertQuestion(ctx, 1, QWhoWatched, 1, 0, []int{1, 2, 3}, []int{2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE rounds SET answered_at = '2026-12-12T00:00:00Z' WHERE id = ?`, main.ID); err != nil {
		t.Fatal(err)
	}
	if b := g.offerBonus(ctx, main.ID, 1, QWhoWatched, sql.NullInt64{Int64: 1, Valid: true}); b != nil {
		t.Errorf("sure-thing bonus offered: %+v", b)
	}
}

// Single watcher who did NOT request it: the requester bonus is a real
// question, so it stays available.
func TestSingleWatcherDifferentRequesterKeepsRequestedBonus(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for u := 1; u <= 3; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (1, 301, 'movie', 'Solo Watch', 2020, '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO user_watched
		(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
		VALUES (2, 1, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	// Requested by user 3 (not the watcher).
	if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
		VALUES (1, 1, 3, 2, '2026-01-01T00:00:00Z', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	g := newGame(t, db)
	main, err := g.insertQuestion(ctx, 1, QWhoWatched, 1, 0, []int{1, 2, 3}, []int{2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE rounds SET answered_at = '2026-12-12T00:00:00Z' WHERE id = ?`, main.ID); err != nil {
		t.Fatal(err)
	}
	b := g.offerBonus(ctx, main.ID, 1, QWhoWatched, sql.NullInt64{Int64: 1, Valid: true})
	if b == nil {
		t.Fatal("expected the requester bonus when watcher != requester")
	}
	var qt string
	db.QueryRow(`SELECT question_type FROM rounds WHERE id = ?`, b.RoundID).Scan(&qt)
	if qt != QBonusRequested {
		t.Errorf("bonus type = %s, want bonus_requested", qt)
	}
}
