package web

import (
	"net/http"

	"github.com/glarizza/snitchlist/internal/achievements"
)

// leaderRow is one leaderboard line.
type leaderRow struct {
	ID       int
	Name     string
	Points   int
	Rounds   int
	Correct  int
	Accuracy int
	Trophies int
	Hidden   bool
}

// handleLeaderboard renders the all-time points leaderboard.
func (a *App) handleLeaderboard(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	// Resolve "me" BEFORE opening the board rows: a second query while
	// rows are open deadlocks single-connection pools.
	me := sessDisplayName(a, sess.UserID)
	rows, err := a.DB.QueryContext(r.Context(), `
		SELECT u.id,
		       COALESCE(NULLIF(u.display_name_override,''), u.display_name),
		       COALESCE(sum(r.points), 0),
		       count(*),
		       COALESCE(sum(CASE WHEN r.correct = 1 THEN 1 ELSE 0 END), 0),
		       u.hide_from_leaderboards
		FROM questions r JOIN users u ON u.id = r.player_id
		WHERE r.answered_at IS NOT NULL AND r.bonus_of IS NULL AND u.deleted = 0
		GROUP BY u.id
		ORDER BY sum(r.points) DESC, count(*) ASC, u.display_name`)
	if err != nil {
		http.Error(w, "leaderboard failed", http.StatusInternalServerError)
		return
	}
	type raw struct {
		id       int
		name     string
		points   int
		rounds   int
		correct  int
		hidden   int
	}
	var raws []raw
	for rows.Next() {
		var x raw
		if err := rows.Scan(&x.id, &x.name, &x.points, &x.rounds, &x.correct, &x.hidden); err != nil {
			continue
		}
		raws = append(raws, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		http.Error(w, "leaderboard failed", http.StatusInternalServerError)
		return
	}
	// Badge counts run AFTER the row cursor closes: the store is a
	// single connection, and achievement checks open their own queries.
	var board []leaderRow
	for _, x := range raws {
		if x.hidden == 1 {
			continue
		}
		row := leaderRow{ID: x.id, Name: x.name, Points: x.points,
			Rounds: x.rounds, Correct: x.correct, Hidden: x.hidden == 1}
		if row.Rounds > 0 {
			row.Accuracy = row.Correct * 100 / row.Rounds
		}
		row.Trophies = achievements.Count(r.Context(), a.DB, x.id)
		board = append(board, row)
	}
	a.render(w, r, "leaderboard.html", map[string]any{
		"CSRFToken": sess.CSRFToken, "Board": board, "Me": me,
	})
}

// handleAchievements renders the viewer's own Hall of Fame: unlocked badges
// first, locked ones with their progress line (near-misses stay motivating).
func (a *App) handleAchievements(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	results := achievements.Evaluate(r.Context(), a.DB, sess.UserID)
	a.render(w, r, "achievements.html", map[string]any{
		"CSRFToken": sess.CSRFToken, "Results": results,
	})
}

func sessDisplayName(a *App, userID int) string {
	var name string
	_ = a.DB.QueryRow(`SELECT COALESCE(NULLIF(display_name_override,''), display_name) FROM users WHERE id = ?`, userID).Scan(&name)
	return name
}