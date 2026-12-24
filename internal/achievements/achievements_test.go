package achievements

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glarizza/snitchlist/internal/store"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func seedUser(t *testing.T, db *sql.DB, id int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
		VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, id, id); err != nil {
		t.Fatal(err)
	}
}

// seedRound inserts an ended match for the player.
func seedRound(t *testing.T, db *sql.DB, id, player int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO rounds (id, player_id, started_at, ended_at)
		VALUES (?, ?, '2026-12-12T00:00:00Z', '2026-12-12T01:00:00Z')`, id, player); err != nil {
		t.Fatal(err)
	}
}

// seedQuestion inserts one finalized main question.
func seedQuestion(t *testing.T, db *sql.DB, id, player int, qt string,
	roundID any, mediaID any, correct, attempts, hint, pts int,
	created, answered string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, question_type, media_id, options, answer_ids, correct, attempts,
		 hint_used, points, created_at, answered_at, round_id)
		VALUES (?, ?, ?, NULLIF(?,0), '[]', '[]', ?, ?, ?, ?, ?, ?, NULLIF(?,0))`,
		id, player, qt, mediaID, correct, attempts, hint, pts, created, answered, roundID); err != nil {
		t.Fatal(err)
	}
}

// seedRare inserts an answered rare-question-type: after the uniform
// question types, the rare types are ordinary questions (spec
// 20261214-uniform-question-types), so there is no bonus_of to point at.
func seedBonus(t *testing.T, db *sql.DB, id, player, correct int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, question_type, options, answer_ids, correct, attempts,
		 created_at, answered_at)
		VALUES (?, ?, 'watch_count', '[]', '[]', ?, 1,
		        '2026-12-12T00:00:00Z', '2026-12-12T00:00:01Z')`,
		id, player, correct); err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, db *sql.DB, id string, player int) (bool, string) {
	t.Helper()
	for _, a := range All() {
		if a.ID == id {
			return a.Check(context.Background(), db, player)
		}
	}
	t.Fatalf("no achievement %q", id)
	return false, ""
}

func TestPerfectMatch(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	seedRound(t, db, 1, 1)
	for i := 0; i < 5; i++ {
		seedQuestion(t, db, 100+i, 1, "who_watched", 1, nil, 1, 1, 0, 100,
			"2026-12-12T00:00:0"+string(rune('0'+i))+"Z", "2026-12-12T00:00:30Z")
	}
	unlocked, _ := check(t, db, "perfect_round", 1)
	if !unlocked {
		t.Error("5/5 first-try match should unlock Perfect Match")
	}

	db2 := testDB(t)
	seedUser(t, db2, 1)
	seedRound(t, db2, 1, 1)
	for i := 0; i < 5; i++ {
		correct := 1
		if i == 4 {
			correct = 0
		}
		seedQuestion(t, db2, 100+i, 1, "who_watched", 1, nil, correct, 1, 0, 100,
			"2026-12-12T00:00:0"+string(rune('0'+i))+"Z", "2026-12-12T00:00:30Z")
	}
	unlocked, progress := check(t, db2, "perfect_round", 1)
	if unlocked {
		t.Error("4/5 match should not unlock Perfect Match")
	}
	if !strings.Contains(progress, "4/5") {
		t.Errorf("progress = %q, want 4/5 near-miss", progress)
	}
}

func TestStreakLegend(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	for i := 0; i < 10; i++ {
		seedQuestion(t, db, 100+i, 1, "who_watched", nil, nil, 1, 1, 0, 100,
			"2026-12-12T00:00:0"+string(rune('0'+i))+"Z", "2026-12-12T00:00:30Z")
	}
	unlocked, _ := check(t, db, "streak_legend", 1)
	if !unlocked {
		t.Error("10 first-try answers should unlock Streak Legend")
	}

	db2 := testDB(t)
	seedUser(t, db2, 1)
	for i := 0; i < 9; i++ {
		seedQuestion(t, db2, 100+i, 1, "who_watched", nil, nil, 1, 1, 0, 100,
			"2026-12-12T00:00:0"+string(rune('0'+i))+"Z", "2026-12-12T00:00:30Z")
	}
	unlocked, progress := check(t, db2, "streak_legend", 1)
	if unlocked {
		t.Error("9 first-try answers should not unlock Streak Legend")
	}
	if !strings.Contains(progress, "9") {
		t.Errorf("progress = %q, want 9", progress)
	}
}

func TestTypeAccuracy(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	for m := 1; m <= 10; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'tv', 'Show' || ?, 2020, '2026-12-11T00:00:00Z')`, m, 500+m, m); err != nil {
			t.Fatal(err)
		}
		correct := 1
		if m == 10 {
			correct = 0 // 9/10 = 90%
		}
		seedQuestion(t, db, 100+m, 1, "who_watched", nil, m, correct, 1, 0, 100,
			"2026-12-12T00:00:00Z", "2026-12-12T00:00:30Z")
	}
	unlocked, _ := check(t, db, "tv_tenacious", 1)
	if !unlocked {
		t.Error("90% on 10 TV rounds should unlock TV Tenacious")
	}
	unlocked, progress := check(t, db, "movie_maven", 1)
	if unlocked {
		t.Error("no movie rounds should not unlock Movie Maven")
	}
	if !strings.Contains(progress, "no movie") {
		t.Errorf("progress = %q", progress)
	}
}

