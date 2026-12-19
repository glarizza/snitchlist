// Package achievements is SnitchList's Hall of Fame: small, funny, derived
// badges computed from round history. No storage in v1 — every badge is a
// predicate over the questions/rounds tables, so old history can't drift from
// the definitions. (Owner idea, 2026-12-12: the leaderboard alone rewards
// hours played; achievements add personality.)
package achievements

import (
	"context"
	"database/sql"
	"fmt"
)

// Achievement is one badge. Check reports whether the player has unlocked
// it plus a progress line for the locked state (near-misses stay motivating:
// "4/5 first-try rounds — one more perfect round to go").
type Achievement struct {
	ID          string
	Name        string
	Emoji       string
	Description string
	Check       func(ctx context.Context, db *sql.DB, playerID int) (bool, string)
}

// Result is one achievement evaluated for one player.
type Result struct {
	Achievement
	Unlocked bool
	Progress string
}

// All is the badge table, in display order.
func All() []Achievement {
	return []Achievement{
		{ID: "perfect_round", Name: "Perfect Round", Emoji: "💎",
			Description: "Every question in a round, correct on the first try.",
			Check:       checkPerfectRound},
		{ID: "streak_legend", Name: "Streak Legend", Emoji: "🔥",
			Description: "Ten questions correct on the first try, back to back.",
			Check:       checkStreakLegend},
		{ID: "tv_tenacious", Name: "TV Tenacious", Emoji: "📺",
			Description: "Ninety percent on TV questions, ten or more played.",
			Check: func(ctx context.Context, db *sql.DB, p int) (bool, string) {
				return checkTypeAccuracy(ctx, db, p, "tv", "TV")
			}},
		{ID: "movie_maven", Name: "Movie Maven", Emoji: "🎬",
			Description: "Ninety percent on movie questions, ten or more played.",
			Check: func(ctx context.Context, db *sql.DB, p int) (bool, string) {
				return checkTypeAccuracy(ctx, db, p, "movie", "movie")
			}},
		{ID: "purist", Name: "Purist", Emoji: "🧘",
			Description: "Five rounds finished without touching a hint.",
			Check:       checkPurist},
		{ID: "rare_set", Name: "Rare Set", Emoji: "🃏",
			Description: "Ten rare-type questions answered correctly.",
			Check:       checkRareSet},
		{ID: "night_owl", Name: "Night Owl", Emoji: "🦉",
			Description: "Ten correct answers on titles the house first watched after midnight.",
			Check:       checkNightOwl},
		{ID: "speed_reader", Name: "Speed Reader", Emoji: "⚡",
			Description: "Average answer time under 90 seconds across ten or more rounds.",
			Check:       checkSpeedReader},
	}
}

// Evaluate runs every badge against a player's history.
func Evaluate(ctx context.Context, db *sql.DB, playerID int) []Result {
	all := All()
	out := make([]Result, 0, len(all))
	for _, a := range all {
		unlocked, progress := a.Check(ctx, db, playerID)
		out = append(out, Result{Achievement: a, Unlocked: unlocked, Progress: progress})
	}
	return out
}

// Count is the leaderboard's "🏆×N" badge tally.
func Count(ctx context.Context, db *sql.DB, playerID int) int {
	n := 0
	for _, r := range Evaluate(ctx, db, playerID) {
		if r.Unlocked {
			n++
		}
	}
	return n
}

// ------------------------------------------------------------------ checks ---

