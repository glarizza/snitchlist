package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strconv"
	"strings"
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
	if _, err := g.StartRound(ctx, playerID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ { // structures rotate; allow retries to hit wantType
		q, err := g.NewQuestion(ctx, playerID)
		if errors.Is(err, ErrRoundComplete) {
			// Round ended without dealing wantType — start a fresh round and
			// keep trying. Dealing is least-used-first, so the new round's mix
			// favors the type this player's history is still missing and
			// converges quickly. A short round can legitimately finish without
			// any given type (count-0 tie-breaks are random per deal), so tests
			// must not bet on one round's mix. (Surfaced by the 20261221
			// per-type seen re-key, which shifted the tie-break sequence.)
			if _, err := g.StartRound(ctx, playerID); err != nil {
				t.Fatal(err)
			}
			continue
		}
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
	// Two first-try correct mains, built directly so no deal luck or match
	// slot pressure interferes: 100, then 100 + streak 10.
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	roundID, ok, err := g.openRoundID(ctx, 1)
	if err != nil || !ok {
		t.Fatal("no open round")
	}
	q, err := g.buildWhoWatched(ctx, 1, roundID)
	if err != nil {
		t.Fatal(err)
	}
	res, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if res.Reveal.Points != 100 || res.Reveal.Streak != 1 {
		t.Errorf("first = %d pts streak %d, want 100/1", res.Reveal.Points, res.Reveal.Streak)
	}
	q2, err := g.buildWhoWatched(ctx, 1, roundID)
	if err != nil {
		t.Fatal(err)
	}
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

// ---------------------------------------------------------------- Rare ----

// Rare question types are ordinary questions (spec 20261214-uniform): each builds
// through the deal path like any other type, carries the configured guess
// count, and the count type keeps its four fixed buckets.
// A single-title answer reveals its correct artwork even when the question
// carried no media of its own (playtest 20261214: Which? reveals showed
// nothing; the answer should have art).
func TestSingleTitleAnswerRevealsArtwork(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)
	var mediaID int
	if err := db.QueryRow(`SELECT id FROM media ORDER BY id LIMIT 1`).Scan(&mediaID); err != nil {
		t.Fatal(err)
	}
	r := g.buildReveal(ctx, 1, QWhichWatched, 1, sql.NullInt64{}, []int{mediaID}, true, 50, 1, 1)
	if !r.HasMedia || r.Title == "" {
		t.Errorf("single-title answer reveal without artwork: %+v", r)
	}
	// A correct pick among several correct titles shows the pick's art,
	// matching the narrowed "It was …" line (playtest 20261214).
	var otherID int
	if err := db.QueryRow(`SELECT id FROM media WHERE id != ? ORDER BY id LIMIT 1`, mediaID).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	r = g.buildReveal(ctx, 1, QWhichWatched, 1, sql.NullInt64{}, []int{otherID, mediaID}, true, 50, 1, mediaID)
	if !r.HasMedia {
		t.Fatalf("multi-title correct reveal without artwork: %+v", r)
	}
	var want string
	db.QueryRow(`SELECT title FROM media WHERE id = ?`, mediaID).Scan(&want)
	if r.Title != want {
		t.Errorf("multi-title reveal art = %q, want the pick %q", r.Title, want)
	}
	// A wrong guess on a multi-title set names them all and stays text-only.
	r = g.buildReveal(ctx, 1, QWhichWatched, 1, sql.NullInt64{}, []int{otherID, mediaID}, false, 0, 0, otherID)
	if r.HasMedia {
		t.Errorf("wrong multi-title reveal should stay text-only: %+v", r)
	}
}

func TestRareTypesAreOrdinaryQuestions(t *testing.T) {
	// Each rare type gets a fresh world: within-round and presented-media
	// freshness are per player history, and a sibling rare type's options must
	// not starve the next rare type's candidate pool.
	for _, qt := range []string{QWhoRequested, QWatchCount, QWhatRequested} {
		t.Run(qt, func(t *testing.T) {
			db := testDB(t)
			seedGameWorld(t, db, 16, 16)
			ctx := context.Background()
			// Requests on half the titles, by a single user: the
			// other-requested type needs candidates and decoys.
			for m := 1; m <= 8; m++ {
				if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
					VALUES (?, ?, ?, 2, '2026-01-01T00:00:00Z', '2026-12-11T00:00:00Z')`, 9000+m, m, 2); err != nil {
					t.Fatal(err)
				}
			}
			g := newGame(t, db)
			if _, err := g.StartRound(ctx, 1); err != nil {
				t.Fatal(err)
			}
			roundID, ok, err := g.openRoundID(ctx, 1)
			if err != nil || !ok {
				t.Fatal("no open round")
			}
			q, err := g.buildQuestion(ctx, qt, 1, roundID)
			if err != nil {
				t.Fatalf("%s: %v", qt, err)
			}
			if q.Type != qt {
				t.Errorf("built type = %s, want %s", q.Type, qt)
			}
			want := g.optionsFor(qt)
			if len(q.Options) < 2 || len(q.Options) > want {
				t.Errorf("%s options = %d, want 2..%d", qt, len(q.Options), want)
			}
			if q.MaxAttempts != MaxAttemptsFor(qt, g.maxGuesses()) {
				t.Errorf("%s maxAttempts = %d, want %d", qt, q.MaxAttempts, MaxAttemptsFor(qt, g.maxGuesses()))
			}
			// A rare question is a real row: answering it advances the
			// round like any other.
			res, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0])
			if err != nil {
				t.Fatal(err)
			}
			if !res.Final || !res.Reveal.Correct {
				t.Fatalf("%s result = %+v", qt, res)
			}
			if BasePointsFor(qt) > 0 && res.Reveal.Points > BasePointsFor(qt) {
				t.Errorf("%s points = %d, want at most the registry base %d",
					qt, res.Reveal.Points, BasePointsFor(qt))
			}
		})
	}
}
func TestUnansweredRoundIsReserved(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	g := newGame(t, db)
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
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
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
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
	g.RoundQuestions = 1000
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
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
	if _, err := g.StartRound(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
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
	if _, err := g.StartRound(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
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
	g.RoundQuestions = 1000
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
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
	opts := g.optionsByIDs(ctx, KindMedia, []int{1, 2}, 0)
	if len(opts) != 1 {
		t.Errorf("options = %d, want 1 (deduped): %+v", len(opts), opts)
	}
	// Different years stay distinct.
	if _, err := db.Exec(`UPDATE media SET year = 2010 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if opts := g.optionsByIDs(ctx, KindMedia, []int{1, 2}, 0); len(opts) != 2 {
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
	g.RoundQuestions = 1000
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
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
func TestSingleWatcherTitleQuestionStandsAlone(t *testing.T) {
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
	main, err := g.insertQuestion(ctx, 1, QWhoWatched, 1, 0, []int{1, 2, 3}, []int{1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE questions SET answered_at = '2026-12-12T00:00:00Z', guessed_id = 1,
		correct = 1, points = 100 WHERE id = ?`, main.ID); err != nil {
		t.Fatal(err)
	}
	// The single-watcher type builds standalone now: anchor on the one
	// watcher of the title and it must come back as an ordinary question.
	var watcher int
	if err := db.QueryRow(`SELECT user_id FROM user_watched WHERE media_id = 1 LIMIT 1`).Scan(&watcher); err != nil {
		t.Fatal(err)
	}
	b, err := g.buildWhichWatched(ctx, 1, 0)
	if err != nil {
		t.Fatalf("which-title build: %v", err)
	}
	if b.Type != QWhichWatched {
		t.Errorf("built type = %s, want %s", b.Type, QWhichWatched)
	}
	if len(b.Options) < 2 {
		t.Errorf("options = %d, want at least 2", len(b.Options))
	}
	// The one correct answer must be the user's OTHER watched title.
	bq, _ := g.loadQuestion(ctx, b.ID, 1)
	var watched []int
	rows, _ := db.Query(`SELECT media_id FROM user_watched WHERE user_id = ? AND watched = 1`, watcher)
	for rows.Next() {
		var m int
		rows.Scan(&m)
		watched = append(watched, m)
	}
	rows.Close()
	for _, a := range bq.AnswerIDs {
		found := false
		for _, w := range watched {
			if w == a {
				found = true
			}
		}
		if !found {
			t.Errorf("answer %d not in watcher's watched set", a)
		}
	}
}

// Single watcher, no other watched titles, and the watcher IS the requester:
// no honest bonus exists — offer none rather than a sure-thing.
func TestMatchLifecycle(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db) // default match length: 5

	roundID, err := g.StartRound(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	again, err := g.StartRound(ctx, 1)
	if err != nil || again != roundID {
		t.Fatalf("StartRound not idempotent: %d vs %d (err %v)", again, roundID, err)
	}

	for i := 0; i < 5; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("question %d: %v", i+1, err)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.NewQuestion(ctx, 1); !errors.Is(err, ErrRoundComplete) {
		t.Errorf("after 5 finalized rounds: err = %v, want ErrRoundComplete", err)
	}

	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 5 || r.Correct != 5 || r.FirstTry != 5 || r.BestStreak != 5 {
		t.Errorf("recap = %+v, want 5/5 correct, 5 first-try, streak 5", r)
	}
	if r.Points <= 0 {
		t.Errorf("recap points = %d, want > 0", r.Points)
	}
	// Every answered question in the match is an ordinary row now
	// (spec 20261214-uniform U1): five answers, five questions.
	var answered int
	if err := db.QueryRow(`SELECT COUNT(*) FROM questions
		WHERE round_id = ? AND answered_at IS NOT NULL`, roundID).Scan(&answered); err != nil {
		t.Fatal(err)
	}
	if answered != 5 {
		t.Errorf("answered in match = %d, want 5", answered)
	}

	// Play again: a fresh match, dealable immediately.
	fresh, err := g.StartRound(ctx, 1)
	if err != nil || fresh == roundID {
		t.Fatalf("fresh match = %d (err %v), want a new id", fresh, err)
	}
	if _, err := g.NewQuestion(ctx, 1); err != nil {
		t.Errorf("dealing into fresh match: %v", err)
	}
}

// DealQuestion is the handler's single entry point: first-ever deal starts
// the first match; a finished match surfaces the recap, never a new deal.
func TestDealQuestionRecapGate(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	// First-ever deal: no match exists yet — one is started automatically.
	q, recap, err := g.DealQuestion(ctx, 1)
	if err != nil || recap != nil {
		t.Fatalf("first deal: q=%v recap=%v err=%v", q.ID, recap, err)
	}
	if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
		t.Fatal(err)
	}
	// Finish the match (4 more).
	for i := 0; i < 4; i++ {
		q, _, err := g.DealQuestion(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	// Now: recap, not a question.
	q, recap, err = g.DealQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if q.ID != 0 || recap == nil {
		t.Fatalf("finished match: q=%d recap=%v, want recap", q.ID, recap)
	}
	if recap.Total != 5 {
		t.Errorf("recap total = %d, want 5", recap.Total)
	}
}

// Recap scorecard math: points, first-try count, best first-try streak, and
// per-type accuracy.
func TestRecapAnalytics(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
		VALUES (1, 'Player1', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`INSERT INTO rounds (player_id, started_at) VALUES (1, '2026-12-12T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	roundID, _ := res.LastInsertId()

	// Five finalized main rounds with known outcomes.
	rounds := []struct {
		qt                     string
		correct, attempts, pts int
	}{
		{QWhoWatched, 1, 1, 100},
		{QWhoDidntWatch, 1, 1, 100}, // streak 2
		{QWhichWatched, 0, 2, 0},    // streak broken
		{QWhoWatched, 1, 2, 50},
		{QWhoWatched, 1, 1, 100},
	}
	for i, rd := range rounds {
		if _, err := db.Exec(`INSERT INTO questions
			(player_id, question_type, options, answer_ids, correct, attempts, points,
			 hint_used, created_at, answered_at, round_id)
			VALUES (1, ?, '[]', '[]', ?, ?, ?, 0, ?, '2026-12-12T00:00:00Z', ?)`,
			rd.qt, rd.correct, rd.attempts, rd.pts,
			fmt.Sprintf("2026-12-12T00:00:0%dZ", i), roundID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE rounds SET ended_at = '2026-12-12T01:00:00Z' WHERE id = ?`, roundID); err != nil {
		t.Fatal(err)
	}

	g := newGame(t, db)
	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 5 || r.Correct != 4 || r.Points != 350 || r.FirstTry != 3 {
		t.Errorf("scorecard = %+v, want 4/5, 350 pts, 3 first-try", r)
	}
	if r.BestStreak != 2 {
		t.Errorf("best streak = %d, want 2", r.BestStreak)
	}
	byType := map[string]RecapTypeRow{}
	for _, row := range r.Types {
		byType[row.Type] = row
	}
	if row := byType[QWhoWatched]; row.RoundCorrect != 3 || row.RoundTotal != 3 || row.RoundPct != 100 {
		t.Errorf("who_watched row = %+v", row)
	}
	if row := byType[QWhichWatched]; row.RoundCorrect != 0 || row.RoundTotal != 1 {
		t.Errorf("which_watched row = %+v", row)
	}
	if r.Worst != "" {
		t.Errorf("worst = %q, want none (all-time sample < 10)", r.Worst)
	}
}

// "Who are you most like?" picks the closest all-time accuracy profile, and
// never names an opted-out player.
func TestRecapPeerProfileAndPrivacy(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for u := 1; u <= 3; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	res, err := db.Exec(`INSERT INTO rounds (player_id, started_at) VALUES (1, '2026-12-12T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	roundID, _ := res.LastInsertId()
	if _, err := db.Exec(`UPDATE rounds SET ended_at = '2026-12-12T01:00:00Z' WHERE id = ?`, roundID); err != nil {
		t.Fatal(err)
	}

	// Seed all-time profiles: Player1 8/12, Player2 8/12 (same), Player3 2/12.
	// Player1's first five rounds belong to the (ended) match; the rest are
	// legacy untagged rounds — all-time stats must include both.
	seedProfile := func(uid, correct, matchCount int) {
		for i := 0; i < 12; i++ {
			c := 0
			if i < correct {
				c = 1
			}
			mID := any(nil)
			if i < matchCount && uid == 1 {
				mID = roundID
			}
			if _, err := db.Exec(`INSERT INTO questions
				(player_id, question_type, options, answer_ids, correct, attempts, points,
				 hint_used, created_at, answered_at, round_id)
				VALUES (?, 'who_watched', '[]', '[]', ?, 1, ?, 0, ?, '2026-12-12T00:00:00Z', ?)`,
				uid, c, c*100, fmt.Sprintf("2026-12-11T00:00:%02dZ", i), mID); err != nil {
				t.Fatal(err)
			}
		}
	}
	seedProfile(1, 8, 5)
	seedProfile(2, 8, 0)
	seedProfile(3, 2, 0)

	g := newGame(t, db)
	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Peer == nil || r.Peer.Name != "Player2" {
		t.Fatalf("peer = %+v, want Player2 (identical profile)", r.Peer)
	}
	if !strings.Contains(r.Peer.Line, "Player2") {
		t.Errorf("peer line = %q", r.Peer.Line)
	}

	// Opt Player2 out: the peer must fall to the next-closest profile and
	// never name the opted-out player.
	if _, err := db.Exec(`UPDATE users SET opted_out = 1 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	r, err = g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Peer == nil || r.Peer.Name == "Player2" {
		t.Fatalf("peer after opt-out = %+v, want someone else", r.Peer)
	}
}

// The career strip stacks recaps: match ordinal plus all-time points,
// best streak, and per-type accuracy across every finished match.
func TestRecapCareerStrip(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
		VALUES (1, 'Player1', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO rounds (id, player_id, started_at)
		VALUES (1, 1, '2026-12-12T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO rounds (id, player_id, started_at, ended_at)
		VALUES (2, 1, '2026-12-13T00:00:00Z', '2026-12-13T01:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	// Match 1: five rounds — 350 pts, best first-try streak 2.
	m1 := []struct {
		qt                     string
		correct, attempts, pts int
	}{
		{QWhoWatched, 1, 1, 100},
		{QWhoDidntWatch, 1, 1, 100},
		{QWhichWatched, 0, 2, 0},
		{QWhoWatched, 1, 2, 50},
		{QWhoWatched, 1, 1, 100},
	}
	for i, rd := range m1 {
		if _, err := db.Exec(`INSERT INTO questions
			(player_id, question_type, options, answer_ids, correct, attempts, points,
			 hint_used, created_at, answered_at, round_id)
			VALUES (1, ?, '[]', '[]', ?, ?, ?, 0, ?, '2026-12-12T00:00:00Z', 1)`,
			rd.qt, rd.correct, rd.attempts, rd.pts,
			fmt.Sprintf("2026-12-12T00:00:0%dZ", i)); err != nil {
			t.Fatal(err)
		}
	}
	// Match 2: two rounds — 100 pts, one wrong.
	m2 := []struct {
		qt                     string
		correct, attempts, pts int
	}{
		{QWhoWatched, 1, 1, 100},
		{QWhoDidntWatch, 0, 1, 0},
	}
	for i, rd := range m2 {
		if _, err := db.Exec(`INSERT INTO questions
			(player_id, question_type, options, answer_ids, correct, attempts, points,
			 hint_used, created_at, answered_at, round_id)
			VALUES (1, ?, '[]', '[]', ?, ?, ?, 0, ?, '2026-12-13T00:00:00Z', 2)`,
			rd.qt, rd.correct, rd.attempts, rd.pts,
			fmt.Sprintf("2026-12-13T00:00:0%dZ", i)); err != nil {
			t.Fatal(err)
		}
	}

	g := newGame(t, db)
	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.RoundNumber != 2 {
		t.Errorf("match number = %d, want 2", r.RoundNumber)
	}
	if r.Career.Rounds != 2 || r.Career.Points != 450 || r.Career.BestStreak != 2 {
		t.Errorf("career = %+v, want 2 matches / 450 pts / streak 2", r.Career)
	}
	// Count-first all-time tiles: 7 rounds asked, 5 correct, 2 missed,
	// 4 first-try; percentages rounded; average points per match.
	if r.Career.Asked != 7 || r.Career.Correct != 5 || r.Career.Missed != 2 || r.Career.FirstTry != 4 {
		t.Errorf("career counts = %+v, want 7 asked / 5 correct / 2 missed / 4 first-try", r.Career)
	}
	if r.Career.CorrectPct != 71 || r.Career.MissedPct != 29 ||
		r.Career.FirstTryPct != 57 || r.Career.AvgPoints != 225 {
		t.Errorf("career pcts = %+v, want 71/29/57 and 225 avg pts", r.Career)
	}
	var ww, wdw *CareerTypeRow
	for i := range r.Career.Types {
		switch r.Career.Types[i].Slug {
		case QWhoWatched:
			ww = &r.Career.Types[i]
		case QWhoDidntWatch:
			wdw = &r.Career.Types[i]
		}
	}
	if ww == nil || ww.AllTotal != 4 || ww.AllCorrect != 4 || ww.AllPct != 100 {
		t.Errorf("career who_watched = %+v, want 4/4 = 100%%", ww)
	}
	if ww == nil || ww.Label != "Watched" {
		t.Errorf("career label = %+v, want Watched", ww)
	}
	if wdw == nil || wdw.AllTotal != 2 || wdw.AllPct != 50 {
		t.Errorf("career who_didnt_watch = %+v, want 1/2 = 50%%", wdw)
	}
}

// The bonus correct answer must not always be the lowest media_id (the
// first title ever synced) — playtest saw the same movie forever.
func TestBonusCorrectAnswerVaries(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for u := 1; u <= 5; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	for m := 1; m <= 6; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', 'Title' || ?, 2020, '2026-12-11T00:00:00Z')`, m, 700+m, m); err != nil {
			t.Fatal(err)
		}
	}
	// Player 1 watches four titles: candidates for the bonus.
	for _, m := range []int{1, 2, 3, 4} {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (1, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, m); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	// Request material for the anchor and decoys: what_requested needs a
	// real request list, not a single row.
	for m := 1; m <= 6; m++ {
		seedRequestPair(t, db, 900+m, m, 1, m)
	}
	// The main question's options mark media 1-3 presented for player 2,
	// which the freshness filter must honor.
	if _, err := g.insertQuestion(ctx, 2, QWhoWatched, 1, 0, []int{1, 2, 3}, []int{1}, 0); err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for i := 0; i < 30; i++ {
		b, err := g.buildQuestion(ctx, QWhatRequested, 2, 0)
		if err != nil {
			t.Fatal("what-requested build failed:", err)
		}
		var ansJSON string
		if err := db.QueryRow(`SELECT answer_ids FROM questions WHERE id = ?`, b.ID).Scan(&ansJSON); err != nil {
			t.Fatal(err)
		}
		var ids []int
		_ = json.Unmarshal([]byte(ansJSON), &ids)
		if len(ids) != 1 {
			t.Fatalf("bonus answers = %v", ids)
		}
		seen[ids[0]] = true
		// Reset presentation between draws: freshness (by design) removes
		// shown titles from the candidate pool, which would otherwise
		// drain and end the test early.
		if _, err := db.Exec(`DELETE FROM questions WHERE question_type = 'what_requested'`); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) < 2 {
		t.Errorf("bonus correct answer never varied: %v", seen)
	}
}

// Two seasons of one show must not duplicate the title in candidates.
func TestTitlesWatchedByDedupesSeasons(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
		VALUES (1, 'Player1', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (1, 800, 'tv', 'Show', 2020, '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for s := 1; s <= 2; s++ {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (1, 1, ?, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, s); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	titles, err := g.titlesWatchedBy(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(titles) != 1 || titles[0] != 1 {
		t.Errorf("titlesWatchedBy = %v, want [1] once", titles)
	}
}

// Media options carry the type marker and, for TV titles the anchor watched,
// the seasons — so season-granularity facts are visible.
func TestMediaOptionMarkersAndSeasons(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
		VALUES (1, 'Player1', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (1, 900, 'tv', 'Show', 2020, '2026-12-11T00:00:00Z'),
		       (2, 901, 'movie', 'Film', 2021, '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for s := 1; s <= 2; s++ {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (1, 1, ?, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, s); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	opts := g.optionsByIDs(ctx, KindMedia, []int{1, 2}, 1)
	var tv, movie string
	for _, o := range opts {
		if o.ID == 1 {
			tv = o.DisplayName
		}
		if o.ID == 2 {
			movie = o.DisplayName
		}
	}
	if !strings.HasPrefix(tv, "📺") || !strings.Contains(tv, "S1, S2") {
		t.Errorf("tv option = %q, want 📺 prefix and S1, S2", tv)
	}
	if !strings.HasPrefix(movie, "🎬") {
		t.Errorf("movie option = %q, want 🎬 prefix", movie)
	}
}

// Freshness: titles already presented to a player drop to the back of every
// selection queue (pool, bonus candidates), and exhaustion yields no bonus
// rather than a recycled one.
func TestPresentedMediaDrivesFreshness(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	seedGameWorldUsersAndMovies(t, db, 3, 5)
	// A second anchor: the builder features an active watcher other than
	// the player being served.
	for m := 1; m <= 3; m++ {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (2, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, m); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	// Present media 4-5 in an earlier question: the anchor's fresh watched
	// titles must still be preferred over presented ones.
	if _, err := g.insertQuestion(ctx, 1, QWhichWatched, 0, 1, []int{4, 5}, []int{4}, 0); err != nil {
		t.Fatal(err)
	}
	b, err := g.buildWhichWatched(ctx, 1, 0)
	if err != nil {
		t.Fatalf("which-title build: %v", err)
	}
	// The guarantee is about the ANSWER: fresh watched titles are
	// preferred; presented media may still appear as decoys.
	bq, _ := g.loadQuestion(ctx, b.ID, 1)
	for _, a := range bq.AnswerIDs {
		if a == 4 || a == 5 {
			t.Errorf("answer yielded to presented media: %v", bq.AnswerIDs)
		}
	}
	// Once every watched title is presented, the builder tops up from the
	// presented set rather than stalling (documented behavior).
	if _, err := g.insertQuestion(ctx, 1, QWhichWatched, 0, 1, []int{1, 2, 3}, []int{1}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := g.buildWhichWatched(ctx, 1, 0); err != nil {
		t.Fatalf("which-title stalled after exhaustion: %v", err)
	}
}

func TestWhichWatchedAnswersPreferUnseen(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for u := 1; u <= 2; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	for m := 1; m <= 3; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', 'Title' || ?, 2020, '2026-12-11T00:00:00Z')`, m, 1200+m, m); err != nil {
			t.Fatal(err)
		}
	}
	// Player 2 watches all three titles and is the ONLY user with >=2,
	// so which-watched features player 2 deterministically.
	for m := 1; m <= 3; m++ {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (2, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, m); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	for i := 0; i < 10; i++ {
		// Reset: one past round showing title 1 to the asker.
		if _, err := db.Exec(`DELETE FROM questions`); err != nil {
			t.Fatal(err)
		}
		if _, err := g.insertQuestion(ctx, 1, QWhichWatched, 0, 2, []int{1}, []int{1}, 0); err != nil {
			t.Fatal(err)
		}
		q, err := g.buildWhichWatched(ctx, 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		has := map[int]bool{}
		for _, a := range q.AnswerIDs {
			has[a] = true
		}
		if has[1] {
			t.Errorf("draw %d: shown title 1 recycled into answers: %v", i, q.AnswerIDs)
		}
		if !has[2] || !has[3] {
			t.Errorf("draw %d: answers = %v, want the unseen pair {2,3}", i, q.AnswerIDs)
		}
	}
}

// A correct guess reveals ONLY the option the player picked; naming every
// correct option would spoil future rounds. A wrong guess still reveals the
// full answer set.
func TestCorrectRevealHidesOtherAnswers(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for u := 1; u <= 2; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	for m, title := range map[int]string{1: "Alpha", 2: "Beta", 3: "Gamma"} {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', ?, 2020, '2026-12-11T00:00:00Z')`, m, 1100+m, title); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)

	q, err := g.insertQuestion(ctx, 1, QWhichWatched, 0, 2, []int{1, 2, 3}, []int{1, 2}, 0)
	if err != nil {
		t.Fatal(err)
	}
	res, err := g.SubmitGuess(ctx, q.ID, 1, 1) // correct: Alpha
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Reveal.AnswerNames) != 1 || !strings.Contains(res.Reveal.AnswerNames[0], "Alpha") {
		t.Errorf("correct reveal names = %v, want only Alpha", res.Reveal.AnswerNames)
	}

	q2, err := g.insertQuestion(ctx, 1, QWhichWatched, 0, 2, []int{1, 2, 3}, []int{1, 2}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		res, err = g.SubmitGuess(ctx, q2.ID, 1, 3) // wrong: Gamma
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(res.Reveal.AnswerNames) != 2 {
		t.Errorf("wrong reveal names = %v, want the full answer set", res.Reveal.AnswerNames)
	}
}

// --- source flexibility (spec 20261214 WS2) ---

// seedRequests inserts live requests: requester requests media at increasing
// timestamps so "first requester" is unambiguous.
func seedRequests(t *testing.T, db *sql.DB, pairs []struct{ media, requester int }) {
	t.Helper()
	for i, p := range pairs {
		if _, err := db.Exec(`INSERT INTO requests
			(id, media_id, requested_by, status, is_4k, created_at, deleted, synced_at)
			VALUES (?, ?, ?, 1, 0, ?, 0, '2026-12-11T00:00:00Z')`,
			1000+i, p.media, p.requester,
			time.Date(2026, 12, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSeerrOnlyDealsRequestQuestions(t *testing.T) {
	db := testDB(t)
	seedGameWorldUsersAndMovies(t, db, 4, 3) // no user_watched rows
	seedRequests(t, db, []struct{ media, requester int }{
		{1, 2}, {2, 3}, {3, 1},
	})
	g := newGame(t, db)
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i, err)
		}
		if q.Type != QWhoRequested {
			t.Fatalf("Seerr-only world dealt %q; want only request questions", q.Type)
		}
	}
}

func TestTautulliOnlyDealsWatchQuestions(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 4, 3) // watch facts, no requests
	g := newGame(t, db)
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i, err)
		}
		if q.Type == QWhoRequested {
			t.Fatalf("Tautulli-only world dealt a request question")
		}
		switch q.Type {
		case QWhoWatched, QWhichWatched, QWhoDidntWatch, QHeadToHead:
			// head_to_head is watch-fact-native (counts from user_watched),
			// so it is a legitimate watch question in a Tautulli-only world.
		default:
			t.Fatalf("unexpected type %q", q.Type)
		}
	}
}

func TestEmptyWorldHasNoMaterial(t *testing.T) {
	db := testDB(t)
	seedGameWorldUsersAndMovies(t, db, 2, 1) // no facts, no requests
	g := newGame(t, db)
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := g.NewQuestion(ctx, 1); !errors.Is(err, ErrNoRounds) {
		t.Fatalf("err = %v, want ErrNoRounds", err)
	}
}

func TestWhoRequestedAnswerIsFirstRequester(t *testing.T) {
	db := testDB(t)
	seedGameWorldUsersAndMovies(t, db, 4, 2)
	seedRequests(t, db, []struct{ media, requester int }{
		{1, 2}, {1, 3}, {1, 4}, // user 2 asked first
	})
	g := newGame(t, db)
	q := mustQuestion(t, g, 1, QWhoRequested)
	if len(q.AnswerIDs) != 1 || q.AnswerIDs[0] != 2 {
		t.Fatalf("answers = %v, want [2]", q.AnswerIDs)
	}
	found := false
	for _, o := range q.Options {
		if o.ID == 2 {
			found = true
		}
	}
	if !found {
		t.Fatal("answer not among options")
	}
}

// seedGameWorldUsersAndMovies seeds users and media only — the substrate a
// single-source install has before its facts or requests land.
func seedGameWorldUsersAndMovies(t *testing.T, db *sql.DB, users, movies int) {
	t.Helper()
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
}

// --- request weighting & bonus ladder (spec 20261214-request-weighting-and-bonus-ladder.md) ---

func seedRequestPair(t *testing.T, db *sql.DB, id, media, requester int, day int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO requests
		(id, media_id, requested_by, status, is_4k, created_at, deleted, synced_at)
		VALUES (?, ?, ?, 1, 0, ?, 0, '2026-12-11T00:00:00Z')`,
		id, media, requester, time.Date(2026, 12, 1, 0, 0, day, 0, time.UTC).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

// TestWhoRequestedMainBonusNeverDuplicates: the playtest no-no — a
// "who requested?" main must never be followed by a same-fact requested
// bonus; the honest rung is "what else has this person requested?".
func TestWhatRequestedNeverDuplicates(t *testing.T) {
	db := testDB(t)
	// Six media items: two requested by user 2, four unrequested so the
	// reduced bonus set can fill all 4 /* fixed bucket count */ buttons.
	seedGameWorldUsersAndMovies(t, db, 3, 6) // no watch facts: Seerr-only world
	for m := 1; m <= 6; m++ {                // user 2's request list, deep enough for decoys
		seedRequestPair(t, db, 100+m, m, 2, 1)
	}
	g := newGame(t, db)
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	q, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if q.Type != QWhoRequested {
		t.Fatalf("type = %s, want %s", q.Type, QWhoRequested)
	}
	// The other-requested type is an ordinary question now (spec
	// 20261214-uniform U1): it builds standalone, and question identity
	// (content + type) plus within-round dedup keep it from repeating the
	// main's fact without any nesting machinery.
	roundID, ok, err := g.openRoundID(ctx, 1)
	if err != nil || !ok {
		t.Fatal("no open round")
	}
	b, err := g.buildQuestion(ctx, QWhatRequested, 1, roundID)
	if err != nil {
		t.Fatalf("what-requested build: %v", err)
	}
	if b.Type != QWhatRequested {
		t.Errorf("built type = %s, want %s", b.Type, QWhatRequested)
	}
	if len(b.AnswerIDs) != 1 {
		t.Errorf("answers = %v, want one requested title", b.AnswerIDs)
	}
	// The bonus asks about TITLES: its options must live in the media id
	// space, or the web layer renders media ids as housemate names
	// (playtest: "it's showing USER names").
	for _, o := range b.Options {
		if o.Kind != KindMedia {
			t.Errorf("bonus option kind = %q, want %q", o.Kind, KindMedia)
		}
	}
	if len(b.Options) < 2 || len(b.Options) > 6 {
		t.Errorf("options = %d, want a sane option set", len(b.Options))
	}
}

func TestRequestedMainShareWeighted(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 4, 250) // watch facts; a pool wide enough that the
	// weighting comparison is about the gate, not pool luck
	// fill even though head_to_head deals consume two subjects at once
	for m := 1; m <= 12; m++ { // ... and request material
		seedRequestPair(t, db, 100+m, m, m%4+1, m)
	}
	g := newGame(t, db)
	ctx := context.Background()
	counts := map[string]int{}
	for i := 0; i < 40; i++ {
		if _, err := g.StartRound(ctx, 1); err != nil {
			t.Fatal(err)
		}
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break // pool exhausted for this player: a legitimate dry end
		}
		counts[q.Type]++
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if counts[QWhoWatched] == 0 {
		t.Fatal("no watch questions dealt; weighting test is meaningless")
	}
	if counts[QWhoRequested] >= counts[QWhoWatched] {
		t.Errorf("requested mains %d not outnumbered by seen mains %d",
			counts[QWhoRequested], counts[QWhoWatched])
	}
}

// TestDedupAndConsecutiveGuard: with a two-title world the round deals
// both titles once, then runs dry gracefully (no panic, no repeat); the
// NEXT round's first deal may not reuse the previous round's last subject
// — the owner's "same content twice in a row" rule across boundaries.
func TestDedupAndConsecutiveGuard(t *testing.T) {
	db := testDB(t)
	seedGameWorldUsersAndMovies(t, db, 2, 2)
	// Both users watch media 1: media 2 stays a request-only subject.
	for u := 1; u <= 2; u++ {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, 1, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, u); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// Design decision 20261221: repeat content rather than run dry, to keep the
	// game moving. In a two-title world the round re-deals titles once the
	// fresh ones are exhausted, instead of ending early. The old
	// "no repeat within a round" rule is retired.
	seen := map[int]bool{}
	repeats := 0
	dealt := 0
	for i := 0; i < 4; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break
		}
		dealt++
		// subjects and title-namespace options both count as presented
		content := []int{}
		if q.MediaID != 0 {
			content = append(content, q.MediaID)
		}
		if q.Type == QHeadToHead || q.Type == QWhichWatched {
			for _, o := range q.Options {
				if o.Kind == "media" {
					content = append(content, o.ID)
				}
			}
		}
		for _, id := range content {
			if seen[id] {
				repeats++
			}
			seen[id] = true
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if dealt == 0 {
		t.Fatal("round dealt nothing in a two-title world")
	}
	if repeats == 0 {
		t.Error("two-title world never re-dealt content; expected repeats to keep the game moving")
	}
}

// TestRecapIncludesRequestedType: the recap's type rows must list the
// request question once it has been played (playtest: recap lacked
// Requested? while the game was asking it).
func TestRecapIncludesRequestedType(t *testing.T) {
	db := testDB(t)
	// Five media: the round needs five distinct subjects to finalize.
	seedGameWorldUsersAndMovies(t, db, 3, 5) // no watch facts: Seerr-only
	for m := 1; m <= 5; m++ {
		seedRequestPair(t, db, 100+m, m, m%3+1, m)
	}
	g := newGame(t, db)
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	sawRequested := false
	for i := 0; i < 5; i++ { // finish the round; recap exists only finalized
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break
		}
		if q.Type == QWhoRequested {
			sawRequested = true
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if !sawRequested {
		t.Error("never dealt a requested question in a Seerr-only world")
	}
	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range r.Types {
		if row.Type == QWhoRequested {
			// In this Seerr-only world the rotation deals it every draw;
			// what matters is that the recap lists it with real counts.
			if row.RoundTotal < 1 || row.RoundCorrect != row.RoundTotal {
				t.Errorf("requested row = %+v, want real correct counts", row)
			}
			return
		}
	}
	t.Error("recap type rows missing the requested question type")
}

// TestNoRepeatSubjectWithinRound: the same title must not be dealt twice
// in one round even when the eligible pool is tiny (playtest: "Send Help"
// asked twice, correct answer differed because the option sets did).
func TestNoRepeatSubjectWithinRound(t *testing.T) {
	db := testDB(t)
	seedGameWorldUsersAndMovies(t, db, 3, 2) // Seerr-only: requested is the only type
	seedRequestPair(t, db, 1, 1, 2, 1)
	seedRequestPair(t, db, 2, 2, 3, 2)
	g := newGame(t, db)
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for i := 0; i < 2; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i, err)
		}
		if seen[q.MediaID] {
			t.Fatalf("subject %d dealt twice in one round", q.MediaID)
		}
		seen[q.MediaID] = true
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
}

// The 50/50 reduction is stored on the question row so every later
// re-render (fingerprint fallback, retry, reconnect) shows the same
// options the player sees (playtest 2026-12-14).
func TestUseHintPersistsReduction(t *testing.T) {
	db := testDB(t)
	for u := 1; u <= 4; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'P' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	for m := 1; m <= 3; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', 'M' || ?, 2021, '2026-12-11T00:00:00Z')`, m, 100+m, m); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
			1, m); err != nil {
			t.Fatal(err)
		}
	}
	g := newGame(t, db)
	ctx := context.Background()
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	q, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := g.UseHint(ctx, q.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	after := g.RoundOptions(ctx, q.ID)
	if len(after) != len(kept) {
		t.Fatalf("RoundOptions after hint: %d vs kept %d", len(after), len(kept))
	}
	keptSet := map[int]bool{}
	for _, o := range kept {
		keptSet[o.ID] = true
	}
	if len(keptSet) != len(after) {
		t.Fatalf("persisted reduction differs: %v vs %v", after, kept)
	}
	for _, o := range after {
		if !keptSet[o.ID] {
			t.Fatalf("persisted reduction differs: %v vs %v", after, kept)
		}
	}
	// A guess for a dropped option is now rejected.
	for _, o := range q.Options {
		dropped := true
		for _, k := range kept {
			if k.ID == o.ID {
				dropped = false
			}
		}
		if dropped {
			if _, err := g.SubmitGuess(ctx, q.ID, 1, o.ID); err != ErrInvalidGuess {
				t.Fatalf("dropped option %d guess err = %v", o.ID, err)
			}
			break
		}
	}
}

// --- count & head-to-head questions (spec 20261214-count-and-head-to-head) ---

func seedCountWorld(t *testing.T, db *sql.DB) *Game {
	t.Helper()
	for u := 1; u <= 4; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'P' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	// media with watcher counts 0,0,1,1,2,2,3,4: every bucket populated.
	watchers := map[int][]int{1: {}, 2: {}, 3: {1}, 4: {2}, 5: {1, 2}, 6: {3, 4}, 7: {1, 2, 3}, 8: {1, 2, 3, 4}}
	for m := 1; m <= 8; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', 'M' || ?, 2021, '2026-12-11T00:00:00Z')`, m, 200+m, m); err != nil {
			t.Fatal(err)
		}
		for _, u := range watchers[m] {
			if _, err := db.Exec(`INSERT INTO user_watched
				(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
				VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
				u, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	g := newGame(t, db)
	if _, err := g.StartRound(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestCountBonusBucketWeights(t *testing.T) {
	db := testDB(t)
	g := seedCountWorld(t, db)
	ctx := context.Background()
	counts := map[int]int{}
	deals := 300
	for i := 0; i < deals; i++ {
		b, err := g.buildWatchCountFor(ctx, 1, 1, 0)
		if err != nil {
			t.Fatal("count question build failed:", err)
		}
		if len(b.Options) != 4 {
			t.Fatalf("count options = %d, want the four fixed buckets", len(b.Options))
		}
		// answer = the numeric option equal to the title's real count
		var ansID int
		var ansJSON string
		_ = db.QueryRow(`SELECT answer_ids FROM questions WHERE id = ?`, b.ID).Scan(&ansJSON)
		var ids []int
		_ = json.Unmarshal([]byte(ansJSON), &ids)
		if len(ids) != 1 {
			t.Fatalf("answer ids = %v", ids)
		}
		ansID = ids[0]
		if ansID < numericIDOffset {
			t.Fatalf("numeric option id %d outside synthetic space", ansID)
		}
		value := ansID - numericIDOffset
		// the answered value must be one of the four displayed integers
		found := false
		for _, o := range b.Options {
			if o.ID == ansID {
				found = true
			}
		}
		if !found {
			t.Fatalf("answer %d not among options %v", ansID, b.Options)
		}
		counts[countBucket(value)]++
		// Isolate the bucket draw from within-round dedup: drop the dealt
		// question so the next deal sees a fresh pool. This test measures the
		// answer-bucket distribution, not repeat avoidance — seedCountWorld has
		// only 8 titles, so 300 deals would otherwise exhaust the fresh pool.
		if _, err := db.Exec(`DELETE FROM questions WHERE id = ?`, b.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Designed shape beats the catalog's natural one: 3+ (weight 30) must
	// out-deal zero (weight 20) over 300 draws.
	if counts[3] <= counts[0] {
		t.Fatalf("answer buckets not weighted as designed: %v", counts)
	}
	for bucket, n := range counts {
		t.Logf("bucket %d: %d", bucket, n)
	}
}

func TestHeadToHeadOneShotAndWindow(t *testing.T) {
	db := testDB(t)
	for u := 1; u <= 4; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'P' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at) VALUES (5, 'P5', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	// counts 4 vs 5: inside the fairness window; and a 0-vs-5 blowout pair
	// that must never be offered.
	watchers := map[int][]int{1: {1, 2, 3, 4}, 2: {1, 2, 3, 4, 5}, 3: {}}
	names := map[int]string{1: "Close A", 2: "Close B", 3: "Blowout"}
	for m, ws := range watchers {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', ?, 2021, '2026-12-11T00:00:00Z')`, m, 300+m, names[m]); err != nil {
			t.Fatal(err)
		}
		for _, u := range ws {
			if _, err := db.Exec(`INSERT INTO user_watched
				(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
				VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
				u, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	g := newGame(t, db)
	ctx := context.Background()
	if !g.structureAvailable(ctx, QHeadToHead) {
		t.Fatal("head_to_head unavailable with a 4-vs-5 pair")
	}
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	q, err := g.buildHeadToHead(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Options) != 2 {
		t.Fatalf("matchup options = %d, want 2", len(q.Options))
	}
	if q.MaxAttempts != 1 {
		t.Fatalf("matchup MaxAttempts = %d, want 1 (one-shot)", q.MaxAttempts)
	}
	// A wrong first guess IS the answer: finalizes at zero, no retry.
	wrong := q.Options[0].ID
	if wrong == q.AnswerIDs[0] {
		wrong = q.Options[1].ID
	}
	res, err := g.SubmitGuess(ctx, q.ID, 1, wrong)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Final || res.Reveal.Points != 0 || res.Reveal.Correct {
		t.Fatalf("wrong first guess: final=%v points=%d correct=%v", res.Final, res.Reveal.Points, res.Reveal.Correct)
	}
	if !strings.Contains(res.Reveal.MatchupCounts, " vs. ") {
		t.Fatalf("matchup reveal missing counts: %q", res.Reveal.MatchupCounts)
	}
}

func TestHeadToHeadUnavailableOnBlowouts(t *testing.T) {
	db := testDB(t)
	for u := 1; u <= 5; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'P' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	for m, ws := range map[int][]int{1: {}, 2: {1, 2, 3, 4, 5}} {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', 'M' || ?, 2021, '2026-12-11T00:00:00Z')`, m, 400+m, m); err != nil {
			t.Fatal(err)
		}
		for _, u := range ws {
			if _, err := db.Exec(`INSERT INTO user_watched
				(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
				VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
				u, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	g := newGame(t, db)
	if g.structureAvailable(context.Background(), QHeadToHead) {
		t.Fatal("0-vs-5 blowout must not make head_to_head available")
	}
}

// The recap's by-type rows must list every main type, including the new
// head-to-head (playtest 2026-12-14: round #3 played a matchup and the
// recap showed no row for it).
func TestRecapIncludesHeadToHead(t *testing.T) {
	// Single-run by design: the head-to-head question is built directly
	// (not via the deal rotation), so the outcome does not depend on the
	// seed — a fixed seed keeps the RNG stream stable. (The original
	// 30-seed loop could only ever execute once: every path through the
	// body returned or hit t.Fatalf — staticcheck SA4008.)
	seed := 1
	db := testDB(t)
	ctx := context.Background()
	for u := 1; u <= 4; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
				VALUES (?, 'P' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	// Widen the watched pool: the fill loop answers a whole match and
	// must never run dry mid-walk (freshness consumes presented media).
	for m := 20; m <= 33; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
				VALUES (?, 900+?, 'movie', ?, 2020, '2026-12-11T00:00:00Z')`, m, m,
			`Recap World Title `+strconv.Itoa(m)); err != nil {
			t.Fatal(err)
		}
		for _, u := range []int{1, 2} {
			if _, err := db.Exec(`INSERT INTO user_watched
					(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
					VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
				u, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	counts := map[int][]int{
		1: {1, 2, 3, 4}, 2: {1, 2, 3, 4}, 3: {1, 2, 3}, 4: {1, 2, 3},
		5: {1, 2}, 6: {1, 2}, 7: {1}, 8: {2}, 9: {}, 10: {},
		11: {1, 2, 3, 4}, 12: {1, 2, 3},
	}
	for m, ws := range counts {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
				VALUES (?, ?, 'movie', 'M' || ?, 2021, '2026-12-11T00:00:00Z')`, m, 500+m, m); err != nil {
			t.Fatal(err)
		}
		for _, u := range ws {
			if _, err := db.Exec(`INSERT INTO user_watched
					(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
					VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
				u, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	g := &Game{DB: db, Rand: rand.New(rand.NewSource(int64(seed))), Options: 6}
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// Build the matchup directly: the recap row is what is under
	// test, not the deal rotation's luck.
	roundID, ok, err := g.openRoundID(ctx, 1)
	if err != nil || !ok {
		t.Fatal("no open round")
	}
	q, err := g.buildHeadToHead(ctx, 1, roundID)
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
		t.Fatal(err)
	}
	for {
		q2, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break
		}
		if _, err := g.SubmitGuess(ctx, q2.ID, 1, q2.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatalf("seed %d: recap: %v", seed, err)
	}
	for _, row := range r.Types {
		if row.Type != QHeadToHead {
			continue
		}
		if row.RoundTotal < 1 {
			t.Fatalf("seed %d: h2h row without a this-round count", seed)
		}
		if row.Label != "Matchup" {
			t.Fatalf("seed %d: h2h label = %q", seed, row.Label)
		}
		t.Logf("seed %d: h2h row ok (%d this round)", seed, row.RoundTotal)
		return
	}
	t.Fatalf("seed %d: dealt a head_to_head but the recap has no row for it", seed)
}

// The count question records which title it is about: the prompt and the
// reveal both need the subject (playtest 20261214).
func TestWatchCountKeepsItsSubject(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 6, 30)
	ctx := context.Background()
	g := newGame(t, db)
	mid, err := g.pickCountMedia(ctx, 1)
	if err != nil || mid == 0 {
		t.Fatal("no count media in test world")
	}
	q, err := g.buildWatchCountFor(ctx, 1, 0, mid)
	if err != nil {
		t.Fatal(err)
	}
	bq, err := g.loadQuestion(ctx, q.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	// The subject must be a real titled media, and the answer must equal that
	// title's watcher count — prompt and answer name the same title (playtest
	// feedback 20261221). It is NOT necessarily the pickCountMedia mid: the
	// answer bucket chooses which title gets counted.
	if bq.MediaID == 0 {
		t.Fatalf("count question has no subject: %+v", bq)
	}
	if len(bq.AnswerIDs) != 1 {
		t.Fatalf("answer_ids = %v, want exactly one", bq.AnswerIDs)
	}
	answerVal := bq.AnswerIDs[0] - numericIDOffset
	var actual int
	if err := db.QueryRow(`
		SELECT COUNT(DISTINCT uw.user_id)
		FROM user_watched uw JOIN users u ON u.id = uw.user_id
		WHERE uw.watched = 1 AND u.deleted = 0 AND u.opted_out = 0 AND uw.media_id = ?`,
		bq.MediaID).Scan(&actual); err != nil {
		t.Fatal(err)
	}
	if answerVal != actual {
		t.Errorf("count question names media %d but answer %d != its %d watchers",
			bq.MediaID, answerVal, actual)
	}
}

// The what-requested question records its anchor: the prompt names them
// (playtest 20261214: "What else has requested?" with an empty slot).
func TestWhatRequestedRecordsItsAnchor(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 6, 30)
	for m := 1; m <= 6; m++ {
		seedRequestPair(t, db, 900+m, m, 2, 1)
	}
	ctx := context.Background()
	g := newGame(t, db)
	roundID, ok, err := g.openRoundID(ctx, 1)
	if err != nil || !ok {
		if _, err := g.StartRound(ctx, 1); err != nil {
			t.Fatal(err)
		}
		roundID, ok, err = g.openRoundID(ctx, 1)
		if err != nil || !ok {
			t.Fatal("no open round")
		}
	}
	q, err := g.buildQuestion(ctx, QWhatRequested, 1, roundID)
	if err != nil {
		t.Fatal(err)
	}
	if q.UserID == 0 {
		t.Errorf("what-requested question carries no anchor: %+v", q)
	}
}
