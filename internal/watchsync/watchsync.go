// Package watchsync pulls watch data from Tautulli into watch_stats
// (aggregates) and user_watched (per-user facts).
//
// PRIVACY (amended 2026-12-12, ai-specs/20261212-snitchlist-watch-game.md
// §2): aggregates stay aggregate-only. Per-user storage is limited to the
// minimum fact that answers the watch game — (user, season/movie) → watched,
// with first/last timestamps and an episode count for shows. No watch
// events, no per-episode rows, no per-user view counts, ever. Opted-out and
// deleted users are never written, and stale facts are pruned each pass.
package watchsync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/glarizza/snitchlist/internal/store"
	"github.com/glarizza/snitchlist/internal/tautulli"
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

// Result reports what one watch sync did. The accounting fields make the
// sync's match rate measurable (spec 20261223-watch-sync-completeness §6.3):
// RecordsTotal vs HistoryRows shows whether paging fetched everything
// Tautulli reports; DistinctKeys/KeysMapped/KeysUnmapped give the key match
// rate; the Skip* counters say WHY unmapped keys were skipped; FactsAttempted
// vs FactsWritten gives fact coverage.
type Result struct {
	HistoryRows    int
	RecordsTotal   int // Tautulli's recordsTotal for get_history
	DistinctKeys   int // distinct top-level rating keys in history
	KeysMapped     int
	KeysUnmapped   int // DistinctKeys - KeysMapped
	MediaUpdated   int
	FactsWritten   int
	FactsAttempted int // (user, fact-key) pairs attempted for active users

	// Why an unmapped key was skipped (one per unmapped key).
	SkipNegCached    int // last metadata failure within keyFailureTTL
	SkipNoTMDB       int // metadata carried no tmdb:// guid
	SkipMediaUnknown int // tmdb id resolved but no matching media row
	SkipAPIError     int // mapping hit an error (metadata call or DB)

	// Orphan recovery (spec §16/§17.2). TitleMatched keys count as mapped
	// and are not in any Skip* counter; TitleRejected keys had a unique
	// title match that failed the year guard and stay under their Skip*.
	TitleMatched  int
	TitleRejected int
	// SkipNoShowKey counts distinct episode keys with no show key (live TV
	// in practice). They are excluded from DistinctKeys (§17.1 C3).
	SkipNoShowKey int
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

// loadEarliestRequesters returns the earliest requester per media
// (requests are ordered by created_at, id).
func loadEarliestRequesters(ctx context.Context, tx *sql.Tx) (map[int]int, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT media_id, requested_by FROM requests WHERE deleted = 0 ORDER BY media_id, created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	earliest := map[int]int{}
	for rows.Next() {
		var mediaID, userID int
		if err := rows.Scan(&mediaID, &userID); err != nil {
			return nil, err
		}
		if _, ok := earliest[mediaID]; !ok {
			earliest[mediaID] = userID
		}
	}
	return earliest, rows.Err()
}

// loadOptedOut returns the set of opted-out Seerr user ids. Watch facts are
// never written for them (privacy amendment §2).
func loadOptedOut(ctx context.Context, tx *sql.Tx) (map[int]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM users WHERE opted_out = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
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

// keyMeta is what a history row says about its top-level key, kept for
// orphan recovery when Plex metadata is gone (spec §16/§17.2).
type keyMeta struct {
	title     string
	year      int    // movies: release year; 0 = unknown
	mediaType string // "movie" | "tv"
	minEpYear int    // tv: earliest episode air year seen; 0 = unknown
}

// seasonMeta is what a history row says about its season, the fallback
// when season metadata is gone (spec §17.2 increment 3).
type seasonMeta struct {
	title string // parent_title: "Season N" / "Specials"
	index int    // parent_media_index: N, 0 for specials
}

// seasonFromHistory derives a season number from history alone. The title
// must parse (same strict rule as metadata) AND agree with the index;
// otherwise 0 (skip — a wrong season is a wrong fact).
func seasonFromHistory(sm seasonMeta) int {
	n, ok := parseSeasonTitle(sm.title)
	switch {
	case !ok:
		return 0
	case n == seasonSpecials && sm.index == 0:
		return n
	case n > 0 && n == sm.index:
		return n
	default:
		return 0
	}
}

// rowYear is the row's year, falling back to originally_available_at.
func rowYear(r tautulli.HistoryRow) int {
	if r.Year > 0 {
		return int(r.Year)
	}
	if len(r.OriginallyAvailableAt) >= 4 {
		if y, err := strconv.Atoi(r.OriginallyAvailableAt[:4]); err == nil {
			return y
		}
	}
	return 0
}

// noteKeyMeta records a row's title/year under its top-level key.
func noteKeyMeta(meta map[int]*keyMeta, r tautulli.HistoryRow) {
	switch {
	case r.MediaType == "movie" && r.GrandparentRatingKey == 0:
		k := int(r.RatingKey)
		if meta[k] == nil {
			meta[k] = &keyMeta{title: r.Title, year: int(r.Year), mediaType: "movie"}
		}
	case r.MediaType == "episode" && r.GrandparentRatingKey != 0:
		k := int(r.GrandparentRatingKey)
		m := meta[k]
		if m == nil {
			m = &keyMeta{title: r.GrandparentTitle, mediaType: "tv"}
			meta[k] = m
		}
		if y := rowYear(r); y > 0 && (m.minEpYear == 0 || y < m.minEpYear) {
			m.minEpYear = y
		}
	}
}

type agg struct {
	views int
	users map[int64]bool
	first time.Time
	last  time.Time
}

// factAgg aggregates one (Plex user, fact key) pair for user_watched.
// fact key is the season rating key (shows) or the movie rating key.
type factAgg struct {
	show     int          // grandparent (show) rating key; 0 for movies
	episodes map[int]bool // distinct episode rating keys; nil for movies
	first    time.Time
	last     time.Time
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

	// 1. Page through history, aggregating per Plex rating key AND per
	//    (Plex user, fact key) for user_watched. Movies count by rating_key;
	//    episodes roll up to the show (grandparent_rating_key) for aggregates
	//    and to the season (parent_rating_key) for facts.
	perKey := map[int]*agg{}
	perUser := map[int64]map[int]*factAgg{}
	meta := map[int]*keyMeta{}
	seasons := map[int]seasonMeta{}
	noShowKey := map[int]bool{}
	start := 0
	for page := 0; page < maxHistoryPages; page++ {
		rows, total, err := s.historyWithRetry(ctx, start)
		if err != nil {
			s.recordError(err)
			return res, fmt.Errorf("history page %d: %w", page, err)
		}
		res.RecordsTotal = total
		for _, r := range rows {
			res.HistoryRows++
			// An episode with no show key (live TV in practice) has no
			// season or show to attribute; never treat it as a movie.
			if r.MediaType == "episode" && r.GrandparentRatingKey == 0 {
				noShowKey[int(r.RatingKey)] = true
				continue
			}
			noteKeyMeta(meta, r)
			key := int(r.RatingKey)
			if r.GrandparentRatingKey != 0 {
				key = int(r.GrandparentRatingKey)
			}
			t := time.Unix(r.Date, 0)
			if key != 0 {
				a := perKey[key]
				if a == nil {
					a = &agg{users: map[int64]bool{}}
					perKey[key] = a
				}
				a.views++
				if r.UserID != 0 {
					a.users[r.UserID] = true
				}
				if a.last.IsZero() || t.After(a.last) {
					a.last = t
				}
				if a.first.IsZero() || t.Before(a.first) {
					a.first = t
				}
			}
			// Per-user facts (grain: user × season/movie).
			if r.UserID == 0 {
				continue
			}
			var fk, show int
			switch {
			case r.GrandparentRatingKey != 0 && r.ParentRatingKey != 0:
				fk, show = int(r.ParentRatingKey), int(r.GrandparentRatingKey)
				if _, seen := seasons[fk]; !seen {
					seasons[fk] = seasonMeta{title: r.ParentTitle, index: int(r.ParentMediaIndex)}
				}
			case r.GrandparentRatingKey == 0 && r.RatingKey != 0:
				fk = int(r.RatingKey) // movie
			default:
				continue // episode without a season key: no fact to build
			}
			m := perUser[r.UserID]
			if m == nil {
				m = map[int]*factAgg{}
				perUser[r.UserID] = m
			}
			fa := m[fk]
			if fa == nil {
				fa = &factAgg{show: show}
				m[fk] = fa
			}
			if show != 0 {
				if fa.episodes == nil {
					fa.episodes = map[int]bool{}
				}
				fa.episodes[int(r.RatingKey)] = true
			}
			if fa.last.IsZero() || t.After(fa.last) {
				fa.last = t
			}
			if fa.first.IsZero() || t.Before(fa.first) {
				fa.first = t
			}
		}
		start += len(rows)
		if len(rows) < s.page() || start >= total {
			break
		}
	}

	res.DistinctKeys = len(perKey)
	res.SkipNoShowKey = len(noShowKey)

	// 2. PHASE A — resolve Plex keys → media rows (network-bound,
	//    autocommit per cache write). This runs OUTSIDE the application
	//    transaction on purpose: metadata lookups are slow (throttled),
	//    and holding the write lock for minutes starved every gameplay
	//    write (playtest incident, 2026-12-12: guesses hung during sync).
	//    Failed keys are negatively cached (key_failures, 24h TTL).
	mediaAgg := map[int]*agg{}
	resolved := map[int]int{} // plex key → media id (0 = failed/unknown)
	for key, a := range perKey {
		mediaID, skip, err := s.mapKey(ctx, key)
		if err != nil {
			s.logger().Warn("key mapping failed", "key", key, "error", err)
		}
		// Orphan recovery: ONLY when metadata is unavailable. When metadata
		// answered (no_tmdb / media_unknown) its answer wins — a title match
		// there can be a different same-named title (spec §17.1 C4).
		if mediaID == 0 && (skip == keySkipNegCached || skip == keySkipAPIError) {
			id, outcome := s.recoverByTitle(ctx, key, meta[key])
			switch outcome {
			case titleMatched:
				mediaID, skip = id, keySkipNone
				res.TitleMatched++
			case titleRejected:
				res.TitleRejected++
			}
		}
		switch skip {
		case keySkipAPIError:
			res.SkipAPIError++
		case keySkipNegCached:
			res.SkipNegCached++
		case keySkipNoTMDB:
			res.SkipNoTMDB++
		case keySkipMediaUnknown:
			res.SkipMediaUnknown++
		}
		resolved[key] = mediaID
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
	// Pre-resolve season numbers for every fact key (also network).
	seasonNums := map[int]int{}
	for _, facts := range perUser {
		for fk, fa := range facts {
			if fa.show == 0 {
				continue
			}
			if _, done := seasonNums[fk]; done {
				continue
			}
			if resolved[fa.show] == 0 {
				continue // show unknown: no fact possible, skip the lookup
			}
			sec, err := s.mapSeason(ctx, fk)
			if err != nil {
				s.logger().Warn("season mapping failed", "key", fk, "error", err)
				sec = 0
			}
			if sec == 0 {
				// Season metadata gone (orphaned or re-keyed show): fall
				// back to the history row's own season, cross-checked.
				sec = seasonFromHistory(seasons[fk])
			}
			seasonNums[fk] = sec // 0 = failed/skip
		}
	}

	// 3. PHASE B — ONE short transaction, pure SQL: apply every aggregate
	//    and fact atomically. No network calls in here; the write lock is
	//    held for milliseconds, never minutes.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback() //nolint:errcheck

	// 3. Upsert aggregates with per-item requester facts; drop rows that no
	// longer have any history.
	now := time.Now().UTC()
	ts := now.Format(time.RFC3339Nano)

	plexToUser, err := loadPlexToUser(ctx, tx)
	if err != nil {
		s.recordError(err)
		return res, err
	}
	earliest, err := loadEarliestRequesters(ctx, tx)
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

	// 4. Per-user watch facts (user_watched) — the minimum grain that
	// answers the watch game (privacy amendment §2). Opted-out users are
	// never written; unknown Plex users cannot be attributed and are skipped.
	optedOut, err := loadOptedOut(ctx, tx)
	if err != nil {
		s.recordError(err)
		return res, err
	}
	facts, attempted, err := s.writeFacts(ctx, tx, perUser, plexToUser, optedOut, resolved, seasonNums, ts)
	if err != nil {
		s.recordError(err)
		return res, err
	}
	res.FactsWritten = facts
	res.FactsAttempted = attempted
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM user_watched WHERE synced_at <> ?`, ts); err != nil {
		s.recordError(err)
		return res, fmt.Errorf("prune stale user_watched: %w", err)
	}

	if err := tx.Commit(); err != nil {
		s.recordError(err)
		return res, err
	}

	res.KeysUnmapped = res.DistinctKeys - res.KeysMapped
	_ = store.SetSetting(s.DB, settingLastOK, now.Format(time.RFC3339))
	_ = store.SetSetting(s.DB, settingError, "")
	s.logger().Info("watch sync complete",
		"historyRows", res.HistoryRows, "recordsTotal", res.RecordsTotal,
		"distinctKeys", res.DistinctKeys, "keysMapped", res.KeysMapped,
		"keysUnmapped", res.KeysUnmapped,
		"skipNegCached", res.SkipNegCached, "skipNoTMDB", res.SkipNoTMDB,
		"skipMediaUnknown", res.SkipMediaUnknown, "skipAPIError", res.SkipAPIError,
		"titleMatched", res.TitleMatched, "titleRejected", res.TitleRejected,
		"skipNoShowKey", res.SkipNoShowKey,
		"media", res.MediaUpdated,
		"factsAttempted", res.FactsAttempted, "facts", res.FactsWritten)
	return res, nil
}

// seasonNumRE matches Tautulli's season titles ("Season 6"). Verified
// against the live instance 2026-12-12; unparsable titles are skipped, never
// guessed (a wrong season number is a wrong fact).
var seasonNumRE = regexp.MustCompile(`(?i)^\s*season\s+(\d+)\s*$`)

// seasonSpecials is the sentinel for a show's specials season: Tautulli
// calls it "Specials" (or "Special"), and season 0 already means movie, so
// specials need their own grain. Player-facing language stays upstream's:
// "Specials", never "Season 0".
const seasonSpecials = -1

// parseSeasonTitle maps a Tautulli season title to its season number:
// "Season 6" -> 6, "Specials"/"Special" -> seasonSpecials. ok=false for
// titles this build cannot interpret.
func parseSeasonTitle(title string) (int, bool) {
	t := strings.TrimSpace(title)
	if strings.EqualFold(t, "Specials") || strings.EqualFold(t, "Special") {
		return seasonSpecials, true
	}
	if m := seasonNumRE.FindStringSubmatch(t); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

// writeFacts upserts (user, season/movie) facts and reports how many were
// written and how many (user, fact-key) pairs were attempted for active
// users, so fact coverage (written/attempted) is measurable. PURE SQL —
// key/season resolution happens in phase A (the resolved / seasonNums maps
// are passed in), so this runs inside the short phase-B transaction without
// any network calls. Movies land at season 0 (the primary-key sentinel).
func (s *Syncer) writeFacts(ctx context.Context, tx *sql.Tx,
	perUser map[int64]map[int]*factAgg,
	plexToUser map[int64]int, optedOut map[int]bool,
	resolved map[int]int, seasonNums map[int]int, ts string) (int, int, error) {
	written := 0
	attempted := 0
	upsert := func(uid, mediaID, season int, episodes any, first, last time.Time) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO user_watched
				(user_id, media_id, season, watched, episodes, first_watched_at, last_watched_at, synced_at)
			VALUES (?, ?, ?, 1, ?, ?, ?, ?)
			ON CONFLICT(user_id, media_id, season) DO UPDATE SET
				watched = 1,
				episodes = CASE
					WHEN user_watched.episodes IS NULL THEN excluded.episodes
					WHEN excluded.episodes IS NULL THEN user_watched.episodes
					ELSE MAX(user_watched.episodes, excluded.episodes) END,
				first_watched_at = MIN(user_watched.first_watched_at, excluded.first_watched_at),
				last_watched_at = MAX(user_watched.last_watched_at, excluded.last_watched_at),
				synced_at = excluded.synced_at`,
			uid, mediaID, season, episodes,
			first.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339), ts)
		return err
	}
	for pid, facts := range perUser {
		uid, ok := plexToUser[pid]
		if !ok || optedOut[uid] {
			continue
		}
		for factKey, fa := range facts {
			attempted++
			var mediaID, season int
			var episodes any
			if fa.show == 0 {
				// Movie: fact key is the movie's rating key (resolved in phase A).
				mid := resolved[factKey]
				if mid == 0 {
					continue
				}
				mediaID, season = mid, 0
			} else {
				sec := seasonNums[factKey]
				if sec == 0 {
					continue
				}
				mid := resolved[fa.show]
				if mid == 0 {
					continue
				}
				mediaID, season = mid, sec
				episodes = len(fa.episodes)
			}
			if err := upsert(uid, mediaID, season, episodes, fa.first, fa.last); err != nil {
				return written, attempted, fmt.Errorf("upsert user_watched: %w", err)
			}
			written++
		}
	}
	return written, attempted, nil
}

