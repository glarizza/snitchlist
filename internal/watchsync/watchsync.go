// Package watchsync pulls watch aggregates from Tautulli into watch_stats.
//
// PRIVACY (design doc §18.2): aggregate-only. History rows carry Plex user
// ids; they are used solely to count distinct viewers in memory and are
// never persisted. No names, no per-user rows, ever.
package watchsync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/glarizza/seerr-guess-who/internal/store"
	"github.com/glarizza/seerr-guess-who/internal/tautulli"
)

const (
	settingLastOK = "last_watch_sync_ok_at"
	settingError  = "last_watch_sync_error"
	pageSize      = 1000
	// maxHistoryPages guards against runaway paging (1000 × 50 = 50k rows).
	maxHistoryPages = 50
)

// Syncer copies Tautulli watch aggregates into SQLite.
type Syncer struct {
	DB           *sql.DB
	Client       *tautulli.Client
	Log          *slog.Logger
	MetaThrottle time.Duration // delay between metadata lookups (default 200ms)
	PageSize     int
}

// Result reports what one watch sync did.
type Result struct {
	HistoryRows  int
	KeysMapped   int
	MediaUpdated int
}

func (s *Syncer) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Syncer) throttle() time.Duration {
	switch {
	case s.MetaThrottle < 0:
		return 0
	case s.MetaThrottle == 0:
		return 200 * time.Millisecond
	default:
		return s.MetaThrottle
	}
}

func (s *Syncer) page() int {
	if s.PageSize > 0 {
		return s.PageSize
	}
	return pageSize
}

type agg struct {
	views int
	users map[int64]bool
	last  time.Time
}

// RunOnce performs one full watch-history aggregation pass.
func (s *Syncer) RunOnce(ctx context.Context) (Result, error) {
	var res Result

	// 1. Page through history, aggregating per Plex rating key.
	//    Movies count by rating_key; episodes roll up to the show
	//    (grandparent_rating_key).
	perKey := map[int]*agg{}
	start := 0
	for page := 0; page < maxHistoryPages; page++ {
		rows, total, err := s.historyWithRetry(ctx, start)
		if err != nil {
			s.recordError(err)
			return res, fmt.Errorf("history page %d: %w", page, err)
		}
		for _, r := range rows {
			res.HistoryRows++
			key := int(r.RatingKey)
			if r.GrandparentRatingKey != 0 {
				key = int(r.GrandparentRatingKey)
			}
			if key == 0 {
				continue
			}
			a := perKey[key]
			if a == nil {
				a = &agg{users: map[int64]bool{}}
				perKey[key] = a
			}
			a.views++
			if r.UserID != 0 {
				a.users[r.UserID] = true
			}
			if t := time.Unix(r.Date, 0); t.After(a.last) {
				a.last = t
			}
		}
		start += len(rows)
		if len(rows) < s.page() || start >= total {
			break
		}
	}

	// 2. Map Plex keys → media rows via the cache, fetching Tautulli
	//    metadata GUIDs only for uncached keys (rate-limited).
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback() //nolint:errcheck

	mediaAgg := map[int]*agg{}
	for key, a := range perKey {
		mediaID, err := s.mapKey(ctx, tx, key)
		if err != nil {
			s.logger().Warn("key mapping failed", "key", key, "error", err)
			continue
		}
		if mediaID == 0 {
			continue // unknown to our media table
		}
		res.KeysMapped++
		dst := mediaAgg[mediaID]
		if dst == nil {
			dst = &agg{users: map[int64]bool{}}
			mediaAgg[mediaID] = dst
		}
		// Merge across keys of the same media (e.g. SD + 4K versions).
		dst.views += a.views
		for u := range a.users {
			dst.users[u] = true
		}
		if a.last.After(dst.last) {
			dst.last = a.last
		}
	}

	// 3. Upsert aggregates; drop rows that no longer have any history.
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339Nano)
	for mediaID, a := range mediaAgg {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO watch_stats (media_id, views, distinct_viewers, last_watched_at, synced_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(media_id) DO UPDATE SET
				views = excluded.views,
				distinct_viewers = excluded.distinct_viewers,
				last_watched_at = excluded.last_watched_at,
				synced_at = excluded.synced_at`,
			mediaID, a.views, len(a.users), a.last.Format(time.RFC3339), ts)
		if err != nil {
			s.recordError(err)
			return res, fmt.Errorf("upsert watch_stats: %w", err)
		}
		res.MediaUpdated++
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM watch_stats WHERE synced_at <> ?`, ts); err != nil {
		s.recordError(err)
		return res, fmt.Errorf("prune stale watch_stats: %w", err)
	}
	if err := tx.Commit(); err != nil {
		s.recordError(err)
		return res, err
	}

	_ = store.SetSetting(s.DB, settingLastOK, now.Format(time.RFC3339))
	_ = store.SetSetting(s.DB, settingError, "")
	s.logger().Info("watch sync complete",
		"historyRows", res.HistoryRows, "keysMapped", res.KeysMapped, "media", res.MediaUpdated)
	return res, nil
}

