package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/glarizza/seerr-guess-who/internal/game"
)

// requireSession redirects anonymous users to the landing page.
func (a *App) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Authenticated pages carry personal data (names, scores): never
		// let a shared/caching proxy keep a copy.
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := sessionFrom(r.Context()); !ok {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		next(w, r)
	}
}

func (a *App) handlePlay(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	f, err := a.loadFlags(sess)
	if err == nil {
		if !f.NoticeAcked {
			http.Redirect(w, r, "/notice", http.StatusFound)
			return
		}
		if a.blockedForOptOut(w, r, f) {
			return
		}
	}
	a.render(w, r, "play.html", map[string]any{
		"CSRFToken": sess.CSRFToken,
		"Seasons":   seasonsOffered(),
		"HasSets":   a.Sets != nil,
	})
}

// handleRound creates the next classic round and returns the fragment.
func (a *App) handleRound(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if f, err := a.loadFlags(sess); err == nil && a.blockedForOptOut(w, r, f) {
		return
	}
	if !a.roundLimiter.allow(sess.UserID) {
		a.Log.Warn("rate limited: round", "user", sess.UserID)
		http.Error(w, "slow down a moment", http.StatusTooManyRequests)
		return
	}
	round, err := a.Game.NewRound(r.Context(), sess.UserID)
	if err != nil {
		if errors.Is(err, game.ErrNoRounds) || errors.Is(err, game.ErrTooFewOptions) {
			a.Log.Debug("no rounds available", "user", sess.UserID, "error", err)
			a.renderFragment(w, "nomore.html", nil)
			return
		}
		a.Log.Error("new round", "error", err, "user", sess.UserID)
		http.Error(w, "could not start a round", http.StatusInternalServerError)
		return
	}
	a.Log.Debug("round created",
		"user", sess.UserID, "round", round.ID, "media", round.MediaID,
		"title", round.Title, "options", len(round.Options))
	a.renderFragment(w, "round.html", roundView{
		Round: round, RoundID: round.ID, ShowFifty: true, ShowFingerprint: true,
	})
}

// roundView is the client-safe projection of a round. It deliberately has
// no answer field (D13): the correct option is indistinguishable from the
// decoys until the guess is submitted.
type roundView struct {
	game.Round
	RoundID         int
	ShowFifty       bool
	ShowFingerprint bool
}

// hintView drives the hint/retry fragments.
type hintView struct {
	RoundID int
	Options []game.Option
	// Media header (populated for the wrong-guess retry fragment so the
	// content and synopsis survive the swap — playtest, 2026-12-11).
	Title           string
	Year            int
	MediaType       string
	PosterPath      string
	Overview        string
	Cast            []string
	Director        string
	Creators        []string
	HasAbout        bool // stored synopsis/credits exist → render expanded
	Fingerprint     *game.Fingerprint
	Note            string
	AttemptsLeft    int
	ShowFifty       bool
	ShowFingerprint bool
}

// handleHint applies the 50/50 hint (high-value) and returns reduced options.
func (a *App) handleHint(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	roundID, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.Error(w, "bad round id", http.StatusBadRequest)
		return
	}
	if !a.guessLimiter.allow(sess.UserID) {
		http.Error(w, "slow down a moment", http.StatusTooManyRequests)
		return
	}
	options, err := a.Game.UseHint(r.Context(), roundID, sess.UserID)
	if err != nil {
		switch {
		case errors.Is(err, game.ErrRoundNotFound):
			a.Log.Warn("hint for unknown round", "user", sess.UserID, "round", roundID)
			http.Error(w, "round not found", http.StatusNotFound)
		case errors.Is(err, game.ErrHintUsed):
			http.Error(w, "already used that hint", http.StatusConflict)
		default:
			a.Log.Error("hint", "error", err)
			http.Error(w, "hint failed", http.StatusInternalServerError)
		}
		return
	}
	a.Log.Debug("hint used", "user", sess.UserID, "round", roundID, "type", "fifty", "optionsLeft", len(options))
	_, fp := a.hintState(r, roundID, sess.UserID)
	a.renderFragment(w, "options.html", hintView{
		RoundID: roundID, Options: options,
		ShowFifty: false, ShowFingerprint: !fp,
	})
}

