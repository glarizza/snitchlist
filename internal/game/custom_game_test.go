package game

// Tests for Custom Game (spec 20261218-custom-game): a second way into the
// same engine where the player chooses the question types and the round
// length. Classic Game is untouched; these pin the Custom-Game dealing path,
// the per-match round length, and the round tagging.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
)

// TestStartCustomRoundTaggedAndIdempotent pins CG8: a custom match is tagged
// mode='custom' and carries its chosen types + round length, and starting
// again while a match is open returns that match (like StartRound).
func TestStartCustomRoundTaggedAndIdempotent(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 8, 8)
	ctx := context.Background()
	g := newGame(t, db)

	roundID, err := g.StartCustomRound(ctx, 1, []string{QWhoWatched, QHeadToHead}, 7)
	if err != nil {
		t.Fatal(err)
	}
	var mode, customTypes string
	var roundLength int
	if err := db.QueryRow(`SELECT mode, custom_types, round_length FROM rounds WHERE id = ?`,
		roundID).Scan(&mode, &customTypes, &roundLength); err != nil {
		t.Fatal(err)
	}
	if mode != "custom" {
		t.Errorf("mode = %q, want custom", mode)
	}
	if roundLength != 7 {
		t.Errorf("round_length = %d, want 7", roundLength)
	}
	var types []string
	if err := json.Unmarshal([]byte(customTypes), &types); err != nil {
		t.Fatalf("custom_types %q: %v", customTypes, err)
	}
	if len(types) != 2 || types[0] != QWhoWatched || types[1] != QHeadToHead {
		t.Errorf("custom_types = %v, want [who_watched head_to_head]", types)
	}

	// Idempotent: an open match is returned as-is, config ignored.
	again, err := g.StartCustomRound(ctx, 1, []string{QWhichWatched}, 3)
	if err != nil || again != roundID {
		t.Fatalf("StartCustomRound not idempotent: %d vs %d (err %v)", again, roundID, err)
	}
}

