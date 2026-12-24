// Package game implements the watch question engine
// (ai-specs/20261212-snitchlist-watch-game.md, implemented per
// 20261212-watch-engine-plan.md). Question structures are chosen per round
// by what the watch data makes interesting; answers are SETS of option ids
// ("any listed id scores"). The correct answers never leave server-side
// state until a guess is submitted (D13).
package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Question types. Main questions and bonus questions share one table;
const (
	QWhoWatched    = "who_watched"
	QWhoDidntWatch = "who_didnt_watch"
	QWhichWatched  = "which_watched"
	QWhoRequested  = "who_requested"
	QWatchCount    = "watch_count"
	QWhatRequested = "what_requested"
	QHeadToHead    = "head_to_head"

	// KindNumeric: integer options (the count bonus). Synthetic ids keep
	// them disjoint from media/user rowids: 1000000 + value.
	KindNumeric = "numeric"

	// numericIDOffset keeps synthetic numeric option ids far above any
	// real rowid (the world is hundreds of rows; six digits is plenty).
	numericIDOffset = 1000000

	// matchupWindowMin/Max: fairness window for head_to_head pairs.
	matchupWindowMin = 1
	matchupWindowMax = 2

	// deliberately easier than main questions.
	// minInversionViewers is how many distinct active viewers a title needs
	// before the "who DIDN'T watch" inversion is fair to offer. Tunable.
	minInversionViewers = 5
)

// Option kinds.
const (
	KindUser  = "user"
	KindMedia = "media"
)

// Sentinel errors.
var (
	ErrNoRounds       = errors.New("no eligible rounds")
	ErrAlreadyGuessed = errors.New("round already guessed")
	ErrRoundNotFound  = errors.New("round not found")
	ErrInvalidGuess   = errors.New("invalid guess")
	ErrHintUsed       = errors.New("hint already used")
	ErrNoFingerprint  = errors.New("no fingerprint available")
	ErrTooFewOptions  = errors.New("not enough options available")
)

// Option is one tappable choice: a player or a title.
type Option struct {
	ID          int    `json:"id"`
	Kind        string `json:"kind"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	PosterPath  string `json:"poster_path,omitempty"`
	Year        int    `json:"year,omitempty"`
	MediaType   string `json:"media_type,omitempty"`
}

// Question is a server-side round. AnswerIDs must never be serialized to a
// client before the guess is finalized (D13).
type Question struct {
	ID          int
	Type        string
	MediaID     int
	UserID      int
	Options     []Option
	AnswerIDs   []int
	MaxAttempts int
}

// Fingerprint is the "this person also watched…" hint payload.
type Fingerprint struct {
	Title      string
	Year       int
	PosterPath string
}

// Reveal is shown after the final guess.
type Reveal struct {
	Correct     bool
	AnswerNames []string
	Points      int
	Streak      int
	TotalPoints int
	// Media card (kept visible post-guess; no D13 concern).
	HasMedia   bool
	Title      string
	Year       int
	MediaType  string
	PosterPath string
	WatchedBy  int
	// MatchupCounts (head_to_head only): "7 vs. 5" style, printed after the
	// guess so the fact the question was about is learned, not stolen.
	MatchupCounts string
	// Picked (head_to_head, wrong guess only): the title the player chose.
	// Playtest 2026-12-14: on a miss the pick vanished entirely and players
	// could not remember what they chose; the reveal now names it.
	Picked string
}

// GuessResult is what one guess submission produces. A non-final result is
// a wrong guess with attempts remaining: the answer is NOT revealed.
type GuessResult struct {
	Final        bool
	Reveal       Reveal
	Remaining    []Option
	AttemptsLeft int
}

// Game runs the question engine against the SQLite store.
type Game struct {
	DB   *sql.DB
	Rand *rand.Rand
	Now  func() time.Time
	// Options is the option count for MAIN questions (answer + decoys).
	// Zero means the default of 6. Bonus questions always use 4.
	Options int
	// GuessesPerRound is how many attempts a player gets before the answer
	// is revealed. Zero means the default of 2 (watch-game spec §5).
	GuessesPerRound int
	// RoundQuestions is the number of MAIN questions per match; zero means
	// the default of 5 (match-recap spec). Bonus rounds never count.
	RoundQuestions int
}

func (g *Game) maxGuesses() int {
	if g.GuessesPerRound >= 1 {
		return g.GuessesPerRound
	}
	return 2
}

// optionsFor resolves a type's option count against the env knob.
func (g *Game) optionsFor(qt string) int { return OptionsFor(qt, g.optionCount()) }

func (g *Game) optionCount() int {
	if g.Options >= 4 {
		return g.Options
	}
	return 6
}

func (g *Game) rand() *rand.Rand {
	if g.Rand != nil {
		return g.Rand
	}
	return rand.New(rand.NewSource(time.Now().UnixNano()))
}

func (g *Game) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now().UTC()
}

// optionKind is the id space a question type's options live in.
func optionKind(qt string) string {
	switch qt {
	case QWhichWatched, QHeadToHead, QWhatRequested:
		return KindMedia // title-namespace questions
	case QWatchCount:
		return KindNumeric
	}
	return KindUser
}

// countBucketWeights (approved 20261214): the count bonus draws its
// ANSWER bucket first, so the question's shape is designed rather than
// inherited from a catalog that is ~48% zero-watchers. Zero-watcher titles are the garnish, not the meal.
// not the meal; 3+ is the most common bucket by design. Pairs: bucket, weight.
var countBucketWeights = []int{0, 20, 1, 25, 2, 25, 3, 30}

// countBucket folds a watcher count into a weight-table bucket (3+ => 3).
func countBucket(n int) int {
	if n > 3 {
		return 3
	}
	return n
}

// roundSubjectExclusionTyped excludes a title the SAME question type has
// already presented as its subject in this player's current round.
// Uniqueness is per (question_type, namevar) — design decision 20261221: a
// title asked about by one type stays eligible for the others, so "who
// requested The Batman" no longer blocks "how many watched The Batman" or a
// head_to_head featuring it. Only a repeat of the SAME type's subject is
// blocked here; head_to_head's pair identity carries its own namevar (see
// buildHeadToHead). The type is bound as a query argument; the media column
// is m.id (every caller joins media as m).
const roundSubjectExclusionTyped = `AND NOT EXISTS (
	SELECT 1 FROM questions q2
	WHERE q2.player_id = ? AND q2.round_id = ?
	  AND q2.question_type = ?
	  AND q2.media_id = m.id)`

// presentedMedia returns the media ids this player has already seen in any
// question — as a subject (media_id) or as an option/answer of a title
// question. Repeat-avoidance: the same titles coming back over and over is
// what makes a game feel tired (playtest, 2026-12-13).
func (g *Game) presentedMedia(ctx context.Context, playerID int) (map[int]bool, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT DISTINCT mid FROM (
			SELECT media_id AS mid FROM questions
			WHERE player_id = ? AND media_id IS NOT NULL
			UNION ALL
			SELECT je.value FROM questions r, json_each(r.options) je
			WHERE r.player_id = ? AND r.question_type IN ('which_watched','bonus_other_title','what_requested')
			UNION ALL
			SELECT ja.value FROM questions r, json_each(r.answer_ids) ja
			WHERE r.player_id = ? AND r.question_type IN ('which_watched','bonus_other_title','what_requested')
		)`, playerID, playerID, playerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err == nil {
			out[id] = true
		}
	}
	return out, rows.Err()
}

// presentedSubquery is the NOT-seen-before predicate, inlined into selection
// queries (correlated on m.id / the featured title).
const presentedSubquery = `EXISTS (
	SELECT 1 FROM questions r2
	WHERE r2.player_id = ?
	  AND (r2.media_id = m.id
	       OR (r2.question_type IN ('which_watched','bonus_other_title','what_requested')
	           AND (EXISTS (SELECT 1 FROM json_each(r2.options) je WHERE je.value = m.id)
	                OR EXISTS (SELECT 1 FROM json_each(r2.answer_ids) ja WHERE ja.value = m.id)))))`

// anchorInt unwraps a nullable user id (0 = unknown).
func anchorInt(id sql.NullInt64) int {
	if id.Valid {
		return int(id.Int64)
	}
	return 0
}

// ---------------------------------------------------------------- pool ----

// activeUsers returns ids of users who can appear as options or answers:
// not deleted, not opted out. access_approved is the LOGIN parking gate
// (M6, default off) and must NOT shrink the guessable pool — an unapproved
// user appearing as a decoy carries the same visibility as any synced user
// (live incident, 2026-12-12).
func (g *Game) activeUsers(ctx context.Context) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx,
		`SELECT id FROM users WHERE deleted = 0 AND opted_out = 0
		 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// watchersOf returns the active users who watched a title (any season).
func (g *Game) watchersOf(ctx context.Context, mediaID int) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT DISTINCT uw.user_id FROM user_watched uw
		JOIN users u ON u.id = uw.user_id
		WHERE uw.media_id = ? AND uw.watched = 1
		  AND u.deleted = 0 AND u.opted_out = 0
		ORDER BY u.id`, mediaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// titlesWatchedBy returns media ids an active user has facts for.
func (g *Game) titlesWatchedBy(ctx context.Context, userID int) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT DISTINCT uw.media_id FROM user_watched uw
		JOIN users u ON u.id = uw.user_id
		JOIN media m ON m.id = uw.media_id AND m.meta_synced_at IS NOT NULL
		WHERE uw.user_id = ? AND uw.watched = 1
		  AND u.deleted = 0 AND u.opted_out = 0
		ORDER BY uw.media_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// titlesRequestedBy returns media ids the user live-requested, request
// grain (the request analogue of titlesWatchedBy).
func (g *Game) titlesRequestedBy(ctx context.Context, userID int) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT DISTINCT r.media_id FROM requests r
		JOIN users u ON u.id = r.requested_by
		JOIN media m ON m.id = r.media_id AND m.meta_synced_at IS NOT NULL
		WHERE r.requested_by = ? AND r.deleted = 0 AND r.status <> 3
		  AND u.deleted = 0 AND u.opted_out = 0
		ORDER BY r.media_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// unrequestedTitlesBy returns random titles the user has NOT requested,
