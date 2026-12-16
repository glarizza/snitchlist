// Package sync pulls users, requests and media metadata from Seerr into SQLite.
package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/glarizza/snitchlist/internal/seerr"
	"github.com/glarizza/snitchlist/internal/store"
)

const (
	settingLastOK      = "last_sync_ok_at"
	settingLastAttempt = "last_sync_attempt_at"
	settingLastCounts  = "last_sync_counts"
	settingLastError   = "last_sync_error"
)

// Syncer copies Seerr state into the local database.
type Syncer struct {
	DB     *sql.DB
	Client *seerr.Client
	Log    *slog.Logger
	// StartDate, when set, skips requests created before it (D18).
	StartDate    time.Time
	HasStartDate bool
	// MetaMaxAge: refetch metadata older than this (default 30 days).
	MetaMaxAge time.Duration
	// MetaThrottle is the minimum delay between metadata API calls.
	// 0 (default) = 200ms (~5/s per design doc §5.1); negative = disabled (tests).
	MetaThrottle time.Duration
}

// Result reports what one sync pass did.
type Result struct {
	Users      int
	Requests   int
	MediaAdded int
	MetaUpd    int
	StartedAt  time.Time
}

func (s *Syncer) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Syncer) metaMaxAge() time.Duration {
	if s.MetaMaxAge > 0 {
		return s.MetaMaxAge
	}
	return 30 * 24 * time.Hour
}

func (s *Syncer) metaThrottle() time.Duration {
	if s.MetaThrottle < 0 {
		return 0
	}
	if s.MetaThrottle == 0 {
		return 200 * time.Millisecond
	}
	return s.MetaThrottle
}

// Backoff for metadata that can never resolve: after metaFailCap consecutive
// failures an id goes quiet — the sync stops fetching and warning about it —
// and probes once every metaProbeEvery in case the id becomes resolvable
// upstream. Probe failures log at debug so quiet ids stay quiet, while a
// successful probe still backfills the title and resets the counter.
const (
	metaFailCap    = 3
	metaProbeEvery = 7 * 24 * time.Hour
)