// TestStartCustomRoundDoesNotResumeClassic pins the 2026-12-21 bug fix: an
// open Classic match must NOT be resumed by a Custom start. Starting a Custom
// Game while a Classic match is open ends the Classic match and creates a
// fresh Custom one, so the player's chosen config is never silently dropped.
func TestStartCustomRoundDoesNotResumeClassic(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 8, 8)
	ctx := context.Background()
	g := newGame(t, db)

	// Open a Classic match first.
	classicID, err := g.StartRound(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var classicMode string
	if err := db.QueryRow(`SELECT mode FROM rounds WHERE id = ?`, classicID).Scan(&classicMode); err != nil {
		t.Fatal(err)
	}
	if classicMode != "classic" {
		t.Fatalf("seed round mode = %q, want classic", classicMode)
	}

	// Starting a Custom Game must NOT resume the open Classic match.
	customID, err := g.StartCustomRound(ctx, 1, []string{QHeadToHead}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if customID == classicID {
		t.Fatalf("StartCustomRound resumed the open Classic match (%d)", classicID)
	}
	var customMode string
	var customLen int
	if err := db.QueryRow(`SELECT mode, round_length FROM rounds WHERE id = ?`, customID).Scan(&customMode, &customLen); err != nil {
		t.Fatal(err)
	}
	if customMode != "custom" || customLen != 5 {
		t.Errorf("new match = mode %q len %d, want custom/5", customMode, customLen)
	}
	// The Classic match must now be closed so exactly one match stays active.
	var ended sql.NullString
	if err := db.QueryRow(`SELECT ended_at FROM rounds WHERE id = ?`, classicID).Scan(&ended); err != nil {
		t.Fatal(err)
	}
	if !ended.Valid {
		t.Errorf("open Classic match %d was not ended when Custom started", classicID)
	}
	var open int
	if err := db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE player_id = 1 AND ended_at IS NULL`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 1 {
		t.Errorf("open matches = %d, want 1", open)
	}
}

// TestNewQuestionDoesNotResurfaceSupersededPending pins the second 2026-12-21
// bug fix: a question left unanswered in a superseded (ended) match must not
// be resurfaced by NewQuestion; dealing proceeds into the new open match.
// (Before the fix the pending lookup was global, so a stale Classic question
// shadowed every deal into the new Custom match.)
func TestNewQuestionDoesNotResurfaceSupersededPending(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	// Open a Classic match and deal one question, then leave it unanswered.
	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	classicQ, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}

	// Start a Custom match: this ends (supersedes) the Classic match.
	customID, err := g.StartCustomRound(ctx, 1, []string{QHeadToHead}, 5)
	if err != nil {
		t.Fatal(err)
	}
	var classicRoundID int
	if err := db.QueryRow(`SELECT round_id FROM questions WHERE id = ?`, classicQ.ID).Scan(&classicRoundID); err != nil {
		t.Fatal(err)
	}
	var classicEnded bool
	if err := db.QueryRow(`SELECT ended_at IS NOT NULL FROM rounds WHERE id = ?`, classicRoundID).Scan(&classicEnded); err != nil {
		t.Fatal(err)
	}
	if !classicEnded {
		t.Fatalf("classic round %d not ended after custom start", classicRoundID)
	}

	// Dealing must NOT resurface the pending Classic question; it deals into
	// the new Custom match from its chosen type.
	q, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if q.ID == classicQ.ID {
		t.Fatalf("NewQuestion resurfaced the superseded pending question %d", classicQ.ID)
	}
	var newRoundID int
	var newType string
	if err := db.QueryRow(`SELECT round_id, question_type FROM questions WHERE id = ?`, q.ID).Scan(&newRoundID, &newType); err != nil {
		t.Fatal(err)
	}
	if newRoundID != customID {
		t.Errorf("new question round = %d, want custom round %d", newRoundID, customID)
	}
	if newType != QHeadToHead {
		t.Errorf("new question type = %q, want %q", newType, QHeadToHead)
	}
}

// TestStartAgainMatchResumesGameType pins the owner requirement (2026-12-21):
// the recap's "Play again" continues the game type just played. A finished
// Custom match is followed by another Custom match carrying the same chosen
// types and length; a player with no history gets Classic.
func TestStartAgainMatchResumesGameType(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 8, 8)
	ctx := context.Background()
	g := newGame(t, db)

	// Player 1 has a FINISHED Custom match (head_to_head, length 4).
	if _, err := db.Exec(`INSERT INTO rounds (player_id, started_at, ended_at, mode, custom_types, round_length)
		VALUES (1, '2026-12-20T00:00:00Z', '2026-12-20T01:00:00Z', 'custom', '["head_to_head"]', 4)`); err != nil {
		t.Fatal(err)
	}
	id, err := g.StartAgainMatch(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var mode, types string
	var length int
	if err := db.QueryRow(`SELECT mode, custom_types, round_length FROM rounds WHERE id = ?`, id).Scan(&mode, &types, &length); err != nil {
		t.Fatal(err)
	}
	if mode != "custom" || length != 4 || types != `["head_to_head"]` {
		t.Errorf("StartAgainMatch after custom = mode %q len %d types %s, want custom/4/[head_to_head]", mode, length, types)
	}

	// Player 2 has no history → StartAgainMatch starts a Classic match.
	id2, err := g.StartAgainMatch(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	var mode2 string
	if err := db.QueryRow(`SELECT mode FROM rounds WHERE id = ?`, id2).Scan(&mode2); err != nil {
		t.Fatal(err)
	}
	if mode2 != "classic" {
		t.Errorf("StartAgainMatch with no history = mode %q, want classic", mode2)
	}
}

// TestCustomGameDealsUniformlyNotLeastUsed pins the 2026-12-21 odds fix: a
// Custom Game deals uniformly among the chosen types, NOT least-used-first.
// who_watched is given a heavy all-time history; a least-used-first rule would
// shut it out in favor of head_to_head, but uniform dealing must still surface
// it (owner requirement: two chosen types means ~50/50).
func TestCustomGameDealsUniformlyNotLeastUsed(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	// 40 answered who_watched questions = a heavy all-time history for that type.
	for i := 0; i < 40; i++ {
		if _, err := db.Exec(`
			INSERT INTO questions (player_id, question_type, options, answer_ids, attempts, created_at, answered_at)
			VALUES (1, 'who_watched', '[]', '[]', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := g.StartCustomRound(ctx, 1, []string{QWhoWatched, QHeadToHead}, 16); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for i := 0; i < 16; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break // material exhausted / round complete
		}
		counts[q.Type]++
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatalf("submit: %v", err)
		}
	}
	if counts[QWhoWatched] == 0 {
		t.Errorf("who_watched (40 all-time answers) was shut out; dealt %v — custom dealing should be uniform, not least-used-first", counts)
	}
}