// fresh-first (the request analogue of unwatchedTitlesBy) for bonus decoys.
func (g *Game) unrequestedTitlesBy(ctx context.Context, userID int, limit int,
	presented map[int]bool) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT m.id FROM media m
		WHERE m.meta_synced_at IS NOT NULL
		  AND m.id NOT IN (SELECT media_id FROM requests
		                   WHERE requested_by = ? AND deleted = 0 AND status <> 3)
		ORDER BY RANDOM() LIMIT ?`, userID, limit*3)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fresh, seen []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if presented[id] {
			seen = append(seen, id)
		} else {
			fresh = append(fresh, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := fresh
	for _, id := range seen {
		if len(out) >= limit {
			break
		}
		out = append(out, id)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// eligibleTitles returns media ids with at least one active watcher,
// unseen-by-this-player first, random within each group.
func (g *Game) eligibleTitles(ctx context.Context, playerID, roundID int, qt string) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT m.id FROM media m
		WHERE m.meta_synced_at IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM user_watched uw JOIN users u ON u.id = uw.user_id
			WHERE uw.media_id = m.id AND uw.watched = 1
			  AND u.deleted = 0 AND u.opted_out = 0)
`+roundSubjectExclusionTyped+`
		ORDER BY (`+presentedSubquery+`) ASC, RANDOM()`,
		playerID, roundID, qt, playerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// unwatchedTitlesBy returns media ids a user has NO fact for (decoys).
// unwatchedTitlesBy returns random titles the user has NOT watched,
// preferring ones this player has not been shown before (fresh first;
// presented ones only fill in when fresh runs out).
func (g *Game) unwatchedTitlesBy(ctx context.Context, userID int, limit int,
	presented map[int]bool) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT m.id FROM media m
		WHERE m.meta_synced_at IS NOT NULL
		  AND m.id NOT IN (SELECT media_id FROM user_watched WHERE user_id = ?)
		ORDER BY RANDOM() LIMIT ?`, userID, limit*3)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fresh, seen []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if presented[id] {
			seen = append(seen, id)
		} else {
			fresh = append(fresh, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := fresh
	for _, id := range seen {
		if len(out) >= limit {
			break
		}
		out = append(out, id)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ---------------------------------------------------------------- selection ----

// structureAvailable reports whether a main question type can fire on the
// current pool.
// AnyTypeAvailable reports whether at least one of the given question types
// currently has dealable material. This is the CG9 Custom-Game start guard
// (spec 20261218-custom-game): a custom match is never begun when none of
// the chosen types could be dealt.
func (g *Game) AnyTypeAvailable(ctx context.Context, types []string) bool {
	for _, qt := range types {
		if g.structureAvailable(ctx, qt) {
			return true
		}
	}
	return false
}

func (g *Game) structureAvailable(ctx context.Context, qt string) bool {
	switch qt {
	case QWhoWatched:
		var n int
		_ = g.DB.QueryRowContext(ctx, `
			SELECT count(*) FROM media m
			WHERE m.meta_synced_at IS NOT NULL
			  AND EXISTS (SELECT 1 FROM user_watched uw JOIN users u ON u.id = uw.user_id
			              WHERE uw.media_id = m.id AND uw.watched = 1
			                AND u.deleted = 0 AND u.opted_out = 0)`).Scan(&n)
		return n > 0
	case QWhichWatched:
		var n int
		_ = g.DB.QueryRowContext(ctx, `
			SELECT count(*) FROM (
				SELECT uw.user_id FROM user_watched uw
				JOIN users u ON u.id = uw.user_id
				WHERE uw.watched = 1 AND u.deleted = 0 AND u.opted_out = 0
				GROUP BY uw.user_id HAVING count(DISTINCT uw.media_id) >= 2)`).Scan(&n)
		return n > 0
	case QWhoDidntWatch:
		var n int
		_ = g.DB.QueryRowContext(ctx, fmt.Sprintf(`
			SELECT count(*) FROM (
				SELECT uw.media_id FROM user_watched uw
				JOIN users u ON u.id = uw.user_id
				WHERE uw.watched = 1 AND u.deleted = 0 AND u.opted_out = 0
				GROUP BY uw.media_id HAVING count(DISTINCT uw.user_id) >= %d)`,
			minInversionViewers)).Scan(&n)
		return n > 0
	case QWhoRequested:
		var n int
		_ = g.DB.QueryRowContext(ctx, `
			SELECT count(*) FROM media m
			WHERE m.meta_synced_at IS NOT NULL
			  AND EXISTS (SELECT 1 FROM requests r JOIN users u ON u.id = r.requested_by
			              WHERE r.media_id = m.id AND r.deleted = 0 AND r.status <> 3
			                AND u.deleted = 0 AND u.opted_out = 0)`).Scan(&n)
		return n > 0
	case QHeadToHead:
		// at least one pair inside the fairness window
		counts := g.watcherCounts(ctx)
		ids := g.titledMedia(ctx)
		for i, a := range ids {
			ca := counts[a]
			for _, b := range ids[i+1:] {
				d := ca - counts[b]
				if d < 0 {
					d = -d
				}
				if d >= matchupWindowMin && d <= matchupWindowMax {
					return true
				}
			}
		}
		return false
	case QWhatRequested:
		// an active requester with at least one live request
		var n int
		_ = g.DB.QueryRowContext(ctx, `
			SELECT count(*) FROM requests r
			JOIN users u ON u.id = r.requested_by
			WHERE r.deleted = 0 AND r.status <> 3
			  AND u.deleted = 0 AND u.opted_out = 0`).Scan(&n)
		return n > 0
	case QWatchCount:
		// a titled title with at least one watcher (the builder's pool)
		counts := g.watcherCounts(ctx)
		for id, n := range counts {
			if n == 0 {
				continue
			}
			var title string
			if err := g.DB.QueryRowContext(ctx,
				`SELECT COALESCE(title,'') FROM media WHERE id = ?`, id).Scan(&title); err == nil && title != "" {
				return true
			}
		}
		return false
	}
	return false
}

// NewQuestion serves the player's next main question: an unanswered
// in-progress round is re-served as-is (idempotent); otherwise the
// least-recently-used eligible structure fires.
func (g *Game) NewQuestion(ctx context.Context, playerID int) (Question, error) {
	// Re-show this player's pending question (infinite scroll) — but never one
	// whose match has already ended: a question left unanswered in a
	// superseded match must not shadow dealing into the new open match
	// (2026-12-21 bug). Questions with no match (legacy/test rows) stay
	// eligible, as does a pending question in the still-open match.
	var existingID int
	err := g.DB.QueryRowContext(ctx, `
		SELECT q.id FROM questions q
		LEFT JOIN rounds r ON q.round_id = r.id
		WHERE q.player_id = ? AND q.answered_at IS NULL AND r.ended_at IS NULL
		ORDER BY q.id LIMIT 1`, playerID).Scan(&existingID)
	if err == nil {
		return g.loadQuestion(ctx, existingID, playerID)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Question{}, err
	}

	// Rounds give the infinite scroll a beginning and an end: no open
	// match means the latest one finished — the web layer renders the
	// recap. (StartRound is called by the web layer before dealing.)
	roundID, ok, err := g.openRoundID(ctx, playerID)
	if err != nil {
		return Question{}, err
	}
	if !ok {
		return Question{}, ErrRoundComplete
	}

	// Custom Game (spec 20261218-custom-game, CG2): the match carries its own
	// config. Deal only from the chosen types, with no rare gate — explicit
	// selection replaces the probability curation. Classic falls through.
	var mode string
	var customTypes sql.NullString
	if err := g.DB.QueryRowContext(ctx,
		`SELECT mode, custom_types FROM rounds WHERE id = ?`, roundID).
		Scan(&mode, &customTypes); err != nil {
		return Question{}, err
	}
	if mode == "custom" {
		return g.dealCustom(ctx, playerID, roundID, customTypes.String)
	}

	watchAvailable, rareAvailable := []string{}, []string{}
	counts := map[string]int{}
	rows, err := g.DB.QueryContext(ctx, `
		SELECT question_type, count(*) FROM questions
		WHERE player_id = ? AND answered_at IS NOT NULL
		GROUP BY question_type`, playerID)
	if err != nil {
		return Question{}, err
	}
	for rows.Next() {
		var qt string
		var n int
		if err := rows.Scan(&qt, &n); err == nil {
			counts[qt] = n
		}
	}
	rows.Close()
	for _, qt := range WatchTypes() {
		if g.structureAvailable(ctx, qt) {
			watchAvailable = append(watchAvailable, qt)
		}
	}
	for _, qt := range RareTypes() {
		if g.structureAvailable(ctx, qt) {
			rareAvailable = append(rareAvailable, qt)
		}
	}
	if len(watchAvailable) == 0 && len(rareAvailable) == 0 {
		return Question{}, ErrNoRounds
	}
	// Least-used first, random tie-break: the mix weighting of design
	// policy 20261214, kept intact across the uniform-type pivot.
	order := func(types []string) []string {
		g.rand().Shuffle(len(types), func(i, j int) {
			types[i], types[j] = types[j], types[i]
		})
		sort.SliceStable(types, func(i, j int) bool {
			return counts[types[i]] < counts[types[j]]
		})
		return types
	}
	// Rare question types get their own slot roughly one deal in N — a
	// probability, not a count (design policy 20261214). When watch
	// material exists at all, Rare waits for the gate; when it does not,
	// Rare fills the slot rather than the match stalling.
	primary, secondary := order(watchAvailable), order(rareAvailable)
	if len(watchAvailable) == 0 || g.rand().Intn(requestedMainEvery) != 0 {
		primary, secondary = order(watchAvailable), order(rareAvailable)
	} else {
		primary, secondary = order(rareAvailable), order(watchAvailable)
	}
	// Builder-failure fallback: a type that runs dry for this player right
	// now (freshness exhausted, too few options) yields to the next type
	// instead of failing the deal — the honest "if we need them" path.
	for _, pass := range [][]string{primary, secondary} {
		for _, qt := range pass {
			q, err := g.buildQuestion(ctx, qt, playerID, roundID)
			if err == nil {
				return q, nil
			}
			if !errors.Is(err, ErrNoRounds) && !errors.Is(err, ErrTooFewOptions) {
				return Question{}, err
			}
		}
	}
	return Question{}, ErrNoRounds
}

// dealCustom serves the next question of a Custom-Game match: drawn ONLY
// from the match's chosen types (spec 20261218-custom-game, CG2), with NO
// rare gate. Each chosen type is equally likely per deal (uniform-random,
// owner requirement 2026-12-21); Classic keeps its least-used-first mix
// weighting. This is the chosen-pool dealing path.
func (g *Game) dealCustom(ctx context.Context, playerID, roundID int, typesJSON string) (Question, error) {
	var types []string
	if err := json.Unmarshal([]byte(typesJSON), &types); err != nil || len(types) == 0 {
		return Question{}, ErrNoRounds
	}
	available := []string{}
	for _, qt := range types {
		if g.structureAvailable(ctx, qt) {
			available = append(available, qt)
		}
	}
	if len(available) == 0 {
		return Question{}, ErrNoRounds
	}
	// Uniform-random among the chosen types (owner requirement, 2026-12-21):
	// each chosen type is equally likely per deal — ~50/50 for two. Classic
	// keeps its least-used-first mix weighting; Custom does not, because the
	// player explicitly chose the pool. A type whose builder runs dry yields to
	// the next at random rather than failing the deal.
	g.rand().Shuffle(len(available), func(i, j int) {
		available[i], available[j] = available[j], available[i]
	})
	for _, qt := range available {
		q, err := g.buildQuestion(ctx, qt, playerID, roundID)
		if err == nil {
			return q, nil
		}
		// Builder-failure fallback: a type that runs dry right now yields to
		// the next chosen type instead of failing the deal.
		if !errors.Is(err, ErrNoRounds) && !errors.Is(err, ErrTooFewOptions) {
			return Question{}, err
		}
	}
	return Question{}, ErrNoRounds
}

// requestedMainEvery gates requested mains to ~1 deal in N while watch
// material exists (see mix weighting above). Tuning knob is this constant.
const requestedMainEvery = 8

// buildQuestion dispatches one question type: watch grains build directly,
// rare question types go through buildRare (spec 20261214-uniform U1).
func (g *Game) buildQuestion(ctx context.Context, qt string, playerID, roundID int) (Question, error) {
	switch qt {
	case QWhoWatched:
		return g.buildWhoWatched(ctx, playerID, roundID)
	case QWhichWatched:
		return g.buildWhichWatched(ctx, playerID, roundID)
	case QWhoRequested:
		return g.buildWhoRequested(ctx, playerID, roundID)
	case QWhoDidntWatch:
		return g.buildWhoDidntWatch(ctx, playerID, roundID)
	case QHeadToHead:
		return g.buildHeadToHead(ctx, playerID, roundID)
	case QWhatRequested:
		anchor := g.randomAnchor(ctx, playerID, false)
		if anchor == 0 {
			return Question{}, ErrNoRounds
		}
		return g.buildWhatRequestedFor(ctx, roundID, playerID, anchor, 0)
	case QWatchCount:
		mid, err := g.pickCountMedia(ctx, playerID)
		if err != nil || mid == 0 {
			return Question{}, ErrNoRounds
		}
		return g.buildWatchCountFor(ctx, playerID, roundID, mid)
	}
	return Question{}, ErrNoRounds
}

// ---------------------------------------------------------------- builders ----

// pickFrom returns up to n ids from pool, shuffled, skipping excluded ids.
func (g *Game) pickFrom(ctx context.Context, pool []int, n int, exclude map[int]bool) []int {
	var picks []int
	shuffled := append([]int(nil), pool...)
	g.rand().Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})
	for _, id := range shuffled {
		if exclude[id] {
			continue
		}
		picks = append(picks, id)
		if len(picks) == n {
			break
		}
	}
	return picks
}

func (g *Game) buildWhoWatched(ctx context.Context, playerID, roundID int) (Question, error) {
	titles, err := g.eligibleTitles(ctx, playerID, roundID, QWhoWatched)
	if err != nil || len(titles) == 0 {
		return Question{}, ErrNoRounds
	}
	mediaID := titles[0]
	watchers, err := g.watchersOf(ctx, mediaID)
	if err != nil || len(watchers) == 0 {
		return Question{}, ErrNoRounds
	}
	answer := watchers[g.rand().Intn(len(watchers))]
	others, err := g.activeUsers(ctx)
	if err != nil {
		return Question{}, err
	}
	// Curated options: the answer, at most ONE additional watcher (the
	// spec's "both count" case), then non-watcher fillers. Uncurated
	// random decoys would make dense pools degenerate (5 of 6 correct).
	wset := map[int]bool{}
	for _, w := range watchers {
		wset[w] = true
	}
	var extraWatchers, nonWatchers []int
	for _, u := range others {
		if u == answer {
			continue
		}
		if wset[u] {
			extraWatchers = append(extraWatchers, u)
		} else {
			nonWatchers = append(nonWatchers, u)
		}
	}
	ids := []int{answer}
	if len(extraWatchers) > 0 {
		ids = append(ids, extraWatchers[g.rand().Intn(len(extraWatchers))])
	}
	ids = append(ids, g.pickFrom(ctx, nonWatchers, g.optionCount()-len(ids), nil)...)
	if len(ids) < 2 {
		return Question{}, ErrTooFewOptions
	}
	// Answer set: every watcher of the title present among the options.
	var answers []int
	for _, id := range ids {
		if wset[id] {
			answers = append(answers, id)
		}
	}
	return g.insertQuestion(ctx, playerID, QWhoWatched, mediaID, 0, ids, answers, roundID)
}

// requestedTitles returns media ids with a live request, fresh-first then
// random — the request-grain analogue of eligibleTitles for installs
// without Tautulli watch data (spec 20261214 WS2).
func (g *Game) requestedTitles(ctx context.Context, playerID, roundID int, qt string) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT m.id FROM media m
		WHERE m.meta_synced_at IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM requests r JOIN users u ON u.id = r.requested_by
			WHERE r.media_id = m.id AND r.deleted = 0 AND r.status <> 3
			  AND u.deleted = 0 AND u.opted_out = 0)
`+roundSubjectExclusionTyped+`
		ORDER BY (`+presentedSubquery+`) ASC, RANDOM()`,
		playerID, roundID, qt, playerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// buildWhoRequested asks who requested a title: the request-grain main