// RunOnce performs one full sync pass. Data changes are applied in a single
// transaction so a mid-pass failure leaves the previous state intact.
// Metadata fetching happens after the transaction and is best-effort.
func (s *Syncer) RunOnce(ctx context.Context) (Result, error) {
	now := time.Now().UTC()
	res := Result{StartedAt: now}

	if err := store.SetSetting(s.DB, settingLastAttempt, now.Format(time.RFC3339)); err != nil {
		return res, err
	}

	users, err := s.fetchAllUsers(ctx)
	if err != nil {
		s.recordError(err)
		return res, err
	}
	requests, err := s.fetchAllRequests(ctx)
	if err != nil {
		s.recordError(err)
		return res, err
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit

	knownUsers, err := s.applyUsers(ctx, tx, users, now)
	if err != nil {
		s.recordError(err)
		return res, err
	}
	nReq, nMedia, err := s.applyRequests(ctx, tx, requests, knownUsers, now)
	if err != nil {
		s.recordError(err)
		return res, err
	}
	if err := tx.Commit(); err != nil {
		s.recordError(err)
		return res, err
	}

	res.Users = len(users)
	res.Requests = nReq
	res.MediaAdded = nMedia

	counts, _ := json.Marshal(map[string]int{
		"users": res.Users, "requests": res.Requests, "media": nMedia,
	})
	_ = store.SetSetting(s.DB, settingLastOK, now.Format(time.RFC3339))
	_ = store.SetSetting(s.DB, settingLastCounts, string(counts))
	_ = store.SetSetting(s.DB, settingLastError, "")

	res.MetaUpd = s.refreshMetadata(ctx, now)
	return res, nil
}

func (s *Syncer) recordError(err error) {
	s.logger().Error("sync failed", "error", err)
	_ = store.SetSetting(s.DB, settingLastError, err.Error())
}

func (s *Syncer) fetchAllUsers(ctx context.Context) ([]seerr.User, error) {
	var out []seerr.User
	for pageNum := 1; ; pageNum++ {
		p, err := s.Client.ListUsers(ctx, pageNum)
		if err != nil {
			return nil, fmt.Errorf("list users page %d: %w", pageNum, err)
		}
		out = append(out, p.Results...)
		if pageNum >= p.PageInfo.Pages || len(p.Results) == 0 {
			break
		}
	}
	return out, nil
}

func (s *Syncer) fetchAllRequests(ctx context.Context) ([]seerr.Request, error) {
	var out []seerr.Request
	for pageNum := 1; ; pageNum++ {
		p, err := s.Client.ListRequests(ctx, pageNum)
		if err != nil {
			return nil, fmt.Errorf("list requests page %d: %w", pageNum, err)
		}
		out = append(out, p.Results...)
		if pageNum >= p.PageInfo.Pages || len(p.Results) == 0 {
			break
		}
	}
	return out, nil
}

// applyUsers upserts users by Plex identity (plex_id, falling back to
// seerr_id for rows synced before plex ids existed), resets deleted, and
// marks Seerr-managed users nobody saw this pass as deleted. Returns the
// Seerr-id -> local-id map requests need to translate requested_by.
// access_approved and display_name_override are NEVER overwritten here
// (D19/D20).
func (s *Syncer) applyUsers(ctx context.Context, tx *sql.Tx, users []seerr.User, now time.Time) (map[int]int, error) {
	ts := now.Format(time.RFC3339Nano)
	localByID := make(map[int]int, len(users))
	for _, u := range users {
		admin := 0
		if u.IsAdmin() {
			admin = 1
		}
		var localID sql.NullInt64
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM users WHERE plex_id = ? OR seerr_id = ?`, u.PlexID, u.ID).
			Scan(&localID)
		if err == nil {
			_, err = tx.ExecContext(ctx, `
				UPDATE users SET
					display_name = ?,
					avatar_url = ?,
					email = ?,
					is_admin = ?,
					request_count = ?,
					deleted = 0,
					synced_at = ?,
					plex_username = COALESCE(NULLIF(?, ''), plex_username),
					seerr_id = COALESCE(seerr_id, ?),
					plex_id = COALESCE(plex_id, ?)
				WHERE id = ?`,
				u.DisplayName, nullIfEmpty(u.Avatar), nullIfEmpty(u.Email),
				admin, u.RequestCount, ts, u.PlexUsername, u.ID, u.PlexID,
				localID.Int64)
			if err != nil {
				return nil, fmt.Errorf("update user %d: %w", u.ID, err)
			}
			localByID[u.ID] = int(localID.Int64)
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("lookup user %d: %w", u.ID, err)
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO users (plex_id, plex_username, seerr_id, display_name,
				avatar_url, email, is_admin, request_count, deleted, access_approved, synced_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?)`,
			u.PlexID, u.PlexUsername, u.ID, u.DisplayName,
			nullIfEmpty(u.Avatar), nullIfEmpty(u.Email), admin, u.RequestCount, ts)
		if err != nil {
			return nil, fmt.Errorf("insert user %d: %w", u.ID, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, fmt.Errorf("last insert id user %d: %w", u.ID, err)
		}
		localByID[u.ID] = int(id)
	}
	// Users not seen in this pass are marked deleted (design doc §7.4).
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET deleted = 1 WHERE deleted = 0 AND synced_at <> ?`, ts); err != nil {
		return nil, fmt.Errorf("mark missing users deleted: %w", err)
	}
	return localByID, nil
}

// applyRequests upserts media and requests, honoring the DATA_START_DATE
// cutoff, and marks requests not seen in this pass as deleted.
func (s *Syncer) applyRequests(ctx context.Context, tx *sql.Tx, requests []seerr.Request,
	localByID map[int]int, now time.Time) (nReq, nMedia int, err error) {

	ts := now.Format(time.RFC3339Nano)
	skippedCutoff, skippedUnknown := 0, 0
	for _, r := range requests {
		created := r.CreatedAt.Time()
		if s.HasStartDate && created.Before(s.StartDate) {
			skippedCutoff++
			continue
		}
		localID, ok := localByID[r.RequestedBy.ID]
		if !ok {
			s.logger().Warn("request references unknown user; skipping",
				"request", r.ID, "user", r.RequestedBy.ID)
			skippedUnknown++
			continue
		}
		mediaType := r.Media.MediaType
		if mediaType != "movie" && mediaType != "tv" {
			s.logger().Warn("request with unknown media type; skipping",
				"request", r.ID, "type", mediaType)
			continue
		}
		mediaID, added, err := upsertMedia(ctx, tx, r.Media.TMDBID, mediaType)
		if err != nil {
			return nReq, nMedia, fmt.Errorf("upsert media %d/%s: %w", r.Media.TMDBID, mediaType, err)
		}
		nMedia += added
		is4k := 0
		if r.Is4K {
			is4k = 1
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO requests (id, media_id, requested_by, status, is_4k, created_at, deleted, synced_at)
			VALUES (?, ?, ?, ?, ?, ?, 0, ?)
			ON CONFLICT(id) DO UPDATE SET
				media_id = excluded.media_id,
				requested_by = excluded.requested_by,
				status = excluded.status,
				is_4k = excluded.is_4k,
				created_at = excluded.created_at,
				deleted = 0,
				synced_at = excluded.synced_at`,
			r.ID, mediaID, localID, r.Status, is4k,
			created.Format(time.RFC3339), ts)
		if err != nil {
			return nReq, nMedia, fmt.Errorf("upsert request %d: %w", r.ID, err)
		}
		nReq++
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE requests SET deleted = 1 WHERE deleted = 0 AND synced_at <> ?`, ts); err != nil {
		return nReq, nMedia, fmt.Errorf("mark missing requests deleted: %w", err)
	}
	if skippedCutoff > 0 || skippedUnknown > 0 {
		s.logger().Info("request sync skip counts",
			"beforeStartDate", skippedCutoff, "unknownRequester", skippedUnknown)
	}
	return nReq, nMedia, nil
}

func upsertMedia(ctx context.Context, tx *sql.Tx, tmdbID int, mediaType string) (id int64, added int, err error) {
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM media WHERE tmdb_id = ? AND media_type = ?`, tmdbID, mediaType).Scan(&id)
	if err == nil {
		return id, 0, nil
	}
	if err != sql.ErrNoRows {
		return 0, 0, err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO media (tmdb_id, media_type) VALUES (?, ?)`, tmdbID, mediaType)
	if err != nil {
		return 0, 0, err
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, 0, err
	}
	return id, 1, nil
}

// refreshMetadata fetches title/year/poster/genres for media rows that are
// missing metadata or stale, rate-limited. Errors are logged, never fatal.
func (s *Syncer) refreshMetadata(ctx context.Context, now time.Time) int {
	cutoff := now.Add(-s.metaMaxAge()).Format(time.RFC3339)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id, tmdb_id, media_type FROM media
		WHERE meta_synced_at IS NULL OR meta_synced_at = '' OR meta_synced_at < ?
		   OR overview IS NULL OR credits IS NULL`, cutoff)
	if err != nil {
		s.logger().Error("query stale metadata", "error", err)
		return 0
	}
	type row struct {
		id        int64
		tmdbID    int
		mediaType string
	}
	var stale []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.tmdbID, &r.mediaType); err != nil {
			rows.Close()
			s.logger().Error("scan metadata row", "error", err)
			return 0
		}
		stale = append(stale, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.logger().Error("metadata rows", "error", err)
		return 0
	}

	ts := now.Format(time.RFC3339Nano)
	updated := 0
	for i, r := range stale {
		failures, lastFail := s.metaFailures(ctx, r.tmdbID, r.mediaType)
		if failures >= metaFailCap && !probeDue(lastFail, now) {
			s.logger().Debug("metadata fetch skipped; id repeatedly unresolvable",
				"tmdbId", r.tmdbID, "type", r.mediaType, "failures", failures)
			continue
		}
		if i > 0 {
			select {
			case <-ctx.Done():
				return updated
			case <-time.After(s.metaThrottle()):
			}
		}
		title, year, poster, overview, credits, genres, err := s.fetchMeta(ctx, r.tmdbID, r.mediaType)
		if err != nil {
			n := s.recordMetaFailure(ctx, r.tmdbID, r.mediaType, now)
			if n > metaFailCap {
				s.logger().Debug("metadata fetch failed; retries capped, probing weekly",
					"tmdbId", r.tmdbID, "type", r.mediaType, "error", err)
			} else {
				s.logger().Warn("metadata fetch failed; will retry next sync",
					"tmdbId", r.tmdbID, "type", r.mediaType, "error", err)
			}
			continue
		}
		s.clearMetaFailure(ctx, r.tmdbID, r.mediaType)
		// NULL means "not processed"; empty string means "processed, nothing
		// there" — only NULL triggers a refetch, so legitimately-empty fields
		// don't cause an endless refetch loop.
		_, err = s.DB.ExecContext(ctx, `
			UPDATE media SET title = ?, year = ?, poster_path = ?, overview = ?, credits = ?, genres = ?, meta_synced_at = ?
			WHERE id = ?`, title, year, nullIfEmpty(poster), overview, credits, mustJSON(genres), ts, r.id)
		if err != nil {
			s.logger().Error("update metadata", "error", err, "mediaId", r.id)
			continue
		}
		updated++
	}
	if updated > 0 {
		s.logger().Info("metadata refreshed", "count", updated)
	}
	return updated
}

