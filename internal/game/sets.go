package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand"
	"strings"
	"time"
)

// SetSize is how many rounds a challenge set contains (M5, owner revision).
const SetSize = 10

// ErrSetComplete is returned by NextRound when a player has played every
// item in their set.
var ErrSetComplete = errors.New("challenge set complete")

// ErrBadMode rejects unknown challenge modes at the application layer
// (the DB no longer carries a CHECK after migration 0011).
var ErrBadMode = errors.New("unknown challenge mode")

// Sets manages challenge sets: shared sets (daily, popular, seasonal —
// identical items for every player) with per-player progress.
//
// Classic mode does NOT use sets: it stays the uncapped, one-round-at-a-time
// flow (owner, 2026-12-12: modes over a daily cap).
type Sets struct {
	DB   *sql.DB
	Game *Game
	// Loc names the timezone used for "today" (daily) and season windows.
	// Defaults to UTC.
	Loc *time.Location
	Now func() time.Time
}

// SetStatus describes a player's position in a set.
type SetStatus struct {
	ID       int
	Mode     string
	Label    string
	NextIdx  int
	Size     int
	Complete bool
}

func (s *Sets) loc() *time.Location {
	if s.Loc != nil {
		return s.Loc
	}
	return time.UTC
}

func (s *Sets) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

// validChallengeMode reports whether mode is one of the set-based modes.
func validChallengeMode(mode string) bool {
	switch mode {
	case "daily", "popular_movie", "popular_tv", "popular_all", "seasonal":
		return true
	}
	return false
}

// SeedKeyFor builds the canonical seed key for a mode given "now".
// daily and popular modes rotate daily; seasonal keys are season labels.
func (s *Sets) SeedKeyFor(mode string) (string, error) {
	switch mode {
	case "daily", "popular_movie", "popular_tv", "popular_all":
		return mode + ":" + s.now().In(s.loc()).Format("2006-01-02"), nil
	case "seasonal":
		return "", ErrBadMode // caller supplies the season label
	default:
		return "", ErrBadMode
	}
}