// question. The answer is the first live requester (the honest grain: the
// person who put it on the list); decoys are other active players.
func (g *Game) buildWhoRequested(ctx context.Context, playerID, roundID int) (Question, error) {
	titles, err := g.requestedTitles(ctx, playerID, roundID, QWhoRequested)
	if err != nil || len(titles) == 0 {
		return Question{}, ErrNoRounds
	}
	mediaID := titles[0]
	// Main-title preference (spec 20261214-consolidation): when the round's
	// own title is itself a fresh request, ask about it first so the
	// question keeps its tie to the round; otherwise any fresh requested
	// title serves — the fallback chain replaces the absorbed "whose
	// request?" grain and its anchor plumbing.
	var mainMedia int
	_ = g.DB.QueryRowContext(ctx, `
		SELECT COALESCE(media_id, 0) FROM questions
		WHERE round_id = ? AND media_id IS NOT NULL
		ORDER BY id LIMIT 1`, roundID).Scan(&mainMedia)
	for _, t := range titles {
		if t == mainMedia {
			mediaID = t
			break
		}
	}
	var answer int
	if err := g.DB.QueryRowContext(ctx, `
		SELECT requested_by FROM requests
		WHERE media_id = ? AND deleted = 0 AND status <> 3
		ORDER BY created_at, id LIMIT 1`, mediaID).Scan(&answer); err != nil {
		return Question{}, ErrNoRounds
	}
	others, err := g.activeUsers(ctx)
	if err != nil {
		return Question{}, err
	}
	decoys := make([]int, 0, len(others))
	for _, u := range others {
		if u != answer {
			decoys = append(decoys, u)
		}
	}
	ids := append([]int{answer}, g.pickFrom(ctx, decoys, g.optionCount()-1, nil)...)
	if len(ids) < 2 {
		return Question{}, ErrTooFewOptions
	}
	return g.insertQuestion(ctx, playerID, QWhoRequested, mediaID, 0, ids, []int{answer}, roundID)
}

func (g *Game) buildWhichWatched(ctx context.Context, playerID, roundID int) (Question, error) {
	// Feature an active user with >=2 watched titles, least-recently-featured.
	rows, err := g.DB.QueryContext(ctx, `
		SELECT uw.user_id FROM user_watched uw
		JOIN users u ON u.id = uw.user_id
		WHERE uw.watched = 1 AND u.deleted = 0 AND u.opted_out = 0
		GROUP BY uw.user_id
		HAVING count(DISTINCT uw.media_id) >= 2
		ORDER BY (SELECT count(*) FROM questions r
		          WHERE r.user_id = uw.user_id AND r.question_type = ?) ASC,
		         RANDOM()
		LIMIT 5`, QWhichWatched)
	if err != nil {
		return Question{}, err
	}
	var featured []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err == nil {
			featured = append(featured, id)
		}
	}
	rows.Close()
	if len(featured) == 0 {
		return Question{}, ErrNoRounds
	}
	// which_watched's namevar is the composite (featured user, correct-answer
	// set) — design decision 20261221 (spec §9). Uniqueness is per
	// (question_type, namevar): the same user + the same answer-set is the same
	// question and is rerolled away from; a different answer-set is a different
	// question. The answer is decided during building, so this is build-then-
	// test-then-reroll. Titles presented by OTHER question types stay eligible
	// here (cross-type allowance, spec §9) — only the namevar is deduped. If
	// the whole (user, answer-set) space is exhausted, degrade to a repeat
	// rather than run dry (the owner's final word, 20261221).
	roundNamevars := g.dealtNamevarsRound(ctx, playerID, roundID, QWhichWatched)
	presented, err := g.presentedMedia(ctx, playerID)
	if err != nil {
		return Question{}, err
	}
	g.rand().Shuffle(len(featured), func(i, j int) {
		featured[i], featured[j] = featured[j], featured[i]
	})
	var repeatUser int
	var repeatAnswers []int
	haveRepeat := false
	for _, userID := range featured {
		watched, err := g.titlesWatchedBy(ctx, userID)
		if err != nil || len(watched) < 2 {
			continue
		}
		// Answers prefer titles this player has not been shown before — the
		// same two answers recycling is the "same questions over and over"
		// feeling (playtest). Presented ones only top up when fresh runs out.
		// (All-time freshness preference is unchanged; spec §9 Q4 scopes it out.)
		var fresh, seenWatched []int
		for _, t := range watched {
			if presented[t] {
				seenWatched = append(seenWatched, t)
			} else {
				fresh = append(fresh, t)
			}
		}
		answerTitles := g.pickFrom(ctx, fresh, 2, nil)
		if len(answerTitles) < 2 {
			answerTitles = append(answerTitles,
				g.pickFrom(ctx, seenWatched, 2-len(answerTitles), nil)...)
		}
		if len(answerTitles) == 0 {
			continue
		}
		if !roundNamevars[namevarKey(userID, answerTitles)] {
			return g.dealWhichWatched(ctx, playerID, roundID, userID, answerTitles, presented)
		}
		if !haveRepeat {
			repeatUser, repeatAnswers, haveRepeat = userID, answerTitles, true
		}
	}
	if haveRepeat {
		return g.dealWhichWatched(ctx, playerID, roundID, repeatUser, repeatAnswers, presented)
	}
	return Question{}, ErrNoRounds
}

