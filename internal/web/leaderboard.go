package web

import (
	"net/http"
)

// leaderRow is one leaderboard line.
type leaderRow struct {
	Name     string
	Points   int
	Rounds   int
	Correct  int
	Accuracy int
	Hidden   bool
}

// handleLeaderboard renders the all-time points leaderboard.
func (a *App) handleLeaderboard(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	// Resolve "me" BEFORE opening the board rows: a second query while
	// rows are open deadlocks single-connection pools.
	me := sessDisplayName(a, sess.UserID)
	rows, err := a.DB.QueryContext(r.Context(), `
		SELECT COALESCE(NULLIF(u.display_name_override,''), u.display_name),
		       COALESCE(sum(r.points), 0),
		       count(*),
		       COALESCE(sum(CASE WHEN r.correct = 1 THEN 1 ELSE 0 END), 0),
		       u.hide_from_leaderboards
		FROM rounds r JOIN users u ON u.id = r.player_id
		WHERE r.answered_at IS NOT NULL AND u.deleted = 0
		GROUP BY u.id
		ORDER BY sum(r.points) DESC, count(*) ASC, u.display_name`)
	if err != nil {
		http.Error(w, "leaderboard failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	var board []leaderRow
	for rows.Next() {
		var row leaderRow
		var hidden int
		if err := rows.Scan(&row.Name, &row.Points, &row.Rounds, &row.Correct, &hidden); err != nil {
			continue
		}
		row.Hidden = hidden == 1
		if row.Rounds > 0 {
			row.Accuracy = row.Correct * 100 / row.Rounds
		}
		if !row.Hidden {
			board = append(board, row)
		}
	}
	a.render(w, r, "leaderboard.html", map[string]any{
		"CSRFToken": sess.CSRFToken, "Board": board, "Me": me,
	})
	_ = rows.Err()
}

func sessDisplayName(a *App, userID int) string {
	var name string
	_ = a.DB.QueryRow(`SELECT COALESCE(NULLIF(display_name_override,''), display_name) FROM users WHERE id = ?`, userID).Scan(&name)
	return name
}