// probeDue reports whether a capped id is eligible for its weekly retry.
// A missing timestamp counts as due: better one extra probe than a title
// that never backfills.
func probeDue(lastFail time.Time, now time.Time) bool {
	return lastFail.IsZero() || now.Sub(lastFail) > metaProbeEvery
}

// metaFailures returns the consecutive-failure count and last-failure time
// recorded for a TMDB id; zero values when nothing has been recorded.
func (s *Syncer) metaFailures(ctx context.Context, tmdbID int, mediaType string) (int, time.Time) {
	var n int
	var last string
	err := s.DB.QueryRowContext(ctx,
		`SELECT failures, COALESCE(last_failure_at, '') FROM media_meta_failures
		  WHERE tmdb_id = ? AND media_type = ?`, tmdbID, mediaType).Scan(&n, &last)
	if err != nil {
		return 0, time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, last)
	return n, t
}

// recordMetaFailure bumps the consecutive-failure count and returns the new
// total. Bookkeeping problems are treated as capped: quieter than hammering.
func (s *Syncer) recordMetaFailure(ctx context.Context, tmdbID int, mediaType string, now time.Time) int {
	ts := now.UTC().Format(time.RFC3339)
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO media_meta_failures (tmdb_id, media_type, failures, last_failure_at)
		VALUES (?, ?, 1, ?)
		ON CONFLICT(tmdb_id, media_type) DO UPDATE SET
		  failures = failures + 1,
		  last_failure_at = excluded.last_failure_at`,
		tmdbID, mediaType, ts)
	if err != nil {
		s.logger().Error("record metadata failure", "error", err, "tmdbId", tmdbID)
		return metaFailCap
	}
	var n int
	err = s.DB.QueryRowContext(ctx,
		`SELECT failures FROM media_meta_failures WHERE tmdb_id = ? AND media_type = ?`,
		tmdbID, mediaType).Scan(&n)
	if err != nil {
		return metaFailCap
	}
	return n
}

// clearMetaFailure forgets the failure history after a successful fetch, so
// a later transient blip starts counting from zero again.
func (s *Syncer) clearMetaFailure(ctx context.Context, tmdbID int, mediaType string) {
	_, err := s.DB.ExecContext(ctx,
		`DELETE FROM media_meta_failures WHERE tmdb_id = ? AND media_type = ?`,
		tmdbID, mediaType)
	if err != nil {
		s.logger().Error("clear metadata failure", "error", err, "tmdbId", tmdbID)
	}
}

// storedCredits is the JSON shape saved in media.credits.
type storedCredits struct {
	Cast     []string `json:"cast,omitempty"`
	Director string   `json:"director,omitempty"`
	Creators []string `json:"creators,omitempty"`
}

func topCastNames(cast []seerr.CreditPerson, n int) []string {
	sorted := make([]seerr.CreditPerson, len(cast))
	copy(sorted, cast)
	for i := 1; i < len(sorted); i++ { // insertion sort by Order
		for j := i; j > 0 && sorted[j].Order < sorted[j-1].Order; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	out := make([]string, 0, n)
	for _, p := range sorted {
		if p.Name == "" {
			continue
		}
		out = append(out, p.Name)
		if len(out) == n {
			break
		}
	}
	return out
}

func (s *Syncer) fetchMeta(ctx context.Context, tmdbID int, mediaType string) (title string, year int, poster string, overview string, credits string, genres []string, err error) {
	if mediaType == "movie" {
		m, err := s.Client.Movie(ctx, tmdbID)
		if err != nil {
			return "", 0, "", "", "", nil, err
		}
		sc := storedCredits{Cast: topCastNames(m.Credits.Cast, 5)}
		for _, p := range m.Credits.Crew {
			if p.Job == "Director" && p.Name != "" {
				sc.Director = p.Name
				break
			}
		}
		cj, _ := json.Marshal(sc)
		return m.Title, yearOf(m.ReleaseDate), m.PosterPath, m.Overview, string(cj), genreNames(m.Genres), nil
	}
	v, err := s.Client.TV(ctx, tmdbID)
	if err != nil {
		return "", 0, "", "", "", nil, err
	}
	sc := storedCredits{Cast: topCastNames(v.Credits.Cast, 5)}
	for _, c := range v.CreatedBy {
		if c.Name != "" {
			sc.Creators = append(sc.Creators, c.Name)
		}
	}
	cj, _ := json.Marshal(sc)
	return v.Name, yearOf(v.FirstAirDate), v.PosterPath, v.Overview, string(cj), genreNames(v.Genres), nil
}

func yearOf(date string) int {
	if len(date) >= 4 {
		y := 0
		for _, ch := range date[:4] {
			if ch < '0' || ch > '9' {
				return 0
			}
			y = y*10 + int(ch-'0')
		}
		return y
	}
	return 0
}

func genreNames(gs []seerr.Genre) []string {
	out := make([]string, 0, len(gs))
	for _, g := range gs {
		out = append(out, g.Name)
	}
	return out
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func mustJSON(v []string) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}