// handleSameHint applies the fingerprint hint (low-value): shows another
// title requested by the answer user.
func (a *App) handleSameHint(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	roundID, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.Error(w, "bad round id", http.StatusBadRequest)
		return
	}
	if !a.guessLimiter.allow(sess.UserID) {
		http.Error(w, "slow down a moment", http.StatusTooManyRequests)
		return
	}
	view := hintView{RoundID: roundID}
	fp, options, err := a.Game.UseFingerprintHint(r.Context(), roundID, sess.UserID)
	switch {
	case errors.Is(err, game.ErrNoFingerprint):
		// Hint not consumed; offer the other hint if available.
		fifty, _ := a.hintState(r, roundID, sess.UserID)
		view.Options = a.currentOptions(r, roundID)
		view.Note = "This person has no other eligible title yet — hint not used."
		view.ShowFifty = !fifty
		a.renderFragment(w, "fingerprint.html", view)
		return
	case err != nil:
		if errors.Is(err, game.ErrHintUsed) {
			http.Error(w, "already used that hint", http.StatusConflict)
		} else if errors.Is(err, game.ErrRoundNotFound) {
			http.Error(w, "round not found", http.StatusNotFound)
		} else {
			a.Log.Error("fingerprint hint", "error", err)
			http.Error(w, "hint failed", http.StatusInternalServerError)
		}
		return
	}
	a.Log.Debug("hint used", "user", sess.UserID, "round", roundID, "type", "fingerprint",
		"fingerprint", fp.Title)
	fifty, _ := a.hintState(r, roundID, sess.UserID)
	view.Options = options
	view.Fingerprint = &fp
	view.ShowFifty = !fifty
	a.renderFragment(w, "fingerprint.html", view)
}

func (a *App) hintState(r *http.Request, roundID, userID int) (fifty, fp bool) {
	f, p, err := a.Game.HintState(r.Context(), roundID, userID)
	if err != nil {
		return false, false
	}
	return f, p
}

func (a *App) currentOptions(r *http.Request, roundID int) []game.Option {
	// Used only for the no-fingerprint fallback; options come from the round.
	return a.Game.RoundOptions(r.Context(), roundID)
}

// handleGuess scores a guess and returns the reveal fragment.
func (a *App) handleGuess(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	roundID, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.Error(w, "bad round id", http.StatusBadRequest)
		return
	}
	if !a.guessLimiter.allow(sess.UserID) {
		http.Error(w, "slow down a moment", http.StatusTooManyRequests)
		return
	}
	guessID, err := strconv.Atoi(r.PostFormValue("user_id"))
	if err != nil {
		http.Error(w, "missing user_id", http.StatusBadRequest)
		return
	}
	reveal, err := a.Game.SubmitGuess(r.Context(), roundID, sess.UserID, guessID)
	if err != nil {
		switch {
		case errors.Is(err, game.ErrAlreadyGuessed):
			a.Log.Warn("duplicate guess", "user", sess.UserID, "round", roundID)
			http.Error(w, "already guessed", http.StatusConflict)
		case errors.Is(err, game.ErrRoundNotFound):
			http.Error(w, "round not found", http.StatusNotFound)
		case errors.Is(err, game.ErrInvalidGuess):
			a.Log.Warn("invalid guess rejected", "user", sess.UserID, "round", roundID, "guess", guessID)
			http.Error(w, "not one of the options", http.StatusBadRequest)
		default:
			a.Log.Error("guess", "error", err)
			http.Error(w, "guess failed", http.StatusInternalServerError)
		}
		return
	}
	if !reveal.Final {
		// Wrong guess with attempts left: no reveal (playtest decision), but
		// keep the full media card + stored synopsis so nothing is lost
		// (playtest, 2026-12-11: "content is being lost after a guess").
		a.Log.Debug("wrong guess, retry",
			"user", sess.UserID, "round", roundID, "attemptsLeft", reveal.AttemptsLeft)
		fifty, fp := a.hintState(r, roundID, sess.UserID)
		view := hintView{
			RoundID: roundID, Options: reveal.Remaining,
			AttemptsLeft:    reveal.AttemptsLeft,
			ShowFifty:       !fifty && len(reveal.Remaining) > 2,
			ShowFingerprint: !fp,
		}
		a.fillHintMedia(r, roundID, &view)
		a.renderFragment(w, "wrongguess.html", view)
		return
	}
	a.Log.Debug("guess scored",
		"user", sess.UserID, "round", roundID, "guess", guessID,
		"correct", reveal.Reveal.Correct, "points", reveal.Reveal.Points, "streak", reveal.Reveal.Streak)
	a.renderFragment(w, "reveal.html", revealView{Reveal: reveal.Reveal, RoundID: roundID,
		SetID: a.roundSetID(r, roundID)})
}

