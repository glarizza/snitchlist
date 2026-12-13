package watchsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/glarizza/seerr-guess-who/internal/store"
	"github.com/glarizza/seerr-guess-who/internal/tautulli"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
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

// fakeTautulli serves history + metadata fixtures.
type fakeTautulli struct {
	history    []map[string]any
	metaByKeys map[int][]string
	metaHits   atomic.Int32
}

func (f *fakeTautulli) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cmd := r.URL.Query().Get("cmd")
		w.Header().Set("Content-Type", "application/json")
		switch cmd {
		case "get_history":
			start := 0
			if s := r.URL.Query().Get("start"); s != "" {
				start = atoiDefault(s, 0)
			}
			length := 1000
			if l := r.URL.Query().Get("length"); l != "" {
				length = atoiDefault(l, 1000)
			}
			end := min(start+length, len(f.history))
			if start > len(f.history) {
				start = len(f.history)
				end = start
			}
			json.NewEncoder(w).Encode(map[string]any{
				"response": map[string]any{
					"result": "success",
					"data": map[string]any{
						"recordsTotal": len(f.history),
						"data":         f.history[start:end],
					},
				},
			})
		case "get_metadata":
			f.metaHits.Add(1)
			key := atoiDefault(r.URL.Query().Get("rating_key"), 0)
			guids := f.metaByKeys[key]
			json.NewEncoder(w).Encode(map[string]any{
				"response": map[string]any{
					"result": "success",
					"data":   map[string]any{"guids": guids},
				},
			})
		default:
			w.WriteHeader(400)
		}
	})
}

func atoiDefault(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}

func newSyncer(t *testing.T, db *sql.DB, f *fakeTautulli) *Syncer {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	return &Syncer{
		DB: db, Client: tautulli.New(srv.URL, "k"),
		Log:          slog.New(slog.NewTextHandler(devNull{}, nil)),
		MetaThrottle: -1, // no delay in tests
		PageSize:     2,  // exercise paging
	}
}

type devNull struct{}

func (devNull) Write(p []byte) (int, error) { return len(p), nil }

func row(key, gp int, mediaType string, date int64, userID int64) map[string]any {
	return map[string]any{
		"rating_key": key, "grandparent_rating_key": gp, "media_type": mediaType,
		"date": date, "user_id": userID,
		"friendly_name": "Secret Person", "user": "secretuser",
	}
}

func TestWatchSyncAggregates(t *testing.T) {
	db := testDB(t)
	seedMedia(t, db, 550, "movie", "Fight Club")
	seedMedia(t, db, 1396, "tv", "Breaking Bad")
	f := &fakeTautulli{
		history: []map[string]any{
			row(100, 0, "movie", 1797000000, 11), // Alice watches twice...
			row(100, 0, "movie", 1797000100, 11),
			row(100, 0, "movie", 1797000200, 22),     // ...and Bob
			row(200, 199, "episode", 1797000300, 11), // episode rolls up to show 199
			row(201, 199, "episode", 1797000400, 33),
		},
		metaByKeys: map[int][]string{
			100: {"tmdb://550"},
			199: {"tmdb://1396"},
		},
	}
	s := newSyncer(t, db, f)
	res, err := s.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.HistoryRows != 5 || res.KeysMapped != 2 || res.MediaUpdated != 2 {
		t.Errorf("result = %+v", res)
	}
	var views, distinct int
	var last, first string
	if err := db.QueryRow(`SELECT views, distinct_viewers, last_watched_at, first_watched_at FROM watch_stats ws
		JOIN media m ON m.id = ws.media_id WHERE m.tmdb_id = 550`).Scan(&views, &distinct, &last, &first); err != nil {
		t.Fatal(err)
	}
	if views != 3 || distinct != 2 {
		t.Errorf("movie stats = views %d distinct %d, want 3/2", views, distinct)
	}
	// Seasonal-mode watch window: first and last watched timestamps.
	if first == "" || last == "" || first > last {
		t.Errorf("watch window = [%q, %q], want ordered non-empty", first, last)
	}
	if err := db.QueryRow(`SELECT views, distinct_viewers FROM watch_stats ws
		JOIN media m ON m.id = ws.media_id WHERE m.tmdb_id = 1396`).Scan(&views, &distinct); err != nil {
		t.Fatal(err)
	}
	if views != 2 || distinct != 2 {
		t.Errorf("show stats = views %d distinct %d, want 2/2", views, distinct)
	}
}