// mapSeason resolves a season rating key to its season number, caching the
// result in season_key_map. Returns 0 when the title is not "Season N" or
// the show is unknown to the media table. Runs on the pool (autocommit).
func (s *Syncer) mapSeason(ctx context.Context, key int) (int, error) {
	if s.keyRecentlyFailed(ctx, key) {
		return 0, nil
	}
	var season int
	err := s.DB.QueryRowContext(ctx,
		`SELECT season FROM season_key_map WHERE plex_key = ?`, key).
		Scan(&season)
	if err == nil {
		return season, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	title, _, err := s.Client.SeasonInfo(ctx, key)
	if err != nil {
		s.recordKeyFailure(ctx, key)
		return 0, err
	}
	s.clearKeyFailure(ctx, key)
	season, ok := parseSeasonTitle(title)
	if !ok {
		s.logger().Warn("season title not parsable; skipping fact", "key", key, "title", title)
		return 0, nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO season_key_map (plex_key, season, synced_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(plex_key) DO UPDATE SET season = excluded.season, synced_at = excluded.synced_at`,
		key, season, now); err != nil {
		return 0, err
	}
	// Pace metadata lookups (~5/s), same as mapKey.
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-time.After(s.throttle()):
	}
	return season, nil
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

// keyFailureTTL: a key whose metadata lookup FAILED is skipped for this
// long, then retried once. The live instance permanently 400s ~475
// orphaned history keys; retrying them every sync wasted ~95s per pass
// (playtest incident, 2026-12-12).
const keyFailureTTL = 24 * time.Hour

// keyRecentlyFailed reports whether the key's last metadata failure is
// within the TTL (skip it).
func (s *Syncer) keyRecentlyFailed(ctx context.Context, key int) bool {
	cutoff := time.Now().UTC().Add(-keyFailureTTL).Format(time.RFC3339Nano)
	var n int
	_ = s.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM key_failures WHERE plex_key = ? AND failed_at > ?`,
		key, cutoff).Scan(&n)
	return n > 0
}

func (s *Syncer) recordKeyFailure(ctx context.Context, key int) {
	_, _ = s.DB.ExecContext(ctx, `
		INSERT INTO key_failures (plex_key, failed_at) VALUES (?, ?)
		ON CONFLICT(plex_key) DO UPDATE SET failed_at = excluded.failed_at`,
		key, time.Now().UTC().Format(time.RFC3339Nano))
}

func (s *Syncer) clearKeyFailure(ctx context.Context, key int) {
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM key_failures WHERE plex_key = ?`, key)
}

// keySkip explains why mapKey returned media id 0. Exactly one reason is
// reported per unmapped key so the sync can account for every loss path
// (spec 20261223-watch-sync-completeness §6.3 / F1).
type keySkip int

const (
	keySkipNone         keySkip = iota // key resolved to a media id
	keySkipNegCached                   // skipped: last failure within keyFailureTTL
	keySkipNoTMDB                      // skipped: metadata had no tmdb:// guid
	keySkipMediaUnknown                // skipped: tmdb id has no matching media row
	keySkipAPIError                    // failed: metadata lookup or DB error
)

func (k keySkip) String() string {
	switch k {
	case keySkipNegCached:
		return "neg_cached"
	case keySkipNoTMDB:
		return "no_tmdb"
	case keySkipMediaUnknown:
		return "media_unknown"
	case keySkipAPIError:
		return "api_error"
	default:
		return "mapped"
	}
}

// mapKey resolves a Plex rating key to a media id, using plex_key_map as a
// cache and Tautulli metadata GUIDs as the bridge. Returns 0 when the key
// maps to no known media, along with the reason (it is not cached, so a
// later Seerr sync that adds the media can pick it up). Runs on the pool
// (autocommit) — never inside the phase-B transaction.
func (s *Syncer) mapKey(ctx context.Context, key int) (int, keySkip, error) {
	if s.keyRecentlyFailed(ctx, key) {
		return 0, keySkipNegCached, nil
	}
	var mediaID int
	var mediaType string
	err := s.DB.QueryRowContext(ctx,
		`SELECT media_id, media_type FROM plex_key_map WHERE plex_key = ?`, key).
		Scan(&mediaID, &mediaType)
	if err == nil {
		return mediaID, keySkipNone, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, keySkipAPIError, err
	}

	guids, err := s.Client.MetadataGUIDs(ctx, key)
	if err != nil {
		s.recordKeyFailure(ctx, key)
		return 0, keySkipAPIError, err
	}
	s.clearKeyFailure(ctx, key)
	tmdbID := tautulli.TMDBID(guids)
	if tmdbID == 0 {
		return 0, keySkipNoTMDB, nil
	}
	// Decide type by what exists in our media table. Episode rollups
	// (grandparent keys) are TV; direct plays are movies. When both exist
	// for the same TMDB id (rare), prefer TV.
	var movieExists, tvExists bool
	if err := s.DB.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM media WHERE tmdb_id=? AND media_type='movie'),
		        EXISTS(SELECT 1 FROM media WHERE tmdb_id=? AND media_type='tv')`,
		tmdbID, tmdbID).Scan(&movieExists, &tvExists); err != nil {
		return 0, keySkipAPIError, err
	}
	switch {
	case movieExists && !tvExists:
		mediaType = "movie"
	case tvExists:
		mediaType = "tv"
	default:
		return 0, keySkipMediaUnknown, nil // unknown media; don't cache
	}

	err = s.DB.QueryRowContext(ctx,
		`SELECT id FROM media WHERE tmdb_id = ? AND media_type = ?`, tmdbID, mediaType).Scan(&mediaID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, keySkipMediaUnknown, nil
		}
		return 0, keySkipAPIError, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO plex_key_map (plex_key, media_id, media_type, synced_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(plex_key) DO UPDATE SET media_id = excluded.media_id,
		 (media_type) = excluded.media_type, synced_at = excluded.synced_at`,
		key, mediaID, mediaType, now); err != nil {
		return 0, keySkipAPIError, err
	}
	// Pace metadata lookups (~5/s).
	select {
	case <-ctx.Done():
		return 0, keySkipAPIError, ctx.Err()
	case <-time.After(s.throttle()):
	}
	return mediaID, keySkipNone, nil
}

// matchMediaByTitle resolves a watch row's title to a media id when EXACTLY
// ONE media row matches, using trim-only normalization (no case-folding, no
// fuzzy — the never-guess rule, spec §16). Year narrows movie matches. Returns
// (0, false) for zero or ambiguous matches so the caller skips rather than
// guesses. This is the orphan-recovery bridge: Tautulli history rows carry the
// title/year/type even when the Plex item is gone and get_metadata 400s.
func (s *Syncer) matchMediaByTitle(ctx context.Context, title string, year int,
	mediaType string) (id, catalogYear int, ok bool) {
	if strings.TrimSpace(title) == "" {
		return 0, 0, false
	}
	q := `SELECT id, COALESCE(year, 0) FROM media WHERE TRIM(title) = TRIM(?) AND media_type = ?`
	args := []any{title, mediaType}
	if mediaType == "movie" && year != 0 {
		q += ` AND year = ?`
		args = append(args, year)
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return 0, 0, false
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
		if err := rows.Scan(&id, &catalogYear); err != nil {
			return 0, 0, false
		}
	}
	if rows.Err() != nil || n != 1 {
		return 0, 0, false
	}
	return id, catalogYear, true
}

type titleOutcome int

const (
	titleNoMatch  titleOutcome = iota // no unique catalog title (or no meta)
	titleMatched                      // resolved and cached
	titleRejected                     // unique title, but the year guard refused it
)

// recoverByTitle resolves an orphaned key (Plex metadata unavailable) from
// its history rows' own title/year. Movies match title+year; TV matches
// title, then must pass the year guard: when both years are known, the
// earliest episode air year must be >= the catalog show's year. When either
// is unknown, a unique title is accepted and logged at Info so it stays
// visible (owner decision 20261223, spec §17.6). A match is cached in
// plex_key_map and the key's failure entry cleared, so later syncs resolve
// it from cache.
func (s *Syncer) recoverByTitle(ctx context.Context, key int, m *keyMeta) (int, titleOutcome) {
	if m == nil {
		return 0, titleNoMatch
	}
	id, catYear, ok := s.matchMediaByTitle(ctx, m.title, m.year, m.mediaType)
	if !ok {
		return 0, titleNoMatch
	}
	if m.mediaType == "tv" {
		switch {
		case m.minEpYear != 0 && catYear != 0 && m.minEpYear < catYear:
			s.logger().Debug("orphan title match rejected by year guard",
				"key", key, "media_id", id, "episode_year", m.minEpYear, "catalog_year", catYear)
			return 0, titleRejected
		case m.minEpYear == 0 || catYear == 0:
			// No year evidence either way: accepted on the unique title.
			// Info, not Debug — this is the one match the guard can't check.
			s.logger().Info("orphan title match accepted without year check",
				"key", key, "media_id", id, "episode_year", m.minEpYear, "catalog_year", catYear)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO plex_key_map (plex_key, media_id, media_type, synced_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(plex_key) DO UPDATE SET media_id = excluded.media_id,
		 media_type = excluded.media_type, synced_at = excluded.synced_at`,
		key, id, m.mediaType, now); err != nil {
		// Still correct for this pass; the next sync re-matches.
		s.logger().Warn("caching title match failed", "key", key, "error", err)
	}
	s.clearKeyFailure(ctx, key)
	s.logger().Debug("orphan key recovered by title", "key", key, "media_id", id)
	return id, titleMatched
}

func (s *Syncer) recordError(err error) {
	s.logger().Error("watch sync failed", "error", err)
	_ = store.SetSetting(s.DB, settingError, err.Error())
}

// Configured reports whether both TAUTULLI_URL and TAUTULLI_API_KEY are set.
func Configured(url, key string) bool {
	return strings.TrimSpace(url) != "" && strings.TrimSpace(key) != ""
}
