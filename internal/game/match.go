package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/glarizza/snitchlist/internal/content"
)

// ErrRoundComplete is returned by NewQuestion when the player's latest match
// has ended and no open match exists: the web layer renders the recap
// instead of a question. "Play again" starts a fresh match via StartRound.
var ErrRoundComplete = errors.New("match complete")

// ---------------------------------------------------------------- lifecycle --

// StartRound returns the player's open Classic match, creating one if needed.
// Idempotent for Classic: an open Classic match is returned as-is. An open
// match of the OTHER mode is superseded (ended) first, so a player always has
// at most one active match — otherwise a stale open match of the wrong mode
// would be resumed when a new game is explicitly started (bug: a Custom start
// resumed an open Classic match and ignored the chosen config).
func (g *Game) StartRound(ctx context.Context, playerID int) (int, error) {
	return g.beginMatch(ctx, playerID, "classic", nil, 0)
}

// StartCustomRound starts (or returns) the player's open match as a CUSTOM
// game (spec 20261218-custom-game, CG2/CG3/CG8): tagged mode='custom' and
// carrying the chosen question types and per-match round length so the match
// resumes with its own rules across sessions. Idempotent for Custom: an open
// Custom match is returned as-is with its stored config. An open Classic match
// is superseded (ended) rather than resumed.
func (g *Game) StartCustomRound(ctx context.Context, playerID int, types []string, roundLength int) (int, error) {
	typesJSON, err := json.Marshal(types)
	if err != nil {
		return 0, err
	}
	typesStr := string(typesJSON)
	return g.beginMatch(ctx, playerID, "custom", &typesStr, roundLength)
}

// beginMatch resumes the player's open match when it is already in the
// requested mode; otherwise it ends any open match of a different mode (keeping
// exactly one active match) and creates a fresh match in the requested mode.
// customTypes/roundLength are written only when creating a "custom" match.
func (g *Game) beginMatch(ctx context.Context, playerID int, mode string, customTypes *string, roundLength int) (int, error) {
	var id int
	var openMode string
	err := g.DB.QueryRowContext(ctx, `
		SELECT id, COALESCE(mode, 'classic') FROM rounds
		WHERE player_id = ? AND ended_at IS NULL
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&id, &openMode)
	switch {
	case err == nil:
		if openMode == mode {
			return id, nil
		}
		// A different-mode match is open: end it so one match stays active.
		if _, uerr := g.DB.ExecContext(ctx,
			`UPDATE rounds SET ended_at = ? WHERE id = ? AND ended_at IS NULL`,
			g.now().Format(time.RFC3339Nano), id); uerr != nil {
			return 0, uerr
		}
	case !errors.Is(err, sql.ErrNoRows):
		return 0, err
	}
	if mode == "custom" {
		res, err := g.DB.ExecContext(ctx,
			`INSERT INTO rounds (player_id, started_at, mode, custom_types, round_length)
			 VALUES (?, ?, 'custom', ?, ?)`,
			playerID, g.now().Format(time.RFC3339Nano), *customTypes, roundLength)
		if err != nil {
			return 0, err
		}
		id64, _ := res.LastInsertId()
		return int(id64), nil
	}
	res, err := g.DB.ExecContext(ctx,
		`INSERT INTO rounds (player_id, started_at) VALUES (?, ?)`,
		playerID, g.now().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	id64, _ := res.LastInsertId()
	return int(id64), nil
}

// StartAgainMatch starts the match that follows a finished one, continuing the
// game type the player was last playing (owner requirement, 2026-12-21): a
// finished Custom match is followed by another Custom match carrying the same
// chosen types and round length; Classic — or no history at all — starts a
// Classic match. This is the recap's "Play again" path.
func (g *Game) StartAgainMatch(ctx context.Context, playerID int) (int, error) {
	var mode string
	var customTypes sql.NullString
	var roundLength sql.NullInt64
	err := g.DB.QueryRowContext(ctx, `
		SELECT mode, custom_types, round_length FROM rounds
		WHERE player_id = ? AND ended_at IS NOT NULL
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&mode, &customTypes, &roundLength)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if err == nil && mode == "custom" {
		var types []string
		if uerr := json.Unmarshal([]byte(customTypes.String), &types); uerr == nil && len(types) > 0 {
			length := 5
			if roundLength.Valid && roundLength.Int64 > 0 {
				length = int(roundLength.Int64)
			}
			return g.StartCustomRound(ctx, playerID, types, length)
		}
	}
	return g.StartRound(ctx, playerID)
}

