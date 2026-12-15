// Package content is SnitchList's content registry: the single place where
// "Did you know?" facts, onboarding tips, and question-type display names
// live. Adding content means adding a table entry here — no new code paths
// elsewhere (feedback, 2026-12-13).
package content

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

// Fact is a computed "Did you know?" fact. Compute returns (text, true)
// when the live data supports the fact; false when it cannot (e.g. no watch
// data yet), in which case the caller skips it.
type Fact struct {
	ID       string
	Category string // "data", "house", "game"
	Compute  func(ctx context.Context, db *sql.DB) (string, bool)
}

// Tip is static onboarding copy that rotates into the "Did you know?" slot
// early on. MinRounds gates it: the tip only appears once the player has
// finished at least that many matches.
type Tip struct {
	ID        string
	MinRounds int
	Text      string
}

// Facts is the computed-fact table. Order matters: Pick() rotates by match
// id over this order, so it is deterministic per match.
func Facts() []Fact {
	return []Fact{
		{ID: "top_watcher", Category: "house", Compute: FactTopWatcher},
		{ID: "most_watched_title", Category: "data", Compute: FactMostWatchedTitle},
		{ID: "night_owl", Category: "house", Compute: FactNightOwlShare},
		{ID: "average_viewers", Category: "data", Compute: FactAverageViewers},
		{ID: "most_requested_title", Category: "data", Compute: FactMostRequestedTitle},
		{ID: "earliest_watch", Category: "data", Compute: FactEarliestWatch},
	}
}

// Tips is the onboarding table. The hint tip is the first-requested tip:
// teach the two hint types and their point cost.
func Tips() []Tip {
	return []Tip{
		{
			ID:        "hints",
			MinRounds: 1,
			Text:      "Two hints exist: 50/50 trims half the wrong answers, and the fingerprint shows one thing this person also watched — each one trims your round's points.",
		},
		{
			ID:        "chips", // internal key; player-facing copy says "question types"
			MinRounds: 1,
			Text:      "Question types, decoded: Seen = they watched it, Unseen = they haven't seen it, Which? = which title they watched, Requested? = who put it on the request list, Matchup? = which of the two titles more (or fewer) people watched.",
		},
		{
			ID:        "bonus",
			MinRounds: 2,
			Text:      "Every main question hides a bonus worth 25 points — sometimes about the very person the main question was about, sometimes about a different title or how many people watched it.",
		},
	}
}

// Pick selection kinds.
const (
	ItemNone = iota
	ItemFact
	ItemTip
)

// Pick chooses one item deterministically from the match id: all facts plus
// the tips the player has unlocked (MinRounds <= matches). A reload of the
// same match always shows the same item.
func Pick(roundID, matches int) (Fact, Tip, int) {
	facts := Facts()
	var eligible []Tip
	for _, t := range Tips() {
		if t.MinRounds <= matches {
			eligible = append(eligible, t)
		}
	}
	total := len(facts) + len(eligible)
	if total == 0 {
		return Fact{}, Tip{}, ItemNone
	}
	idx := ((roundID % total) + total) % total
	if idx < len(facts) {
		return facts[idx], Tip{}, ItemFact
	}
	return Fact{}, eligible[idx-len(facts)], ItemTip
}

// ---------------------------------------------------------------- type names --

// TypeName maps a question-type slug to its display name (approved
// 2026-12-13: Seen / Missed / Which?). Unknown slugs fall back to the slug
// itself so new question types never crash a template.
func TypeName(slug string) string {
	switch slug {
	case "who_watched":
		return "Seen"
	case "who_didnt_watch":
		return "Unseen" // playtest feedback 20261214: "Missed" read as "you missed the question"
	case "which_watched":
		return "Which?"
	case "who_requested":
		return "Requested?" // design decision 20261214: Seerr's word is "request"
	case "head_to_head":
		return "Matchup?"
	case "bonus_count":
		return "How many?"
	case "bonus_other_requested":
		return "Other requests?"
	case "bonus_other_title":
		return "Other titles?"
	case "bonus_other_watcher":
		return "Other watchers?"
	default:
		return slug
	}
}

// -------------------------------------------------------------------- facts ---

// FactTopWatcher: the player who has watched the most distinct titles.
// Opted-out / deleted users never appear (privacy amendment §2).
func FactTopWatcher(ctx context.Context, db *sql.DB) (string, bool) {
	var name string
	var n int
	err := db.QueryRowContext(ctx, `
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

func FactMostWatchedTitle(ctx context.Context, db *sql.DB) (string, bool) {
	var title string
	var n int
	err := db.QueryRowContext(ctx, `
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

func FactNightOwlShare(ctx context.Context, db *sql.DB) (string, bool) {
	var total, night int
	err := db.QueryRowContext(ctx, `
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

func FactAverageViewers(ctx context.Context, db *sql.DB) (string, bool) {
	var avg sql.NullFloat64
	err := db.QueryRowContext(ctx, `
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

func FactMostRequestedTitle(ctx context.Context, db *sql.DB) (string, bool) {
	var title string
	var n int
	err := db.QueryRowContext(ctx, `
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

func FactEarliestWatch(ctx context.Context, db *sql.DB) (string, bool) {
	var ts string
	err := db.QueryRowContext(ctx, `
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
