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
// bonus rows link to their main round via bonus_of.
const (
	QWhoWatched      = "who_watched"
	QWhoDidntWatch   = "who_didnt_watch"
	QWhichWatched    = "which_watched"
	QBonusRequested  = "bonus_requested"
	QBonusOtherWatch = "bonus_other_watcher"
	QBonusOtherTitle = "bonus_other_title"
	QWhoRequested    = "who_requested"
	QBonusOtherReq   = "bonus_other_requested"
	QBonusCount      = "bonus_count"
	QHeadToHead      = "head_to_head"

	// KindNumeric: integer options (the count bonus). Synthetic ids keep
	// them disjoint from media/user rowids: 1000000 + value.
	KindNumeric = "numeric"

	// numericIDOffset keeps synthetic numeric option ids far above any
	// real rowid (the world is hundreds of rows; six digits is plenty).
	numericIDOffset = 1000000

	// matchupWindowMin/Max: fairness window for head_to_head pairs.
	matchupWindowMin = 1
	matchupWindowMax = 2

	// bonusOptions is the fixed option count for bonus questions —
	// deliberately easier than main questions.
	bonusOptions = 4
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
	IsBonus     bool
}

// Fingerprint is the "this person also watched…" hint payload.
type Fingerprint struct {
	Title      string
	Year       int
	PosterPath string
}

// BonusOffer is attached to a reveal when the data supports a bonus.
type BonusOffer struct {
	RoundID int
	Prompt  string
	Options []Option
	// Type/TypeLabel identify the bonus grain so the card and its result
	// carry the same question-type chip the recap uses (spec 20261214 C3).
	Type      string
	TypeLabel string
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
	// Bonus (nil when none is supportable).
	Bonus *BonusOffer
}

// GuessResult is what one guess submission produces. A non-final result is
// a wrong guess with attempts remaining: the answer is NOT revealed.
type GuessResult struct {
	Final        bool
	Bonus        bool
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
	case QWhichWatched, QBonusOtherTitle, QBonusOtherReq, QHeadToHead:
		return KindMedia // title-namespace questions
	case QBonusCount:
		return KindNumeric
	}
	return KindUser
}

// countBucketWeights (approved 20261214): the count bonus draws its
// ANSWER bucket first, so the question's shape is designed rather than
// inherited from a catalog that is ~48% zero-watchers. Zero is the spice,
// not the meal; 3+ is the most common bucket by design. Pairs: bucket, weight.
var countBucketWeights = []int{0, 20, 1, 25, 2, 25, 3, 30}

// countBucket folds a watcher count into a weight-table bucket (3+ => 3).
func countBucket(n int) int {
	if n > 3 {
		return 3
	}
	return n
}

// roundSeenUnion: media ids already presented in this player's CURRENT
// round — as a subject (media_id) or as an option of a title-namespace
// question. Content identity is (content, type); a title re-entering the
// same round through a different question type is a repeat (playtest feedback
// 20261214; playtest leak: a head_to_head option re-entering the next
// main's candidate pool).
const roundSeenUnion = `
	(SELECT q2.media_id FROM questions q2
	 WHERE q2.player_id = ? AND q2.round_id = ?
	   AND q2.media_id IS NOT NULL
	 UNION
	 SELECT json_each.value FROM questions q2, json_each(q2.options)
	 WHERE q2.player_id = ? AND q2.round_id = ?
	   AND q2.question_type IN ('which_watched','head_to_head'))`

const roundSubjectExclusionMedia = "AND m.id NOT IN " + roundSeenUnion
const roundSubjectExclusionWatched = "AND uw.media_id NOT IN " + roundSeenUnion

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
			WHERE r.player_id = ? AND r.question_type IN ('which_watched','bonus_other_title')
			UNION ALL
			SELECT ja.value FROM questions r, json_each(r.answer_ids) ja
			WHERE r.player_id = ? AND r.question_type IN ('which_watched','bonus_other_title')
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
	       OR (r2.question_type IN ('which_watched','bonus_other_title')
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
func (g *Game) eligibleTitles(ctx context.Context, playerID, roundID int) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT m.id FROM media m
		WHERE m.meta_synced_at IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM user_watched uw JOIN users u ON u.id = uw.user_id
			WHERE uw.media_id = m.id AND uw.watched = 1
			  AND u.deleted = 0 AND u.opted_out = 0)