func TestWatchSyncPrivacyNoUserIdentityStored(t *testing.T) {
	db := testDB(t)
	seedMedia(t, db, 550, "movie", "Fight Club")
	f := &fakeTautulli{
		history:    []map[string]any{row(100, 0, "movie", 1797000000, 11)},
		metaByKeys: map[int][]string{100: {"tmdb://550"}},
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	// No user names/ids anywhere in watch_stats or plex_key_map.
	cols, err := db.Query(`SELECT name FROM pragma_table_info('watch_stats')`)
	if err != nil {
		t.Fatal(err)
	}
	for cols.Next() {
		var c string
		cols.Scan(&c)
		if strings.Contains(strings.ToLower(c), "user") {
			t.Errorf("watch_stats has user column %q", c)
		}
	}
	cols.Close()
	var dump string
	if err := db.QueryRow(`SELECT group_concat(name) FROM pragma_table_info('plex_key_map')`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(dump), "user") {
		t.Errorf("plex_key_map has user column: %s", dump)
	}
	// And no fixture user identity strings leaked into any row value.
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM watch_stats WHERE cast(views as text) LIKE '%secret%'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
}

func TestWatchSyncCachesKeyMapping(t *testing.T) {
	db := testDB(t)
	seedMedia(t, db, 550, "movie", "Fight Club")
	f := &fakeTautulli{
		history:    []map[string]any{row(100, 0, "movie", 1797000000, 11)},
		metaByKeys: map[int][]string{100: {"tmdb://550"}},
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := f.metaHits.Load()
	if first != 1 {
		t.Fatalf("metadata hits = %d, want 1", first)
	}
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.metaHits.Load() != first {
		t.Error("cached key re-fetched metadata")
	}
}

func TestWatchSyncUnknownKeyNotCachedAndMediaAddedLater(t *testing.T) {
	db := testDB(t)
	f := &fakeTautulli{
		history:    []map[string]any{row(300, 0, "movie", 1797000000, 11)},
		metaByKeys: map[int][]string{300: {"tmdb://999"}}, // no such media yet
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var mapped int
	db.QueryRow(`SELECT count(*) FROM plex_key_map`).Scan(&mapped)
	if mapped != 0 {
		t.Error("unknown key was cached")
	}
	// Media appears later (Seerr sync adds it) → next watch sync picks it up.
	seedMedia(t, db, 999, "movie", "Late Arrival")
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var views int
	err := db.QueryRow(`SELECT views FROM watch_stats ws JOIN media m ON m.id=ws.media_id WHERE m.tmdb_id=999`).Scan(&views)
	if err != nil || views != 1 {
		t.Errorf("late media stats = %d %v", views, err)
	}
}

func TestConfigured(t *testing.T) {
	if !Configured("https://t.example", "k") {
		t.Error("both set should be configured")
	}
	if Configured("", "k") || Configured("https://t.example", "") {
		t.Error("half-configured should not count")
	}
}

func TestWatchSyncInsights(t *testing.T) {
	db := testDB(t)
	// Users with Plex ids so watch events can be attributed.
	for _, u := range []struct {
		id   int
		name string
		plex int64
	}{{1, "Alice", 11}, {2, "Bob", 22}, {3, "Carol", 33}} {
		if _, err := db.Exec(`INSERT INTO users (id, display_name, plex_id, synced_at)
			VALUES (?, ?, ?, '2026-12-11T00:00:00Z')`, u.id, u.name, u.plex); err != nil {
			t.Fatal(err)
		}
	}
	m1 := seedMedia(t, db, 550, "movie", "Fight Club")   // requested by Alice
	m2 := seedMedia(t, db, 551, "movie", "Se7en")        // requested by Bob
	m3 := seedMedia(t, db, 552, "movie", "Obscure Pick") // requested by Carol
	for _, r := range []struct{ id, user, media int }{
		{1, 1, m1}, {2, 2, m2}, {3, 3, m3},
	} {
		if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
			VALUES (?, ?, ?, 2, '2026-01-01T00:00:00Z', '2026-12-11T00:00:00Z')`, r.id, r.media, r.user); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeTautulli{
		history: []map[string]any{
			// m1: Alice (requester) + Bob + Carol watched.
			row(100, 0, "movie", 1797000000, 11),
			row(100, 0, "movie", 1797000100, 22),
			row(100, 0, "movie", 1797000200, 33),
			// m2: Carol + Alice watched (Alice = phantom: not her request).
			row(200, 0, "movie", 1797000300, 33),
			row(200, 0, "movie", 1797000400, 11),
			// m3: only an unknown Plex user watched.
			row(300, 0, "movie", 1797000500, 44),
		},
		metaByKeys: map[int][]string{
			100: {"tmdb://550"}, 200: {"tmdb://551"}, 300: {"tmdb://552"},
		},
	}
	s := newSyncer(t, db, f)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	type ws struct {
		views, distinct, wat, beyond int
		watNull                      bool
	}
	check := func(mediaID int, want ws) {
		t.Helper()
		var w ws
		var wat sql.NullInt64
		if err := db.QueryRow(`SELECT views, distinct_viewers, requester_watched,
			watchers_beyond_requester FROM watch_stats WHERE media_id = ?`, mediaID).
			Scan(&w.views, &w.distinct, &wat, &w.beyond); err != nil {
			t.Fatalf("media %d: %v", mediaID, err)
		}
		w.watNull = !wat.Valid
		if !wat.Valid {
			w.wat = -1
		} else {
			w.wat = int(wat.Int64)
		}
		if w != want {
			t.Errorf("media %d watch_stats = %+v, want %+v", mediaID, w, want)
		}
	}
	check(m1, ws{views: 3, distinct: 3, wat: 1, beyond: 2})
	check(m2, ws{views: 2, distinct: 2, wat: 0, beyond: 2})
	check(m3, ws{views: 1, distinct: 1, wat: 0, beyond: 1})

	type us struct {
		req, tracked, watched, crowd, sole, trend, phantom int
	}
	checkUser := func(uid int, want us) {
		t.Helper()
		var got us
		err := db.QueryRow(`SELECT requests_count, own_tracked, own_watched, crowd_sum,
			sole, trendsetter, phantom FROM user_watch_stats WHERE user_id = ?`, uid).
			Scan(&got.req, &got.tracked, &got.watched, &got.crowd, &got.sole, &got.trend, &got.phantom)
		if err != nil {
			t.Fatalf("user %d: %v", uid, err)
		}
		if got != want {
			t.Errorf("user %d stats = %+v, want %+v", uid, got, want)
		}
	}
	// Alice: requested m1 (watched it, 3 viewers, ≥2 beyond → trendsetter);
	// phantom-watched m2.
	checkUser(1, us{req: 1, tracked: 1, watched: 1, crowd: 3, sole: 0, trend: 1, phantom: 1})
	// Bob: requested m2, never watched it; 2 beyond → trendsetter.
	// Bob also phantom-watched m1 (Alice's request).
	checkUser(2, us{req: 1, tracked: 1, watched: 0, crowd: 2, sole: 0, trend: 1, phantom: 1})
	// Carol: requested m3 (only an unknown user watched → 1 beyond);
	// phantom-watched m1 AND m2.
	checkUser(3, us{req: 1, tracked: 1, watched: 0, crowd: 1, sole: 0, trend: 0, phantom: 2})
}
