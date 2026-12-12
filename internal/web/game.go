package web

import (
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
		if _, ok := sessionFrom(r.Context()); !ok {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		next(w, r)
	}
}

func (a *App) handlePlay(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	a.render(w, r, "play.html", map[string]any{"CSRFToken": sess.CSRFToken})
}

// handleRound creates the next classic round and returns the fragment.
func (a *App) handleRound(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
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
	a.renderFragment(w, "round.html", roundView{Round: round})
}

// roundView is the client-safe projection of a round. It deliberately has
// no answer field (D13): the correct option is indistinguishable from the
// decoys until the guess is submitted.
type roundView struct {
	game.Round
}

// handleHint applies the 50/50 hint and returns reduced options.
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
		if errors.Is(err, game.ErrRoundNotFound) {
			a.Log.Warn("hint for unknown round", "user", sess.UserID, "round", roundID)
			http.Error(w, "round not found", http.StatusNotFound)
			return
		}
		a.Log.Error("hint", "error", err)
		http.Error(w, "hint failed", http.StatusInternalServerError)
		return
	}
	a.Log.Debug("hint used", "user", sess.UserID, "round", roundID, "optionsLeft", len(options))
	a.renderFragment(w, "options.html", map[string]any{"RoundID": roundID, "Options": options})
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
			a.Log.Warn("guess for unknown round", "user", sess.UserID, "round", roundID)
			http.Error(w, "round not found", http.StatusNotFound)
		default:
			a.Log.Error("guess", "error", err)
			http.Error(w, "guess failed", http.StatusInternalServerError)
		}
		return
	}
	a.Log.Debug("guess scored",
		"user", sess.UserID, "round", roundID, "guess", guessID,
		"correct", reveal.Correct, "points", reveal.Points, "streak", reveal.Streak)
	a.renderFragment(w, "reveal.html", revealView{Reveal: reveal, RoundID: roundID})
}

// revealView is the client-safe projection of a reveal.
type revealView struct {
	game.Reveal
	RoundID int
}

func (v revealView) RequestedLabel() string {
	if v.RequestedAt.IsZero() {
		return ""
	}
	return "requested " + v.RequestedAt.Format("January 2006")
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
