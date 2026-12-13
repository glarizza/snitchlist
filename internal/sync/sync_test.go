package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/glarizza/seerr-guess-who/internal/seerr"
	"github.com/glarizza/seerr-guess-who/internal/store"
)

// fakeSeerr serves fixture-shaped JSON for /user, /request, /movie, /tv.
type fakeSeerr struct {
	t        *testing.T
	users    []map[string]any
	requests []map[string]any
	movieF   func(id int) map[string]any
	tvF      func(id int) map[string]any
	movieHit atomic.Int32
}

func (f *fakeSeerr) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/user", func(w http.ResponseWriter, r *http.Request) {
		writePage(f.t, w, f.users)
	})
	mux.HandleFunc("/api/v1/request", func(w http.ResponseWriter, r *http.Request) {
		writePage(f.t, w, f.requests)
	})
	mux.HandleFunc("/api/v1/movie/", func(w http.ResponseWriter, r *http.Request) {
		f.movieHit.Add(1)
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v1/movie/"))
		w.Header().Set("Content-Type", "application/json")
		if f.movieF != nil {
			json.NewEncoder(w).Encode(f.movieF(id))
		} else {
			json.NewEncoder(w).Encode(map[string]any{
				"title":    "Movie " + strconv.Itoa(id),
				"overview": "Synopsis of movie " + strconv.Itoa(id),
				"credits": map[string]any{
					"cast": []map[string]any{
						{"name": "Star One", "order": 0},
						{"name": "Star Two", "order": 1},
					},
					"crew": []map[string]any{
						{"name": "Film Director", "job": "Director"},
						{"name": "Editor Person", "job": "Editor"},
					},
				},
			})
		}
	})
	mux.HandleFunc("/api/v1/tv/", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v1/tv/"))
		w.Header().Set("Content-Type", "application/json")
		if f.tvF != nil {
			json.NewEncoder(w).Encode(f.tvF(id))
		} else {
			json.NewEncoder(w).Encode(map[string]any{"name": "TV " + strconv.Itoa(id)})
		}
	})
	return mux
}

func writePage(t *testing.T, w http.ResponseWriter, items []map[string]any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	// Single page fixtures are fine for tests; pageInfo.pages = 1.
	json.NewEncoder(w).Encode(map[string]any{
		"pageInfo": map[string]any{
			"pages": 1, "pageSize": 100, "results": len(items), "page": 1, "totalResults": len(items),
		},
		"results": items,
	})
}

func user(id int, name string, plexID int64) map[string]any {
	return map[string]any{
		"id": id, "plexId": plexID, "displayName": name, "plexUsername": name,
		"email": fmt.Sprintf("u%d@example.com", id), "permissions": 1, "requestCount": 1,
	}
}

func request(id, userID, tmdbID int, mediaType string, status int, createdAt time.Time) map[string]any {
	return map[string]any{
		"id": id, "status": status, "is4k": false,
		"createdAt":   createdAt.Format(time.RFC3339),
		"type":        mediaType,
		"media":       map[string]any{"tmdbId": tmdbID, "mediaType": mediaType},
		"requestedBy": map[string]any{"id": userID},
	}
}

func newTestSyncer(t *testing.T, fs *fakeSeerr) (*Syncer, *sql.DB) {
	t.Helper()
	srv := httptest.NewServer(fs.handler())
	t.Cleanup(srv.Close)
	fs.t = t
	db, err := store.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &Syncer{
		DB: db, Client: seerr.New(srv.URL, "k"),
		Log: slog.New(slog.NewTextHandler(devNull{}, nil)),
		// no throttle in tests
		MetaThrottle: -1,
	}, db
}

type devNull struct{}

func (devNull) Write(p []byte) (int, error) { return len(p), nil }

func count(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestFullSync(t *testing.T) {
	fs := &fakeSeerr{
		users: []map[string]any{user(1, "Alice", 101), user(2, "Bob", 102)},
		requests: []map[string]any{
			request(10, 1, 550, "movie", 2, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)),
			request(11, 2, 777, "tv", 3, time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)), // declined, still stored
		},
	}
	s, db := newTestSyncer(t, fs)
	res, err := s.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Users != 2 || res.Requests != 2 || res.MediaAdded != 2 {
		t.Errorf("result = %+v", res)
	}
	if got := count(t, db, `SELECT count(*) FROM users WHERE deleted=0`); got != 2 {
		t.Errorf("live users = %d", got)
	}
	if got := count(t, db, `SELECT count(*) FROM requests`); got != 2 {
		t.Errorf("requests = %d", got)
	}
	// Declined request stored with status 3.
	var status, requestedBy int
	if err := db.QueryRow(`SELECT status, requested_by FROM requests WHERE id=11`).Scan(&status, &requestedBy); err != nil {
		t.Fatal(err)
	}
	if status != 3 || requestedBy != 2 {
		t.Errorf("request 11 = status %d user %d", status, requestedBy)
	}
	// Metadata fetched for both items.
	if got := count(t, db, `SELECT count(*) FROM media WHERE meta_synced_at IS NOT NULL`); got != 2 {
		t.Errorf("media with metadata = %d", got)
	}
	var title, genres, overview, credits string
	if err := db.QueryRow(`SELECT title, genres, COALESCE(overview,''), COALESCE(credits,'') FROM media WHERE tmdb_id=550`).Scan(&title, &genres, &overview, &credits); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(credits, "Star One") || !strings.Contains(credits, `"director":"Film Director"`) {
		t.Errorf("credits = %q", credits)
	}
	if title != "Movie 550" || genres != "[]" {
		t.Errorf("media 550 = %q %q", title, genres)
	}
	if overview != "Synopsis of movie 550" {
		t.Errorf("overview = %q", overview)
	}
	// settings recorded
	okAt, _ := store.GetSetting(db, settingLastOK)
	if okAt == "" {
		t.Error("last_sync_ok_at not set")
	}
}