// revealView is the client-safe projection of a reveal.
type revealView struct {
	game.Reveal
	RoundID int
	// SetID is nonzero when the round belongs to a challenge set; the
	// reveal's Next button then links back to the set.
	SetID int
}

func (v revealView) RequestedLabel() string {
	if v.RequestedAt.IsZero() {
		return ""
	}
	return "requested " + v.RequestedAt.Format("January 2006")
}

// roundSetID returns the challenge set a round belongs to (0 = classic).
func (a *App) roundSetID(r *http.Request, roundID int) int {
	var setID int
	_ = a.DB.QueryRowContext(r.Context(), `SELECT COALESCE(set_id, 0) FROM rounds WHERE id = ?`,
		roundID).Scan(&setID)
	return setID
}

func (a *App) renderFragment(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := a.Tmpl.ExecuteTemplate(w, name, data); err != nil {
		a.Log.Error("render fragment", "template", name, "error", err)
	}
}

// rateLimiter is a fixed-window per-user limiter (basic per-session limit,
// design doc §9).
type rateLimiter struct {
	mu      sync.Mutex
	windows map[int]*window
	limit   int
	window  time.Duration
	Now     func() time.Time
}

type window struct {
	start time.Time
	count int
}

func newRateLimiter(limit int, win time.Duration) *rateLimiter {
	return &rateLimiter{windows: map[int]*window{}, limit: limit, window: win}
}

func (l *rateLimiter) allow(userID int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	w, ok := l.windows[userID]
	if !ok || now.Sub(w.start) >= l.window {
		l.windows[userID] = &window{start: now, count: 1}
		return true
	}
	w.count++
	return w.count <= l.limit
}

var _ = fmt.Sprintf

// aboutView drives the about fragment.
type aboutView struct {
	Title     string
	Year      int
	MediaType string
	Overview  string
	Cast      []string
	Director  string
	Creators  []string
	TMDBURL   string
}

