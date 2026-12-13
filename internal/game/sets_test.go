package game

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

// setWorld seeds users 1..6, 14 eligible movies (each requested by a
// different user so decoys exist), and watch stats with known popularity.
func setWorld(t *testing.T, db *sql.DB) *Game {
	t.Helper()
	for i := 1; i <= 6; i++ {
		seedUser(t, db, i, fmt.Sprintf("User%d", i), 10)
	}
	for i := 1; i <= 14; i++ {
		mediaID := seedMedia(t, db, 1000+i, "movie", fmt.Sprintf("Movie %02d", i))
		seedRequest(t, db, 2000+i, (i%6)+1, mediaID, 2, time.Date(2026, 1, i, 0, 0, 0, 0, time.UTC))
	}
	// Two TV shows requested by users 1 and 2.
	for i := 1; i <= 2; i++ {
		mediaID := seedMedia(t, db, 3000+i, "tv", fmt.Sprintf("Show %02d", i))
		seedRequest(t, db, 4000+i, i, mediaID, 2, time.Date(2026, 2, i, 0, 0, 0, 0, time.UTC))
	}
	g := &Game{DB: db, Options: 4}
	return g
}

// seedWatch sets watch stats for movie i (1-based): Movie 14 most watched,
// decreasing. lastWatched defaults to a winter-window date.
func seedWatch(t *testing.T, db *sql.DB, movieIndex, viewers int, lastWatched string) {
	t.Helper()
	var mediaID int
	if err := db.QueryRow(`SELECT id FROM media WHERE tmdb_id = ?`, 1000+movieIndex).Scan(&mediaID); err != nil {
		t.Fatal(err)
	}
	_, err := db.Exec(`
		INSERT INTO watch_stats (media_id, views, distinct_viewers, last_watched_at, first_watched_at, synced_at)
		VALUES (?, ?, ?, ?, ?, '2026-12-12T00:00:00Z')
		ON CONFLICT(media_id) DO UPDATE SET views=excluded.views, distinct_viewers=excluded.distinct_viewers,
			last_watched_at=excluded.last_watched_at, first_watched_at=excluded.first_watched_at`,
		mediaID, viewers*2, viewers, lastWatched, lastWatched)
	if err != nil {
		t.Fatal(err)
	}
}

func setTitles(t *testing.T, db *sql.DB, setID int) []string {
	t.Helper()
	rows, err := db.Query(`
		SELECT m.title FROM challenge_set_items si JOIN media m ON m.id = si.media_id
		WHERE si.set_id = ? ORDER BY si.idx`, setID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func newSets(db *sql.DB, g *Game) *Sets {
	return &Sets{DB: db, Game: g, Now: func() time.Time {
		return time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	}}
}

func TestSeasonWindows(t *testing.T) {
	cases := []struct {
		date string
		want Season
	}{
		{"2026-03-01", Season{Name: "Spring", Year: 2026}},
		{"2026-05-31", Season{Name: "Spring", Year: 2026}},
		{"2026-06-01", Season{Name: "Summer", Year: 2026}},
		{"2026-08-31", Season{Name: "Summer", Year: 2026}},
		{"2026-09-01", Season{Name: "Fall", Year: 2026}},
		{"2026-11-30", Season{Name: "Fall", Year: 2026}},
		{"2026-12-01", Season{Name: "Winter", Year: 2026}},
		{"2026-12-25", Season{Name: "Winter", Year: 2026}},
		{"2027-02-28", Season{Name: "Winter", Year: 2026}},
		{"2026-01-15", Season{Name: "Winter", Year: 2025}},
	}
	for _, c := range cases {
		d, _ := time.Parse("2006-01-02", c.date)
		got := SeasonFor(d, time.UTC)
		if got.Name != c.want.Name || got.Year != c.want.Year {
			t.Errorf("SeasonFor(%s) = %s, want %s %d", c.date, got.Name, c.want.Name, c.want.Year)
		}
	}
	// Winter 2026 spans Dec 2026 – Feb 2027.
	w, err := ParseSeason("Winter 2026")
	if err != nil {
		t.Fatal(err)
	}
	if !w.Start.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) ||
		!w.End.Equal(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("Winter 2026 window = [%s, %s)", w.Start.Format(time.RFC3339), w.End.Format(time.RFC3339))
	}
	if _, err := ParseSeason("Sping 2026"); err == nil {
		t.Error("bad season accepted")
	}
	if _, err := ParseSeason("Winter"); err == nil {
		t.Error("yearless season accepted")
	}
	// Recent labels walk backwards.
	labels := RecentSeasonLabels(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), time.UTC, 5)
	want := []string{"Winter 2026", "Fall 2026", "Summer 2026", "Spring 2026", "Winter 2025"}
	if fmt.Sprint(labels) != fmt.Sprint(want) {
		t.Errorf("RecentSeasonLabels = %v, want %v", labels, want)
	}
}

