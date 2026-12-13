package game

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// ErrMatchComplete is returned by NewQuestion when the player's latest match
// has ended and no open match exists: the web layer renders the recap
// instead of a question. "Play again" starts a fresh match via StartMatch.
var ErrMatchComplete = errors.New("match complete")

// ---------------------------------------------------------------- lifecycle --

// StartMatch returns the player's open match, creating one if needed.
// Idempotent: repeated calls return the same match id.
func (g *Game) StartMatch(ctx context.Context, playerID int) (int, error) {
	var id int
	err := g.DB.QueryRowContext(ctx, `
		SELECT id FROM matches
		WHERE player_id = ? AND ended_at IS NULL
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	res, err := g.DB.ExecContext(ctx,
		`INSERT INTO matches (player_id, started_at) VALUES (?, ?)`,
		playerID, g.now().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	id64, _ := res.LastInsertId()
	return int(id64), nil
}

// DealQuestion is the web layer's single entry point for "give me the next
// thing to look at". It returns exactly one of:
//   - a question (open match, or first-ever deal which starts a match), or
//   - a recap (no open match, but the player has match history).
//
// The continue-vs-recap decision lives HERE, not in the handler: a handler
// that blindly started matches would paper over finished ones and the recap
// would never surface. "Play again" goes through StartMatch explicitly
// (POST /match/start), which is what distinguishes it from this path.
func (g *Game) DealQuestion(ctx context.Context, playerID int) (Question, *Recap, error) {
	q, err := g.NewQuestion(ctx, playerID)
	if err == nil {
		return q, nil, nil
	}
	if !errors.Is(err, ErrMatchComplete) {
		return Question{}, nil, err
	}
	var matches int
	if err := g.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM matches WHERE player_id = ?`, playerID).Scan(&matches); err != nil {
		return Question{}, nil, err
	}
	if matches > 0 {
		r, err := g.MatchRecap(ctx, playerID)
		if err != nil {
			return Question{}, nil, err
		}
		return Question{}, &r, nil
	}
	// First-ever deal: start the first match, then deal into it.
	if _, err := g.StartMatch(ctx, playerID); err != nil {
		return Question{}, nil, err
	}
	q, err = g.NewQuestion(ctx, playerID)
	if err != nil {
		return Question{}, nil, err
	}
	return q, nil, nil
}

// openMatchID returns the player's open (not-yet-ended) match, if any.
func (g *Game) openMatchID(ctx context.Context, playerID int) (int, bool, error) {
	var id int
	err := g.DB.QueryRowContext(ctx, `
		SELECT id FROM matches
		WHERE player_id = ? AND ended_at IS NULL
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// matchLen is the number of MAIN questions per match. Bonus rounds ride
// along with their main round and never consume a slot.
func (g *Game) matchLen() int {
	if g.MatchQuestions < 3 {
		return 5
	}
	if g.MatchQuestions > 1000 {
		return 1000
	}
	return g.MatchQuestions
}

// endMatchIfNeeded closes the match once its target number of main rounds
// is finalized. Called after every finalizing guess.
func (g *Game) endMatchIfNeeded(ctx context.Context, matchID int) error {
	if matchID == 0 {
		return nil
	}
	var done int
	err := g.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM rounds
		WHERE match_id = ? AND answered_at IS NOT NULL AND bonus_of IS NULL`,
		matchID).Scan(&done)
	if err != nil {
		return err
	}
	if done < g.matchLen() {
		return nil
	}
	_, err = g.DB.ExecContext(ctx,
		`UPDATE matches SET ended_at = ? WHERE id = ? AND ended_at IS NULL`,
		g.now().Format(time.RFC3339Nano), matchID)
	return err
}

// matchOfRound returns the match a round belongs to (0 when untagged).
func (g *Game) matchOfRound(ctx context.Context, roundID int) int {
	var m sql.NullInt64
	_ = g.DB.QueryRowContext(ctx,
		`SELECT match_id FROM rounds WHERE id = ?`, roundID).Scan(&m)
	if !m.Valid {
		return 0
	}
	return int(m.Int64)
}

// endMatchForRound closes the player's match if the given round belonged to
// one and its finalization hit the target.
func (g *Game) endMatchForRound(ctx context.Context, roundID int) error {
	var matchID sql.NullInt64
	err := g.DB.QueryRowContext(ctx,
		`SELECT match_id FROM rounds WHERE id = ?`, roundID).Scan(&matchID)
	if err != nil {
		return err
	}
	if !matchID.Valid {
		return nil
	}
	return g.endMatchIfNeeded(ctx, int(matchID.Int64))
}