// handleAbout shows what the round's title is about (playtest feedback:
// "some of these movies I've never heard of"). Uses the synopsis stored at
// sync time; fetches it live from Seerr if missing; always offers a TMDB
// link as the last-resort fallback. Contains no requester information.
func (a *App) handleAbout(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	roundID, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.Error(w, "bad round id", http.StatusBadRequest)
		return
	}
	if !a.guessLimiter.allow(sess.UserID) {
		http.Error(w, "slow down a moment", http.StatusTooManyRequests)
		return
	}
	var mediaID int
	err = a.DB.QueryRowContext(r.Context(),
		`SELECT media_id FROM rounds WHERE id = ? AND player_id = ?`, roundID, sess.UserID).Scan(&mediaID)
	if err != nil {
		http.Error(w, "round not found", http.StatusNotFound)
		return
	}
	var (
		title     string
		mediaType string
		tmdbID    int
		year      sql.NullInt64
		overview  sql.NullString
		credits   sql.NullString
	)
	err = a.DB.QueryRowContext(r.Context(),
		`SELECT title, media_type, tmdb_id, year, overview, credits FROM media WHERE id = ?`, mediaID).
		Scan(&title, &mediaType, &tmdbID, &year, &overview, &credits)
	if err != nil {
		http.Error(w, "media not found", http.StatusNotFound)
		return
	}
	view := aboutView{
		Title: title, MediaType: mediaType, Year: int(year.Int64),
		TMDBURL: fmt.Sprintf("https://www.themoviedb.org/%s/%d", mediaType, tmdbID),
	}
	if credits.Valid && credits.String != "" {
		var sc struct {
			Cast     []string `json:"cast"`
			Director string   `json:"director"`
			Creators []string `json:"creators"`
		}
		if json.Unmarshal([]byte(credits.String), &sc) == nil {
			view.Cast, view.Director, view.Creators = sc.Cast, sc.Director, sc.Creators
		}
	}
	if overview.Valid && overview.String != "" {
		view.Overview = overview.String
	} else if a.Seerr != nil {
		// Live fallback: fetch the synopsis now and store it.
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		if syn, err := a.fetchOverview(ctx, tmdbID, mediaType); err == nil && syn != "" {
			view.Overview = syn
			_, _ = a.DB.ExecContext(r.Context(),
				`UPDATE media SET overview = ? WHERE id = ?`, syn, mediaID)
			a.Log.Debug("about: fetched overview live", "media", mediaID)
		} else if err != nil {
			a.Log.Warn("about: live overview fetch failed", "media", mediaID, "error", err)
		}
	}
	a.renderFragment(w, "about.html", view)
}

func (a *App) fetchOverview(ctx context.Context, tmdbID int, mediaType string) (string, error) {
	if mediaType == "tv" {
		v, err := a.Seerr.TV(ctx, tmdbID)
		return v.Overview, err
	}
	m, err := a.Seerr.Movie(ctx, tmdbID)
	return m.Overview, err
}

// fillHintMedia loads the round's media card data (title/poster/synopsis/
// credits) into a hintView for the wrong-guess retry fragment.
func (a *App) fillHintMedia(r *http.Request, roundID int, view *hintView) {
	var mediaID int
	if err := a.DB.QueryRowContext(r.Context(),
		`SELECT media_id FROM rounds WHERE id = ?`, roundID).Scan(&mediaID); err != nil {
		return
	}
	var (
		title     string
		mediaType string
		year      sql.NullInt64
		poster    sql.NullString
		overview  sql.NullString
		credits   sql.NullString
	)
	err := a.DB.QueryRowContext(r.Context(),
		`SELECT title, media_type, year, poster_path, overview, credits FROM media WHERE id = ?`,
		mediaID).Scan(&title, &mediaType, &year, &poster, &overview, &credits)
	if err != nil {
		return
	}
	view.Title, view.MediaType, view.Year = title, mediaType, int(year.Int64)
	if poster.Valid {
		view.PosterPath = poster.String
	}
	if overview.Valid {
		view.Overview = overview.String
	}
	if credits.Valid && credits.String != "" {
		var sc struct {
			Cast     []string `json:"cast"`
			Director string   `json:"director"`
			Creators []string `json:"creators"`
		}
		if json.Unmarshal([]byte(credits.String), &sc) == nil {
			view.Cast, view.Director, view.Creators = sc.Cast, sc.Director, sc.Creators
		}
	}
	view.HasAbout = view.Overview != "" || len(view.Cast) > 0 ||
		view.Director != "" || len(view.Creators) > 0
}
