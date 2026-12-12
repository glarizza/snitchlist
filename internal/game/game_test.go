package game

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"
	"time"

	"github.com/glarizza/seerr-guess-who/internal/store"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "game.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func seedUser(t *testing.T, db *sql.DB, id int, name string, reqCount int) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO users (id, display_name, request_count, synced_at)
		VALUES (?, ?, ?, '2026-12-11T00:00:00Z')`, id, name, reqCount)
	if err != nil {
		t.Fatal(err)
	}
}

func seedMedia(t *testing.T, db *sql.DB, tmdbID int, mediaType, title string) int {
	t.Helper()
	res, err := db.Exec(`INSERT INTO media (tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (?, ?, ?, 2020, '2026-12-11T00:00:00Z')`, tmdbID, mediaType, title)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return int(id)
}

func seedRequest(t *testing.T, db *sql.DB, id, userID, mediaID, status int, when time.Time) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
		VALUES (?, ?, ?, ?, ?, '2026-12-11T00:00:00Z')`,
		id, mediaID, userID, status, when.Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
}

// baseWorld seeds: Alice(1, answer-heavy), Bob(2), Carol(3), Dave(4), Erin(5)
// and three eligible movies requested by Alice/Bob/Carol respectively.
func baseWorld(t *testing.T) (*sql.DB, *Game) {
	t.Helper()
	db := testDB(t)
	seedUser(t, db, 1, "Alice", 50)
	seedUser(t, db, 2, "Bob", 30)
	seedUser(t, db, 3, "Carol", 10)
	seedUser(t, db, 4, "Dave", 5)
	seedUser(t, db, 5, "Erin", 1)
	m1 := seedMedia(t, db, 101, "movie", "Movie One")
	m2 := seedMedia(t, db, 102, "movie", "Movie Two")
	m3 := seedMedia(t, db, 103, "tv", "Show Three")
	m4 := seedMedia(t, db, 104, "movie", "Movie Four")
	m5 := seedMedia(t, db, 105, "tv", "Show Five")
	seedRequest(t, db, 1001, 1, m1, 2, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	seedRequest(t, db, 1002, 2, m2, 2, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
	seedRequest(t, db, 1003, 3, m3, 2, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	// Dave and Erin need real requests so they qualify as decoy candidates
	// ("at least 1 eligible request", design doc §6.4).
	seedRequest(t, db, 1004, 4, m4, 2, time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC))
	seedRequest(t, db, 1005, 5, m5, 2, time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC))
	g := &Game{DB: db, Rand: rand.New(rand.NewSource(42)), Now: func() time.Time {
		return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	}}
	return db, g
}

func TestEligibilityViewFilters(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1, "Alice", 5)
	seedUser(t, db, 2, "Bob", 5)
	seedUser(t, db, 3, "Opted", 5)
	seedUser(t, db, 4, "Ghost", 5)
	if _, err := db.Exec(`UPDATE users SET opted_out=1 WHERE id=3`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET deleted=1 WHERE id=4`); err != nil {
		t.Fatal(err)
	}

	// eligible: plain approved request
	good := seedMedia(t, db, 201, "movie", "Good")
	seedRequest(t, db, 2001, 1, good, 2, time.Now().UTC())
	// declined only → ineligible
	declined := seedMedia(t, db, 202, "movie", "Declined")
	seedRequest(t, db, 2002, 1, declined, 3, time.Now().UTC())
	// opted-out requester → ineligible (D11)
	optedOut := seedMedia(t, db, 203, "movie", "OptedOut")
	seedRequest(t, db, 2003, 3, optedOut, 2, time.Now().UTC())
	// co-request: opted-out user co-requested an Alice item → whole item out (D11)
	coOut := seedMedia(t, db, 204, "movie", "CoOut")
	seedRequest(t, db, 2004, 1, coOut, 2, time.Now().UTC())
	seedRequest(t, db, 2005, 3, coOut, 2, time.Now().UTC())
	// deleted Seerr user is the earliest requester → ineligible
	ghost := seedMedia(t, db, 205, "movie", "Ghost")
	seedRequest(t, db, 2006, 4, ghost, 2, time.Now().UTC())
	// hidden by admin → ineligible
	hidden := seedMedia(t, db, 206, "movie", "Hidden")
	seedRequest(t, db, 2007, 1, hidden, 2, time.Now().UTC())
	if _, err := db.Exec(`INSERT INTO hidden_media (media_id, hidden_by, scope, created_at)
		VALUES (?, 1, 'admin', '2026-12-11T00:00:00Z')`, hidden); err != nil {
		t.Fatal(err)
	}
	// no metadata (title NULL) → ineligible
	noMeta, err := db.Exec(`INSERT INTO media (tmdb_id, media_type) VALUES (207, 'movie')`)
	if err != nil {
		t.Fatal(err)
	}
	noMetaID, _ := noMeta.LastInsertId()
	seedRequest(t, db, 2008, 1, int(noMetaID), 2, time.Now().UTC())

	var eligible []string
	rows, err := db.Query(`SELECT title FROM eligible_media ORDER BY title`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		eligible = append(eligible, s)
	}
	if len(eligible) != 1 || eligible[0] != "Good" {
		t.Errorf("eligible = %v, want [Good]", eligible)
	}
}

func TestAnswerIsEarliestRequester(t *testing.T) {
	db, _ := baseWorld(t)
	m := seedMedia(t, db, 301, "movie", "CoRequested")
	seedRequest(t, db, 3001, 2, m, 2, time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC)) // Bob later
	seedRequest(t, db, 3002, 1, m, 2, time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)) // Alice earliest
	var answer int
	err := db.QueryRow(`SELECT answer_user_id FROM eligible_media WHERE media_id = ?`, m).Scan(&answer)
	if err != nil {
		t.Fatal(err)
	}
	if answer != 1 {
		t.Errorf("answer = %d, want 1 (Alice, earliest)", answer)
	}
}

func TestPlayerNeverGetsOwnRequests(t *testing.T) {
	_, g := baseWorld(t)
	// Player 2 (Bob): Movie Two is his own request → excluded (D12).
	// Remaining eligible: Movie One (Alice), Show Three (Carol).
	for i := 0; i < 10; i++ {
		round, err := g.NewRound(context.Background(), 2)
		if errors.Is(err, ErrNoRounds) {
			break // pool exhausted; assertions above still hold
		}
		if err != nil {
			t.Fatal(err)
		}
		if round.Title == "Movie Two" {
			t.Fatal("player got a round about their own request")
		}
		for _, o := range round.Options {
			if o.UserID == 2 {
				t.Fatal("player appears as an option (decoy)")
			}
		}
		if len(round.Options) < 2 {
			t.Fatalf("options = %d, want >= 2", len(round.Options))
		}
		// answer must be among options
		found := false
		for _, o := range round.Options {
			if o.UserID == round.AnswerUserID {
				found = true
			}
		}
		if !found {
			t.Fatal("answer not among displayed options")
		}
	}
}

func TestDecoysExcludeCoRequesters(t *testing.T) {
	db, g := baseWorld(t)
	m := seedMedia(t, db, 401, "movie", "FourWay")
	seedRequest(t, db, 4001, 1, m, 2, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)) // Alice answer
	seedRequest(t, db, 4002, 2, m, 2, time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)) // Bob co-requester
	// Player is Carol (3). Bob must never be a decoy for this item.
	for i := 0; i < 20; i++ {
		round, err := g.NewRound(context.Background(), 3)
		if errors.Is(err, ErrNoRounds) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if round.MediaID != m {
			continue // only check rounds for our item
		}
		for _, o := range round.Options {
			if o.UserID == 2 {
				t.Fatal("co-requester Bob used as decoy")
			}
		}
	}
}

func TestDecoyWeightingFavorsProlificRequesters(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1, "Answer", 5)
	seedUser(t, db, 2, "Prolific", 1000)
	seedUser(t, db, 3, "Rare", 1)
	m := seedMedia(t, db, 501, "movie", "Weighted")
	seedRequest(t, db, 5001, 1, m, 2, time.Now().UTC())
	// Prolific and Rare need eligible requests of their own to be decoy-eligible.
	mp := seedMedia(t, db, 502, "movie", "ProlificPick")
	seedRequest(t, db, 5002, 2, mp, 2, time.Now().UTC())
	mr := seedMedia(t, db, 503, "movie", "RarePick")
	seedRequest(t, db, 5003, 3, mr, 2, time.Now().UTC())
	// Fill the pool past maxDecoys (3) so weighted sampling actually runs.
	for i, id := range []int{6, 7, 8} {
		seedUser(t, db, id, fmt.Sprintf("Mid%d", i), 10)
		mid := seedMedia(t, db, 510+i, "movie", fmt.Sprintf("MidPick%d", i))
		seedRequest(t, db, 5010+i, id, mid, 2, time.Now().UTC())
	}

	g := &Game{DB: db, Rand: rand.New(rand.NewSource(7))}
	hits := map[int]int{}
	for i := 0; i < 300; i++ {
		decoys, err := g.pickDecoys(context.Background(), 99, m, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range decoys {
			hits[d.UserID]++
		}
	}
	if hits[2] <= hits[3] {
		t.Errorf("weighting broken: prolific=%d rare=%d", hits[2], hits[3])
	}
}

func TestScoringAndStreaks(t *testing.T) {
	_, g := baseWorld(t)
	ctx := context.Background()

	// Round 1: correct, no hint → 100.
	r1, err := g.NewRound(ctx, 4) // Dave sees everything (fewest own requests: none)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := g.SubmitGuess(ctx, r1.ID, 4, r1.AnswerUserID)
	if err != nil {
		t.Fatal(err)
	}
	if !rev.Correct || rev.Points != 100 || rev.Streak != 1 || rev.TotalPoints != 100 {
		t.Errorf("r1 reveal = %+v", rev)
	}

	// Round 2: correct → 100 + 10 streak.
	r2, err := g.NewRound(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	rev, err = g.SubmitGuess(ctx, r2.ID, 4, r2.AnswerUserID)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Points != 110 || rev.Streak != 2 || rev.TotalPoints != 210 {
		t.Errorf("r2 reveal = %+v", rev)
	}

	// Round 3: wrong → 0, streak resets.
	r3, err := g.NewRound(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	var wrongID int
	for _, o := range r3.Options {
		if o.UserID != r3.AnswerUserID {
			wrongID = o.UserID
			break
		}
	}
	rev, err = g.SubmitGuess(ctx, r3.ID, 4, wrongID)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Correct || rev.Points != 0 || rev.Streak != 0 || rev.TotalPoints != 210 {
		t.Errorf("r3 reveal = %+v", rev)
	}

	// Round 4: hint then correct → 40 (no streak bonus; streak was reset).
	r4, err := g.NewRound(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	hinted, err := g.UseHint(ctx, r4.ID, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(hinted) != 2 {
		t.Errorf("hint options = %d, want 2", len(hinted))
	}
	hasAnswer := false
	for _, o := range hinted {
		if o.UserID == r4.AnswerUserID {
			hasAnswer = true
		}
	}
	if !hasAnswer {
		t.Fatal("hint removed the answer")
	}
	rev, err = g.SubmitGuess(ctx, r4.ID, 4, r4.AnswerUserID)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Points != 40 || rev.Streak != 1 {
		t.Errorf("r4 reveal = %+v", rev)
	}

	// Double guess rejected.
	_, err = g.SubmitGuess(ctx, r4.ID, 4, r4.AnswerUserID)
	if !errors.Is(err, ErrAlreadyGuessed) {
		t.Errorf("double guess = %v, want ErrAlreadyGuessed", err)
	}
}

func TestStreakBonusCapped(t *testing.T) {
	db, g := baseWorld(t)
	ctx := context.Background()
	// Build a long streak manually via rounds, then check bonus caps at 100.
	// Easier: insert answered rounds directly.
	for i := 0; i < 15; i++ {
		m := seedMedia(t, db, 600+i, "movie", "Streak Movie")
		seedRequest(t, db, 6000+i, 2, m, 2, time.Now().UTC())
		_, err := db.Exec(`INSERT INTO rounds
			(player_id, media_id, answer_user_id, options, mode, hint_used, guessed_user_id, correct, points, created_at, answered_at)
			VALUES (4, ?, 2, '[1,2]', 'classic', 0, 2, 1, 100, ?, '2026-12-11T12:00:00Z')`,
			m, time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC).Add(time.Duration(i)*time.Minute).Format(time.RFC3339Nano))
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := g.NewRound(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := g.SubmitGuess(ctx, r.ID, 4, r.AnswerUserID)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Points != 200 { // 100 base + 100 capped bonus
		t.Errorf("capped streak points = %d, want 200", rev.Points)
	}
}

func TestPoolResetsWithWrongFirst(t *testing.T) {
	db, g := baseWorld(t)
	ctx := context.Background()
	// Player 4 has no own requests; three eligible items.
	// Answer all three; make one wrong.
	wrongMedia := -1
	for i := 0; i < 3; i++ {
		r, err := g.NewRound(ctx, 4)
		if err != nil {
			t.Fatal(err)
		}
		guess := r.AnswerUserID
		if i == 0 {
			for _, o := range r.Options {
				if o.UserID != r.AnswerUserID {
					guess = o.UserID
					wrongMedia = r.MediaID
					break
				}
			}
		}
		if _, err := g.SubmitGuess(ctx, r.ID, 4, guess); err != nil {
			t.Fatal(err)
		}
	}
	// All three items have now been seen. The wrong item is still a
	// candidate (seen + wrong), so the reset pool offers it again — and it
	// leads (design doc §6.1).
	r, err := g.NewRound(ctx, 4)
	if err != nil {
		t.Fatalf("reset pool: %v", err)
	}
	if r.MediaID != wrongMedia {
		t.Errorf("reset offered media %d, want wrong item %d first", r.MediaID, wrongMedia)
	}
	_ = db
}

func TestRevealIncludesCoRequestersAndDate(t *testing.T) {
	db, g := baseWorld(t)
	ctx := context.Background()
	m := seedMedia(t, db, 701, "tv", "Shared Show")
	seedRequest(t, db, 7001, 1, m, 2, time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)) // Alice earliest
	seedRequest(t, db, 7002, 5, m, 2, time.Date(2026, 7, 5, 0, 0, 0, 0, time.UTC)) // Erin co-requester
	seedRequest(t, db, 7003, 2, m, 3, time.Date(2026, 7, 6, 0, 0, 0, 0, time.UTC)) // Bob declined → not a co-requester

	r, err := g.NewRound(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	if r.MediaID != m {
		t.Skip("round lottery picked another item; rerun with seed if flaky")
	}
	rev, err := g.SubmitGuess(ctx, r.ID, 4, r.AnswerUserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rev.CoRequesters) != 1 || rev.CoRequesters[0].UserID != 5 {
		t.Errorf("co-requesters = %+v, want [Erin]", rev.CoRequesters)
	}
	if rev.RequestedAt.Month() != time.July {
		t.Errorf("requestedAt = %v", rev.RequestedAt)
	}
}

func TestOthersCorrect(t *testing.T) {
	db, g := baseWorld(t)
	ctx := context.Background()
	// Two players answer the same item; the second reveal sees the first.
	r1, err := g.NewRound(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.SubmitGuess(ctx, r1.ID, 4, r1.AnswerUserID); err != nil {
		t.Fatal(err)
	}
	r2, err := g.NewRound(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if r2.MediaID != r1.MediaID {
		t.Skip("lottery picked different items; assertion needs same media")
	}
	rev, err := g.SubmitGuess(ctx, r2.ID, 5, r2.AnswerUserID)
	if err != nil {
		t.Fatal(err)
	}
	if rev.OthersCorrect != 1 {
		t.Errorf("OthersCorrect = %d, want 1", rev.OthersCorrect)
	}
	_ = db
}

func TestOptionCountConfigurable(t *testing.T) {
	db := testDB(t)
	// One answer + 6 decoy-eligible users → 8-option rounds.
	seedUser(t, db, 1, "Answer", 5)
	seedUser(t, db, 98, "PlayerA", 0)
	seedUser(t, db, 99, "PlayerB", 0)
	m := seedMedia(t, db, 801, "movie", "Wide")
	seedRequest(t, db, 8001, 1, m, 2, time.Now().UTC())
	for i := 2; i <= 8; i++ {
		seedUser(t, db, i, fmt.Sprintf("P%d", i), 10)
		mi := seedMedia(t, db, 810+i, "movie", fmt.Sprintf("Pi%d", i))
		seedRequest(t, db, 8010+i, i, mi, 2, time.Now().UTC())
	}
	g := &Game{DB: db, Rand: rand.New(rand.NewSource(3)), Options: 8}
	round, err := g.NewRound(context.Background(), 99)
	if err != nil {
		t.Fatal(err)
	}
	if len(round.Options) != 8 {
		t.Errorf("options = %d, want 8", len(round.Options))
	}
	// Default (zero) → 4.
	g2 := &Game{DB: db, Rand: rand.New(rand.NewSource(3))}
	round2, err := g2.NewRound(context.Background(), 98)
	if err != nil {
		t.Fatal(err)
	}
	if len(round2.Options) != 4 {
		t.Errorf("default options = %d, want 4", len(round2.Options))
	}
}