func TestPurist(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	for m := 1; m <= 5; m++ {
		seedRound(t, db, m, 1)
		seedQuestion(t, db, 100+m, 1, "who_watched", m, nil, 1, 1, 0, 100,
			"2026-12-12T00:00:00Z", "2026-12-12T00:00:30Z")
	}
	unlocked, _ := check(t, db, "purist", 1)
	if !unlocked {
		t.Error("5 hint-free matches should unlock Purist")
	}

	db2 := testDB(t)
	seedUser(t, db2, 1)
	for m := 1; m <= 5; m++ {
		seedRound(t, db2, m, 1)
		hint := 0
		if m == 5 {
			hint = 1
		}
		seedQuestion(t, db2, 100+m, 1, "who_watched", m, nil, 1, 1, hint, 100,
			"2026-12-12T00:00:00Z", "2026-12-12T00:00:30Z")
	}
	unlocked, progress := check(t, db2, "purist", 1)
	if unlocked {
		t.Error("4 hint-free matches should not unlock Purist")
	}
	if !strings.Contains(progress, "4") {
		t.Errorf("progress = %q, want 4", progress)
	}
}

func TestRareSet(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	for i := 0; i < 10; i++ {
		seedQuestion(t, db, 10+i, 1, "who_watched", nil, nil, 1, 1, 0, 100,
			"2026-12-12T00:00:00Z", "2026-12-12T00:00:30Z")
		seedBonus(t, db, 200+i, 1, 1)
	}
	unlocked, _ := check(t, db, "rare_set", 1)
	if !unlocked {
		t.Error("10 correct rare-type answers should unlock Rare Set")
	}
}