// StartSet gets (or creates) the player's set for a challenge mode and
// reports their progress. Shared modes hand every player the same items.
func (s *Sets) StartSet(ctx context.Context, playerID int, mode, seedKey string) (SetStatus, error) {
	var st SetStatus
	if !validChallengeMode(mode) {
		return st, ErrBadMode
	}
	if mode == "seasonal" {
		if _, err := ParseSeason(seedKey); err != nil {
			return st, err
		}
	}
	setID, err := s.getOrCreateSet(ctx, mode, seedKey)
	if err != nil {
		return st, err
	}
	if _, err := s.DB.ExecContext(ctx, `
		INSERT OR IGNORE INTO challenge_progress (set_id, player_id) VALUES (?, ?)`,
		setID, playerID); err != nil {
		return st, err
	}
	var size int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM challenge_set_items WHERE set_id = ?`, setID).Scan(&size); err != nil {
		return st, err
	}
	var nextIdx, completed int
	if err := s.DB.QueryRowContext(ctx, `
		SELECT next_idx, completed FROM challenge_progress WHERE set_id = ? AND player_id = ?`,
		setID, playerID).Scan(&nextIdx, &completed); err != nil {
		return st, err
	}
	return SetStatus{
		ID: setID, Mode: mode, Label: seasonLabel(mode, seedKey),
		NextIdx: nextIdx, Size: size, Complete: completed == 1 || nextIdx >= size,
	}, nil
}

func seasonLabel(mode, seedKey string) string {
	switch mode {
	case "daily":
		return "Daily Challenge"
	case "popular_movie":
		return "Most Popular Movies"
	case "popular_tv":
		return "Most Popular TV & Seasons"
	case "popular_all":
		return "Most Popular Everything"
	case "seasonal":
		if _, err := ParseSeason(seedKey); err == nil {
			return seedKey + " Challenge"
		}
	}
	return mode
}

// getOrCreateSet returns the shared set id for (mode, seedKey), creating it
// (with a deterministic, seeded item selection) when absent.
func (s *Sets) getOrCreateSet(ctx context.Context, mode, seedKey string) (int, error) {
	var id int
	err := s.DB.QueryRowContext(ctx, `
		SELECT id FROM challenge_sets WHERE mode = ? AND seed_key = ? AND owner_id IS NULL`,
		mode, seedKey).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck

	// Another request may have created it between our SELECT and INSERT.
	var existing int
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM challenge_sets WHERE mode = ? AND seed_key = ? AND owner_id IS NULL`,
		mode, seedKey).Scan(&existing)
	if err == nil {
		if commitErr := tx.Commit(); commitErr != nil {
			return 0, commitErr
		}
		return existing, nil
	}

	var windowStart, windowEnd any
	if mode == "seasonal" {
		season, perr := ParseSeason(seedKey)
		if perr != nil {
			return 0, perr
		}
		windowStart = season.Start.UTC().Format(time.RFC3339)
		windowEnd = season.End.UTC().Format(time.RFC3339)
	}
	ts := s.now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `
		INSERT INTO challenge_sets (mode, seed_key, window_start, window_end, created_at)
		VALUES (?, ?, ?, ?, ?)`, mode, seedKey, windowStart, windowEnd, ts)
	if err != nil {
		return 0, err
	}
	setID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	mediaIDs, err := selectSetItems(ctx, tx, mode, seedKey)
	if err != nil {
		return 0, err
	}
	for i, mediaID := range mediaIDs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO challenge_set_items (set_id, idx, media_id) VALUES (?, ?, ?)`,
			setID, i, mediaID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(setID), nil
}

// selectSetItems picks the set's media ids for a mode. Shared sets are
// seeded from the seed key so every player (and every restart) gets the
// same list. Items are topped up from the general eligible pool when a
// mode's filter yields fewer than SetSize titles.
func selectSetItems(ctx context.Context, tx *sql.Tx, mode, seedKey string) ([]int, error) {
	rng := rand.New(rand.NewSource(int64(fnvHash(seedKey))))
	var query string
	var args []any
	switch mode {
	case "daily":
		query = `SELECT em.media_id FROM eligible_media em ORDER BY em.media_id`
	case "popular_movie":
		query = popularQuery(`em.media_type = 'movie'`)
		args = []any{SetSize}
	case "popular_tv":
		query = popularQuery(`em.media_type = 'tv'`)
		args = []any{SetSize}
	case "popular_all":
		query = popularQuery(`1 = 1`)
		args = []any{SetSize}
	case "seasonal":
		season, err := ParseSeason(seedKey)
		if err != nil {
			return nil, err
		}
		query = `
			SELECT em.media_id FROM eligible_media em
			JOIN watch_stats ws ON ws.media_id = em.media_id
			WHERE ws.last_watched_at IS NOT NULL
			  AND ws.last_watched_at >= ? AND ws.last_watched_at < ?
			ORDER BY ws.distinct_viewers DESC, ws.views DESC, em.title
			LIMIT ?`
		args = []any{season.Start.UTC().Format(time.RFC3339), season.End.UTC().Format(time.RFC3339), SetSize}
	default:
		return nil, ErrBadMode
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var picked []int
	seen := map[int]bool{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		picked = append(picked, id)
		seen[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(picked) >= SetSize {
		return picked[:SetSize], nil
	}
	if mode == "seasonal" {
		// Seasonal sets are strictly the window's titles — a short set
		// beats padding with unwatched filler (the point IS the season).
		return picked, nil
	}
	// Top up from the remaining eligible pool, seeded-shuffled.
	rows, err = tx.QueryContext(ctx, `SELECT em.media_id FROM eligible_media em ORDER BY em.media_id`)
	if err != nil {
		return nil, err
	}
	var pool []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		if !seen[id] {
			pool = append(pool, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rng.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	for _, id := range pool {
		if len(picked) >= SetSize {
			break
		}
		picked = append(picked, id)
	}
	return picked, nil
}

func popularQuery(typeFilter string) string {
	return `
		SELECT em.media_id FROM eligible_media em
		JOIN watch_stats ws ON ws.media_id = em.media_id
		WHERE ` + typeFilter + ` AND ws.views > 0
		ORDER BY ws.distinct_viewers DESC, ws.views DESC, em.title
		LIMIT ?`
}

// fnvHash is the deterministic set-seed hash.
func fnvHash(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}

// SetProgress returns the player's progress in a set (for UI headers).
func (s *Sets) SetProgress(ctx context.Context, setID, playerID int) (SetStatus, error) {
	var st SetStatus
	st.ID = setID
	var size int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM challenge_set_items WHERE set_id = ?`, setID).Scan(&size); err != nil {
		return st, err
	}
	st.Size = size
	var nextIdx, completed int
	err := s.DB.QueryRowContext(ctx, `
		SELECT next_idx, completed FROM challenge_progress WHERE set_id = ? AND player_id = ?`,
		setID, playerID).Scan(&nextIdx, &completed)
	if errors.Is(err, sql.ErrNoRows) {
		st.Complete = size == 0
		return st, nil
	}
	if err != nil {
		return st, err
	}
	var mode, seedKey string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT mode, seed_key FROM challenge_sets WHERE id = ?`, setID).Scan(&mode, &seedKey); err != nil {
		return st, err
	}
	st.Mode = mode
	st.Label = seasonLabel(mode, seedKey)
	st.NextIdx = nextIdx
	st.Complete = completed == 1 || nextIdx >= size
	return st, nil
}

// NextRound builds the player's next round in a set. The progress pointer
// only advances when the current slot's round is ANSWERED (or the item is
// skipped because it became ineligible) — calling NextRound repeatedly
// never skips an unanswered item. Items that became ineligible since the
// set was created (requester opted out, title hidden) are skipped.
func (s *Sets) NextRound(ctx context.Context, playerID, setID int) (Round, error) {
	st, err := s.SetProgress(ctx, setID, playerID)
	if err != nil {
		return Round{}, err
	}
	if st.Complete {
		return Round{}, ErrSetComplete
	}
	idx := st.NextIdx
	for {
		var mediaID int
		err := s.DB.QueryRowContext(ctx, `
			SELECT media_id FROM challenge_set_items WHERE set_id = ? AND idx = ?`,
			setID, idx).Scan(&mediaID)
		if errors.Is(err, sql.ErrNoRows) {
			if _, uerr := s.DB.ExecContext(ctx, `UPDATE challenge_progress SET completed = 1
				WHERE set_id = ? AND player_id = ?`, setID, playerID); uerr != nil {
				return Round{}, uerr
			}
			return Round{}, ErrSetComplete
		}
		if err != nil {
			return Round{}, err
		}

		// A round already exists for this slot?
		existing, answered, err := s.roundForSetSlot(ctx, playerID, setID, idx)
		if err != nil {
			return Round{}, err
		}
		if answered {
			if err := s.advance(ctx, setID, playerID, idx+1, st.Size); err != nil {
				return Round{}, err
			}
			idx++
			continue
		}
		if existing != nil {
			return *existing, nil // finish what you started
		}

		// Build the round for this slot (pointer does NOT advance yet).
		round, err := s.buildSetRound(ctx, playerID, setID, idx, mediaID)
		if err == nil {
			return round, nil
		}
		if errors.Is(err, errIneligible) || errors.Is(err, ErrTooFewOptions) {
			if err := s.advance(ctx, setID, playerID, idx+1, st.Size); err != nil {
				return Round{}, err
			}
			idx++
			continue
		}
		return Round{}, err
	}
}

// advance moves the progress pointer; reaching the end marks the set
// complete.
func (s *Sets) advance(ctx context.Context, setID, playerID, nextIdx, size int) error {
	completed := 0
	if nextIdx >= size {
		completed = 1
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE challenge_progress SET next_idx = ?, completed = ?
		WHERE set_id = ? AND player_id = ?`, nextIdx, completed, setID, playerID)
	return err
}

