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
	UsersUpdated int
}

func nullIfNegOne(n int) any {
	if n < 0 {
		return nil
	}
	return n
}

// loadPlexToUser maps Plex user ids to Seerr user ids (active users only).
func loadPlexToUser(ctx context.Context, tx *sql.Tx) (map[int64]int, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, plex_id FROM users WHERE plex_id IS NOT NULL AND deleted = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var uid int
		var pid int64
		if err := rows.Scan(&uid, &pid); err != nil {
			return nil, err
		}
		out[pid] = uid
	}
	return out, rows.Err()
}

// loadRequestMaps returns: earliest requester per media (requests are
// ordered by created_at, id), all requesters per media, and request counts
// per user.
func loadRequestMaps(ctx context.Context, tx *sql.Tx) (
	earliest map[int]int,
	allRequesters map[int]map[int]bool,
	reqCounts map[int]int, err error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT media_id, requested_by FROM requests WHERE deleted = 0 ORDER BY media_id, created_at, id`)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	earliest = map[int]int{}
	allRequesters = map[int]map[int]bool{}
	reqCounts = map[int]int{}
	for rows.Next() {
		var mediaID, userID int
		if err := rows.Scan(&mediaID, &userID); err != nil {
			return nil, nil, nil, err
		}
		if _, ok := earliest[mediaID]; !ok {
			earliest[mediaID] = userID
		}
		if allRequesters[mediaID] == nil {
			allRequesters[mediaID] = map[int]bool{}
		}
		allRequesters[mediaID][userID] = true
		reqCounts[userID]++
	}
	return earliest, allRequesters, reqCounts, rows.Err()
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
	first time.Time
	last  time.Time
}

// watchWindow returns the min/max watched timestamps; both are zero when
// unset. The pair is stored for seasonal challenge modes (M5).
func (a *agg) watchWindow() (first, last any) {
	if !a.first.IsZero() {
		first = a.first.UTC().Format(time.RFC3339)
	}
	if !a.last.IsZero() {
		last = a.last.UTC().Format(time.RFC3339)
	}
	return first, last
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
			t := time.Unix(r.Date, 0)
			if a.last.IsZero() || t.After(a.last) {
				a.last = t
			}
			if a.first.IsZero() || t.Before(a.first) {
				a.first = t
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
		if dst.first.IsZero() || (!a.first.IsZero() && a.first.Before(dst.first)) {
			dst.first = a.first
		}
	}

	// 3. Upsert aggregates with per-item requester facts; drop rows that no
	// longer have any history.
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339Nano)

	plexToUser, err := loadPlexToUser(ctx, tx)
	if err != nil {
		s.recordError(err)
		return res, err
	}
	earliest, allRequesters, reqCounts, err := loadRequestMaps(ctx, tx)
	if err != nil {
		s.recordError(err)
		return res, err
	}

	type medInfo struct {
		answer       int
		requesterWat int // -1 unknown, 0 no, 1 yes
		beyond       int
		distinct     int
	}
	infos := make(map[int]medInfo, len(mediaAgg))

	for mediaID, a := range mediaAgg {
		answer := earliest[mediaID]
		info := medInfo{answer: answer, requesterWat: -1}
		watchers := map[int]bool{}
		for pid := range a.users {
			if uid, ok := plexToUser[pid]; ok {
				watchers[uid] = true
			}
		}
		info.distinct = len(a.users)
		if answer != 0 {
			if watchers[answer] {
				info.requesterWat = 1
			} else {
				info.requesterWat = 0
			}
			// Beyond counts everyone who watched except the requester —
			// unknown Plex users still count (they're people, just not
			// Seerr players).
			if info.requesterWat == 1 {
				info.beyond = info.distinct - 1
			} else {
				info.beyond = info.distinct
			}
		}
		infos[mediaID] = info
		firstTS, lastTS := a.watchWindow()
		_, err := tx.ExecContext(ctx, `
			INSERT INTO watch_stats (media_id, views, distinct_viewers, last_watched_at, synced_at,
			                         requester_watched, watchers_beyond_requester, first_watched_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(media_id) DO UPDATE SET
				views = excluded.views,
				distinct_viewers = excluded.distinct_viewers,
				last_watched_at = excluded.last_watched_at,
				synced_at = excluded.synced_at,
				requester_watched = excluded.requester_watched,
				watchers_beyond_requester = excluded.watchers_beyond_requester,
				first_watched_at = COALESCE(watch_stats.first_watched_at, excluded.first_watched_at)`,
			mediaID, a.views, info.distinct, lastTS, ts,
			nullIfNegOne(info.requesterWat), info.beyond, firstTS)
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

	// 4. Per-user derived aggregates (§18.4 B). Counts only — the Plex ids
	// and per-title watch events that produced them stay in memory.
	type ustat struct {
		requests, tracked, watched, crowdSum, sole, trend, phantom int
	}
	userStats := map[int]*ustat{}
	getStats := func(uid int) *ustat {
		st := userStats[uid]
		if st == nil {
			st = &ustat{}
			userStats[uid] = st
		}
		return st
	}
	for uid, n := range reqCounts {
		getStats(uid).requests = n
	}
	for mediaID, info := range infos {
		if info.answer != 0 {
			st := getStats(info.answer)
			st.tracked++
			st.crowdSum += info.distinct
			if info.requesterWat == 1 {
				st.watched++
			}
			if info.beyond == 0 {
				st.sole++
			}
			if info.beyond >= 2 {
				st.trend++
			}
		}
		// Phantom: a Seerr user watched a title they never requested.
		for pid := range mediaAgg[mediaID].users {
			uid, ok := plexToUser[pid]
			if !ok {
				continue
			}
			if _, requested := allRequesters[mediaID][uid]; !requested {
				getStats(uid).phantom++
			}
		}
	}
	for uid, st := range userStats {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO user_watch_stats
				(user_id, requests_count, own_tracked, own_watched, crowd_sum, sole, trendsetter, phantom, synced_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(user_id) DO UPDATE SET
				requests_count = excluded.requests_count,
				own_tracked = excluded.own_tracked,
				own_watched = excluded.own_watched,
				crowd_sum = excluded.crowd_sum,
				sole = excluded.sole,
				trendsetter = excluded.trendsetter,
				phantom = excluded.phantom,
				synced_at = excluded.synced_at`,
			uid, st.requests, st.tracked, st.watched, st.crowdSum, st.sole, st.trend, st.phantom, ts)
		if err != nil {
			s.recordError(err)
			return res, fmt.Errorf("upsert user_watch_stats: %w", err)
		}
		res.UsersUpdated++
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM user_watch_stats WHERE synced_at <> ?`, ts); err != nil {
		s.recordError(err)
		return res, fmt.Errorf("prune stale user_watch_stats: %w", err)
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