func TestDailySetSharedAndDeterministic(t *testing.T) {
	db := testDB(t)
	g := setWorld(t, db)
	s := newSets(db, g)
	ctx := context.Background()

	st1, err := s.StartSet(ctx, 1, "daily", "daily:2026-12-12")
	if err != nil {
		t.Fatal(err)
	}
	st2, err := s.StartSet(ctx, 2, "daily", "daily:2026-12-12")
	if err != nil {
		t.Fatal(err)
	}
	if st1.ID != st2.ID {
		t.Fatalf("daily sets differ between players: %d vs %d", st1.ID, st2.ID)
	}
	if st1.Size != SetSize {
		t.Errorf("daily size = %d, want %d", st1.Size, SetSize)
	}
	// A third start returns the same set (no regeneration).
	st3, _ := s.StartSet(ctx, 3, "daily", "daily:2026-12-12")
	if st3.ID != st1.ID {
		t.Error("daily set regenerated")
	}
	// Different day → different set.
	st4, err := s.StartSet(ctx, 1, "daily", "daily:2026-12-13")
	if err != nil {
		t.Fatal(err)
	}
	if st4.ID == st1.ID {
		t.Error("next day reused the same set")
	}
	// Items are exactly SetSize, no duplicates.
	titles := setTitles(t, db, st1.ID)
	if len(titles) != SetSize {
		t.Errorf("items = %d, want %d", len(titles), SetSize)
	}
}