// dealWhichWatched renders one which_watched question: the featured user, the
// chosen answer titles, plus decoys this user has NOT watched. The answer set
// stored on the question is whichever options the user actually watched.
func (g *Game) dealWhichWatched(ctx context.Context, playerID, roundID, userID int, answerTitles []int, presented map[int]bool) (Question, error) {
	watched, err := g.titlesWatchedBy(ctx, userID)
	if err != nil {
		return Question{}, err
	}
	decoys, err := g.unwatchedTitlesBy(ctx, userID, g.optionCount(), presented)
	if err != nil {
		return Question{}, err
	}
	ids := append(append([]int{}, answerTitles...), g.pickFrom(ctx, decoys, g.optionCount()-len(answerTitles), nil)...)
	if len(ids) < 2 {
		return Question{}, ErrTooFewOptions
	}
	wset := map[int]bool{}
	for _, t := range watched {
		wset[t] = true
	}
	var answers []int
	for _, id := range ids {
		if wset[id] {
			answers = append(answers, id)
		}
	}
	return g.insertQuestion(ctx, playerID, QWhichWatched, 0, userID, ids, answers, roundID)
}

func (g *Game) buildWhoDidntWatch(ctx context.Context, playerID, roundID int) (Question, error) {
	var mediaID int
	err := g.DB.QueryRowContext(ctx, fmt.Sprintf(`
		SELECT uw.media_id FROM user_watched uw
		JOIN users u ON u.id = uw.user_id
		JOIN media m ON m.id = uw.media_id AND m.meta_synced_at IS NOT NULL
		WHERE uw.watched = 1 AND u.deleted = 0 AND u.opted_out = 0
`+roundSubjectExclusionTyped+`
		GROUP BY uw.media_id
		HAVING count(DISTINCT uw.user_id) >= %d
		ORDER BY (`+presentedSubquery+`) ASC, RANDOM() LIMIT 1`,
		minInversionViewers), playerID, roundID, QWhoDidntWatch,
		playerID).Scan(&mediaID)
	if errors.Is(err, sql.ErrNoRows) {
		return Question{}, ErrNoRounds
	}
	if err != nil {
		return Question{}, err
	}
	watchers, err := g.watchersOf(ctx, mediaID)
	if err != nil {
		return Question{}, err
	}
	others, err := g.activeUsers(ctx)
	if err != nil {
		return Question{}, err
	}
	wset := map[int]bool{}
	for _, w := range watchers {
		wset[w] = true
	}
	var nonWatchers []int
	for _, u := range others {
		if !wset[u] {
			nonWatchers = append(nonWatchers, u)
		}
	}
	if len(nonWatchers) == 0 {
		return Question{}, ErrNoRounds
	}
	answer := nonWatchers[g.rand().Intn(len(nonWatchers))]
	// Curated options: exactly one non-watcher answer (the sharp case),
	// viewer fillers first, then any remaining non-watchers (which join
	// the answer set — "any listed non-watcher scores" still holds).
	var viewers []int
	for _, u := range others {
		if wset[u] {
			viewers = append(viewers, u)
		}
	}
	ids := []int{answer}
	ids = append(ids, g.pickFrom(ctx, viewers, g.optionCount()-1, nil)...)
	// Top up with non-watchers only if viewers ran out.
	if len(ids) < g.optionCount() {
		var moreNon []int
		for _, u := range nonWatchers {
			if u != answer {
				moreNon = append(moreNon, u)
			}
		}
		ids = append(ids, g.pickFrom(ctx, moreNon, g.optionCount()-len(ids), nil)...)
	}
	if len(ids) < 2 {
		return Question{}, ErrTooFewOptions
	}
	// Answer set: every NON-watcher among the options.
	nset := map[int]bool{}
	for _, u := range nonWatchers {
		nset[u] = true
	}
	var answers []int
	for _, id := range ids {
		if nset[id] {
			answers = append(answers, id)
		}
	}
	return g.insertQuestion(ctx, playerID, QWhoDidntWatch, mediaID, 0, ids, answers, roundID)
}

// insertQuestion stores a round and returns it. Main questions allow
// maxGuesses() attempts; bonus questions are single-shot.
//
// Options are shuffled server-side before storage: builders place the
// answer first (convenient, and dedupe-safe), but the player must never
// see that ordering — "the correct answer is always choice 1" was a
// playtest-reported dead giveaway. (Design doc §6.4 always required this;
// the engine rewrite initially dropped it.)
func (g *Game) insertQuestion(ctx context.Context, playerID int, qt string,
	mediaID, userID int, optionIDs, answerIDs []int, roundID int) (Question, error) {
	g.rand().Shuffle(len(optionIDs), func(i, j int) {
		optionIDs[i], optionIDs[j] = optionIDs[j], optionIDs[i]
	})
	optsJSON, _ := json.Marshal(optionIDs)
	ansJSON, _ := json.Marshal(answerIDs)
	maxAttempts := MaxAttemptsFor(qt, g.maxGuesses())
	res, err := g.DB.ExecContext(ctx, `
		INSERT INTO questions (player_id, question_type, media_id, user_id, options,
		                    answer_ids, attempts, created_at, round_id)
		VALUES (?, ?, NULLIF(?,0), NULLIF(?,0), ?, ?, 0, ?, NULLIF(?,0))`,
		playerID, qt, mediaID, userID, string(optsJSON), string(ansJSON),
		g.now().Format(time.RFC3339Nano), roundID)
	if err != nil {
		return Question{}, err
	}
	id, _ := res.LastInsertId()
	return Question{
		ID:          int(id),
		Type:        qt,
		MediaID:     mediaID,
		UserID:      userID,
		Options:     g.optionsByIDs(ctx, optionKind(qt), optionIDs, userID),
		AnswerIDs:   answerIDs,
		MaxAttempts: maxAttempts,
	}, nil
}

// ---------------------------------------------------------------- loading ----

// loadQuestion rebuilds a stored round (server-side; includes answers).
func (g *Game) loadQuestion(ctx context.Context, roundID, playerID int) (Question, error) {
	var (
		qt              string
		mediaID, userID sql.NullInt64
		optsJSON        string
		guessed         sql.NullInt64
	)
	err := g.DB.QueryRowContext(ctx, `
		SELECT question_type, media_id, user_id, options, guessed_id
		FROM questions WHERE id = ? AND player_id = ?`, roundID, playerID).
		Scan(&qt, &mediaID, &userID, &optsJSON, &guessed)
	if errors.Is(err, sql.ErrNoRows) {
		return Question{}, ErrRoundNotFound
	}
	if err != nil {
		return Question{}, err
	}
	var optionIDs, answerIDs []int
	_ = json.Unmarshal([]byte(optsJSON), &optionIDs)
	var ansJSON string
	_ = g.DB.QueryRowContext(ctx, `SELECT answer_ids FROM questions WHERE id = ?`, roundID).Scan(&ansJSON)
	_ = json.Unmarshal([]byte(ansJSON), &answerIDs)
	q := Question{
		ID:          roundID,
		Type:        qt,
		Options:     g.optionsByIDs(ctx, optionKind(qt), optionIDs, anchorInt(userID)),
		AnswerIDs:   answerIDs,
		MaxAttempts: MaxAttemptsFor(qt, g.maxGuesses()),
	}
	if mediaID.Valid {
		q.MediaID = int(mediaID.Int64)
	}
	if userID.Valid {
		q.UserID = int(userID.Int64)
	}
	_ = guessed
	return q, nil
}