`+roundSubjectExclusionMedia+`
		ORDER BY (`+presentedSubquery+`) ASC, RANDOM()`,
		playerID, roundID, playerID, roundID, playerID)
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
	}
	return false
}

// NewQuestion serves the player's next main question: an unanswered
// in-progress round is re-served as-is (idempotent); otherwise the
// least-recently-used eligible structure fires.
func (g *Game) NewQuestion(ctx context.Context, playerID int) (Question, error) {
	var existingID int
	err := g.DB.QueryRowContext(ctx, `
		SELECT id FROM questions
		WHERE player_id = ? AND bonus_of IS NULL AND answered_at IS NULL
		ORDER BY id LIMIT 1`, playerID).Scan(&existingID)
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

	types := MainTypes()
	var available []string
	counts := map[string]int{}
	rows, err := g.DB.QueryContext(ctx, `
		SELECT question_type, count(*) FROM questions
		WHERE player_id = ? AND answered_at IS NOT NULL AND bonus_of IS NULL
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
	for _, qt := range types {
		if g.structureAvailable(ctx, qt) {
			available = append(available, qt)
		}
	}
	if len(available) == 0 {
		return Question{}, ErrNoRounds
	}
	// Mix weighting (design policy 20261214): with watch material present,
	// requested mains are rare spice — roughly one deal in N, independent
	// of historical counts. A count-based penalty loses to a veteran
	// world's hundreds of answered watch rows (playtest: "I'm ONLY seeing
	// Who requested this"), so the gate is a probability, not a count.
	weighted := make(map[string]int, len(available))
	for _, qt := range available {
		weighted[qt] = counts[qt]
	}
	g.rand().Shuffle(len(available), func(i, j int) {
		available[i], available[j] = available[j], available[i]
	})
	best := available[0]
	for _, qt := range available[1:] {
		if weighted[qt] < weighted[best] {
			best = qt
		}
	}
	// Builder-failure fallback: walk the rotation weighted-least-used
	// first; a type that runs dry for this player right now (freshness
	// exhausted, too few options) yields to the next type instead of
	// failing the deal — the honest "if we need them" path for requested
	// mains when the watch pool dries up.
	order := []string{best}
	rest := make([]string, 0, len(available)-1)
	for _, qt := range available {
		if qt != best {
			rest = append(rest, qt)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool {
		return weighted[rest[i]] < weighted[rest[j]]
	})
	order = append(order, rest...)

	// Mix weighting (design policy 20261214): with watch material present,
	// requested mains are rare spice — roughly one deal in N, independent
	// of historical counts. The skip is a PASS ORDER, not a pre-filter:
	// requested is walked last when alternatives exist, and still gets
	// its own pass when they all run dry (starvation guard, playtest).
	skipRequested := g.structureAvailable(ctx, QWhoWatched) &&
		g.rand().Intn(requestedMainEvery) != 0
	passes := [][]string{order}
	if skipRequested {
		noReq, onlyReq := []string{}, []string{}
		for _, qt := range order {
			if qt == QWhoRequested {
				onlyReq = append(onlyReq, qt)
			} else {
				noReq = append(noReq, qt)
			}
		}
		passes = [][]string{noReq, onlyReq}
	}
	for _, pass := range passes {
		for _, qt := range pass {
			q, err := g.buildMain(ctx, qt, playerID, roundID)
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

// requestedMainEvery gates requested mains to ~1 deal in N while watch
// material exists (see mix weighting above). Tuning knob is this constant.
const requestedMainEvery = 8

// buildMain dispatches one main question type.
func (g *Game) buildMain(ctx context.Context, qt string, playerID, roundID int) (Question, error) {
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
	titles, err := g.eligibleTitles(ctx, playerID, roundID)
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
func (g *Game) requestedTitles(ctx context.Context, playerID, roundID int) ([]int, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT m.id FROM media m
		WHERE m.meta_synced_at IS NOT NULL
		  AND EXISTS (
			SELECT 1 FROM requests r JOIN users u ON u.id = r.requested_by
			WHERE r.media_id = m.id AND r.deleted = 0 AND r.status <> 3
			  AND u.deleted = 0 AND u.opted_out = 0)
`+roundSubjectExclusionMedia+`
		ORDER BY (`+presentedSubquery+`) ASC, RANDOM()`,
		playerID, roundID, playerID, roundID, playerID)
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
	titles, err := g.requestedTitles(ctx, playerID, roundID)
	if err != nil || len(titles) == 0 {
		return Question{}, ErrNoRounds
	}
	mediaID := titles[0]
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
	userID := featured[g.rand().Intn(len(featured))]
	watched, err := g.titlesWatchedBy(ctx, userID)
	if err != nil || len(watched) < 2 {
		return Question{}, ErrNoRounds
	}
	// Titles already dealt this round are off the menu: the same subject
	// twice in one round reads as a duplicate question (playtest).
	roundSeen := map[int]bool{}
	rrows, err := g.DB.QueryContext(ctx, `
		SELECT media_id FROM questions
		WHERE player_id = ? AND round_id = ? AND media_id IS NOT NULL`,
		playerID, roundID)
	if err != nil {
		return Question{}, err
	}
	for rrows.Next() {
		var id int
		if err := rrows.Scan(&id); err == nil {
			roundSeen[id] = true
		}
	}
	rrows.Close()
	// Answers prefer titles this player has not been shown before — the
	// same two answers recycling is the "same questions over and over"
	// feeling (playtest). Presented ones only top up when fresh runs out.
	presented, err := g.presentedMedia(ctx, playerID)
	if err != nil {
		return Question{}, err
	}
	var fresh, seenWatched []int
	for _, t := range watched {
		// title-namespace options count as presented too (same rule as the
		// SQL exclusion above)
		orows, oerr := g.DB.QueryContext(ctx, `
		SELECT options FROM questions
		WHERE player_id = ? AND round_id = ?
		  AND question_type IN ('which_watched','head_to_head')`,
			playerID, roundID)
		if oerr == nil {
			for orows.Next() {
				var blob string
				if orows.Scan(&blob) == nil {
					var ids []int
					_ = json.Unmarshal([]byte(blob), &ids)
					for _, id := range ids {
						roundSeen[id] = true
					}
				}
			}
			orows.Close()
		}
		if roundSeen[t] {
			continue
		}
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
	// Round-dedup can empty the candidate list; deal nothing rather than
	// a question with no honest answer set.
	if len(answerTitles) == 0 {
		return Question{}, ErrNoRounds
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
`+roundSubjectExclusionWatched+`
		GROUP BY uw.media_id
		HAVING count(DISTINCT uw.user_id) >= %d
		ORDER BY (`+presentedSubquery+`) ASC, RANDOM() LIMIT 1`,
		minInversionViewers), playerID, roundID, playerID, roundID,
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
	isBonus := strings.HasPrefix(qt, "bonus_")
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
		IsBonus:     isBonus,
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
		IsBonus:     strings.HasPrefix(qt, "bonus_"),
		Options:     g.optionsByIDs(ctx, optionKind(qt), optionIDs, anchorInt(userID)),
		AnswerIDs:   answerIDs,
		MaxAttempts: g.maxGuesses(),
	}
	if q.IsBonus {
		q.MaxAttempts = 1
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
						parts = append(parts, fmt.Sprintf("S%d", s))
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
	isBonus := strings.HasPrefix(qt, "bonus_")
	attemptsNew := attempts + 1
	answerSet := map[int]bool{}
	for _, id := range answerIDs {
		answerSet[id] = true
	}
	correct := answerSet[guessID]
	now := g.now().Format(time.RFC3339Nano)

	if correct {
		points := 25 // bonus default; main questions recompute below
		streak := 0
		if !isBonus {
			base := 100
			if attemptsNew >= 2 {
				base = 50
			}
			if bp := BasePointsFor(qt); bp > 0 {
				base = bp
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
		if !isBonus {
			_ = g.endRoundForQuestion(ctx, roundID)
			anchor := 0
			if qt == QWhoWatched {
				anchor = guessID // the correct pick names the bonus anchor
			}
			reveal.Bonus = g.offerBonus(ctx, roundID, playerID, qt, mediaID, anchor)
		}
		return GuessResult{Final: true, Bonus: isBonus, Reveal: reveal}, nil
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
		if !isBonus {
			_ = g.endRoundForQuestion(ctx, roundID)
			reveal.Bonus = g.offerBonus(ctx, roundID, playerID, qt, mediaID, 0)
		}
		return GuessResult{Final: true, Bonus: isBonus, Reveal: reveal}, nil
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

// offerBonus resolves the bonus for a finalized main: the per-main-type
// ladder first, then the count bonus as the final rung (spec
// 20261214-count-and-head-to-head) — it can attach to any main because its
// subject is a different title entirely.
func (g *Game) offerBonus(ctx context.Context, mainRoundID, playerID int, qt string, mediaID sql.NullInt64, bonusAnchor int) *BonusOffer {
	if b := g.offerBonusLadder(ctx, mainRoundID, playerID, qt, mediaID, bonusAnchor); b != nil {
		return b
	}
	var mid int
	if mediaID.Valid {
		mid = int(mediaID.Int64)
	}
	return g.buildBonusCountFor(ctx, playerID, mainRoundID, mid)
}

func (g *Game) offerBonusLadder(ctx context.Context, mainRoundID, playerID int, qt string, mediaID sql.NullInt64, bonusAnchor int) *BonusOffer {
	var existing int
	err := g.DB.QueryRowContext(ctx,
		`SELECT id FROM questions WHERE bonus_of = ?`, mainRoundID).Scan(&existing)
	if err == nil {
		q, err := g.loadQuestion(ctx, existing, playerID)
		if err != nil {
			return nil
		}
		return &BonusOffer{RoundID: q.ID, Prompt: bonusPrompt(q.Type), Options: q.Options,
			Type: q.Type, TypeLabel: typeName(q.Type)}
	}
	var mid int
	if mediaID.Valid {
		mid = int(mediaID.Int64)
	}
	// Ladder per main type (spec 20261214-request-weighting-and-bonus-
	// ladder): structure-native bonuses first, then the request-grain
	// "what else has this person requested?" rung, then the requester
	// bonus only where it stays honest. A requested bonus against the
	// main's own media is forbidden for who_requested mains — that would
	// repeat the question the reveal just answered (playtest no-no).
	firstAnswer := func() int {
		var ansJSON string
		_ = g.DB.QueryRowContext(ctx,
			`SELECT answer_ids FROM questions WHERE id = ?`, mainRoundID).Scan(&ansJSON)
		var ids []int
		_ = json.Unmarshal([]byte(ansJSON), &ids)
		if len(ids) > 0 {
			return ids[0]
		}
		return 0
	}
	switch qt {
	case QWhichWatched:
		var anchor int
		_ = g.DB.QueryRowContext(ctx, `SELECT user_id FROM questions WHERE id = ?`, mainRoundID).Scan(&anchor)
		if b := g.buildBonusOtherTitleFor(ctx, mainRoundID, playerID, anchor, 0); b != nil {
			return b
		}
		if b := g.buildBonusOtherRequestedFor(ctx, mainRoundID, playerID, anchor, 0); b != nil {
			return b
		}
	case QWhoWatched:
		// "Who was the OTHER watcher?" is retired: the reveal already
		// names every correct answer, so it would be a freebie (playtest).
		// The honest bonuses are "what else has this person watched?"
		// then "what else has this person requested?" — anchored on the
		// player's correct pick, else the first answer.
		if bonusAnchor == 0 {
			bonusAnchor = firstAnswer()
		}
		if bonusAnchor != 0 {
			if b := g.buildBonusOtherTitleFor(ctx, mainRoundID, playerID, bonusAnchor, mid); b != nil {
				return b
			}
			if b := g.buildBonusOtherRequestedFor(ctx, mainRoundID, playerID, bonusAnchor, mid); b != nil {
				return b
			}
		}
		// Fallback. Single watcher: the requester bonus is a near
		// sure-thing, so keep it only when the watcher didn't request it;
		// with nothing honest left, offer no bonus at all.
		watchers, err := g.watchersOf(ctx, mid)
		if err == nil && len(watchers) == 1 {
			var requester int
			err := g.DB.QueryRowContext(ctx, `
				SELECT requested_by FROM requests
				WHERE media_id = ? AND deleted = 0 AND status <> 3
				ORDER BY created_at, id LIMIT 1`, mid).Scan(&requester)
			if err == nil && requester != watchers[0] {
				return g.buildBonusRequested(ctx, mainRoundID, playerID, mid)
			}
			return nil
		}
	case QWhoDidntWatch:
		if anchor := firstAnswer(); anchor != 0 {
			if b := g.buildBonusOtherRequestedFor(ctx, mainRoundID, playerID, anchor, mid); b != nil {
				return b
			}
		}
	case QWhoRequested:
		// The main already asked who requested this title: the only
		// honest bonus is what ELSE they requested, else none.
		if anchor := firstAnswer(); anchor != 0 {
			if b := g.buildBonusOtherRequestedFor(ctx, mainRoundID, playerID, anchor, mid); b != nil {
				return b
			}
		}
		return nil
	}
	return g.buildBonusRequested(ctx, mainRoundID, playerID, mid)
}

// buildBonusOtherRequestedFor: a bonus of "another title this person
// requested" — the request-grain analogue of buildBonusOtherTitleFor.
func (g *Game) buildBonusOtherRequestedFor(ctx context.Context, mainRoundID, playerID, anchorUser, excludeMedia int) *BonusOffer {
	if anchorUser == 0 {
		return nil
	}
	requested, err := g.titlesRequestedBy(ctx, anchorUser)
	if err != nil {
		return nil
	}
	var candidates []int
	for _, t := range requested {
		if t == excludeMedia {
			continue
		}
		candidates = append(candidates, t)
	}
	// Fresh first: a bonus about an already-shown title is the recycled-
	// question feel playtest flagged.
	presented, err := g.presentedMedia(ctx, playerID)
	if err != nil {
		return nil
	}
	var fresh []int
	for _, t := range candidates {
		if !presented[t] {
			fresh = append(fresh, t)
		}
	}
	candidates = fresh
	if len(candidates) == 0 {
		return nil
	}
	// Bonuses carry the reduced fixed option set (bonusOptions), not the
	// main-question count — playtest: six buttons on a bonus.
	decoys, err := g.unrequestedTitlesBy(ctx, anchorUser, bonusOptions-1, presented)
	if err != nil {
		return nil
	}
	ids := append([]int{candidates[0]},
		g.pickFrom(ctx, decoys, bonusOptions-1, map[int]bool{candidates[0]: true})...)
	if len(ids) < 2 {
		return nil
	}
	prompt := bonusPrompt(QBonusOtherReq)
	if excludeMedia != 0 {
		var name string
		_ = g.DB.QueryRowContext(ctx, `
			SELECT COALESCE(NULLIF(display_name_override,''), display_name)
			FROM users WHERE id = ?`, anchorUser).Scan(&name)
		prompt = "Bonus — what else has " + name + " requested?"
	}
	q, err := g.insertQuestion(ctx, playerID, QBonusOtherReq, 0, anchorUser, ids,
		candidates[:1], g.roundOfQuestion(ctx, mainRoundID))
	if err != nil {
		return nil
	}
	g.linkBonus(ctx, q.ID, mainRoundID)
	return &BonusOffer{RoundID: q.ID, Prompt: prompt, Options: q.Options,
		Type: QBonusOtherReq, TypeLabel: typeName(QBonusOtherReq)}
}

// seenMediaThisRound: media ids already dealt as a subject or option in the
// player's current round — the within-round dedup set (playtest feedback:
// content identity is (content, type); a repeat inside one round is never
// a fresh question).
func (g *Game) seenMediaThisRound(ctx context.Context, playerID, roundID int) map[int]bool {
	seen := map[int]bool{}
	rows, err := g.DB.QueryContext(ctx, `
		SELECT media_id FROM questions
		WHERE player_id = ? AND round_id = ? AND media_id IS NOT NULL`, playerID, roundID)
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
	// Title-namespace options count as seen too (a title shown as an
	// option this round is not fresh material for a new question).
	orows, err := g.DB.QueryContext(ctx, `
		SELECT options FROM questions
		WHERE player_id = ? AND round_id = ?
		  AND question_type IN ('which_watched','head_to_head')`, playerID, roundID)
	if err != nil {
		return seen
	}
	defer orows.Close()
	for orows.Next() {
		var blob string
		if orows.Scan(&blob) != nil {
			continue
		}
		var ids []int
		_ = json.Unmarshal([]byte(blob), &ids)
		for _, id := range ids {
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
func (g *Game) buildHeadToHead(ctx context.Context, playerID, roundID int) (Question, error) {
	seen := g.seenMediaThisRound(ctx, playerID, roundID)
	counts := g.watcherCounts(ctx)
	var cands []int
	for _, id := range g.titledMedia(ctx) {
		if seen[id] {
			continue
		}
		cands = append(cands, id)
	}
	g.rand().Shuffle(len(cands), func(i, j int) { cands[i], cands[j] = cands[j], cands[i] })
	for _, a := range cands {
		ca, okA := counts[a]
		if !okA {
			ca = 0
		}
		var partners []int
		for _, b := range cands {
			if b == a || seen[b] {
				continue
			}
			cb, okB := counts[b]
			if !okB {
				cb = 0
			}
			d := ca - cb
			if d < 0 {
				d = -d
			}
			if d >= matchupWindowMin && d <= matchupWindowMax {
				partners = append(partners, b)
			}
		}
		if len(partners) == 0 {
			continue
		}
		b := partners[g.rand().Intn(len(partners))]
		cb := counts[b]
		ca2 := ca
		more := g.rand().Intn(2) == 0
		var answerID int
		if (more && ca2 > cb) || (!more && ca2 < cb) {
			answerID = a
		} else {
			answerID = b
		}
		opts := []int{a, b}
		g.rand().Shuffle(len(opts), func(i, j int) { opts[i], opts[j] = opts[j], opts[i] })
		return g.insertQuestion(ctx, playerID, QHeadToHead, 0, 0, opts, []int{answerID}, roundID)
	}
	return Question{}, ErrNoRounds
}

// buildBonusCountFor: "how many people watched this?" — the count bonus.
// The answer bucket is drawn FIRST from countBucketWeights (playtest feedback: the
// answer's variety is designed, not inherited), then a title from that
// bucket; empty buckets fall back in weight order, then to any candidate.
// Options are four distinct integers (numeric id space); the reveal never
// prints a count on a main, so this fact has exactly one home.
func (g *Game) buildBonusCountFor(ctx context.Context, playerID, roundID, mainMediaID int) *BonusOffer {
	seen := g.seenMediaThisRound(ctx, playerID, roundID)
	delete(seen, mainMediaID) // the main's own title is excluded below anyway
	counts := g.watcherCounts(ctx)
	byBucket := map[int][]int{}
	var all []int
	for _, id := range g.titledMedia(ctx) {
		if seen[id] || id == mainMediaID {
			continue
		}
		n := counts[id]
		b := countBucket(n)
		byBucket[b] = append(byBucket[b], id)
		all = append(all, id)
	}
	if len(all) == 0 {
		return nil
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
		if len(values) == bonusOptions {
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
	for len(values) < bonusOptions {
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
	q, err := g.insertQuestion(ctx, playerID, QBonusCount, 0, 0, opts, answer, roundID)
	if err != nil {
		return nil
	}
	if _, uerr := g.DB.ExecContext(ctx,
		`UPDATE questions SET bonus_of = ? WHERE id = ?`, roundID, q.ID); uerr != nil {
		return nil
	}
	return &BonusOffer{RoundID: q.ID, Prompt: bonusPrompt(QBonusCount), Options: q.Options,
		Type: QBonusCount, TypeLabel: typeName(QBonusCount)}
}

func bonusPrompt(qt string) string {
	switch qt {
	case QBonusOtherWatch:
		return "Bonus — who was the OTHER person who watched this?"
	case QBonusOtherTitle:
		return "Bonus — which OTHER title did they watch?"
	case QBonusOtherReq:
		return "Bonus — what else has this person requested?"
	case QBonusCount:
		return "Bonus — how many people watched this?"
	default:
		return "Bonus — who requested this?"
	}
}

// buildBonusOtherTitleFor: a bonus of "another title this person watched",
// anchored on anchorUser. excludeMedia (0 for the which_watched case, where
// the current title is already among the round's options) keeps the title
// being asked about out of the candidate set. The prompt is personalized
// with the person's name when anchored on a watcher (single-watcher case).
func (g *Game) buildBonusOtherTitleFor(ctx context.Context, mainRoundID, playerID, anchorUser, excludeMedia int) *BonusOffer {
	if anchorUser == 0 {
		return nil
	}
	// inMain only applies when the main round's options live in the MEDIA
	// namespace (which_watched). For the single-watcher who_watched case
	// the options are PLAYER ids — excluding candidates by them would
	// collide across namespaces (media 3 dropped because player 3 was an
	// option). excludeMedia covers the title being asked about instead.
	var mainQT string
	_ = g.DB.QueryRowContext(ctx, `SELECT question_type FROM questions WHERE id = ?`, mainRoundID).Scan(&mainQT)
	inMain := map[int]bool{}
	if mainQT == QWhichWatched {
		for _, id := range g.roundOptionIDs(ctx, mainRoundID) {
			inMain[id] = true
		}
	}
	watched, err := g.titlesWatchedBy(ctx, anchorUser)
	if err != nil {
		return nil
	}
	var candidates []int
	for _, t := range watched {
		if inMain[t] || t == excludeMedia {
			continue
		}
		candidates = append(candidates, t)
	}
	// Fresh first: a bonus about an already-shown title is exactly the
	// recycled-question feel playtest flagged.
	presented, err := g.presentedMedia(ctx, playerID)
	if err != nil {
		return nil
	}
	var fresh []int
	for _, t := range candidates {
		if !presented[t] {
			fresh = append(fresh, t)
		}
	}
	candidates = fresh
	if len(candidates) == 0 {
		return nil
	}
	// Shuffle: the correct answer must not be the lowest media_id (the
	// first title ever synced) — playtest saw "what else has X watched?"
	// repeat the same movie forever.
	g.rand().Shuffle(len(candidates), func(i, j int) {
		candidates[i], candidates[j] = candidates[j], candidates[i]
	})
	decoys, err := g.unwatchedTitlesBy(ctx, anchorUser, bonusOptions, presented)
	if err != nil {
		return nil
	}
	ids := append([]int{candidates[0]},
		g.pickFrom(ctx, decoys, bonusOptions-1, map[int]bool{candidates[0]: true})...)
	if len(ids) < 2 {
		return nil
	}
	prompt := bonusPrompt(QBonusOtherTitle)
	if excludeMedia != 0 {
		var name string
		_ = g.DB.QueryRowContext(ctx, `
			SELECT COALESCE(NULLIF(display_name_override,''), display_name)
			FROM users WHERE id = ?`, anchorUser).Scan(&name)
		prompt = "Bonus — what else has " + name + " watched?"
	}
	q, err := g.insertQuestion(ctx, playerID, QBonusOtherTitle, 0, anchorUser, ids,
		candidates[:1], g.roundOfQuestion(ctx, mainRoundID))
	if err != nil {
		return nil
	}
	g.linkBonus(ctx, q.ID, mainRoundID)
	return &BonusOffer{RoundID: q.ID, Prompt: prompt, Options: q.Options,
		Type: QBonusOtherTitle, TypeLabel: typeName(QBonusOtherTitle)}
}

// buildBonusRequested: the earliest requester of the title.
func (g *Game) buildBonusRequested(ctx context.Context, mainRoundID, playerID, mediaID int) *BonusOffer {
	if mediaID == 0 {
		return nil
	}
	var requester int
	err := g.DB.QueryRowContext(ctx, `
		SELECT requested_by FROM requests
		WHERE media_id = ? AND deleted = 0 AND status <> 3
		ORDER BY created_at, id LIMIT 1`, mediaID).Scan(&requester)
	if err != nil {
		return nil
	}
	others, err := g.activeUsers(ctx)
	if err != nil {
		return nil
	}
	active := map[int]bool{}
	for _, u := range others {
		active[u] = true
	}
	if !active[requester] {
		return nil
	}
	ids := append([]int{requester},
		g.pickFrom(ctx, others, bonusOptions-1, map[int]bool{requester: true})...)
	if len(ids) < 2 {
		return nil
	}
	q, err := g.insertQuestion(ctx, playerID, QBonusRequested, mediaID, 0, ids,
		[]int{requester}, g.roundOfQuestion(ctx, mainRoundID))
	if err != nil {
		return nil
	}
	g.linkBonus(ctx, q.ID, mainRoundID)
	return &BonusOffer{RoundID: q.ID, Prompt: bonusPrompt(q.Type), Options: q.Options,
		Type: q.Type, TypeLabel: typeName(q.Type)}
}

func (g *Game) roundOptionIDs(ctx context.Context, roundID int) []int {
	var optsJSON string
	_ = g.DB.QueryRowContext(ctx, `SELECT options FROM questions WHERE id = ?`, roundID).Scan(&optsJSON)
	var ids []int
	_ = json.Unmarshal([]byte(optsJSON), &ids)
	return ids
}

func (g *Game) linkBonus(ctx context.Context, bonusID, mainID int) {
	_, _ = g.DB.ExecContext(ctx, `UPDATE questions SET bonus_of = ? WHERE id = ?`, mainID, bonusID)
}

// ---------------------------------------------------------------- hints ----

// UseHint applies the 50/50 hint: removes about half the options, always
// keeping at least one correct option. Returns the remaining options.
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
		  AND bonus_of IS NULL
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