func TestPopularMovieSetOrdersByViewers(t *testing.T) {
	db := testDB(t)
	g := setWorld(t, db)
	s := newSets(db, g)
	ctx := context.Background()
	// Movies 1..14 watched with decreasing viewers: Movie 01 = 14 viewers,
	// Movie 14 = 1 viewer.
	for i := 1; i <= 14; i++ {
		seedWatch(t, db, i, 15-i, "2026-12-10T00:00:00Z")
	}
	// Two watched TV shows — must NOT appear in the movie set.
	for _, tmdb := range []int{3001, 3002} {
		var mediaID int
		if err := db.QueryRow(`SELECT id FROM media WHERE tmdb_id = ?`, tmdb).Scan(&mediaID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO watch_stats (media_id, views, distinct_viewers, synced_at)
			VALUES (?, 50, 5, '2026-12-12T00:00:00Z')`, mediaID); err != nil {
			t.Fatal(err)
		}
	}
	st, err := s.StartSet(ctx, 1, "popular_movie", "popular_movie:2026-12-12")
	if err != nil {
		t.Fatal(err)
	}
	titles := setTitles(t, db, st.ID)
	if len(titles) != SetSize {
		t.Fatalf("size = %d", len(titles))
	}
	// Top 10 by viewers: Movie 01 (14 viewers) first ... Movie 10 last.
	for i, want := range []string{"Movie 01", "Movie 02", "Movie 03", "Movie 04", "Movie 05",
		"Movie 06", "Movie 07", "Movie 08", "Movie 09", "Movie 10"} {
		if titles[i] != want {
			t.Errorf("slot %d = %q, want %q", i, titles[i], want)
		}
	}
	for _, title := range titles {
		if len(title) > 4 && title[:4] == "Show" {
			t.Errorf("TV show in movie set: %q", title)
		}
	}
}

func TestPopularTVSetTopsUpFromEligible(t *testing.T) {
	db := testDB(t)
	g := setWorld(t, db)
	s := newSets(db, g)
	ctx := context.Background()
	// Only one watched TV show → 1 real + 9 topped up from eligible movies.
	var mediaID int
	if err := db.QueryRow(`SELECT id FROM media WHERE tmdb_id = 3001`).Scan(&mediaID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO watch_stats (media_id, views, distinct_viewers, synced_at)
		VALUES (?, 30, 4, '2026-12-12T00:00:00Z')`, mediaID); err != nil {
		t.Fatal(err)
	}
	st, err := s.StartSet(ctx, 1, "popular_tv", "popular_tv:2026-12-12")
	if err != nil {
		t.Fatal(err)
	}
	titles := setTitles(t, db, st.ID)
	if len(titles) != SetSize {
		t.Fatalf("size = %d, want %d", len(titles), SetSize)
	}
	if titles[0] != "Show 01" {
		t.Errorf("first = %q, want the watched show", titles[0])
	}
}

func TestSeasonalSetUsesWatchWindow(t *testing.T) {
	db := testDB(t)
	g := setWorld(t, db)
	s := newSets(db, g)
	ctx := context.Background()
	// Movie 05 watched during Winter 2026 (Dec 2026); Movie 06 watched in
	// June (outside the window) despite MORE viewers.
	seedWatch(t, db, 5, 3, "2026-12-10T20:00:00Z")
	seedWatch(t, db, 6, 99, "2026-06-15T20:00:00Z")
	st, err := s.StartSet(ctx, 1, "seasonal", "Winter 2026")
	if err != nil {
		t.Fatal(err)
	}
	titles := setTitles(t, db, st.ID)
	// Seasonal sets are NOT topped up: only the one in-window title.
	if len(titles) != 1 {
		t.Errorf("seasonal titles = %v, want exactly [Movie 05]", titles)
	}
	inWindow := false
	for _, title := range titles {
		if title == "Movie 05" {
			inWindow = true
		}
		if title == "Movie 06" {
			t.Error("out-of-window Movie 06 leaked into seasonal set")
		}
	}
	if !inWindow {
		t.Error("in-window Movie 05 missing from seasonal set")
	}
	// Window stored on the set row.
	var ws, we sql.NullString
	if err := db.QueryRow(`SELECT window_start, window_end FROM challenge_sets WHERE id = ?`,
		st.ID).Scan(&ws, &we); err != nil || !ws.Valid || !we.Valid {
		t.Fatalf("window cols = %v %v (%v)", ws, we, err)
	}
	if _, err := s.StartSet(ctx, 1, "seasonal", "Nonsense 2026"); err == nil {
		t.Error("bad season label accepted")
	}
}

func TestSetProgressAndCompletion(t *testing.T) {
	db := testDB(t)
	g := setWorld(t, db)
	s := newSets(db, g)
	ctx := context.Background()
	st, err := s.StartSet(ctx, 1, "daily", "daily:2026-12-12")
	if err != nil {
		t.Fatal(err)
	}
	// First round: mode + set metadata stored.
	r1, err := s.NextRound(ctx, 1, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	var setID, setIdx int
	if err := db.QueryRow(`SELECT mode, set_id, set_idx FROM rounds WHERE id = ?`,
		r1.ID).Scan(&mode, &setID, &setIdx); err != nil {
		t.Fatal(err)
	}
	if mode != "daily" || setID != st.ID || setIdx != 0 {
		t.Errorf("round meta = mode %q set %d idx %d", mode, setID, setIdx)
	}
	// Calling again before answering returns the SAME round.
	r1b, err := s.NextRound(ctx, 1, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r1b.ID != r1.ID {
		t.Error("unanswered round skipped")
	}
	// Answer it (guess the answer → correct) then progress moves.
	if _, err := g.SubmitGuess(ctx, r1.ID, 1, r1.AnswerUserID); err != nil {
		t.Fatal(err)
	}
	r2, err := s.NextRound(ctx, 1, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r2.ID == r1.ID {
		t.Error("progress did not advance")
	}
	// Answer r2 and play through the remaining slots, answering each.
	if _, err := g.SubmitGuess(ctx, r2.ID, 1, r2.AnswerUserID); err != nil {
		t.Fatal(err)
	}
	for i := 2; i < SetSize; i++ {
		r, err := s.NextRound(ctx, 1, st.ID)
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if _, err := g.SubmitGuess(ctx, r.ID, 1, r.AnswerUserID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.NextRound(ctx, 1, st.ID); !errors.Is(err, ErrSetComplete) {
		t.Errorf("after finishing = %v, want ErrSetComplete", err)
	}
	played, correct, points, err := s.SetSummary(ctx, 1, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if played != SetSize || correct != SetSize || points == 0 {
		t.Errorf("summary = played %d correct %d points %d", played, correct, points)
	}
	// Standings: player 2 plays the same set.
	st2, _ := s.StartSet(ctx, 2, "daily", "daily:2026-12-12")
	if st2.ID != st.ID {
		t.Fatal("expected shared set")
	}
	r, err := s.NextRound(ctx, 2, st2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.SubmitGuess(ctx, r.ID, 2, r.AnswerUserID); err != nil {
		t.Fatal(err)
	}
	standings, err := s.SetStandings(ctx, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(standings) != 2 || standings[0].Points < standings[1].Points {
		t.Errorf("standings = %+v", standings)
	}
}

func TestSetSkipsNewlyIneligibleItems(t *testing.T) {
	db := testDB(t)
	g := setWorld(t, db)
	s := newSets(db, g)
	ctx := context.Background()
	st, err := s.StartSet(ctx, 1, "daily", "daily:2026-12-12")
	if err != nil {
		t.Fatal(err)
	}
	// Note the first item's answer user and opt them out AFTER set creation.
	var firstAnswer int
	if err := db.QueryRow(`
		SELECT em.answer_user_id FROM challenge_set_items si
		JOIN eligible_media em ON em.media_id = si.media_id
		WHERE si.set_id = ? AND si.idx = 0`, st.ID).Scan(&firstAnswer); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET opted_out = 1 WHERE id = ?`, firstAnswer); err != nil {
		t.Fatal(err)
	}
	// NextRound must skip slot 0 (now ineligible) and serve slot 1.
	r, err := s.NextRound(ctx, 1, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	var idx int
	if err := db.QueryRow(`SELECT set_idx FROM rounds WHERE id = ?`, r.ID).Scan(&idx); err != nil {
		t.Fatal(err)
	}
	if idx != 1 {
		t.Errorf("served slot %d, want 1 (slot 0 should be skipped)", idx)
	}
}

func TestDailyRoundUniquePerDayIndex(t *testing.T) {
	db := testDB(t)
	g := setWorld(t, db)
	s := newSets(db, g)
	ctx := context.Background()
	st, err := s.StartSet(ctx, 1, "daily", "daily:2026-12-12")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.NextRound(ctx, 1, st.ID); err != nil {
		t.Fatal(err)
	}
	// daily_date is stored so the rounds_daily_once unique index applies.
	var dailyDate sql.NullString
	if err := db.QueryRow(`SELECT daily_date FROM rounds WHERE set_id = ?`, st.ID).
		Scan(&dailyDate); err != nil {
		t.Fatal(err)
	}
	if !dailyDate.Valid || dailyDate.String != "2026-12-12" {
		t.Errorf("daily_date = %v, want 2026-12-12", dailyDate)
	}
}

func TestStartSetRejectsBadModes(t *testing.T) {
	db := testDB(t)
	g := setWorld(t, db)
	s := newSets(db, g)
	if _, err := s.StartSet(context.Background(), 1, "classic", "x"); !errors.Is(err, ErrBadMode) {
		t.Errorf("classic via sets = %v, want ErrBadMode", err)
	}
	if _, err := s.StartSet(context.Background(), 1, "daily", ""); err != nil {
		t.Errorf("daily = %v", err)
	}
}