// optionsByIDs loads display data for user or media ids, preserving order.
// Media options are deduped by (title, year): the media table can hold two
// rows for the same label (remasters, tv/movie duplicates, different tmdb
// ids), and two IDENTICAL buttons are never acceptable (playtest). Answers
// are always placed before decoys at build time, so the removed duplicate
// is always the decoy. User options are never deduped — distinct people
// with the same name are distinct answers.
// optionsByIDs builds display options. anchorUser (0 when unknown) adds the
// seasons THAT person watched to TV titles — "📺 Show (2020) · S1, S2" — so
// season-grain facts are visible instead of mystifying (playtest: a player
// picked a show they were sure someone watched, but not THAT season's
// watcher). Movies get 🎬, TV seasons 📺; a legend explains the marks.
func (g *Game) optionsByIDs(ctx context.Context, kind string, ids []int, anchorUser int) []Option {
	if len(ids) == 0 {
		return nil
	}
	out := make([]Option, 0, len(ids))
	seenMedia := map[string]bool{}
	for _, id := range ids {
		if kind == KindNumeric {
			out = append(out, Option{
				ID:          id,
				Kind:        KindNumeric,
				DisplayName: strconv.Itoa(id - numericIDOffset),
			})
			continue
		}
		if kind == KindUser {
			var o Option
			err := g.DB.QueryRowContext(ctx, `
				SELECT id, COALESCE(NULLIF(display_name_override,''), display_name),
				       COALESCE(avatar_url,'')
				FROM users WHERE id = ?`, id).
				Scan(&o.ID, &o.DisplayName, &o.AvatarURL)
			if err == nil {
				o.Kind = KindUser
				out = append(out, o)
			}
			continue
		}
		var o Option
		err := g.DB.QueryRowContext(ctx, `
			SELECT id, COALESCE(title,''), COALESCE(year,0), COALESCE(poster_path,''),
			       media_type
			FROM media WHERE id = ?`, id).
			Scan(&o.ID, &o.DisplayName, &o.Year, &o.PosterPath, &o.MediaType)
		if err != nil {
			continue
		}
		o.Kind = KindMedia
		if o.MediaType == "tv" {
			o.DisplayName = "📺 " + o.DisplayName
			if anchorUser > 0 {
				var seasons []int
				srows, err := g.DB.QueryContext(ctx, `
					SELECT season FROM user_watched
					WHERE user_id = ? AND media_id = ? AND watched = 1 AND season > 0
					ORDER BY season`, anchorUser, o.ID)
				if err == nil {
					for srows.Next() {
						var s int
						if err := srows.Scan(&s); err == nil {
							seasons = append(seasons, s)
						}
					}
					srows.Close()
				}
				if len(seasons) > 0 {
					parts := make([]string, 0, 4)
					for i, s := range seasons {
						if i == 3 {
							parts = append(parts, fmt.Sprintf("+%d", len(seasons)-3))
							break
						}
						if s < 0 {
							// specials season: upstream's word, not "Season 0"
							parts = append(parts, "Specials")
						} else {
							parts = append(parts, fmt.Sprintf("S%d", s))
						}
					}
					o.DisplayName += " · " + strings.Join(parts, ", ")
				}
			}
		} else {
			o.DisplayName = "🎬 " + o.DisplayName
		}
		label := o.DisplayName + "|" + strconv.Itoa(o.Year)
		if seenMedia[label] {
			continue
		}
		seenMedia[label] = true
		out = append(out, o)
	}
	return out
}

// ---------------------------------------------------------------- guessing ----

// SubmitGuess records one guess. Correct = the id is in the round's answer
// set. Final results carry the reveal (and, for main rounds, a bonus offer).
func (g *Game) SubmitGuess(ctx context.Context, roundID, playerID, guessID int) (GuessResult, error) {
	var (
		qt                string
		mediaID, userID   sql.NullInt64
		optsJSON, ansJSON string
		wrongJSON         sql.NullString
		guessed           sql.NullInt64
		attempts          int
		hintFifty, hintFP int
		droppedJSON       sql.NullString
	)
	err := g.DB.QueryRowContext(ctx, `
		SELECT question_type, media_id, user_id, options, answer_ids, guessed_id,
		       attempts, hint_fifty, hint_fingerprint, wrong_guesses, hint_dropped
		FROM questions WHERE id = ? AND player_id = ?`, roundID, playerID).
		Scan(&qt, &mediaID, &userID, &optsJSON, &ansJSON, &guessed,
			&attempts, &hintFifty, &hintFP, &wrongJSON, &droppedJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return GuessResult{}, ErrRoundNotFound
	}
	if err != nil {
		return GuessResult{}, err
	}
	if guessed.Valid {
		return GuessResult{}, ErrAlreadyGuessed
	}
	var optionIDs, answerIDs, wrong []int
	_ = json.Unmarshal([]byte(optsJSON), &optionIDs)
	_ = json.Unmarshal([]byte(ansJSON), &answerIDs)
	if wrongJSON.Valid && wrongJSON.String != "" {
		_ = json.Unmarshal([]byte(wrongJSON.String), &wrong)
	}
	// Defense in depth: a guess must be one of the displayed choices —
	// which excludes anything the 50/50 hint eliminated.
	droppedSet := map[int]bool{}
	if droppedJSON.Valid && droppedJSON.String != "" {
		var dropped []int
		_ = json.Unmarshal([]byte(droppedJSON.String), &dropped)
		for _, id := range dropped {
			droppedSet[id] = true
		}
	}
	inOptions := false
	for _, id := range optionIDs {
		if id == guessID && !droppedSet[id] {
			inOptions = true
			break
		}
	}
	if !inOptions {
		return GuessResult{}, ErrInvalidGuess
	}
	attemptsNew := attempts + 1
	answerSet := map[int]bool{}
	for _, id := range answerIDs {
		answerSet[id] = true
	}
	correct := answerSet[guessID]
	now := g.now().Format(time.RFC3339Nano)

	if correct {
		points := 100
		streak := 0
		{
			base := 100
			if bp := BasePointsFor(qt); bp > 0 {
				base = bp
			}
			if attemptsNew >= 2 {
				base /= 2
			}
			points = base
			if (hintFifty == 1 || hintFP == 1) && len(optionIDs) > 2 {
				n := float64(len(optionIDs))
				discount := 0.0
				if hintFifty == 1 {
					discount += 2.0 / n
				}
				if hintFP == 1 {
					discount += 1.0 / n
				}
				if discount > 0.75 {
					discount = 0.75
				}
				points = int(float64(points) * (1 - discount))
			}
			if attemptsNew == 1 {
				prev := g.previousStreak(ctx, playerID, roundID)
				bonusPts := prev * 10
				if bonusPts > 100 {
					bonusPts = 100
				}
				points += bonusPts
				streak = prev + 1
			}
		}
		if _, err := g.DB.ExecContext(ctx, `
			UPDATE questions SET guessed_id = ?, correct = 1, points = ?, answered_at = ?, attempts = ?
			WHERE id = ? AND player_id = ? AND guessed_id IS NULL`,
			guessID, points, now, attemptsNew, roundID, playerID); err != nil {
			return GuessResult{}, err
		}
		reveal := g.buildReveal(ctx, playerID, qt, roundID, mediaID, answerIDs, true, points, streak, guessID)
		_ = g.endRoundForQuestion(ctx, roundID)
		return GuessResult{Final: true, Reveal: reveal}, nil
	}

	// Wrong guess.
	wrong = append(wrong, guessID)
	wrongJSONBytes, _ := json.Marshal(wrong)
	maxAttempts := MaxAttemptsFor(qt, g.maxGuesses())
	if attemptsNew >= maxAttempts {
		if _, err := g.DB.ExecContext(ctx, `
			UPDATE questions SET guessed_id = ?, correct = 0, points = 0, answered_at = ?,
			       attempts = ?, wrong_guesses = ?
			WHERE id = ? AND player_id = ? AND guessed_id IS NULL`,
			guessID, now, attemptsNew, string(wrongJSONBytes), roundID, playerID); err != nil {
			return GuessResult{}, err
		}
		reveal := g.buildReveal(ctx, playerID, qt, roundID, mediaID, answerIDs, false, 0, 0, guessID)
		_ = g.endRoundForQuestion(ctx, roundID)
		return GuessResult{Final: true, Reveal: reveal}, nil
	}
	if _, err := g.DB.ExecContext(ctx,
		`UPDATE questions SET attempts = ?, wrong_guesses = ? WHERE id = ? AND player_id = ?`,
		attemptsNew, string(wrongJSONBytes), roundID, playerID); err != nil {
		return GuessResult{}, err
	}
	ruledOut := map[int]bool{}
	for _, id := range wrong {
		ruledOut[id] = true
	}
	var keep []int
	for _, id := range optionIDs {
		if !ruledOut[id] && !droppedSet[id] {
			keep = append(keep, id)
		}
	}
	return GuessResult{
		Final:        false,
		Remaining:    g.optionsByIDs(ctx, optionKind(qt), keep, anchorInt(userID)),
		AttemptsLeft: maxAttempts - attemptsNew,
	}, nil
}

// buildReveal assembles the post-guess view.
// buildReveal assembles the post-guess view. On a CORRECT guess only the
// option the player picked is named: naming every correct option would spoil
// the other answers for future rounds (design decision 2026-12-13 — "let's
// be able to know which selection the user made, and then if it's correct
// only show THAT one"). A wrong guess still reveals the full answer set.
func (g *Game) buildReveal(ctx context.Context, playerID int, qt string,
	questionID int, mediaID sql.NullInt64, answerIDs []int, correct bool,
	points, streak int, guessedID int) Reveal {
	r := Reveal{
		Correct:     correct,
		Points:      points,
		Streak:      streak,
		TotalPoints: g.totalPoints(ctx, playerID),
	}
	names := answerIDs
	if correct {
		for _, a := range answerIDs {
			if a == guessedID {
				names = []int{a}
				break
			}
		}
	}
	// Correct-answer artwork wherever the reveal NAMES a single title
	// (spec 20261214-uniform U7 + playtest 20261214): the title a question
	// was ABOUT is not always the title its answer IS — Which? and Other
	// titles? reveal the poster from the option set when the question
	// carries none. A correct guess narrows the names to the pick, so a
	// multi-title answer set still shows the art of what the player
	// actually chose; a wrong guess on a multi-title set names them all
	// and stays text-only — no single poster exists to fake.
	if !mediaID.Valid && len(names) == 1 &&
		(qt == QWhichWatched || qt == QWhatRequested) {
		var title, poster, mtype string
		var year int
		if err := g.DB.QueryRowContext(ctx, `
			SELECT COALESCE(title,''), COALESCE(year,0), COALESCE(poster_path,''), media_type
			FROM media WHERE id = ?`, names[0]).Scan(&title, &year, &poster, &mtype); err == nil {
			r.HasMedia, r.Title, r.Year, r.PosterPath, r.MediaType = true, title, year, poster, mtype
		}
	}
	for _, o := range g.optionsByIDs(ctx, optionKind(qt), names, 0) {
		r.AnswerNames = append(r.AnswerNames, o.DisplayName)
	}
	if mediaID.Valid {
		var title, poster, mediaType string
		var year sql.NullInt64
		err := g.DB.QueryRowContext(ctx, `
			SELECT COALESCE(title,''), COALESCE(year,0), COALESCE(poster_path,''), media_type
			FROM media WHERE id = ?`, mediaID.Int64).Scan(&title, &year, &poster, &mediaType)
		if err == nil {
			r.HasMedia = true
			r.Title, r.MediaType, r.PosterPath = title, mediaType, poster
			r.Year = int(year.Int64)
			var distinct int
			_ = g.DB.QueryRowContext(ctx, `
				SELECT distinct_viewers FROM watch_stats WHERE media_id = ?`, mediaID.Int64).Scan(&distinct)
			r.WatchedBy = distinct
		}
	}
	if qt == QHeadToHead {
		// Show the answer: the correct title's poster card, so the reveal
		// is visual and not a black text block (playtest 2026-12-14).
		correctID := guessedID
		if !correct {
			if len(answerIDs) > 0 {
				correctID = answerIDs[0]
			}
		}
		var title, poster, mediaType string
		var year sql.NullInt64
		if err := g.DB.QueryRowContext(ctx, `
			SELECT COALESCE(title,''), COALESCE(poster_path,''), COALESCE(media_type,''), year
			FROM media WHERE id = ?`, correctID).
			Scan(&title, &poster, &mediaType, &year); err == nil {
			r.HasMedia = true
			r.Title, r.MediaType, r.PosterPath = title, mediaType, poster
			r.Year = int(year.Int64)
		}
		if !correct {
			// Name the pick so the miss has closure.
			for _, o := range g.optionsByIDs(ctx, KindMedia, []int{guessedID}, 0) {
				r.Picked = o.DisplayName
			}
		}
		// The fact the question was about, spent now that the guess is in:
		// both counts, higher first.
		var optsJSON string
		_ = g.DB.QueryRowContext(ctx,
			`SELECT options FROM questions WHERE id = ?`, questionID).Scan(&optsJSON)
		var ids []int
		_ = json.Unmarshal([]byte(optsJSON), &ids)
		if len(ids) == 2 {
			counts := g.watcherCounts(ctx)
			c0, c1 := counts[ids[0]], counts[ids[1]]
			if c1 > c0 {
				c0, c1 = c1, c0
			}
			r.MatchupCounts = fmt.Sprintf("%d vs. %d", c0, c1)
		}
	}
	return r
}

