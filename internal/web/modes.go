package web

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/glarizza/seerr-guess-who/internal/game"
)

// handleStartMode starts (or resumes) a challenge set and redirects to it.
// Modes: daily, popular_movie, popular_tv, popular_all, seasonal (?season=).
func (a *App) handleStartMode(w http.ResponseWriter, r *http.Request) {
	if a.Sets == nil {
		http.Error(w, "challenge modes unavailable", http.StatusServiceUnavailable)
		return
	}
	sess, _ := sessionFrom(r.Context())
	if f, err := a.loadFlags(sess); err == nil && a.blockedForOptOut(w, r, f) {
		return
	}
	mode := r.PathValue("mode")
	seedKey := ""
	if mode == "seasonal" {
		season := r.URL.Query().Get("season")
		if season == "" {
			http.Error(w, "missing season", http.StatusBadRequest)
			return
		}
		if _, err := game.ParseSeason(season); err != nil {
			http.Error(w, "bad season", http.StatusBadRequest)
			return
		}
		seedKey = season
	} else {
		key, err := a.Sets.SeedKeyFor(mode)
		if err != nil {
			http.Error(w, "unknown mode", http.StatusNotFound)
			return
		}
		seedKey = key
	}
	st, err := a.Sets.StartSet(r.Context(), sess.UserID, mode, seedKey)
	if err != nil {
		a.Log.Error("start set", "mode", mode, "error", err)
		http.Error(w, "could not start set", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/set/"+strconv.Itoa(st.ID), http.StatusFound)
}

// setView drives set.html.
type setView struct {
	CSRFToken string
	SetID     int
	Label     string
	NextIdx   int
	Size      int
	Complete  bool
	Round     *roundView
	Played    int
	Correct   int
	Points    int
	Standings []game.SetStanding
	Percent   int
}

// handleSet serves a challenge set: the next round, or the completed
// summary with standings.
func (a *App) handleSet(w http.ResponseWriter, r *http.Request) {
	if a.Sets == nil {
		http.Error(w, "challenge modes unavailable", http.StatusServiceUnavailable)
		return
	}
	sess, _ := sessionFrom(r.Context())
	if f, err := a.loadFlags(sess); err == nil && a.blockedForOptOut(w, r, f) {
		return
	}
	setID, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.Error(w, "bad set id", http.StatusBadRequest)
		return
	}
	st, err := a.Sets.SetProgress(r.Context(), setID, sess.UserID)
	if err != nil {
		a.Log.Error("set progress", "error", err)
		http.Error(w, "set not found", http.StatusNotFound)
		return
	}
	view := setView{
		CSRFToken: sess.CSRFToken, SetID: setID,
		Label: st.Label, NextIdx: st.NextIdx, Size: st.Size, Complete: st.Complete,
	}
	if st.Size > 0 {
		view.Percent = st.NextIdx * 100 / st.Size
	}
	if !st.Complete {
		round, err := a.Sets.NextRound(r.Context(), sess.UserID, setID)
		if err != nil {
			if errors.Is(err, game.ErrSetComplete) || errors.Is(err, game.ErrNoRounds) {
				view.Complete = true
			} else if errors.Is(err, game.ErrTooFewOptions) {
				http.Error(w, "not enough players for a round yet", http.StatusServiceUnavailable)
				return
			} else {
				a.Log.Error("set round", "error", err)
				http.Error(w, "could not start round", http.StatusInternalServerError)
				return
			}
		} else {
			view.Round = &roundView{Round: round, RoundID: round.ID,
				ShowFifty: true, ShowFingerprint: true}
		}
	}
	if view.Complete {
		played, correct, points, err := a.Sets.SetSummary(r.Context(), sess.UserID, setID)
		if err != nil {
			a.Log.Error("set summary", "error", err)
		}
		view.Played, view.Correct, view.Points = played, correct, points
		standings, err := a.Sets.SetStandings(r.Context(), setID)
		if err != nil {
			a.Log.Error("set standings", "error", err)
		}
		view.Standings = standings
	}
	a.render(w, r, "set.html", view)
}

// leaderRow is one leaderboard line.
type leaderRow struct {
	Name     string
	Points   int
	Rounds   int
	Correct  int
	Accuracy int // percent
	Hidden   bool
}

// handleLeaderboard renders the all-time board (players who hid
// themselves are excluded; design doc §7).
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

// seasonsOffered lists the current + recent season labels for the picker.
func seasonsOffered() []string {
	return game.RecentSeasonLabels(time.Now().UTC(), time.UTC, 6)
}

var _ = template.HTMLEscapeString
var _ = url.QueryEscape