func TestSecondPassMarksMissingDeleted(t *testing.T) {
	fs := &fakeSeerr{
		users:    []map[string]any{user(1, "Alice", 101), user(2, "Bob", 102)},
		requests: []map[string]any{request(10, 1, 550, "movie", 2, time.Now().UTC())},
	}
	s, db := newTestSyncer(t, fs)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Bob and Alice's request disappear from Seerr.
	fs.users = []map[string]any{user(1, "Alice", 101)}
	fs.requests = nil
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := count(t, db, `SELECT count(*) FROM users WHERE id=2 AND deleted=1`); got != 1 {
		t.Error("user 2 not marked deleted")
	}
	if got := count(t, db, `SELECT count(*) FROM requests WHERE id=10 AND deleted=1`); got != 1 {
		t.Error("request 10 not marked deleted after removal")
	}
	if got := count(t, db, `SELECT count(*) FROM users WHERE id=1 AND deleted=0`); got != 1 {
		t.Error("user 1 should still be live")
	}
}

func TestStartDateCutoff(t *testing.T) {
	fs := &fakeSeerr{
		users: []map[string]any{user(1, "Alice", 101)},
		requests: []map[string]any{
			request(10, 1, 550, "movie", 2, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)), // too old
			request(11, 1, 777, "tv", 2, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)),    // in window
		},
	}
	s, db := newTestSyncer(t, fs)
	s.HasStartDate = true
	s.StartDate = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	res, err := s.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Requests != 1 {
		t.Errorf("requests synced = %d, want 1", res.Requests)
	}
	if got := count(t, db, `SELECT count(*) FROM requests WHERE id=10`); got != 0 {
		t.Error("pre-cutoff request was imported")
	}
	if got := count(t, db, `SELECT count(*) FROM requests WHERE id=11 AND deleted=0`); got != 1 {
		t.Error("in-window request missing or marked deleted")
	}
}

func TestUnknownRequesterSkipped(t *testing.T) {
	fs := &fakeSeerr{
		users: []map[string]any{user(1, "Alice", 101)},
		requests: []map[string]any{
			request(10, 99, 550, "movie", 2, time.Now().UTC()), // user 99 unknown
			request(11, 1, 777, "tv", 2, time.Now().UTC()),
		},
	}
	s, db := newTestSyncer(t, fs)
	res, err := s.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Requests != 1 {
		t.Errorf("requests = %d, want 1 (unknown requester skipped)", res.Requests)
	}
	if got := count(t, db, `SELECT count(*) FROM requests WHERE id=10`); got != 0 {
		t.Error("orphan request was imported")
	}
}