// roundSeenSubjectsOf returns the media ids presented as the SUBJECT of
// question type qt in this player's current round. This is the type-aware
// seen-set (design decision 20261221): a title is "seen" only for the type
// that presented it, so one type's question never blocks another type from
// using the same title. Title-subject types (who_watched, who_requested,
// who_didnt_watch, watch_count) use this; head_to_head and the user-centric
// types carry composite namevars handled elsewhere.
func (g *Game) roundSeenSubjectsOf(ctx context.Context, playerID, roundID int, qt string) map[int]bool {
	seen := map[int]bool{}
	rows, err := g.DB.QueryContext(ctx, `
		SELECT media_id FROM questions
		WHERE player_id = ? AND round_id = ? AND question_type = ?
		  AND media_id IS NOT NULL`, playerID, roundID, qt)
	if err != nil {
		return seen
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			seen[id] = true
		}
	}
	return seen
}

// watcherCounts: media id -> distinct active watchers (watched = 1), the
// same predicate every watcher question uses.
func (g *Game) watcherCounts(ctx context.Context) map[int]int {
	counts := map[int]int{}
	rows, err := g.DB.QueryContext(ctx, `
		SELECT uw.media_id, COUNT(DISTINCT uw.user_id)
		FROM user_watched uw JOIN users u ON u.id = uw.user_id
		WHERE uw.watched = 1 AND u.deleted = 0 AND u.opted_out = 0
		GROUP BY uw.media_id`)
	if err != nil {
		return counts
	}
	defer rows.Close()
	for rows.Next() {
		var id, n int
		if rows.Scan(&id, &n) == nil {
			counts[id] = n
		}
	}
	return counts
}