// errIneligible marks a set item that is no longer playable.
var errIneligible = errors.New("item no longer eligible")

// buildSetRound creates the round for one set slot with mode metadata.
func (s *Sets) buildSetRound(ctx context.Context, playerID, setID, idx, mediaID int) (Round, error) {
	var c candidate
	err := s.Game.DB.QueryRowContext(ctx, `
		SELECT em.media_id, em.title, COALESCE(em.year,0), em.media_type,
		       COALESCE(em.poster_path,''), em.answer_user_id, em.first_requested_at
		FROM eligible_media em WHERE em.media_id = ?`, mediaID).
		Scan(&c.mediaID, &c.title, &c.year, &c.mediaType, &c.poster, &c.answerUserID, &c.firstRequested)
	if errors.Is(err, sql.ErrNoRows) {
		return Round{}, errIneligible
	}
	if err != nil {
		return Round{}, err
	}
	var mode, seedKey string
	if err := s.Game.DB.QueryRowContext(ctx,
		`SELECT mode, seed_key FROM challenge_sets WHERE id = ?`, setID).Scan(&mode, &seedKey); err != nil {
		return Round{}, err
	}
	dailyDate := ""
	if mode == "daily" {
		dailyDate = strings.TrimPrefix(seedKey, "daily:")
	}
	return s.Game.buildRound(ctx, playerID, c, roundMeta{
		mode: mode, dailyDate: dailyDate, setID: setID, setIdx: idx,
	})
}

