package watchsync

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// factRow is one user_watched row as read back by tests.
type factRow struct {
	UserID   int
	MediaID  int
	Season   int
	Episodes sql.NullInt64
	First    string
	Last     string
}

func watchedFacts(t *testing.T, db *sql.DB) []factRow {
	t.Helper()
	rows, err := db.Query(`SELECT user_id, media_id, season, episodes,
		COALESCE(first_watched_at,''), COALESCE(last_watched_at,'')
		FROM user_watched ORDER BY user_id, media_id, season`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []factRow
	for rows.Next() {
		var f factRow
		if err := rows.Scan(&f.UserID, &f.MediaID, &f.Season, &f.Episodes, &f.First, &f.Last); err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The core rollup: episodes land at (user, show, season) grain with distinct
// episode counts and ordered first/last timestamps; movies land at season 0
// with no episode count.
func TestWatchFactsSeasonRollup(t *testing.T) {
	db := testDB(t)
	movie := seedMedia(t, db, 550, "movie", "Fight Club")
	show := seedMedia(t, db, 1396, "tv", "Breaking Bad")
	seedUser(t, db, 1, 11, false) // Alice
	seedUser(t, db, 2, 22, false) // Bob
	f := &fakeTautulli{
		history: []map[string]any{
			rowEp(201, 300, 199, 1797000300, 11), // Alice, S1E1
			rowEp(202, 300, 199, 1797000400, 11), // Alice, S1E2
			rowEp(201, 300, 199, 1797000500, 11), // Alice re-watches S1E1 (distinct count stays 2)
			rowEp(203, 301, 199, 1797000600, 22), // Bob, S2E1
			row(100, 0, "movie", 1797000000, 11), // Alice, movie
		},
		metaByKeys: map[int][]string{
			100: {"tmdb://550"},
			199: {"tmdb://1396"},
		},
		seasonTitles: map[int]string{300: "Season 1", 301: "Season 2"},
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	facts := watchedFacts(t, db)
	if len(facts) != 3 {
		t.Fatalf("facts = %+v, want 3 rows", facts)
	}
	// Alice / movie / season 0.
	if facts[0].UserID != 1 || facts[0].MediaID != movie || facts[0].Season != 0 {
		t.Errorf("movie fact = %+v", facts[0])
	}
	if facts[0].Episodes.Valid {
		t.Errorf("movie fact has episode count %v; want NULL", facts[0].Episodes)
	}
	// Alice / show / season 1: two distinct episodes.
	if facts[1].UserID != 1 || facts[1].MediaID != show || facts[1].Season != 1 {
		t.Errorf("S1 fact = %+v", facts[1])
	}
	if !facts[1].Episodes.Valid || facts[1].Episodes.Int64 != 2 {
		t.Errorf("S1 episodes = %v, want 2 (re-watch must not double-count)", facts[1].Episodes)
	}
	if facts[1].First == "" || facts[1].Last == "" || facts[1].First >= facts[1].Last {
		t.Errorf("S1 window = [%q, %q], want ordered non-empty", facts[1].First, facts[1].Last)
	}
	// Bob / show / season 2.
	if facts[2].UserID != 2 || facts[2].MediaID != show || facts[2].Season != 2 ||
		!facts[2].Episodes.Valid || facts[2].Episodes.Int64 != 1 {
		t.Errorf("S2 fact = %+v", facts[2])
	}
}

// Facts survive re-syncs: first timestamp is preserved even when a later
// pass only sees newer rows, and episode counts never shrink.
func TestWatchFactsIdempotentAcrossSyncs(t *testing.T) {
	db := testDB(t)
	seedMedia(t, db, 1396, "tv", "Breaking Bad")
	seedUser(t, db, 1, 11, false)
	f := &fakeTautulli{
		history: []map[string]any{
			rowEp(201, 300, 199, 1797000300, 11),
		},
		metaByKeys:   map[int][]string{199: {"tmdb://1396"}},
		seasonTitles: map[int]string{300: "Season 1"},
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := watchedFacts(t, db)
	if len(before) != 1 {
		t.Fatalf("facts = %+v, want 1", before)
	}
	// Later pass: history has been partially pruned upstream (only the
	// newer episode remains), plus a fresh episode in the same season.
	f.history = []map[string]any{
		rowEp(201, 300, 199, 1797000300, 11),
		rowEp(202, 300, 199, 1797000900, 11),
	}
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := watchedFacts(t, db)
	if len(after) != 1 {
		t.Fatalf("facts after re-sync = %+v, want 1", after)
	}
	if after[0].First != before[0].First {
		t.Errorf("first_watched_at moved %q -> %q; want preserved", before[0].First, after[0].First)
	}
	if after[0].Last <= before[0].Last {
		t.Errorf("last_watched_at %q -> %q; want advanced", before[0].Last, after[0].Last)
	}
	if !after[0].Episodes.Valid || after[0].Episodes.Int64 != 2 {
		t.Errorf("episodes = %v, want 2", after[0].Episodes)
	}
}

// Opted-out users never get facts — not on first sync, and re-sync while
// opted out never re-inserts (privacy amendment, spec §2).
func TestWatchFactsOptedOutNeverWritten(t *testing.T) {
	db := testDB(t)
	seedMedia(t, db, 1396, "tv", "Breaking Bad")
	seedUser(t, db, 1, 11, true) // opted out from the start
	f := &fakeTautulli{
		history: []map[string]any{
			rowEp(201, 300, 199, 1797000300, 11),
			row(100, 0, "movie", 1797000000, 11),
		},
		metaByKeys:   map[int][]string{100: {"tmdb://1396"}},
		seasonTitles: map[int]string{300: "Season 1"},
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if facts := watchedFacts(t, db); len(facts) != 0 {
		t.Errorf("opted-out user has facts: %+v", facts)
	}
}

// A season whose metadata title is not "Season N" yields no fact — the
// sync never invents a season number (warn + skip, still succeeds).
func TestWatchFactsUnparsableSeasonSkipped(t *testing.T) {
	db := testDB(t)
	seedMedia(t, db, 1396, "tv", "Breaking Bad")
	seedUser(t, db, 1, 11, false)
	f := &fakeTautulli{
		history: []map[string]any{
			rowEp(201, 300, 199, 1797000300, 11),
		},
		metaByKeys:   map[int][]string{199: {"tmdb://1396"}},
		seasonTitles: map[int]string{300: "Mini-Episodes"},
	}
	s := newSyncer(t, db, f)
	res, err := s.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.FactsWritten != 0 {
		t.Errorf("FactsWritten = %d, want 0", res.FactsWritten)
	}
	if facts := watchedFacts(t, db); len(facts) != 0 {
		t.Errorf("invented season fact: %+v", facts)
	}
}

// Season key mapping is cached like plex_key_map: the second sync does not
// re-fetch season metadata.
func TestWatchFactsSeasonCache(t *testing.T) {
	db := testDB(t)
	seedMedia(t, db, 1396, "tv", "Breaking Bad")
	seedUser(t, db, 1, 11, false)
	f := &fakeTautulli{
		history: []map[string]any{
			rowEp(201, 300, 199, 1797000300, 11),
		},
		metaByKeys:   map[int][]string{199: {"tmdb://1396"}},
		seasonTitles: map[int]string{300: "Season 1"},
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	hits := f.metaHits.Load()
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.metaHits.Load() != hits {
		t.Error("season metadata re-fetched after caching")
	}
}

// Facts are pruned when they no longer appear in a pass (e.g. the user was
// deleted from Seerr, or opted out between syncs).
func TestWatchFactsPrunedWhenAbsent(t *testing.T) {
	db := testDB(t)
	seedMedia(t, db, 1396, "tv", "Breaking Bad")
	seedUser(t, db, 1, 11, false)
	f := &fakeTautulli{
		history: []map[string]any{
			rowEp(201, 300, 199, 1797000300, 11),
		},
		metaByKeys:   map[int][]string{199: {"tmdb://1396"}},
		seasonTitles: map[int]string{300: "Season 1"},
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	// User opts out; next sync sees the same history but must not keep facts.
	if _, err := db.Exec(`UPDATE users SET opted_out = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if facts := watchedFacts(t, db); len(facts) != 0 {
		t.Errorf("facts survived opt-out sync: %+v", facts)
	}
}

// The grain contract (spec §2): user_watched holds exactly the fact columns
// and nothing finer — no events, no episode-level rows, no view counts.
func TestWatchFactsGrainContract(t *testing.T) {
	db := testDB(t)
	rows, err := db.Query(`SELECT name FROM pragma_table_info('user_watched') ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		got[c] = true
	}
	want := map[string]bool{
		"user_id": true, "media_id": true, "season": true, "watched": true,
		"episodes": true, "first_watched_at": true, "last_watched_at": true,
		"synced_at": true,
	}
	if len(got) != len(want) {
		t.Errorf("user_watched columns = %v, want exactly %v", got, want)
	}
	for c := range want {
		if !got[c] {
			t.Errorf("user_watched missing column %q", c)
		}
	}
	for c := range got {
		if !want[c] {
			t.Errorf("user_watched has extra column %q — finer grain than the contract", c)
		}
		low := strings.ToLower(c)
		if strings.Contains(low, "event") || strings.Contains(low, "count") && low != "episodes" {
			t.Errorf("user_watched column %q smells like finer-than-contract data", c)
		}
	}
}

// Permanently-failing metadata keys are negatively cached for the TTL:
// the first sync pays the failed lookup, later syncs skip it entirely
// (playtest incident: ~475 orphaned keys re-fetched with 200ms throttle
// every sync, wasting ~95s and starving gameplay writes).
func TestFailedKeysAreNegativelyCached(t *testing.T) {
	db := testDB(t)
	show := seedMedia(t, db, 1396, "tv", "Breaking Bad")
	seedUser(t, db, 1, 11, false)
	f := &fakeTautulli{
		history: []map[string]any{
			rowEp(201, 300, 199, 1797000300, 11),
			rowEp(202, 999, 199, 1797000400, 11), // orphaned season key
		},
		metaByKeys:   map[int][]string{199: {"tmdb://1396"}},
		seasonTitles: map[int]string{300: "Season 1"},
		errorKeys:    map[int]bool{999: true},
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	hits := f.metaHits.Load()
	if hits == 0 {
		t.Fatal("no metadata lookups happened")
	}
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.metaHits.Load() != hits {
		t.Errorf("failed key re-fetched on second sync: %d -> %d", hits, f.metaHits.Load())
	}
	// The good season still produced its fact.
	if facts := watchedFacts(t, db); len(facts) != 1 || facts[0].MediaID != show {
		t.Errorf("facts = %+v", facts)
	}
}

// A recovered (orphaned) show still needs a season number. With season
// metadata gone too, it comes from the history row's parent_title,
// cross-checked against parent_media_index (spec §17.2 increment 3).
func TestOrphanShowSeasonFromHistory(t *testing.T) {
	db := testDB(t)
	show := seedMediaYear(t, db, 930, "tv", "Invented Harbor", 2019)
	seedUser(t, db, 1, 11, false)
	f := &fakeTautulli{
		history: []map[string]any{
			rowEpT(5001, 5100, 5000, "Invented Harbor", "Season 2", 2, 2021, 1797000000, 11),
			rowEpT(5002, 5100, 5000, "Invented Harbor", "Season 2", 2, 2021, 1797000100, 11),
			rowEpT(5003, 5101, 5000, "Invented Harbor", "Specials", 0, 2020, 1797000200, 11),
			// parent_title and parent_media_index disagree: never guess.
			rowEpT(5004, 5102, 5000, "Invented Harbor", "Season 3", 4, 2022, 1797000300, 11),
		},
		errorKeys: map[int]bool{5000: true, 5100: true, 5101: true, 5102: true},
	}
	res, err := newSyncer(t, db, f).RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.TitleMatched != 1 || res.FactsWritten != 2 {
		t.Errorf("titleMatched %d facts %d, want 1/2", res.TitleMatched, res.FactsWritten)
	}
	got := map[int]int{} // season -> episodes
	for _, fr := range watchedFacts(t, db) {
		if fr.MediaID != show {
			t.Errorf("fact for unexpected media %d", fr.MediaID)
		}
		got[fr.Season] = int(fr.Episodes.Int64)
	}
	if got[2] != 2 {
		t.Errorf("season 2 episodes = %d, want 2 (facts %v)", got[2], got)
	}
	if _, ok := got[seasonSpecials]; !ok {
		t.Errorf("specials fact missing (facts %v)", got)
	}
	if _, ok := got[3]; ok {
		t.Errorf("wrote a season from disagreeing title/index (facts %v)", got)
	}
}

// Seasons of a show that did not resolve can never produce a fact, so their
// metadata is not looked up (saves daily failing lookups, spec §17.2).
func TestSeasonsOfUnresolvedShowNotLookedUp(t *testing.T) {
	db := testDB(t)
	seedUser(t, db, 1, 11, false)
	f := &fakeTautulli{
		history: []map[string]any{
			rowEp(6001, 6100, 6000, 1797000000, 11),
			rowEp(6002, 6101, 6000, 1797000100, 11),
		},
		metaByKeys:   map[int][]string{6000: {"tmdb://999"}}, // not in catalog
		seasonTitles: map[int]string{6100: "Season 1", 6101: "Season 2"},
	}
	if _, err := newSyncer(t, db, f).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if hits := f.metaHits.Load(); hits != 1 {
		t.Errorf("metadata lookups = %d, want 1 (show only, no seasons)", hits)
	}
}