// DealQuestion is the web layer's single entry point for "give me the next
// thing to look at". It returns exactly one of:
//   - a question (open match, or first-ever deal which starts a match), or
//   - a recap (no open match, but the player has match history).
//
// The continue-vs-recap decision lives HERE, not in the handler: a handler
// that blindly started matches would paper over finished ones and the recap
// would never surface. "Play again" goes through StartRound explicitly
// (POST /round/start), which is what distinguishes it from this path.
func (g *Game) DealQuestion(ctx context.Context, playerID int) (Question, *Recap, error) {
	q, err := g.NewQuestion(ctx, playerID)
	if err == nil {
		return q, nil, nil
	}
	if !errors.Is(err, ErrRoundComplete) {
		// Thin material: the pool dried up mid-round. Close the round
		// honestly and recap what was played rather than serving a dead
		// end (playtest: a 5-question round over 3 titles).
		if errors.Is(err, ErrNoRounds) {
			rid, ok, oerr := g.openRoundID(ctx, playerID)
			if oerr == nil && ok {
				var answered int
				qerr := g.DB.QueryRowContext(ctx, `
					SELECT COUNT(*) FROM questions
					WHERE round_id = ? AND player_id = ?
					  AND answered_at IS NOT NULL`,
					rid, playerID).Scan(&answered)
				if qerr == nil && answered > 0 {
					_, uerr := g.DB.ExecContext(ctx,
						`UPDATE rounds SET ended_at = ? WHERE id = ? AND ended_at IS NULL`,
						g.now().Format(time.RFC3339Nano), rid)
					if uerr == nil {
						if r, rerr := g.RoundRecap(ctx, playerID); rerr == nil {
							return Question{}, &r, nil
						}
					}
				}
			}
		}
		return Question{}, nil, err
	}
	var matches int
	if err := g.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM rounds WHERE player_id = ?`, playerID).Scan(&matches); err != nil {
		return Question{}, nil, err
	}
	if matches > 0 {
		r, err := g.RoundRecap(ctx, playerID)
		if err != nil {
			return Question{}, nil, err
		}
		return Question{}, &r, nil
	}
	// First-ever deal: start the first match, then deal into it.
	if _, err := g.StartRound(ctx, playerID); err != nil {
		return Question{}, nil, err
	}
	q, err = g.NewQuestion(ctx, playerID)
	if err != nil {
		return Question{}, nil, err
	}
	return q, nil, nil
}

// openRoundID returns the player's open (not-yet-ended) match, if any.
func (g *Game) openRoundID(ctx context.Context, playerID int) (int, bool, error) {
	var id int
	err := g.DB.QueryRowContext(ctx, `
		SELECT id FROM rounds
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

// roundLen is the number of MAIN questions per match. Bonus rounds ride
// along with their main round and never consume a slot.
func (g *Game) roundLen() int {
	if g.RoundQuestions < 3 {
		return 5
	}
	if g.RoundQuestions > 1000 {
		return 1000
	}
	return g.RoundQuestions
}

// roundLenFor returns the target question count for a specific match: the
// round's own round_length when set (Custom Game, CG3), else the global env
// default (Classic).
func (g *Game) roundLenFor(ctx context.Context, roundID int) int {
	var n sql.NullInt64
	_ = g.DB.QueryRowContext(ctx, `SELECT round_length FROM rounds WHERE id = ?`, roundID).Scan(&n)
	if n.Valid && n.Int64 > 0 {
		return int(n.Int64)
	}
	return g.roundLen()
}

// endRoundIfNeeded closes the match once its target number of main rounds
// is finalized. Called after every finalizing guess.
func (g *Game) endRoundIfNeeded(ctx context.Context, roundID int) error {
	if roundID == 0 {
		return nil
	}
	var done int
	err := g.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM questions
		WHERE round_id = ? AND answered_at IS NOT NULL`,
		roundID).Scan(&done)
	if err != nil {
		return err
	}
	if done < g.roundLenFor(ctx, roundID) {
		return nil
	}
	_, err = g.DB.ExecContext(ctx,
		`UPDATE rounds SET ended_at = ? WHERE id = ? AND ended_at IS NULL`,
		g.now().Format(time.RFC3339Nano), roundID)
	return err
}

// roundOfQuestion returns the round a question belongs to (0 when untagged).
func (g *Game) roundOfQuestion(ctx context.Context, questionID int) int {
	var m sql.NullInt64
	_ = g.DB.QueryRowContext(ctx,
		`SELECT round_id FROM questions WHERE id = ?`, questionID).Scan(&m)
	if !m.Valid {
		return 0
	}
	return int(m.Int64)
}

// endRoundForQuestion closes the player's round if the given question belonged
// to one and its finalization hit the target.
func (g *Game) endRoundForQuestion(ctx context.Context, questionID int) error {
	var roundID sql.NullInt64
	err := g.DB.QueryRowContext(ctx,
		`SELECT round_id FROM questions WHERE id = ?`, questionID).Scan(&roundID)
	if err != nil {
		return err
	}
	if !roundID.Valid {
		return nil
	}
	return g.endRoundIfNeeded(ctx, int(roundID.Int64))
}

// ------------------------------------------------------------------- recap ---

// RecapTypeRow is per-question-type accuracy for one match and all-time.
// Slug is the display class hook (chip color); Label is the approved
// display name from the content registry.
type RecapTypeRow struct {
	Type, Slug, Label        string
	RoundCorrect, RoundTotal int
	AllCorrect, AllTotal     int
	RoundPct, AllPct         int
}

// CareerTypeRow is all-time accuracy for one question type.
type CareerTypeRow struct {
	Slug, Label          string
	AllCorrect, AllTotal int
	AllPct               int
}

// Career aggregates a player's finished matches and all finalized main
// rounds (every match plus legacy untagged rounds).
type Career struct {
	Rounds, Points, BestStreak int
	// All-time counts drive the recap's big count-first tiles; the
	// percentages are precomputed for the template (no arithmetic there).
	Asked, Correct, Missed, FirstTry              int
	CorrectPct, MissedPct, FirstTryPct, AvgPoints int
	Types                                         []CareerTypeRow
}

// RecapPeer is the "who are you most like?" result.
type RecapPeer struct {
	Name string
	Line string
}

// Recap is everything the end-of-match screen shows.
type Recap struct {
	MatchID, Target        int
	RoundNumber            int // this match's ordinal for the player
	Points, Correct, Total int
	FirstTry, BestStreak   int
	Hints                  int
	Types                  []RecapTypeRow
	Career                 Career
	Worst                  string // all-time toughest type label, "" if none
	Peer                   *RecapPeer
	Fact                   string
}

var recapTypeOrder = []string{QWhoWatched, QWhoDidntWatch, QWhichWatched, QWhoRequested, QHeadToHead}

// typeName delegates to the content registry (Seen / Missed / Which?).
var typeName = content.TypeName

// RoundRecap builds the recap for the player's most recent ENDED match.
func (g *Game) RoundRecap(ctx context.Context, playerID int) (Recap, error) {
	var roundID int
	err := g.DB.QueryRowContext(ctx, `
		SELECT id FROM rounds
		WHERE player_id = ? AND ended_at IS NOT NULL
		ORDER BY id DESC LIMIT 1`, playerID).Scan(&roundID)
	if errors.Is(err, sql.ErrNoRows) {
		return Recap{}, ErrRoundComplete
	}
	if err != nil {
		return Recap{}, err
	}
	r := Recap{MatchID: roundID, Target: g.roundLenFor(ctx, roundID)}

	// Match ordinal: how many of the player's matches exist up to this one.
	if err := g.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM rounds WHERE player_id = ? AND id <= ?`,
		playerID, roundID).Scan(&r.RoundNumber); err != nil {
		return Recap{}, err
	}

	// Scorecard.
	err = g.DB.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN correct = 1 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(points), 0),
		       COALESCE(SUM(CASE WHEN correct = 1 AND attempts = 1 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(hint_used), 0)
		FROM questions
		WHERE round_id = ? AND answered_at IS NOT NULL`,
		roundID).Scan(&r.Total, &r.Correct, &r.Points, &r.FirstTry, &r.Hints)
	if err != nil {
		return Recap{}, err
	}

	// Best first-try streak: longest run of consecutive finalized main
	// rounds (created_at order) that were correct on the first attempt.
	rows, err := g.DB.QueryContext(ctx, `
		SELECT correct, attempts FROM questions
		WHERE round_id = ? AND answered_at IS NOT NULL
		ORDER BY created_at, id`, roundID)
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
		row := RecapTypeRow{Type: qt, Slug: qt, Label: typeName(qt)}
		if err := g.DB.QueryRowContext(ctx, `
			SELECT COUNT(*),
			       COALESCE(SUM(CASE WHEN correct = 1 THEN 1 ELSE 0 END), 0)
			FROM questions
			WHERE round_id = ? AND question_type = ?
			  AND answered_at IS NOT NULL`,
			roundID, qt).Scan(&row.RoundTotal, &row.RoundCorrect); err != nil {
			return Recap{}, err
		}
		if err := g.DB.QueryRowContext(ctx, `
			SELECT COUNT(*),
			       COALESCE(SUM(CASE WHEN correct = 1 THEN 1 ELSE 0 END), 0)
			FROM questions
			WHERE player_id = ? AND question_type = ?
			  AND answered_at IS NOT NULL`,
			playerID, qt).Scan(&row.AllTotal, &row.AllCorrect); err != nil {
			return Recap{}, err
		}
		if row.RoundTotal > 0 {
			row.RoundPct = int(math.Round(100 * float64(row.RoundCorrect) / float64(row.RoundTotal)))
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

	// Career strip: every finalized main round the player has ever finished,
	// so recaps stack on history instead of floating as islands.
	career, err := g.career(ctx, playerID)
	if err != nil {
		return Recap{}, err
	}
	r.Career = career

	// "Did you know?": deterministic per match so a reload shows the same
	// item. Early matches lean on onboarding tips (content registry).
	r.Fact = g.didYouKnow(ctx, roundID, r.Career.Rounds)
	return r, nil
}

// career aggregates all-time points, best first-try streak, and per-type
// accuracy across every finalized main round (matches + legacy rounds).
func (g *Game) career(ctx context.Context, playerID int) (Career, error) {
	c := Career{}
	if err := g.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM rounds WHERE player_id = ?`, playerID).Scan(&c.Rounds); err != nil {
		return Career{}, err
	}
	// Career points sum the player's finalized MAIN rounds (matches have no
	// points of their own).
	if err := g.DB.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(points), 0) FROM questions
		WHERE player_id = ? AND answered_at IS NOT NULL`,
		playerID).Scan(&c.Points); err != nil {
		return Career{}, err
	}
	rows, err := g.DB.QueryContext(ctx, `
		SELECT question_type, correct, attempts
		FROM questions
		WHERE player_id = ? AND answered_at IS NOT NULL
		ORDER BY created_at, id`, playerID)
	if err != nil {
		return Career{}, err
	}
	type acc struct{ correct, total int }
	byType := map[string]*acc{}
	streak, best := 0, 0
	asked, correctN, firstTryN := 0, 0, 0
	for rows.Next() {
		var qt string
		var correct, attempts int
		if err := rows.Scan(&qt, &correct, &attempts); err != nil {
			rows.Close()
			return Career{}, err
		}
		a := byType[qt]
		if a == nil {
			a = &acc{}
			byType[qt] = a
		}
		a.total++
		asked++
		if correct == 1 {
			a.correct++
			correctN++
		}
		if correct == 1 && attempts == 1 {
			firstTryN++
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
		return Career{}, err
	}
	c.BestStreak = best
	c.Asked, c.Correct, c.Missed, c.FirstTry = asked, correctN, asked-correctN, firstTryN
	if asked > 0 {
		c.CorrectPct = int(math.Round(100 * float64(correctN) / float64(asked)))
		c.MissedPct = 100 - c.CorrectPct
		c.FirstTryPct = int(math.Round(100 * float64(firstTryN) / float64(asked)))
	}
	if c.Rounds > 0 {
		c.AvgPoints = c.Points / c.Rounds
	}
	for _, qt := range recapTypeOrder {
		a := byType[qt]
		if a == nil || a.total == 0 {
			continue
		}
		c.Types = append(c.Types, CareerTypeRow{
			Slug:       qt,
			Label:      typeName(qt),
			AllCorrect: a.correct,
			AllTotal:   a.total,
			AllPct:     int(math.Round(100 * float64(a.correct) / float64(a.total))),
		})
	}
	return c, nil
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
			FROM questions
			WHERE player_id = ? AND answered_at IS NOT NULL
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
					names[i], closestPct, typeName(closestType)),
			}
		}
	}
	if best == nil {
		return nil, "", nil
	}
	return &RecapPeer{Name: best.name}, best.line, nil
}

// ------------------------------------------------------------------- facts ---

// didYouKnow picks one item from the content registry deterministically by
// match id (so a recap reload shows the same item). Tips gate on the
// player's match count; facts the data cannot support fall back to a
// friendly line.
func (g *Game) didYouKnow(ctx context.Context, roundID, matches int) string {
	fact, tip, kind := content.Pick(roundID, matches)
	switch kind {
	case content.ItemTip:
		return tip.Text
	case content.ItemFact:
		if s, ok := fact.Compute(ctx, g.DB); ok {
			return s
		}
	}
	return "The data warehouse is empty — go watch something!"
}