// TestCustomGameDealsOnlyChosenType pins CG2: a Custom Game deals ONLY from
// the chosen set. A who_watched-only game must never deal another type.
func TestCustomGameDealsOnlyChosenType(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	if _, err := g.StartCustomRound(ctx, 1, []string{QWhoWatched}, 8); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i+1, err)
		}
		if q.Type != QWhoWatched {
			t.Fatalf("custom game dealt %q, want only who_watched", q.Type)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCustomGameDealsOnlyFromChosenSet pins CG2 for a multi-type selection:
// every dealt type is a member of the chosen set.
func TestCustomGameDealsOnlyFromChosenSet(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	chosen := map[string]bool{QWhoWatched: true, QHeadToHead: true}
	if _, err := g.StartCustomRound(ctx, 1, []string{QWhoWatched, QHeadToHead}, 10); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i+1, err)
		}
		if !chosen[q.Type] {
			t.Fatalf("dealt unchosen type %q", q.Type)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCustomGameRoundLengthRespected pins CG3: the round ends at its custom
// length, not the env default, and the recap reports the custom target.
func TestCustomGameRoundLengthRespected(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db) // env default would be 5

	if _, err := g.StartCustomRound(ctx, 1, []string{QWhoWatched}, 3); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i+1, err)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.NewQuestion(ctx, 1); !errors.Is(err, ErrRoundComplete) {
		t.Errorf("after 3 finalized: err = %v, want ErrRoundComplete", err)
	}
	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Target != 3 {
		t.Errorf("recap Target = %d, want 3 (custom length)", r.Target)
	}
	if r.Total != 3 {
		t.Errorf("recap Total = %d, want 3", r.Total)
	}
}

// TestClassicRoundLengthUnaffected is the control: a classic match still ends
// at the env default (newGame leaves RoundQuestions unset => 5), proving the
// custom-length change did not leak into the classic path.
func TestClassicRoundLengthUnaffected(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i+1, err)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.NewQuestion(ctx, 1); !errors.Is(err, ErrRoundComplete) {
		t.Errorf("after 5 finalized classic: err = %v, want ErrRoundComplete", err)
	}
	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Target != 5 {
		t.Errorf("classic recap Target = %d, want 5", r.Target)
	}
}

// ---------------------------------------------------------------- CG5 gap closures ----

// TestMatchupPairKeyUnordered pins that A-vs-B and B-vs-A collide on one key.
func TestMatchupPairKeyUnordered(t *testing.T) {
	if matchupPairKey(5, 3) != matchupPairKey(3, 5) {
		t.Errorf("pair key not unordered")
	}
	if got := matchupPairKey(5, 3); got != "3|5" {
		t.Errorf("matchupPairKey(5,3) = %q, want %q", got, "3|5")
	}
}