func TestNightOwl(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (1, 600, 'movie', 'Late Show', 2020, '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO user_watched
		(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
		VALUES (1, 1, 0, 1, '2026-12-11T02:30:00Z', '2026-12-11T03:00:00Z', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		seedQuestion(t, db, 100+i, 1, "who_watched", nil, 1, 1, 1, 0, 100,
			"2026-12-12T00:00:00Z", "2026-12-12T00:00:30Z")
	}
	unlocked, _ := check(t, db, "night_owl", 1)
	if !unlocked {
		t.Error("10 correct answers on an after-midnight title should unlock Night Owl")
	}

	// A daytime first watch does not count.
	db2 := testDB(t)
	seedUser(t, db2, 1)
	if _, err := db2.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (1, 600, 'movie', 'Day Show', 2020, '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db2.Exec(`INSERT INTO user_watched
		(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
		VALUES (1, 1, 0, 1, '2026-12-11T14:30:00Z', '2026-12-11T15:00:00Z', '2026-12-11T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		seedQuestion(t, db2, 100+i, 1, "who_watched", nil, 1, 1, 1, 0, 100,
			"2026-12-12T00:00:00Z", "2026-12-12T00:00:30Z")
	}
	unlocked, _ = check(t, db2, "night_owl", 1)
	if unlocked {
		t.Error("daytime first watch should not unlock Night Owl")
	}
}

func TestSpeedReader(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	for i := 0; i < 10; i++ {
		seedQuestion(t, db, 100+i, 1, "who_watched", nil, nil, 1, 1, 0, 100,
			"2026-12-12T00:00:00Z", "2026-12-12T00:00:30Z") // 30s each
	}
	unlocked, _ := check(t, db, "speed_reader", 1)
	if !unlocked {
		t.Error("30s average should unlock Speed Reader")
	}

	db2 := testDB(t)
	seedUser(t, db2, 1)
	for i := 0; i < 10; i++ {
		seedQuestion(t, db2, 100+i, 1, "who_watched", nil, nil, 1, 1, 0, 100,
			"2026-12-12T00:00:00Z", "2026-12-12T00:05:00Z") // 300s each
	}
	unlocked, progress := check(t, db2, "speed_reader", 1)
	if unlocked {
		t.Error("300s average should not unlock Speed Reader")
	}
	if !strings.Contains(progress, "300") {
		t.Errorf("progress = %q, want 300s", progress)
	}
}

// Count matches the unlocked tally; Evaluate covers every badge.
func TestEvaluateAndCount(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	results := Evaluate(context.Background(), db, 1)
	if len(results) != len(All()) {
		t.Errorf("Evaluate returned %d results for %d badges", len(results), len(All()))
	}
	if Count(context.Background(), db, 1) != 0 {
		t.Error("fresh player should have 0 badges")
	}
}

// seedCustomRound inserts an ENDED custom-mode match (spec
// 20261218-custom-game CG8): the mode tag is what keeps its questions out of
// the achievement checks.
func seedCustomRound(t *testing.T, db *sql.DB, id, player int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO rounds (id, player_id, started_at, ended_at, mode)
		VALUES (?, ?, '2026-12-12T00:00:00Z', '2026-12-12T01:00:00Z', 'custom')`, id, player); err != nil {
		t.Fatal(err)
	}
}

// TestAchievementsIgnoreCustomGameQuestions pins CG7: a player whose only play
// is in Custom-Game rounds earns nothing, even when the activity would unlock
// several badges if it counted (Rare Set, Perfect Round, Streak Legend, Speed
// Reader). The same activity in a Classic round does unlock Rare Set.
func TestAchievementsIgnoreCustomGameQuestions(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	seedCustomRound(t, db, 1, 1)
	for i := 0; i < 10; i++ {
		seedQuestion(t, db, 200+i, 1, "who_requested", 1, nil, 1, 1, 0, 100,
			"2026-12-12T00:00:0"+string(rune('0'+i))+"Z", "2026-12-12T00:00:30Z")
	}
	if n := Count(context.Background(), db, 1); n != 0 {
		t.Errorf("custom-only player has %d badges, want 0 (achievements are Classic-only)", n)
	}
	unlocked, _ := check(t, db, "rare_set", 1)
	if unlocked {
		t.Error("custom-game rare answers should not unlock Rare Set")
	}

	// The same answers in a Classic round DO unlock Rare Set.
	db2 := testDB(t)
	seedUser(t, db2, 1)
	seedRound(t, db2, 1, 1)
	for i := 0; i < 10; i++ {
		seedQuestion(t, db2, 200+i, 1, "who_requested", 1, nil, 1, 1, 0, 100,
			"2026-12-12T00:00:0"+string(rune('0'+i))+"Z", "2026-12-12T00:00:30Z")
	}
	unlocked2, _ := check(t, db2, "rare_set", 1)
	if !unlocked2 {
		t.Error("classic rare answers should unlock Rare Set")
	}
}

// TestPuristIgnoresCustomRounds pins the specific farming hole CG7 closes:
// matchup-only Custom rounds are hint-free by construction, so without the
// Classic filter they would trivially earn Purist.
func TestPuristIgnoresCustomRounds(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1)
	for m := 1; m <= 5; m++ {
		seedCustomRound(t, db, m, 1)
		seedQuestion(t, db, 100+m, 1, "head_to_head", m, nil, 1, 1, 0, 50,
			"2026-12-12T00:00:00Z", "2026-12-12T00:00:30Z")
	}
	unlocked, progress := check(t, db, "purist", 1)
	if unlocked {
		t.Error("hint-free CUSTOM rounds should not unlock Purist")
	}
	if !strings.Contains(progress, "0") {
		t.Errorf("progress = %q, want 0 hint-free classic rounds", progress)
	}
}