// CG7 (spec 20261218-custom-game): every badge is earned in Classic Game
// only. Each check excludes questions whose round is mode='custom'; legacy
// questions with no round (round_id NULL) are Classic and still count.
func checkPerfectRound(ctx context.Context, db *sql.DB, playerID int) (bool, string) {
	rows, err := db.QueryContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN correct = 1 AND attempts = 1 THEN 1 ELSE 0 END), 0)
		FROM questions
		WHERE player_id = ? AND answered_at IS NOT NULL
		  AND round_id IN (SELECT id FROM rounds WHERE player_id = ? AND ended_at IS NOT NULL AND mode = 'classic')
		GROUP BY round_id
		HAVING COUNT(*) >= 3`, playerID, playerID)
	if err != nil {
		return false, ""
	}
	defer rows.Close()
	bestN, bestFirst := 0, 0
	unlocked := false
	for rows.Next() {
		var n, first int
		if err := rows.Scan(&n, &first); err != nil {
			continue
		}
		if n == first && n >= 3 {
			unlocked = true
		}
		if first > bestFirst {
			bestN, bestFirst = n, first
		}
	}
	if unlocked {
		return true, ""
	}
	if bestN == 0 {
		return false, "no finished rounds yet"
	}
	return false, fmt.Sprintf("best round: %d/%d first-try — a perfect round needs all of them", bestFirst, bestN)
}

func checkStreakLegend(ctx context.Context, db *sql.DB, playerID int) (bool, string) {
	rows, err := db.QueryContext(ctx, `
		SELECT correct, attempts FROM questions
		WHERE player_id = ? AND answered_at IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM rounds rr WHERE rr.id = round_id AND rr.mode = 'custom')
		ORDER BY created_at, id`, playerID)
	if err != nil {
		return false, ""
	}
	defer rows.Close()
	streak, best := 0, 0
	for rows.Next() {
		var correct, attempts int
		if err := rows.Scan(&correct, &attempts); err != nil {
			continue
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
	if best >= 10 {
		return true, ""
	}
	return false, fmt.Sprintf("best first-try streak: %d (need 10)", best)
}

func checkTypeAccuracy(ctx context.Context, db *sql.DB, playerID int, mediaType, label string) (bool, string) {
	var n, correct int
	err := db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN r.correct = 1 THEN 1 ELSE 0 END), 0)
		FROM questions r JOIN media m ON m.id = r.media_id
		WHERE r.player_id = ? AND r.answered_at IS NOT NULL
		  AND m.media_type = ?
		  AND NOT EXISTS (SELECT 1 FROM rounds rr WHERE rr.id = r.round_id AND rr.mode = 'custom')`, playerID, mediaType).Scan(&n, &correct)
	if err != nil || n == 0 {
		return false, fmt.Sprintf("no %s questions played yet", label)
	}
	pct := correct * 100 / n
	if n >= 10 && pct >= 90 {
		return true, ""
	}
	return false, fmt.Sprintf("%d%% on %d %s rounds (need 90%% of 10+)", pct, n, label)
}

func checkPurist(ctx context.Context, db *sql.DB, playerID int) (bool, string) {
	var n int
	err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM (
			SELECT round_id FROM questions
			WHERE player_id = ? AND answered_at IS NOT NULL
			  AND round_id IS NOT NULL
			  AND NOT EXISTS (SELECT 1 FROM rounds rr WHERE rr.id = round_id AND rr.mode = 'custom')
			GROUP BY round_id
			HAVING COALESCE(SUM(hint_used), 0) = 0
		)`, playerID).Scan(&n)
	if err != nil {
		return false, ""
	}
	if n >= 5 {
		return true, ""
	}
	return false, fmt.Sprintf("%d hint-free rounds (need 5)", n)
}

func checkRareSet(ctx context.Context, db *sql.DB, playerID int) (bool, string) {
	var n int
	// Rare question types answered correctly (spec 20261214-consolidation:
	// the rare set is about rare question types, however they are delivered).
	err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM questions
		WHERE player_id = ? AND correct = 1
		  AND question_type IN ('who_requested','what_requested',
		                        'watch_count') AND NOT EXISTS (SELECT 1 FROM rounds rr WHERE rr.id = round_id AND rr.mode = 'custom')`, playerID).Scan(&n)
	if err != nil {
		return false, ""
	}
	if n >= 10 {
		return true, ""
	}
	return false, fmt.Sprintf("%d correct bonuses (need 10)", n)
}

func checkNightOwl(ctx context.Context, db *sql.DB, playerID int) (bool, string) {
	var n int
	err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM questions r
		JOIN (SELECT media_id, MIN(first_watched_at) AS fw
		      FROM user_watched WHERE first_watched_at IS NOT NULL
		      GROUP BY media_id) uw ON uw.media_id = r.media_id
		WHERE r.player_id = ? AND r.correct = 1 AND r.answered_at IS NOT NULL
		  AND CAST(substr(uw.fw, 12, 2) AS INTEGER) < 5
		  AND NOT EXISTS (SELECT 1 FROM rounds rr WHERE rr.id = r.round_id AND rr.mode = 'custom')`, playerID).Scan(&n)
	if err != nil {
		return false, ""
	}
	if n >= 10 {
		return true, ""
	}
	return false, fmt.Sprintf("%d correct answers on after-midnight titles (need 10)", n)
}

func checkSpeedReader(ctx context.Context, db *sql.DB, playerID int) (bool, string) {
	var avg sql.NullFloat64
	var n int
	err := db.QueryRowContext(ctx, `
		SELECT AVG(strftime('%s', answered_at) - strftime('%s', created_at)), COUNT(*)
		FROM questions
		WHERE player_id = ? AND answered_at IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM rounds rr WHERE rr.id = round_id AND rr.mode = 'custom')`,
		playerID).Scan(&avg, &n)
	if err != nil || n == 0 || !avg.Valid {
		return false, "no finished rounds yet"
	}
	secs := int(avg.Float64)
	if n >= 10 && secs <= 90 {
		return true, ""
	}
	return false, fmt.Sprintf("average answer time: %ds (need ≤90s over 10+ rounds)", secs)
}