// TestDealtMatchupPairsTracksDealt pins that a dealt head_to_head pair is
// recorded so the next deal can avoid it.
func TestDealtMatchupPairsTracksDealt(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)
	if _, err := g.StartCustomRound(ctx, 1, []string{QHeadToHead}, 1); err != nil {
		t.Fatal(err)
	}
	q, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	pair := matchupPairKey(q.Options[0].ID, q.Options[1].ID)
	if !g.dealtMatchupPairs(ctx, 1)[pair] {
		t.Errorf("dealtMatchupPairs missing the just-dealt pair %s", pair)
	}
}

// TestHeadToHeadAvoidsExactPairAcrossMatches pins the CG5 gap closure: an exact
// pair dealt in one match is not re-dealt in a later one (A-C / B-C remain open).
func TestHeadToHeadAvoidsExactPairAcrossMatches(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	if _, err := g.StartCustomRound(ctx, 1, []string{QHeadToHead}, 1); err != nil {
		t.Fatal(err)
	}
	q1, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	pair1 := matchupPairKey(q1.Options[0].ID, q1.Options[1].ID)
	if _, err := g.SubmitGuess(ctx, q1.ID, 1, q1.AnswerIDs[0]); err != nil {
		t.Fatal(err)
	}

	if _, err := g.StartCustomRound(ctx, 1, []string{QHeadToHead}, 1); err != nil {
		t.Fatal(err)
	}
	q2, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	pair2 := matchupPairKey(q2.Options[0].ID, q2.Options[1].ID)
	if pair2 == pair1 {
		t.Errorf("head_to_head re-dealt exact pair %s across matches", pair1)
	}
}

// seedMinimalMatchupWorld creates the smallest world with a matchup: two titled
// movies whose watcher counts differ by exactly 1 (3 and 2), so there is exactly
// one valid head_to_head pair. Used to pin the repeats-over-exhaustion fallback.
func seedMinimalMatchupWorld(t *testing.T, db *sql.DB) {
	t.Helper()
	for u := 1; u <= 3; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-01-01T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at) VALUES
		(101, 901, 'movie', 'Title A', 2020, '2026-01-01T00:00:00Z'),
		(102, 902, 'movie', 'Title B', 2020, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	watched := []struct{ user, media int }{
		{1, 101}, {2, 101}, {3, 101}, // movie 101: 3 watchers
		{1, 102}, {2, 102}, // movie 102: 2 watchers
	}
	for _, w := range watched {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, ?, 0, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			w.user, w.media); err != nil {
			t.Fatal(err)
		}
	}
}

// TestHeadToHeadFallsBackToRepeatWhenAllPairsDealt pins the owner bias
// (20261218): when no fresh pair exists, head_to_head deals an already-dealt
// pair rather than running out (ErrNoRounds).
func TestHeadToHeadFallsBackToRepeatWhenAllPairsDealt(t *testing.T) {
	db := testDB(t)
	seedMinimalMatchupWorld(t, db)
	ctx := context.Background()
	g := newGame(t, db)

	if _, err := g.StartCustomRound(ctx, 1, []string{QHeadToHead}, 1); err != nil {
		t.Fatal(err)
	}
	q1, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatalf("first matchup: %v", err)
	}
	pair1 := matchupPairKey(q1.Options[0].ID, q1.Options[1].ID)
	if _, err := g.SubmitGuess(ctx, q1.ID, 1, q1.AnswerIDs[0]); err != nil {
		t.Fatal(err)
	}

	if _, err := g.StartCustomRound(ctx, 1, []string{QHeadToHead}, 1); err != nil {
		t.Fatal(err)
	}
	q2, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatalf("second matchup should fall back to a repeat, got: %v", err)
	}
	pair2 := matchupPairKey(q2.Options[0].ID, q2.Options[1].ID)
	if pair2 != pair1 {
		t.Errorf("expected fallback repeat of %s, got %s", pair1, pair2)
	}
}