// historyWithRetry fetches one history page, retrying once after a short
// backoff (the CF tunnel occasionally drops a page mid-sync; the next tick
// would otherwise redo everything).
func (s *Syncer) historyWithRetry(ctx context.Context, start int) ([]tautulli.HistoryRow, int, error) {
	rows, total, err := s.Client.History(ctx, start, s.page())
	if err == nil {
		return rows, total, nil
	}
	s.logger().Warn("history page failed; retrying once", "start", start, "error", err)
	select {
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	case <-time.After(2 * time.Second):
	}
	return s.Client.History(ctx, start, s.page())
}

// mapKey resolves a Plex rating key to a media id, using plex_key_map as a
// cache and Tautulli metadata GUIDs as the bridge. Returns 0 when the key
// maps to no known media (it is not cached, so a later Seerr sync that adds
// the media can pick it up).
func (s *Syncer) mapKey(ctx context.Context, tx *sql.Tx, key int) (int, error) {
	var mediaID int
	var mediaType string
	err := tx.QueryRowContext(ctx,
		`SELECT media_id, media_type FROM plex_key_map WHERE plex_key = ?`, key).
		Scan(&mediaID, &mediaType)
	if err == nil {
		return mediaID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}

	guids, err := s.Client.MetadataGUIDs(ctx, key)
	if err != nil {
		return 0, err
	}
	tmdbID := tautulli.TMDBID(guids)
	if tmdbID == 0 {
		return 0, nil
	}
	// Decide type by what exists in our media table. Episode rollups
	// (grandparent keys) are TV; direct plays are movies. When both exist
	// for the same TMDB id (rare), prefer TV.
	var movieExists, tvExists bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM media WHERE tmdb_id=? AND media_type='movie'),
		        EXISTS(SELECT 1 FROM media WHERE tmdb_id=? AND media_type='tv')`,
		tmdbID, tmdbID).Scan(&movieExists, &tvExists); err != nil {
		return 0, err
	}
	switch {
	case movieExists && !tvExists:
		mediaType = "movie"
	case tvExists:
		mediaType = "tv"
	default:
		return 0, nil // unknown media; don't cache
	}

	err = tx.QueryRowContext(ctx,
		`SELECT id FROM media WHERE tmdb_id = ? AND media_type = ?`, tmdbID, mediaType).Scan(&mediaID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO plex_key_map (plex_key, media_id, media_type, synced_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(plex_key) DO UPDATE SET media_id = excluded.media_id,
		 (media_type) = excluded.media_type, synced_at = excluded.synced_at`,
		key, mediaID, mediaType, now); err != nil {
		return 0, err
	}
	// Pace metadata lookups (~5/s).
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-time.After(s.throttle()):
	}
	return mediaID, nil
}

func (s *Syncer) recordError(err error) {
	s.logger().Error("watch sync failed", "error", err)
	_ = store.SetSetting(s.DB, settingError, err.Error())
}

// Configured reports whether both TAUTULLI_URL and TAUTULLI_API_KEY are set.
func Configured(url, key string) bool {
	return strings.TrimSpace(url) != "" && strings.TrimSpace(key) != ""
}