// titledMedia: synced media ids with a non-empty title. Deleted-and-
// requested content stays eligible (recon 2026-12-14: Maintainerr removes
// library files, Seerr requests survive), but a titleless row would render
// an empty question card.
func (g *Game) titledMedia(ctx context.Context) []int {
	var ids []int
	rows, err := g.DB.QueryContext(ctx, `
		SELECT id FROM media
		WHERE meta_synced_at IS NOT NULL AND COALESCE(title,'') <> ''`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// buildHeadToHead: the inclusive coin flip — "which did MORE/FEWER people
// watch?" between two titles whose watcher counts differ by 1 or 2 (no
// ties, no blowouts: 8-vs-0 is not a question, it's a formality). One-shot
// by registry definition (50 points or 0).
// buildWhatRequestedFor: "what else has this person requested?" — the
// request-flavored twin of which_watched: options live in the title
// namespace and the answer is a title this person put on the request list.
// Kept as its own type (spec 20261214-question-type-consolidation) because
// the fact differs: requested, not watched.
func (g *Game) buildWhatRequestedFor(ctx context.Context, roundID, playerID, anchorUser, excludeMedia int) (Question, error) {
	if anchorUser == 0 {
		return Question{}, ErrNoRounds
	}
	requested, err := g.titlesRequestedBy(ctx, anchorUser)
	if err != nil || len(requested) == 0 {
		return Question{}, ErrNoRounds
	}
	var candidates []int
	for _, t := range requested {
		if t == excludeMedia {
			continue
		}
		candidates = append(candidates, t)
	}
	presented, err := g.presentedMedia(ctx, playerID)
	if err != nil {
		return Question{}, ErrNoRounds
	}
	var fresh []int
	for _, t := range candidates {
		if !presented[t] {
			fresh = append(fresh, t)
		}
	}
	pool := fresh
	if len(pool) == 0 {
		pool = candidates
	}
	// what_requested's namevar is the composite (anchor user, answer-set) —
	// design decision 20261221 (spec §9); the answer-set is a single title
	// here. Build-then-test-then-reroll: prefer an answer whose namevar has
	// not been presented this round; if every answer collides, degrade to a
	// repeat rather than run dry (the owner's final word, 20261221).
	roundNamevars := g.dealtNamevarsRound(ctx, playerID, roundID, QWhatRequested)
	shuffled := append([]int(nil), pool...)
	g.rand().Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	answer, found := 0, false
	var repeatAnswer int
	haveRepeat := false
	for _, t := range shuffled {
		if !roundNamevars[namevarKey(anchorUser, []int{t})] {
			answer, found = t, true
			break
		}
		if !haveRepeat {
			repeatAnswer, haveRepeat = t, true
		}
	}
	if !found {
		if !haveRepeat {
			return Question{}, ErrNoRounds
		}
		answer = repeatAnswer // exhausted: repeat rather than run dry
	}
	decoys := g.pickFrom(ctx, pool, g.optionsFor(QWhatRequested)-1, map[int]bool{answer: true})
	opts := append([]int{answer}, decoys...)
	// The anchor rides on the question: the prompt names them (playtest
	// 20261214: "What else has requested?" had an empty name slot).
	return g.insertQuestion(ctx, playerID, QWhatRequested, 0, anchorUser, opts, []int{answer}, roundID)
}

func (g *Game) buildHeadToHead(ctx context.Context, playerID, roundID int) (Question, error) {
	// head_to_head's namevar is the unordered title PAIR (design decision
	// 20261221, Q1), not an individual title. A title presented by another
	// question type stays eligible here; only the exact pair is deduped, and
	// the dedup is a PREFERENCE ladder, never a dead end: a pair never dealt
	// before wins, then a pair dealt in an earlier match, and — the owner's
	// final word, repeat rather than run dry (20261221, same rule as
	// buildWatchCountFor) — a pair already dealt THIS round is the last
	// resort. ErrNoRounds only when no partner is inside the fairness window
	// at all.
	roundPairs := g.dealtMatchupPairsRound(ctx, playerID, roundID)
	dealt := g.dealtMatchupPairs(ctx, playerID)
	counts := g.watcherCounts(ctx)
	cands := g.titledMedia(ctx)
	g.rand().Shuffle(len(cands), func(i, j int) { cands[i], cands[j] = cands[j], cands[i] })
	// Fallback ladder across candidate anchors: (1) a never-dealt pair, (2)
	// a pair dealt in an earlier match, (3) a pair dealt this round. Each
	// level keeps the first anchor that has a partner, so the ladder is
	// deterministic given the shuffle.
	var (
		freshA, freshB int
		haveFresh      bool
		allA, allB     int
		haveAll        bool
		roundA, roundB int
		haveRound      bool
	)
	for _, a := range cands {
		ca, okA := counts[a]
		if !okA {
			ca = 0
		}
		var freshP, allTimeP, roundP []int
		for _, b := range cands {
			if b == a {
				continue
			}
			key := matchupPairKey(a, b)
			cb, okB := counts[b]
			if !okB {
				cb = 0
			}
			d := ca - cb
			if d < 0 {
				d = -d
			}
			if d < matchupWindowMin || d > matchupWindowMax {
				continue
			}
			switch {
			case !dealt[key]:
				freshP = append(freshP, b) // never dealt in any match
			case !roundPairs[key]:
				allTimeP = append(allTimeP, b) // dealt in an earlier match
			default:
				roundP = append(roundP, b) // dealt this round: last resort
			}
		}
		if len(freshP) > 0 && !haveFresh {
			freshA, freshB, haveFresh = a, freshP[g.rand().Intn(len(freshP))], true
		}
		if len(allTimeP) > 0 && !haveAll {
			allA, allB, haveAll = a, allTimeP[g.rand().Intn(len(allTimeP))], true
		}
		if len(roundP) > 0 && !haveRound {
			roundA, roundB, haveRound = a, roundP[g.rand().Intn(len(roundP))], true
		}
	}
	if haveFresh {
		return g.dealMatchup(ctx, playerID, roundID, freshA, freshB, counts)
	}
	if haveAll {
		return g.dealMatchup(ctx, playerID, roundID, allA, allB, counts)
	}
	if haveRound {
		return g.dealMatchup(ctx, playerID, roundID, roundA, roundB, counts)
	}
	return Question{}, ErrNoRounds
}

// dealMatchup renders one head_to_head question for the pair (a, b): direction
// is a per-deal coin flip, the answer is whichever title the prompt asks for
// (MORE or FEWER watchers), and the two options are shuffled.
func (g *Game) dealMatchup(ctx context.Context, playerID, roundID, a, b int, counts map[int]int) (Question, error) {
	ca := counts[a]
	cb := counts[b]
	more := g.rand().Intn(2) == 0
	var answerID int
	if (more && ca > cb) || (!more && ca < cb) {
		answerID = a
	} else {
		answerID = b
	}
	opts := []int{a, b}
	g.rand().Shuffle(len(opts), func(i, j int) { opts[i], opts[j] = opts[j], opts[i] })
	return g.insertQuestion(ctx, playerID, QHeadToHead, 0, 0, opts, []int{answerID}, roundID)
}

// namevarKey is the canonical key for a user-centric composite namevar: the
// featured user plus the SET of correct-answer ids (design decision 20261221,
// spec §9). Same user + same answer-set collides on one key; a different answer
// set is a different question. The order of the answer ids does not matter.
func namevarKey(userID int, answerIDs []int) string {
	sorted := append([]int(nil), answerIDs...)
	sort.Ints(sorted)
	parts := make([]string, len(sorted))
	for i, id := range sorted {
		parts[i] = strconv.Itoa(id)
	}
	return strconv.Itoa(userID) + ":" + strings.Join(parts, ",")
}

// dealtNamevarsRound returns the composite namevars (user + answer-set) already
// presented for question type qt in this player's current round, so a rebuild
// can reroll to a different namevar instead of repeating the same question.
func (g *Game) dealtNamevarsRound(ctx context.Context, playerID, roundID int, qt string) map[string]bool {
	out := map[string]bool{}
	rows, err := g.DB.QueryContext(ctx, `
		SELECT user_id, answer_ids FROM questions
		WHERE player_id = ? AND round_id = ? AND question_type = ?
		  AND user_id IS NOT NULL`, playerID, roundID, qt)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var userID int
		var blob string
		if rows.Scan(&userID, &blob) != nil {
			continue
		}
		var ids []int
		if json.Unmarshal([]byte(blob), &ids) != nil {
			continue
		}
		out[namevarKey(userID, ids)] = true
	}
	return out
}

// matchupPairKey is the canonical unordered key for a title pair, so A-vs-B and
// B-vs-A — and the same pair from any earlier match — collide on one key.
func matchupPairKey(a, b int) string {
	if a > b {
		a, b = b, a
	}
	return strconv.Itoa(a) + "|" + strconv.Itoa(b)
}

// dealtMatchupPairs returns the unordered title pairs already presented in this
// player's head_to_head questions (all modes — Classic and Custom share the
// presented history, spec 20261218-custom-game CG5/CG6), so a new matchup does
// not re-deal the exact same two titles. Within-round dedup is separate, via
// dealtMatchupPairsRound.
func (g *Game) dealtMatchupPairs(ctx context.Context, playerID int) map[string]bool {
	out := map[string]bool{}
	rows, err := g.DB.QueryContext(ctx, `
		SELECT options FROM questions
		WHERE player_id = ? AND question_type = 'head_to_head'`, playerID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var blob string
		if rows.Scan(&blob) != nil {
			continue
		}
		var ids []int
		if json.Unmarshal([]byte(blob), &ids) != nil || len(ids) != 2 {
			continue
		}
		out[matchupPairKey(ids[0], ids[1])] = true
	}
	return out
}

// dealtMatchupPairsRound returns the unordered title pairs already presented
// in this player's head_to_head questions THIS ROUND, so a new matchup does
// not re-deal the exact same pair within the round. (The all-time twin is
// dealtMatchupPairs; this round-scoped set is the hard per-round block.)
func (g *Game) dealtMatchupPairsRound(ctx context.Context, playerID, roundID int) map[string]bool {
	out := map[string]bool{}
	rows, err := g.DB.QueryContext(ctx, `
		SELECT options FROM questions
		WHERE player_id = ? AND round_id = ? AND question_type = 'head_to_head'`,
		playerID, roundID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var blob string
		if rows.Scan(&blob) != nil {
			continue
		}
		var ids []int
		if json.Unmarshal([]byte(blob), &ids) != nil || len(ids) != 2 {
			continue
		}
		out[matchupPairKey(ids[0], ids[1])] = true
	}
	return out
}

// buildWatchCountFor: "how many people watched this?" — the count type.
// The answer bucket is drawn FIRST from countBucketWeights (playtest feedback: the
// answer's variety is designed, not inherited), then a title from that
// bucket; empty buckets fall back in weight order, then to any candidate.
// Options are four distinct integers (numeric id space); the reveal never
// prints a count on a main, so this fact has exactly one home.
func (g *Game) buildWatchCountFor(ctx context.Context, playerID, roundID, mainMediaID int) (Question, error) {
	seen := g.roundSeenSubjectsOf(ctx, playerID, roundID, QWatchCount)
	delete(seen, mainMediaID) // the main's own title is excluded below anyway
	counts := g.watcherCounts(ctx)
	titled := g.titledMedia(ctx)
	byBucket := map[int][]int{}
	var all []int
	buildPool := func(excludeSeen bool) {
		byBucket = map[int][]int{}
		all = nil
		for _, id := range titled {
			if id == mainMediaID {
				continue
			}
			if excludeSeen && seen[id] {
				continue
			}
			n := counts[id]
			b := countBucket(n)
			byBucket[b] = append(byBucket[b], id)
			all = append(all, id)
		}
	}
	buildPool(true) // fresh (unseen) titles first
	if len(all) == 0 {
		// Design decision 20261221: repeat content rather than run dry, to keep
		// the game moving. Once the fresh pool is exhausted, seen titles are
		// fair game — a repeat beats an early-ending round.
		buildPool(false)
	}
	if len(all) == 0 {
		return Question{}, ErrNoRounds
	}
	total := 0
	for i := 1; i < len(countBucketWeights); i += 2 {
		total += countBucketWeights[i]
	}
	roll := g.rand().Intn(total)
	bucket := 0
	acc := 0
	for i := 1; i < len(countBucketWeights); i += 2 {
		acc += countBucketWeights[i]
		if roll < acc {
			bucket = countBucketWeights[i-1]
			break
		}
	}
	pool := byBucket[bucket]
	if len(pool) == 0 {
		// fallback: nearest populated bucket in weight order, then any
		for i := 1; i < len(countBucketWeights); i += 2 {
			if b := countBucketWeights[i-1]; len(byBucket[b]) > 0 {
				pool = byBucket[b]
				break
			}
		}
	}
	if len(pool) == 0 {
		pool = all
	}
	titleID := pool[g.rand().Intn(len(pool))]
	count := counts[titleID]
	// four distinct integers: the count plus three decoys
	decoyPool := []int{count + 1, count + 2, count + 3, count - 1, count - 2}
	if count == 0 {
		decoyPool = []int{1, 2, 3, 5}
	}
	g.rand().Shuffle(len(decoyPool), func(i, j int) {
		decoyPool[i], decoyPool[j] = decoyPool[j], decoyPool[i]
	})
	values := []int{count}
	for _, d := range decoyPool {
		if len(values) == g.optionsFor(QWatchCount) {
			break
		}
		if d < 0 {
			continue
		}
		dup := false
		for _, v := range values {
			if v == d {
				dup = true
			}
		}
		if !dup {
			values = append(values, d)
		}
	}
	for len(values) < g.optionsFor(QWatchCount) {
		candidate := len(values) + 1
		values = append(values, candidate)
	}
	g.rand().Shuffle(len(values), func(i, j int) { values[i], values[j] = values[j], values[i] })
	opts := make([]int, 0, len(values))
	var answer []int
	for _, v := range values {
		id := numericIDOffset + v
		opts = append(opts, id)
		if v == count {
			answer = append(answer, id)
		}
	}
	// The question's subject is the bucket-picked title (titleID) — the very
	// title whose watcher count is the answer — so the prompt (built from
	// q.MediaID) and the answer name the same title. Tagging it with
	// mainMediaID instead named a different title than the one counted
	// (playtest feedback 20261221).
	q, err := g.insertQuestion(ctx, playerID, QWatchCount, titleID, 0, opts, answer, roundID)
	if err != nil {
		return Question{}, err
	}
	return q, nil
}

func (g *Game) roundOptionIDs(ctx context.Context, roundID int) []int {
	var optsJSON string
	_ = g.DB.QueryRowContext(ctx, `SELECT options FROM questions WHERE id = ?`, roundID).Scan(&optsJSON)
	var ids []int
	_ = json.Unmarshal([]byte(optsJSON), &ids)
	return ids
}

// randomAnchor picks an active user with at least one title in the
// requested (watched=false) or watched (true) namespace, other than the
// player being served.
func (g *Game) randomAnchor(ctx context.Context, playerID int, watched bool) int {
	cond := `EXISTS (SELECT 1 FROM requests r WHERE r.requested_by = u.id
	               AND r.deleted = 0 AND r.status <> 3)`
	if watched {
		cond = `EXISTS (SELECT 1 FROM user_watched uw WHERE uw.user_id = u.id
		              AND uw.watched = 1)`
	}
	rows, err := g.DB.QueryContext(ctx, fmt.Sprintf(`
		SELECT u.id FROM users u
		WHERE u.deleted = 0 AND u.opted_out = 0 AND u.id <> ? AND %s`, cond), playerID)
	if err != nil {
		return 0
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return 0
	}
	g.rand().Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	return ids[0]
}

// pickCountMedia chooses a titled media row with at least one watcher. Its
// old within-round seen filter was a no-op (round_id = 0 matches nothing);
// watch_count's per-round freshness lives in buildWatchCountFor's type-scoped
// seen set.
func (g *Game) pickCountMedia(ctx context.Context, playerID int) (int, error) {
	counts := g.watcherCounts(ctx)
	var candidates []int
	for id, n := range counts {
		if n > 0 {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	g.rand().Shuffle(len(candidates), func(i, j int) {
		candidates[i], candidates[j] = candidates[j], candidates[i]
	})
	for _, id := range candidates {
		var title string
		err := g.DB.QueryRowContext(ctx,
			`SELECT COALESCE(title,'') FROM media WHERE id = ?`, id).Scan(&title)
		if err == nil && title != "" {
			return id, nil
		}
	}
	return 0, nil
}

func (g *Game) UseHint(ctx context.Context, roundID, playerID int) ([]Option, error) {
	q, wrongSet, err := g.hintContext(ctx, roundID, playerID)
	if err != nil {
		return nil, err
	}
	var used int
	_ = g.DB.QueryRowContext(ctx,
		`SELECT hint_fifty FROM questions WHERE id = ?`, roundID).Scan(&used)
	if used == 1 {
		return nil, ErrHintUsed
	}
	if _, err := g.DB.ExecContext(ctx,
		`UPDATE questions SET hint_fifty = 1, hint_used = 1 WHERE id = ?`, roundID); err != nil {
		return nil, err
	}
	answerSet := map[int]bool{}
	for _, id := range q.AnswerIDs {
		answerSet[id] = true
	}
	var remaining []int
	answerCount := 0
	for _, o := range q.Options {
		if wrongSet[o.ID] {
			continue
		}
		remaining = append(remaining, o.ID)
		if answerSet[o.ID] {
			answerCount++
		}
	}
	if answerCount == 0 {
		return nil, ErrNoFingerprint // degenerate round; nothing sensible to halve
	}
	target := len(remaining) / 2
	if target < 1 {
		target = 1
	}
	g.rand().Shuffle(len(remaining), func(i, j int) {
		remaining[i], remaining[j] = remaining[j], remaining[i]
	})
	dropped := map[int]bool{}
	var nonAnswers []int
	for _, id := range remaining {
		if !answerSet[id] {
			nonAnswers = append(nonAnswers, id)
		}
	}
	toDrop := len(remaining) - target
	for _, id := range nonAnswers {
		if toDrop <= 0 {
			break
		}
		dropped[id] = true
		toDrop--
	}
	var keep []int
	for _, id := range remaining {
		if !dropped[id] {
			keep = append(keep, id)
		}
	}
	// Persist the elimination: every later server re-render of this question
	// (fingerprint fallback, retry, reconnect) must show the same options
	// the player is staring at (playtest: the 50/50 "came back"). The
	// options column keeps the original set — the scoring denominator
	// depends on it — so the dropped ids live in their own column.
	keepSet := map[int]bool{}
	for _, id := range keep {
		keepSet[id] = true
	}
	var droppedIDs []int
	for _, id := range remaining {
		if !keepSet[id] {
			droppedIDs = append(droppedIDs, id)
		}
	}
	if len(droppedIDs) > 0 {
		blob, merr := json.Marshal(droppedIDs)
		if merr == nil {
			if _, uerr := g.DB.ExecContext(ctx,
				`UPDATE questions SET hint_dropped = ? WHERE id = ?`, blob, roundID); uerr != nil {
				return nil, uerr
			}
		}
	}
	return g.optionsByIDs(ctx, optionKind(q.Type), keep, q.UserID), nil
}

// QuestionType reports a dealt question's type; used by the web layer to
// decide hint availability without re-decoding the whole question.
func (g *Game) QuestionType(ctx context.Context, roundID int) (string, error) {
	var qt string
	err := g.DB.QueryRowContext(ctx,
		`SELECT question_type FROM questions WHERE id = ?`, roundID).Scan(&qt)
	return qt, err
}

// RoundMode returns the game mode ('classic' or 'custom') of the match the
// given question belongs to — the CG10 mode chip's source of truth (spec
// 20261218-custom-game). Legacy questions with no round are Classic.
func (g *Game) RoundMode(ctx context.Context, questionID int) string {
	var mode string
	_ = g.DB.QueryRowContext(ctx, `
		SELECT COALESCE(r.mode, 'classic')
		FROM questions q LEFT JOIN rounds r ON q.round_id = r.id
		WHERE q.id = ?`, questionID).Scan(&mode)
	if mode == "" {
		return "classic"
	}
	return mode
}

// UseFingerprint applies the watch-native hint: "this person also watched…".
// For player-answer questions it shows another title an answer-id user
// watched; for which_watched, another title the featured player watched.
// who_didnt_watch has no "this person" — the hint is unavailable.
func (g *Game) UseFingerprint(ctx context.Context, roundID, playerID int) (Fingerprint, []Option, error) {
	q, wrongSet, err := g.hintContext(ctx, roundID, playerID)
	if err != nil {
		return Fingerprint{}, nil, err
	}
	if q.Type == QWhoDidntWatch {
		return Fingerprint{}, nil, ErrNoFingerprint
	}
	var used int
	_ = g.DB.QueryRowContext(ctx,
		`SELECT hint_fingerprint FROM questions WHERE id = ?`, roundID).Scan(&used)
	if used == 1 {
		return Fingerprint{}, nil, ErrHintUsed
	}
	var anchorUser int
	if q.Type == QWhichWatched {
		anchorUser = q.UserID
	} else if len(q.AnswerIDs) > 0 {
		anchorUser = q.AnswerIDs[0]
	} else {
		return Fingerprint{}, nil, ErrNoFingerprint
	}
	onOptions := map[int]bool{}
	for _, o := range q.Options {
		onOptions[o.ID] = true
	}
	watched, err := g.titlesWatchedBy(ctx, anchorUser)
	if err != nil {
		return Fingerprint{}, nil, err
	}
	order := g.rand().Perm(len(watched))
	for _, i := range order {
		t := watched[i]
		if onOptions[t] || wrongSet[t] {
			continue
		}
		if _, err := g.DB.ExecContext(ctx,
			`UPDATE questions SET hint_fingerprint = 1, hint_used = 1 WHERE id = ?`, roundID); err != nil {
			return Fingerprint{}, nil, err
		}
		var title, poster string
		var year sql.NullInt64
		_ = g.DB.QueryRowContext(ctx, `
			SELECT COALESCE(title,''), COALESCE(year,0), COALESCE(poster_path,'')
			FROM media WHERE id = ?`, t).Scan(&title, &year, &poster)
		fp := Fingerprint{Title: title, Year: int(year.Int64), PosterPath: poster}
		var remaining []int
		for _, o := range q.Options {
			if !wrongSet[o.ID] {
				remaining = append(remaining, o.ID)
			}
		}
		opts := g.optionsByIDs(ctx, optionKind(q.Type), remaining, q.UserID)
		return fp, opts, nil
	}
	return Fingerprint{}, nil, ErrNoFingerprint
}

// hintContext loads a round for hint operations, rejecting answered rounds.
func (g *Game) hintContext(ctx context.Context, roundID, playerID int) (Question, map[int]bool, error) {
	var q Question
	var guessed sql.NullInt64
	err := g.DB.QueryRowContext(ctx,
		`SELECT guessed_id FROM questions WHERE id = ? AND player_id = ?`, roundID, playerID).Scan(&guessed)
	if errors.Is(err, sql.ErrNoRows) {
		return q, nil, ErrRoundNotFound
	}
	if err != nil {
		return q, nil, err
	}
	if guessed.Valid {
		return q, nil, ErrAlreadyGuessed
	}
	q, err = g.loadQuestion(ctx, roundID, playerID)
	if err != nil {
		return q, nil, err
	}
	wrongSet := map[int]bool{}
	var wrongJSON sql.NullString
	_ = g.DB.QueryRowContext(ctx, `SELECT wrong_guesses FROM questions WHERE id = ?`, roundID).Scan(&wrongJSON)
	if wrongJSON.Valid && wrongJSON.String != "" {
		var wrong []int
		_ = json.Unmarshal([]byte(wrongJSON.String), &wrong)
		for _, id := range wrong {
			wrongSet[id] = true
		}
	}
	return q, wrongSet, nil
}

// ---------------------------------------------------------------- scoring ----

// previousStreak counts consecutive FIRST-TRY correct main-round answers
// immediately before this round. Retry-correct and wrong rounds break the
// chain; bonus rounds are transparent to it.
func (g *Game) previousStreak(ctx context.Context, playerID, roundID int) int {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT correct, attempts FROM questions
		WHERE player_id = ? AND guessed_id IS NOT NULL AND id < ?
		ORDER BY created_at DESC, id DESC`, playerID, roundID)
	if err != nil {
		return 0
	}
	defer rows.Close()
	streak := 0
	for rows.Next() {
		var correct, attempts int
		if err := rows.Scan(&correct, &attempts); err != nil {
			return streak
		}
		if correct == 1 && attempts <= 1 {
			streak++
		} else {
			break
		}
	}
	return streak
}

func (g *Game) totalPoints(ctx context.Context, playerID int) int {
	var total sql.NullInt64
	_ = g.DB.QueryRowContext(ctx,
		`SELECT sum(points) FROM questions WHERE player_id = ?`, playerID).Scan(&total)
	return int(total.Int64)
}

// HintState reports which hints have been used on a round.
func (g *Game) HintState(ctx context.Context, roundID, playerID int) (fifty, fingerprint bool, err error) {
	var f, fp int
	err = g.DB.QueryRowContext(ctx,
		`SELECT hint_fifty, hint_fingerprint FROM questions WHERE id = ? AND player_id = ?`,
		roundID, playerID).Scan(&f, &fp)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, ErrRoundNotFound
	}
	return f == 1, fp == 1, err
}

// RoundOptions loads the display options for a round (no answer marking).
func (g *Game) RoundOptions(ctx context.Context, roundID int) []Option {
	var qt, optsJSON string
	var droppedJSON sql.NullString
	var userID sql.NullInt64
	err := g.DB.QueryRowContext(ctx,
		`SELECT question_type, options, hint_dropped, user_id FROM questions WHERE id = ?`, roundID).
		Scan(&qt, &optsJSON, &droppedJSON, &userID)
	if err != nil {
		return nil
	}
	var ids []int
	_ = json.Unmarshal([]byte(optsJSON), &ids)
	if droppedJSON.Valid && droppedJSON.String != "" {
		var dropped []int
		_ = json.Unmarshal([]byte(droppedJSON.String), &dropped)
		ds := map[int]bool{}
		for _, id := range dropped {
			ds[id] = true
		}
		var kept []int
		for _, id := range ids {
			if !ds[id] {
				kept = append(kept, id)
			}
		}
		ids = kept
	}
	return g.optionsByIDs(ctx, optionKind(qt), ids, anchorInt(userID))
}