// TestHeadToHeadRepeatsRoundPairRatherThanExhaust pins the 20261221
// refinement of the per-round pair block: the block is a PREFERENCE, never a
// dead end. In a one-pair world a second head_to_head in the SAME round
// repeats the pair instead of returning ErrNoRounds — the owner's final word
// (repeat rather than run dry, 20261221) applied to the pair guardrail.
func TestHeadToHeadRepeatsRoundPairRatherThanExhaust(t *testing.T) {
	db := testDB(t)
	seedMinimalMatchupWorld(t, db)
	ctx := context.Background()
	g := newGame(t, db)

	roundID, err := g.StartCustomRound(ctx, 1, []string{QHeadToHead}, 5)
	if err != nil {
		t.Fatal(err)
	}
	q1, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatalf("first matchup: %v", err)
	}
	pair1 := matchupPairKey(q1.Options[0].ID, q1.Options[1].ID)
	if _, err := g.SubmitGuess(ctx, q1.ID, 1, q1.AnswerIDs[0]); err != nil {
		t.Fatal(err)
	}
	q2, err := g.buildHeadToHead(ctx, 1, roundID)
	if err != nil {
		t.Fatalf("second matchup in the same round should repeat the pair, got: %v", err)
	}
	if pair2 := matchupPairKey(q2.Options[0].ID, q2.Options[1].ID); pair2 != pair1 {
		t.Errorf("expected repeat of %s, got %s", pair1, pair2)
	}
}