// ------------------------------------------------------------------- recap ---

// RecapTypeRow is per-question-type accuracy for one match and all-time.
type RecapTypeRow struct {
	Type, Label            string
	MatchCorrect, MatchTotal int
	AllCorrect, AllTotal     int
	MatchPct, AllPct         int
}

// RecapPeer is the "who are you most like?" result.
type RecapPeer struct {
	Name string
	Line string
}

// Recap is everything the end-of-match screen shows.
type Recap struct {
	MatchID, Target         int
	Points, Correct, Total  int
	FirstTry, BestStreak    int
	Hints                   int
	Types                   []RecapTypeRow
	Worst                   string // all-time toughest type label, "" if none
	Peer                    *RecapPeer
	Fact                    string
}

var recapTypeOrder = []string{QWhoWatched, QWhoDidntWatch, QWhichWatched}

var recapTypeLabels = map[string]string{
	QWhoWatched:    "Who-Watched",
	QWhoDidntWatch: "Who-Didn't-Watch",
	QWhichWatched:  "Which-Watched",
}

// MatchRecap builds the recap for the player's most recent ENDED match.
func (g *Game) MatchRecap(ctx context.Context, playerID int) (Recap, error) {
	var matchID int
	err := g.DB.QueryRowContext(ctx, `
		SELECT id FROM matches
		WHERE player_id = ? AND ended_at IS NOT NULL
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&matchID)
	if errors.Is(err, sql.ErrNoRows) {
		return Recap{}, ErrMatchComplete
	}
	if err != nil {
		return Recap{}, err
	}
	r := Recap{MatchID: matchID, Target: g.matchLen()}

	// Scorecard.
	err = g.DB.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN correct = 1 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(points), 0),
		       COALESCE(SUM(CASE WHEN correct = 1 AND attempts = 1 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(hint_used), 0)
		FROM rounds
		WHERE match_id = ? AND answered_at IS NOT NULL AND bonus_of IS NULL`,
		matchID).Scan(&r.Total, &r.Correct, &r.Points, &r.FirstTry, &r.Hints)
	if err != nil {
		return Recap{}, err
	}

	// Best first-try streak: longest run of consecutive finalized main
	// rounds (created_at order) that were correct on the first attempt.
	rows, err := g.DB.QueryContext(ctx, `
		SELECT correct, attempts FROM rounds
		WHERE match_id = ? AND answered_at IS NOT NULL AND bonus_of IS NULL
		ORDER BY created_at, id`, matchID)
	if err != nil {
		return Recap{}, err
	}
	streak, best := 0, 0
	for rows.Next() {
		var correct, attempts int
		if err := rows.Scan(&correct, &attempts); err != nil {
			rows.Close()
			return Recap{}, err
		}
		if correct == 1 && attempts == 1 {
			streak++
			if streak > best {
				best = streak
			}
		} else {
			streak = 0
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Recap{}, err
	}
	r.BestStreak = best

	// Per-type accuracy: this match and all-time (all finalized main rounds,
	// including legacy rows with no match).
	for _, qt := range recapTypeOrder {
		row := RecapTypeRow{Type: qt, Label: recapTypeLabels[qt]}
		if err := g.DB.QueryRowContext(ctx, `
			SELECT COUNT(*),
			       COALESCE(SUM(CASE WHEN correct = 1 THEN 1 ELSE 0 END), 0)
			FROM rounds
			WHERE match_id = ? AND question_type = ?
			  AND answered_at IS NOT NULL AND bonus_of IS NULL`,
			matchID, qt).Scan(&row.MatchTotal, &row.MatchCorrect); err != nil {
			return Recap{}, err
		}
		if err := g.DB.QueryRowContext(ctx, `
			SELECT COUNT(*),
			       COALESCE(SUM(CASE WHEN correct = 1 THEN 1 ELSE 0 END), 0)
			FROM rounds
			WHERE player_id = ? AND question_type = ?
			  AND answered_at IS NOT NULL AND bonus_of IS NULL`,
			playerID, qt).Scan(&row.AllTotal, &row.AllCorrect); err != nil {
			return Recap{}, err
		}
		if row.MatchTotal > 0 {
			row.MatchPct = int(math.Round(100 * float64(row.MatchCorrect) / float64(row.MatchTotal)))
		}
		if row.AllTotal > 0 {
			row.AllPct = int(math.Round(100 * float64(row.AllCorrect) / float64(row.AllTotal)))
		}
		r.Types = append(r.Types, row)
	}

	// All-time toughest type (meaningful sample only).
	worstPct, worstLabel := 101, ""
	for _, row := range r.Types {
		if row.AllTotal >= 10 && row.AllPct < worstPct {
			worstPct, worstLabel = row.AllPct, row.Label
		}
	}
	r.Worst = worstLabel

	// "Who are you most like?": closest all-time accuracy profile among
	// other active players with a meaningful sample. Compares question-type
	// accuracy only — never watch diaries (privacy posture §2).
	peer, line, err := g.closestPeer(ctx, playerID)
	if err != nil {
		return Recap{}, err
	}
	r.Peer = peer
	if peer != nil {
		r.Peer.Line = line
	}

	// "Did you know?": deterministic per match so a reload shows the same
	// fact.
	r.Fact = g.didYouKnow(ctx, matchID)
	return r, nil
}

// closestPeer finds the other active player whose all-time accuracy profile
// (one accuracy value per question type) is closest to the player's. Returns
// nil when no peer qualifies (sample too small, or nobody else plays).
func (g *Game) closestPeer(ctx context.Context, playerID int) (*RecapPeer, string, error) {
	profile := func(uid int) (map[string][2]int, int, bool) {
		// [2]int = {correct, total} per type; bool = sample >= 10 rounds.
		acc := map[string][2]int{}
		total := 0
		rows, err := g.DB.QueryContext(ctx, `
			SELECT question_type, COUNT(*),
			       COALESCE(SUM(CASE WHEN correct = 1 THEN 1 ELSE 0 END), 0)
			FROM rounds
			WHERE player_id = ? AND answered_at IS NOT NULL AND bonus_of IS NULL
			GROUP BY question_type`, uid)
		if err != nil {
			return nil, 0, false
		}
		for rows.Next() {
			var qt string
			var n, c int
			if err := rows.Scan(&qt, &n, &c); err == nil {
				acc[qt] = [2]int{c, n}
				total += n
			}
		}
		rows.Close()
		return acc, total, total >= 10
	}
	mine, _, mineOK := profile(playerID)
	if !mineOK {
		return nil, "", nil
	}

	type cand struct {
		id   int
		name string
		dist float64
		line string
	}
	var best *cand
	rows, err := g.DB.QueryContext(ctx, `
		SELECT id, COALESCE(NULLIF(display_name_override,''), display_name)
		FROM users
		WHERE id != ? AND deleted = 0 AND opted_out = 0
		ORDER BY id`, playerID)
	if err != nil {
		return nil, "", err
	}
	var ids []int
	var names []string
	for rows.Next() {
		var id int
		var name string
		if err := rows.Scan(&id, &name); err == nil {
			ids = append(ids, id)
			names = append(names, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}

	for i, uid := range ids {
		theirs, _, ok := profile(uid)
		if !ok {
			continue
		}
		// Shared types: both sides have at least one finalized round.
		var sum float64
		var shared int
		closestDiff, closestType, closestPct := 2.0, "", 0
		for _, qt := range recapTypeOrder {
			m, okM := mine[qt]
			o, okO := theirs[qt]
			if !okM || !okO || m[1] == 0 || o[1] == 0 {
				continue
			}
			mA := float64(m[0]) / float64(m[1])
			oA := float64(o[0]) / float64(o[1])
			d := math.Abs(mA - oA)
			sum += d
			shared++
			if d < closestDiff {
				closestDiff, closestType = d, qt
				closestPct = int(math.Round(100 * (mA + oA) / 2))
			}
		}
		if shared == 0 {
			continue
		}
		dist := sum / float64(shared)
		if best == nil || dist < best.dist || (dist == best.dist && uid < best.id) {
			best = &cand{
				id:   uid,
				name: names[i],
				dist: dist,
				line: fmt.Sprintf("You're most like %s — you both hover around %d%% on %s.",
					names[i], closestPct, recapTypeLabels[closestType]),
			}
		}
	}
	if best == nil {
		return nil, "", nil
	}
	return &RecapPeer{Name: best.name}, best.line, nil
}

// ------------------------------------------------------------------- facts ---

// didYouKnow picks one fact deterministically from the match id (so a recap
// reload shows the same fact). Facts are celebratory or collective; anything
// naming a player goes through the active-user filter (same rules as the
// leaderboard). Candidates the data cannot support are skipped.
func (g *Game) didYouKnow(ctx context.Context, matchID int) string {
	candidates := []func(context.Context) (string, bool){
		g.factTopWatcher,
		g.factMostWatchedTitle,
		g.factNightOwlShare,
		g.factAverageViewers,
		g.factMostRequestedTitle,
		g.factEarliestWatch,
	}
	var facts []string
	for _, f := range candidates {
		if s, ok := f(ctx); ok {
			facts = append(facts, s)
		}
	}
	if len(facts) == 0 {
		return "The data warehouse is empty — go watch something!"
	}
	return facts[matchID%len(facts)]
}

// factTopWatcher: the player who has watched the most distinct titles.
// Opted-out / deleted users never appear (privacy amendment §2).
func (g *Game) factTopWatcher(ctx context.Context) (string, bool) {
	var name string
	var n int
	err := g.DB.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(u.display_name_override,''), u.display_name),
		       COUNT(DISTINCT uw.media_id)
		FROM user_watched uw
		JOIN users u ON u.id = uw.user_id
		WHERE u.deleted = 0 AND u.opted_out = 0
		GROUP BY u.id
		ORDER BY COUNT(DISTINCT uw.media_id) DESC, u.id
		LIMIT 1`).Scan(&name, &n)
	if err != nil || n == 0 {
		return "", false
	}
	return fmt.Sprintf("%s has watched %d titles — #1 in the house.", name, n), true
}

func (g *Game) factMostWatchedTitle(ctx context.Context) (string, bool) {
	var title string
	var n int
	err := g.DB.QueryRowContext(ctx, `
		SELECT m.title, COUNT(DISTINCT uw.user_id)
		FROM user_watched uw
		JOIN media m ON m.id = uw.media_id AND m.meta_synced_at IS NOT NULL
		GROUP BY m.id
		ORDER BY COUNT(DISTINCT uw.user_id) DESC, m.title
		LIMIT 1`).Scan(&title, &n)
	if err != nil || n == 0 {
		return "", false
	}
	return fmt.Sprintf("%q has %d viewers — the most anyone has.", title, n), true
}

func (g *Game) factNightOwlShare(ctx context.Context) (string, bool) {
	var total, night int
	err := g.DB.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN CAST(substr(first_watched_at, 12, 2) AS INTEGER) < 5
			                     THEN 1 ELSE 0 END), 0)
		FROM user_watched
		WHERE first_watched_at IS NOT NULL AND length(first_watched_at) >= 13`).
		Scan(&total, &night)
	if err != nil || total == 0 || night == 0 {
		return "", false
	}
	pct := int(math.Round(100 * float64(night) / float64(total)))
	return fmt.Sprintf("%d%% of first watches happened between midnight and 5 a.m. — this house stays up late.", pct), true
}

func (g *Game) factAverageViewers(ctx context.Context) (string, bool) {
	var avg sql.NullFloat64
	err := g.DB.QueryRowContext(ctx, `
		SELECT AVG(c) FROM (
			SELECT COUNT(DISTINCT user_id) AS c
			FROM user_watched
			GROUP BY media_id
		)`).Scan(&avg)
	if err != nil || !avg.Valid || avg.Float64 <= 0 {
		return "", false
	}
	return fmt.Sprintf("The average watched title has %.1f viewers.", avg.Float64), true
}

func (g *Game) factMostRequestedTitle(ctx context.Context) (string, bool) {
	var title string
	var n int
	err := g.DB.QueryRowContext(ctx, `
		SELECT m.title, COUNT(*)
		FROM requests r
		JOIN media m ON m.id = r.media_id
		WHERE r.deleted = 0 AND r.status <> 3
		GROUP BY r.media_id
		ORDER BY COUNT(*) DESC, m.title
		LIMIT 1`).Scan(&title, &n)
	if err != nil || n == 0 {
		return "", false
	}
	return fmt.Sprintf("%q was requested %d times — the most-requested title in the house.", title, n), true
}

func (g *Game) factEarliestWatch(ctx context.Context) (string, bool) {
	var ts string
	err := g.DB.QueryRowContext(ctx, `
		SELECT MIN(first_watched_at) FROM user_watched
		WHERE first_watched_at IS NOT NULL`).Scan(&ts)
	if err != nil || ts == "" {
		return "", false
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(ts))
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("The earliest watch on record dates to %s.", t.Format("January 2, 2006")), true
}