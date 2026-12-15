package content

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
	db, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestTypeName(t *testing.T) {
	for slug, want := range map[string]string{
		"who_watched":     "Watched",
		"who_didnt_watch": "Didn't Watch",
		"which_watched":   "Which title?",
		"who_requested":   "Requested?",
		"what_requested":  "Also requested?",
		"head_to_head":    "Matchup",
		"watch_count":     "How many watched?",
		"brand_new_type":  "brand_new_type",
	} {
		if got := TypeName(slug); got != want {
			t.Errorf("TypeName(%q) = %q, want %q", slug, got, want)
		}
	}
}

// Rotation is deterministic per match id, and tips stay gated on the
// player's match count.
func TestPickDeterministicAndGated(t *testing.T) {
	f1, t1, k1 := Pick(7, 1)
	f2, t2, k2 := Pick(7, 1)
	if k1 != k2 || f1.ID != f2.ID || t1.ID != t2.ID {
		t.Fatal("Pick is not deterministic for the same match id")
	}

	seen := map[string]bool{}
	for i := 0; i < 24; i++ {
		if _, tip, k := Pick(i, 1); k == ItemTip {
			seen[tip.ID] = true
		}
	}
	if seen["bonus"] {
		t.Error("MinRounds=2 tip leaked into a 1-match pool")
	}
	if !seen["hints"] || !seen["chips"] {
		t.Errorf("onboarding tips missing from 1-match pool: %v", seen)
	}

	seen = map[string]bool{}
	for i := 0; i < 36; i++ {
		if _, tip, k := Pick(i, 2); k == ItemTip {
			seen[tip.ID] = true
		}
	}
	if !seen["chips"] {
		t.Error("decoded tip never appeared")
	}
	for id := range seen {
		if id == "bonus" {
			t.Error("stale bonus tip still served: the bonus mechanism is retired")
		}
	}
}

// Fact privacy: the "#1 watcher" fact never names an opted-out player even
// when they have watched the most.
func TestFactTopWatcherRespectsOptOut(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for u := 1; u <= 3; u++ {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at)
			VALUES (?, 'Player' || ?, '2026-12-11T00:00:00Z')`, u, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE users SET opted_out = 1 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	for m := 1; m <= 5; m++ {
		if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title, year, meta_synced_at)
			VALUES (?, ?, 'movie', 'Title' || ?, 2020, '2026-12-11T00:00:00Z')`, m, 400+m, m); err != nil {
			t.Fatal(err)
		}
	}
	fact := func(uid, mediaID int) {
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
			uid, mediaID); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []int{1, 2, 3, 4, 5} {
		fact(2, m) // opted-out Player2: 5 titles
	}
	fact(1, 1)
	fact(1, 2)
	fact(1, 3) // Player1: 3 titles
	fact(3, 1) // Player3: 1 title

	s, ok := FactTopWatcher(ctx, db)
	if !ok {
		t.Fatal("no top-watcher fact")
	}
	if !strings.Contains(s, "Player1") {
		t.Errorf("fact = %q, want Player1 (opted-out Player2 excluded)", s)
	}
	if strings.Contains(s, "Player2") {
		t.Errorf("fact names an opted-out user: %q", s)
	}
}