// TestTypedSeenExclusion pins the 20261221 seen-uniqueness re-key: a title
// presented as the SUBJECT of one question type stays eligible for the OTHER
// types within the same round; only a repeat of the same type's subject is
// blocked (spec 20261221-seen-uniqueness-and-watch-count, design decision
// 20261221).
func TestTypedSeenExclusion(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	roundID, err := g.StartRound(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	titles, err := g.eligibleTitles(ctx, 1, roundID, QWhoWatched)
	if err != nil {
		t.Fatal(err)
	}
	if len(titles) == 0 {
		t.Fatal("no eligible titles in the seeded world")
	}
	x := titles[0]
	if _, err := db.Exec(`INSERT INTO questions
		(player_id, question_type, media_id, options, answer_ids, created_at, round_id)
		VALUES (1, 'who_watched', ?, '[]', '[]', '2026-12-21T00:00:00Z', ?)`,
		x, roundID); err != nil {
		t.Fatal(err)
	}
	// Same type: the subject is blocked for the rest of the round.
	same, err := g.eligibleTitles(ctx, 1, roundID, QWhoWatched)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range same {
		if id == x {
			t.Errorf("same-type subject %d not blocked within the round", x)
		}
	}
	// Other types: the title stays eligible (cross-type allowance).
	other, err := g.eligibleTitles(ctx, 1, roundID, QWhichWatched)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, id := range other {
		if id == x {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("title %d blocked for a different type; cross-type allowance broken", x)
	}
}

// TestRoundSeenSubjectsOfIsTypeScoped pins the helper buildWatchCountFor now
// uses: the per-round seen set carries the question type, so watch_count
// never avoids a title just because another type presented it.
func TestRoundSeenSubjectsOfIsTypeScoped(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	roundID, err := g.StartRound(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	titles, err := g.eligibleTitles(ctx, 1, roundID, QWhoWatched)
	if err != nil || len(titles) < 2 {
		t.Fatalf("need two eligible titles, got %d (err %v)", len(titles), err)
	}
	x, y := titles[0], titles[1]
	if _, err := db.Exec(`INSERT INTO questions
		(player_id, question_type, media_id, options, answer_ids, created_at, round_id)
		VALUES (1, 'who_watched', ?, '[]', '[]', '2026-12-21T00:00:00Z', ?)`,
		x, roundID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO questions
		(player_id, question_type, media_id, options, answer_ids, created_at, round_id)
		VALUES (1, 'watch_count', ?, '[]', '[]', '2026-12-21T00:00:01Z', ?)`,
		y, roundID); err != nil {
		t.Fatal(err)
	}
	if seen := g.roundSeenSubjectsOf(ctx, 1, roundID, QWatchCount); !seen[y] || seen[x] {
		t.Errorf("watch_count seen set = %v, want {%d} only", seen, y)
	}
	if seen := g.roundSeenSubjectsOf(ctx, 1, roundID, QWhoWatched); !seen[x] || seen[y] {
		t.Errorf("who_watched seen set = %v, want {%d} only", seen, x)
	}
}

// TestWhichWatchedNamevarRerollWithinRound pins the §9 composite namevar for
// which_watched (user + answer-set): two which_watched questions in one round
// must not share a namevar while a fresh one exists. Two eligible users, each
// with exactly one possible answer-set, so the round's second deal MUST feature
// the other user rather than repeat the first namevar.
func TestWhichWatchedNamevarRerollWithinRound(t *testing.T) {
	db := testDB(t)
	for u := 1; u <= 2; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-01-01T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at) VALUES
		(201, 901, 'movie', 'Title A', 2020, '2026-01-01T00:00:00Z'),
		(202, 902, 'movie', 'Title B', 2020, '2026-01-01T00:00:00Z'),
		(203, 903, 'movie', 'Title C', 2020, '2026-01-01T00:00:00Z'),
		(204, 904, 'movie', 'Title D', 2020, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	watched := []struct{ user, media int }{
		{1, 201}, {1, 202}, // user 1: one answer-set {201,202}
		{2, 203}, {2, 204}, // user 2: one answer-set {203,204}
	}
	for _, w := range watched {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, ?, 0, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			w.user, w.media); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	g := newGame(t, db)

	roundID, err := g.StartCustomRound(ctx, 1, []string{QWhichWatched}, 5)
	if err != nil {
		t.Fatal(err)
	}
	q1, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatalf("first which_watched: %v", err)
	}
	if _, err := g.SubmitGuess(ctx, q1.ID, 1, q1.AnswerIDs[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := g.NewQuestion(ctx, 1); err != nil {
		t.Fatalf("second which_watched: %v", err)
	}
	if n := len(g.dealtNamevarsRound(ctx, 1, roundID, QWhichWatched)); n != 2 {
		t.Errorf("expected 2 distinct which_watched namevars in the round, got %d", n)
	}
}

// TestWhichWatchedNamevarDegradesToRepeat pins the §9 exhaustion rule: when
// the (user, answer-set) space holds only one namevar, the second
// which_watched in a round degrades to a repeat rather than running dry (the
// owner's final word, 20261221).
func TestWhichWatchedNamevarDegradesToRepeat(t *testing.T) {
	db := testDB(t)
	// One eligible user who watched exactly two of three titles: exactly one
	// possible answer-set, hence exactly one namevar.
	if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
		VALUES (1, 'Solo Viewer', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at) VALUES
		(201, 901, 'movie', 'Title A', 2020, '2026-01-01T00:00:00Z'),
		(202, 902, 'movie', 'Title B', 2020, '2026-01-01T00:00:00Z'),
		(203, 903, 'movie', 'Title C', 2020, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for _, m := range []int{201, 202} {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (1, ?, 0, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, m); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	g := newGame(t, db)

	if _, err := g.StartCustomRound(ctx, 1, []string{QWhichWatched}, 5); err != nil {
		t.Fatal(err)
	}
	q1, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatalf("first which_watched: %v", err)
	}
	if _, err := g.SubmitGuess(ctx, q1.ID, 1, q1.AnswerIDs[0]); err != nil {
		t.Fatal(err)
	}
	q2, err := g.NewQuestion(ctx, 1)
	if err != nil {
		t.Fatalf("second which_watched should degrade to a repeat, got: %v", err)
	}
	if namevarKey(1, q1.AnswerIDs) != namevarKey(1, q2.AnswerIDs) {
		t.Errorf("expected a repeat of the only namevar, got %v vs %v", q1.AnswerIDs, q2.AnswerIDs)
	}
}

// TestWhatRequestedNamevarRerollWithinRound pins the §9 composite namevar for
// what_requested (anchor user + answer): a second what_requested in one round
// rerolls to a different answer while a fresh one exists.
func TestWhatRequestedNamevarRerollWithinRound(t *testing.T) {
	db := testDB(t)
	seedGameWorldUsersAndMovies(t, db, 4, 6) // users 1-4, movies 1-6, no watch facts
	seedRequests(t, db, []struct{ media, requester int }{
		{1, 1}, {2, 1}, {3, 1}, // user 1 requests movies 1-3
	})
	ctx := context.Background()
	g := newGame(t, db)

	roundID, err := g.StartRound(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	q1, err := g.buildWhatRequestedFor(ctx, roundID, 1, 1, 0) // anchor = user 1
	if err != nil {
		t.Fatalf("first what_requested: %v", err)
	}
	q2, err := g.buildWhatRequestedFor(ctx, roundID, 1, 1, 0)
	if err != nil {
		t.Fatalf("second what_requested: %v", err)
	}
	if q1.AnswerIDs[0] == q2.AnswerIDs[0] {
		t.Errorf("same namevar (anchor 1, answer %d) dealt twice in one round; reroll did not avoid it", q1.AnswerIDs[0])
	}
}

// TestWhatRequestedAnswerMarkedPresented pins the other CG5 gap closure: a
// what_requested answer is added to the presented set so it is tracked and
// preferred-away-from like which_watched's.
func TestWhatRequestedAnswerMarkedPresented(t *testing.T) {
	db := testDB(t)
	seedGameWorldUsersAndMovies(t, db, 4, 6) // users 1-4, movies 1-6, no watch facts
	seedRequests(t, db, []struct{ media, requester int }{
		{1, 1}, {2, 1}, {3, 1}, {4, 1}, // user 1 requests movies 1-4
	})
	ctx := context.Background()
	g := newGame(t, db)

	roundID, err := g.StartRound(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	q, err := g.buildWhatRequestedFor(ctx, roundID, 1, 1, 0) // anchor = user 1
	if err != nil {
		t.Fatalf("buildWhatRequestedFor: %v", err)
	}
	if q.Type != QWhatRequested {
		t.Fatalf("type = %q, want what_requested", q.Type)
	}
	presented, err := g.presentedMedia(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, ans := range q.AnswerIDs {
		if !presented[ans] {
			t.Errorf("what_requested answer %d not marked presented", ans)
		}
	}
}

// TestWatchCountAnswerMatchesItsTitle pins the watch-count counting fix: a
// watch_count question's answer must equal the watcher count of the question's
// OWN title — the one its prompt names. Before the fix the answer was drawn
// from a different title than the prompt named (e.g. "Cutting Through Rocks",
// 1 watcher, answered 13).
func TestWatchCountAnswerMatchesItsTitle(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	if _, err := g.StartCustomRound(ctx, 1, []string{QWatchCount}, 8); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for i := 0; i < 8; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break // round complete or material exhausted
		}
		if q.Type != QWatchCount {
			t.Fatalf("dealt %q, want watch_count", q.Type)
		}
		if len(q.AnswerIDs) != 1 {
			t.Fatalf("answer_ids = %v, want exactly one", q.AnswerIDs)
		}
		answerVal := q.AnswerIDs[0] - numericIDOffset
		var actual int
		if err := db.QueryRow(`
			SELECT COUNT(DISTINCT uw.user_id)
			FROM user_watched uw JOIN users u ON u.id = uw.user_id
			WHERE uw.watched = 1 AND u.deleted = 0 AND u.opted_out = 0 AND uw.media_id = ?`,
			q.MediaID).Scan(&actual); err != nil {
			t.Fatal(err)
		}
		if answerVal != actual {
			t.Errorf("question %d names media %d but answer %d != its %d watchers",
				q.ID, q.MediaID, answerVal, actual)
		}
		checked++
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatalf("submit: %v", err)
		}
	}
	if checked == 0 {
		t.Fatal("no watch_count questions were dealt")
	}
}
