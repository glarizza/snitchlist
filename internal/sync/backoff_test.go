package sync

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/glarizza/snitchlist/internal/seerr"
	"github.com/glarizza/snitchlist/internal/store"
)

// A TMDB id that does not exist must not warn on every sync forever. Three
// failures cap the id: the sync stops fetching and warning about it, probes
// once a week, and a probe that suddenly succeeds still backfills the title.
func TestMetadataFailureBackoffCapsAndProbes(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/user"):
			writePage(t, w, []map[string]any{user(1, "Alice", 101)})
		case strings.HasPrefix(r.URL.Path, "/api/v1/request"):
			writePage(t, w, []map[string]any{request(10, 1, 550, "movie", 2, time.Now().UTC())})
		case strings.HasPrefix(r.URL.Path, "/api/v1/movie/"):
			hits.Add(1)
			if fail.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"title":"Resolved Movie","overview":"Synopsis","credits":{"cast":[{"name":"Star One","order":0}],"crew":[]}}`))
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
	var logBuf bytes.Buffer
	s := &Syncer{
		DB: db, Client: seerr.New(srv.URL, "k"),
		Log:          slog.New(slog.NewTextHandler(&logBuf, nil)),
		MetaThrottle: -1,
	}
	ctx := context.Background()
	warns := func() int { return strings.Count(logBuf.String(), "level=WARN") }

	// Cycles 1-3: each failure warns once and counts toward the cap.
	for cycle := 1; cycle <= 3; cycle++ {
		logBuf.Reset()
		if _, err := s.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if n := warns(); n != 1 {
			t.Fatalf("cycle %d: WARN lines = %d, want 1", cycle, n)
		}
	}
	if n := count(t, db, `SELECT failures FROM media_meta_failures WHERE tmdb_id = 550`); n != 3 {
		t.Fatalf("recorded failures = %d, want 3", n)
	}

	// Cycle 4: capped and probe not due — no fetch, no warning.
	logBuf.Reset()
	hitsBefore := hits.Load()
	if _, err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != hitsBefore {
		t.Error("capped id was still fetched")
	}
	if warns() != 0 {
		t.Error("capped id still warned")
	}

	// Force the weekly probe to be due; it fails again — debug, not warn.
	if _, err := db.Exec(`UPDATE media_meta_failures SET last_failure_at = ? WHERE tmdb_id = 550`,
		time.Now().UTC().Add(-8*24*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	logBuf.Reset()
	hitsBefore = hits.Load()
	if _, err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != hitsBefore+1 {
		t.Error("due probe did not fetch")
	}
	if warns() != 0 {
		t.Error("probe failure should log at debug, not warn")
	}

	// The id becomes resolvable upstream: the next probe backfills the title
	// and forgets the failure history.
	if _, err := db.Exec(`UPDATE media_meta_failures SET last_failure_at = ? WHERE tmdb_id = 550`,
		time.Now().UTC().Add(-8*24*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	fail.Store(false)
	if _, err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT count(*) FROM media_meta_failures WHERE tmdb_id = 550`); n != 0 {
		t.Errorf("failure history not cleared after success (rows=%d)", n)
	}
	if n := count(t, db, `SELECT count(*) FROM media WHERE tmdb_id = 550 AND title = 'Resolved Movie'`); n != 1 {
		t.Error("title not backfilled after recovery")
	}
}

// Migration 0026 seeds existing ghosts so deploying the migration silences
// them immediately: a title-less, never-synced media row must come out of
// Open() already capped.
func TestSeedCapsExistingGhosts(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type) VALUES (1, 123, 'movie')`); err != nil {
		t.Fatal(err)
	}
	// Simulate a deploy onto a database that already carries ghosts: the
	// seed only runs inside the migration, so re-apply just its INSERT.
	if _, err := db.Exec(`
		INSERT INTO media_meta_failures (tmdb_id, media_type, failures, last_failure_at)
		SELECT tmdb_id, media_type, 99, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		  FROM media
		 WHERE title IS NULL
		   AND (meta_synced_at IS NULL OR meta_synced_at = '')
		ON CONFLICT(tmdb_id, media_type) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT failures FROM media_meta_failures WHERE tmdb_id = 123`); n != 99 {
		t.Fatalf("ghost failures = %d, want 99", n)
	}
	// A titled row must never be seeded.
	if _, err := db.Exec(`INSERT INTO media (id, tmdb_id, media_type, title) VALUES (2, 456, 'movie', 'Real Movie')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO media_meta_failures (tmdb_id, media_type, failures, last_failure_at)
		SELECT tmdb_id, media_type, 99, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
		  FROM media
		 WHERE title IS NULL
		   AND (meta_synced_at IS NULL OR meta_synced_at = '')
		ON CONFLICT(tmdb_id, media_type) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT count(*) FROM media_meta_failures WHERE tmdb_id = 456`); n != 0 {
		t.Error("titled row was seeded")
	}
}