// roundForSetSlot returns the existing round for a set slot, if any, and
// whether it has been answered.
func (s *Sets) roundForSetSlot(ctx context.Context, playerID, setID, idx int) (*Round, bool, error) {
	var id int
	var answeredAt sql.NullString
	err := s.DB.QueryRowContext(ctx, `
		SELECT id, answered_at FROM rounds WHERE set_id = ? AND player_id = ? AND set_idx = ?
		ORDER BY id DESC LIMIT 1`, setID, playerID, idx).Scan(&id, &answeredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !answeredAt.Valid {
		r, err := s.Game.RoundFromRow(ctx, id)
		if err != nil {
			return nil, false, err
		}
		return r, false, nil
	}
	return nil, true, nil
}

// SetSummary reports a player's score in a completed set.
func (s *Sets) SetSummary(ctx context.Context, playerID, setID int) (played, correct, points int, err error) {
	err = s.DB.QueryRowContext(ctx, `
		SELECT count(*),
		       COALESCE(sum(CASE WHEN correct = 1 THEN 1 ELSE 0 END), 0),
		       COALESCE(sum(points), 0)
		FROM rounds WHERE set_id = ? AND player_id = ? AND answered_at IS NOT NULL`,
		setID, playerID).Scan(&played, &correct, &points)
	return
}

// SetStandings ranks players by points in a shared set (daily and other
// shared modes are comparable because everyone plays the same items).
type SetStanding struct {
	UserID  int
	Name    string
	Played  int
	Correct int
	Points  int
}

func (s *Sets) SetStandings(ctx context.Context, setID int) ([]SetStanding, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT r.player_id, COALESCE(NULLIF(u.display_name_override,''), u.display_name),
		       count(*),
		       COALESCE(sum(CASE WHEN r.correct = 1 THEN 1 ELSE 0 END), 0),
		       COALESCE(sum(r.points), 0)
		FROM rounds r JOIN users u ON u.id = r.player_id
		WHERE r.set_id = ? AND r.answered_at IS NOT NULL AND u.hide_from_leaderboards = 0
		GROUP BY r.player_id
		ORDER BY points DESC, correct DESC, r.player_id`, setID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SetStanding
	for rows.Next() {
		var st SetStanding
		if err := rows.Scan(&st.UserID, &st.Name, &st.Played, &st.Correct, &st.Points); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// MarshalSetStatus is a small helper for templates/tests.
func MarshalSetStatus(st SetStatus) string {
	b, _ := json.Marshal(st)
	return fmt.Sprintf("%s", b)
}