func TestMetadataCache(t *testing.T) {
	fs := &fakeSeerr{
		users:    []map[string]any{user(1, "Alice", 101)},
		requests: []map[string]any{request(10, 1, 550, "movie", 2, time.Now().UTC())},
	}
	s, db := newTestSyncer(t, fs)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := fs.movieHit.Load()
	if first != 1 {
		t.Fatalf("movie fetches after first sync = %d, want 1", first)
	}
	// Second sync: metadata fresh, no refetch.
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fs.movieHit.Load() != first {
		t.Error("metadata refetched inside 30 days")
	}
	// Force staleness, third sync refetches.
	if _, err := db.Exec(`UPDATE media SET meta_synced_at = '2020-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fs.movieHit.Load() != first+1 {
		t.Errorf("stale metadata not refetched (hits=%d)", fs.movieHit.Load())
	}
}

func TestSeerrFailureKeepsDataAndReports(t *testing.T) {
	fs := &fakeSeerr{
		users:    []map[string]any{user(1, "Alice", 101)},
		requests: []map[string]any{request(10, 1, 550, "movie", 2, time.Now().UTC())},
	}
	s, db := newTestSyncer(t, fs)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	okBefore, _ := store.GetSetting(db, settingLastOK)

	// Break Seerr: connection refused by closing then reusing a dead URL.
	s.Client.BaseURL = "http://127.0.0.1:1"
	_, err := s.RunOnce(context.Background())
	if err == nil {
		t.Fatal("want error when Seerr unreachable")
	}
	errMsg, _ := store.GetSetting(db, settingLastError)
	if errMsg == "" {
		t.Error("last_sync_error not recorded")
	}
	okAfter, _ := store.GetSetting(db, settingLastOK)
	if okAfter != okBefore {
		t.Error("last_sync_ok_at changed on failure")
	}
	// Cached data intact.
	if got := count(t, db, `SELECT count(*) FROM users WHERE deleted=0`); got != 1 {
		t.Error("users lost after failed sync")
	}
}

func TestMetadataFailureNotFatal(t *testing.T) {
	// Server where everything works except the metadata endpoints (502).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/user"):
			writePage(t, w, []map[string]any{user(1, "Alice", 101)})
		case strings.HasPrefix(r.URL.Path, "/api/v1/request"):
			writePage(t, w, []map[string]any{request(10, 1, 550, "movie", 2, time.Now().UTC())})
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Syncer{DB: db, Client: seerr.New(srv.URL, "k"), Log: slog.New(slog.NewTextHandler(devNull{}, nil)), MetaThrottle: -1}
	res, err := s.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("metadata failure should not fail sync: %v", err)
	}
	if res.Requests != 1 {
		t.Errorf("requests = %d", res.Requests)
	}
	if got := count(t, db, `SELECT count(*) FROM media WHERE meta_synced_at IS NULL`); got != 1 {
		t.Error("metadata should remain unfetched after failure")
	}
}

func TestMetaThrottleDefaults(t *testing.T) {
	if d := (&Syncer{}).metaThrottle(); d != 200*time.Millisecond {
		t.Errorf("zero MetaThrottle = %v, want 200ms default", d)
	}
	if d := (&Syncer{MetaThrottle: -1}).metaThrottle(); d != 0 {
		t.Errorf("negative MetaThrottle = %v, want 0 (disabled)", d)
	}
	if d := (&Syncer{MetaThrottle: 50 * time.Millisecond}).metaThrottle(); d != 50*time.Millisecond {
		t.Errorf("explicit MetaThrottle = %v, want 50ms", d)
	}
}

func TestOverviewMissingTriggersRefetch(t *testing.T) {
	fs := &fakeSeerr{
		users:    []map[string]any{user(1, "Alice", 101)},
		requests: []map[string]any{request(10, 1, 550, "movie", 2, time.Now().UTC())},
	}
	s, db := newTestSyncer(t, fs)
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := fs.movieHit.Load()
	// Simulate a pre-0005 row: fresh metadata but no overview.
	if _, err := db.Exec(`UPDATE media SET overview = NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fs.movieHit.Load() != first+1 {
		t.Errorf("missing overview did not trigger refetch (hits=%d)", fs.movieHit.Load())
	}
	var overview string
	if err := db.QueryRow(`SELECT COALESCE(overview,'') FROM media WHERE tmdb_id=550`).Scan(&overview); err != nil {
		t.Fatal(err)
	}
	if overview == "" {
		t.Error("overview not repopulated")
	}
}

func TestSyncAccessAndOverridePreserved(t *testing.T) {
	fs := &fakeSeerr{
		users:    []map[string]any{user(1, "Alice", 101), user(2, "Bob", 102)},
		requests: nil,
	}
	s, db := newTestSyncer(t, fs)
	ctx := context.Background()
	if _, err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// First sync: users are new → parked pending approval (D20 gate 2).
	var approved int
	if err := db.QueryRow(`SELECT access_approved FROM users WHERE id=1`).Scan(&approved); err != nil {
		t.Fatal(err)
	}
	if approved != 0 {
		t.Errorf("new user access_approved = %d, want 0", approved)
	}
	// Admin sets an override + approves.
	if _, err := db.Exec(`UPDATE users SET display_name_override = 'Real Name', access_approved = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	// Re-sync with a changed Seerr name: base updates, override and
	// approval survive.
	fs.users = []map[string]any{user(1, "AliceNewNick", 101), user(2, "Bob", 102)}
	if _, err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var base, ovr string
	var appr int
	if err := db.QueryRow(`SELECT display_name, COALESCE(display_name_override,''), access_approved FROM users WHERE id=1`).
		Scan(&base, &ovr, &appr); err != nil {
		t.Fatal(err)
	}
	if base != "AliceNewNick" {
		t.Errorf("base name = %q, want updated", base)
	}
	if ovr != "Real Name" {
		t.Errorf("override = %q, want preserved", ovr)
	}
	if appr != 1 {
		t.Error("approval not preserved across sync")
	}
}
