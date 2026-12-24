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

	"github.com/glarizza/snitchlist/internal/content"
	"github.com/glarizza/snitchlist/internal/game"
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
		"Types":     customGameTypeOptions(),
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
	// DealQuestion decides between a question, the end-of-round recap, or
	// a first-ever deal (which starts the first round).
	q, recap, err := a.Game.DealQuestion(r.Context(), sess.UserID)
	if err != nil {
		if errors.Is(err, game.ErrNoRounds) || errors.Is(err, game.ErrTooFewOptions) {
			a.Log.Debug("no rounds available", "user", sess.UserID, "error", err)
			a.renderFragment(w, "nomore.html", map[string]string{
				"Hint": noMaterialHint(a)})
			return
		}
		a.Log.Error("new question", "error", err, "user", sess.UserID)
		http.Error(w, "could not start a round", http.StatusInternalServerError)
		return
	}
	if recap != nil {
		a.renderFragment(w, "recap.html", recap)
		return
	}
	a.Log.Debug("question created",
		"user", sess.UserID, "round", q.ID, "type", q.Type, "options", len(q.Options))
	fifty, fp := a.hintState(r, q.ID, sess.UserID)
	view := a.buildRoundView(r, q)
	view.ShowFifty = !fifty && len(q.Options) > 2 && game.FiftyHintOK(q.Type)
	// hint availability is a registry property per type (spec
	// 20261214-count-and-head-to-head, C7); who_didnt_watch and the
	// one-shot matchup simply have no valid hint.
	view.ShowFingerprint = !fp && game.FingerprintHintOK(q.Type)
	switch view.Kind {
	case "titles":
		a.renderFragment(w, "round-titles.html", view)
		return
	case "matchup":
		a.renderFragment(w, "round-matchup.html", view)
		return
	}
	a.renderFragment(w, "round-players.html", view)
}

// handleRoundStart is the recap's "Play again": start the next match —
// continuing the game type just played (Custom stays Custom) — and deal its
// first question immediately (one click, no recap in between).
func (a *App) handleRoundStart(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if f, err := a.loadFlags(sess); err == nil && a.blockedForOptOut(w, r, f) {
		return
	}
	if !a.roundLimiter.allow(sess.UserID) {
		a.Log.Warn("rate limited: round start", "user", sess.UserID)
		http.Error(w, "slow down a moment", http.StatusTooManyRequests)
		return
	}
	if _, err := a.Game.StartAgainMatch(r.Context(), sess.UserID); err != nil {
		a.Log.Error("start match", "error", err, "user", sess.UserID)
		http.Error(w, "could not start a match", http.StatusInternalServerError)
		return
	}
	// Delegate to the normal round path for dealing + rendering.
	a.handleRound(w, r)
}

// handleClassicRoundStart is the title screen's "Classic Game": start (or
// resume) a CLASSIC match explicitly, superseding any open Custom match, then
// deal. Posting to /round instead resumed whatever match was open, so an
// unfinished Custom match came back under the Classic button (playtest
// feedback 20261223).
func (a *App) handleClassicRoundStart(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if f, err := a.loadFlags(sess); err == nil && a.blockedForOptOut(w, r, f) {
		return
	}
	if !a.roundLimiter.allow(sess.UserID) {
		a.Log.Warn("rate limited: classic start", "user", sess.UserID)
		http.Error(w, "slow down a moment", http.StatusTooManyRequests)
		return
	}
	if _, err := a.Game.StartRound(r.Context(), sess.UserID); err != nil {
		a.Log.Error("start classic match", "error", err, "user", sess.UserID)
		http.Error(w, "could not start a match", http.StatusInternalServerError)
		return
	}
	a.handleRound(w, r)
}

// typeOption is one question-type selector in the Custom-Game setup card.
type typeOption struct {
	Slug  string
	Label string
}

// customGameTypeSlugs lists the seven question types — everyday first, then
// rare — in the order the setup card shows them.
func customGameTypeSlugs() []string {
	slugs := append([]string{}, game.WatchTypes()...)
	return append(slugs, game.RareTypes()...)
}

// customGameTypeOptions pairs each question-type slug with its player-facing
// label for the Custom-Game setup card.
func customGameTypeOptions() []typeOption {
	slugs := customGameTypeSlugs()
	out := make([]typeOption, 0, len(slugs))
	for _, s := range slugs {
		out = append(out, typeOption{Slug: s, Label: content.TypeName(s)})
	}
	return out
}

// handleCustomRoundStart begins a Custom-Game match from the setup card:
// validate the selection, run the CG9 start guard, start the tagged match,
// and deal its first question (spec 20261218-custom-game).
func (a *App) handleCustomRoundStart(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	if f, err := a.loadFlags(sess); err == nil && a.blockedForOptOut(w, r, f) {
		return
	}
	if !a.roundLimiter.allow(sess.UserID) {
		a.Log.Warn("rate limited: custom round start", "user", sess.UserID)
		http.Error(w, "slow down a moment", http.StatusTooManyRequests)
		return
	}
	// htmx carries CSRF in a header, so the session middleware leaves the body
	// unparsed; parse it here so the multi-value "types" field is readable
	// (PostFormValue would lazily parse but yields only the first value).
	_ = r.ParseForm()
	valid := make(map[string]bool, 7)
	for _, s := range customGameTypeSlugs() {
		valid[s] = true
	}
	var types []string
	for _, t := range r.PostForm["types"] {
		if !valid[t] {
			a.renderCustomSetupError(w, r, "That question type isn't one of ours — go back and try again.")
			return
		}
		types = append(types, t)
	}
	if len(types) == 0 {
		a.renderCustomSetupError(w, r, "Pick at least one question type to play.")
		return
	}
	roundLength := 5 // default when the field is left blank
	if v := r.PostFormValue("round_length"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			a.renderCustomSetupError(w, r, "Round length must be a number.")
			return
		}
		roundLength = n
	}
	if roundLength < 3 || roundLength > 30 {
		a.renderCustomSetupError(w, r, "Round length must be between 3 and 30.")
		return
	}
	// CG9 start guard: never begin a match none of whose chosen types can be dealt.
	if !a.Game.AnyTypeAvailable(r.Context(), types) {
		a.renderCustomSetupError(w, r, "None of those question types have any material yet. Try different types, or play Classic Game.")
		return
	}
	if _, err := a.Game.StartCustomRound(r.Context(), sess.UserID, types, roundLength); err != nil {
		a.Log.Error("start custom match", "error", err, "user", sess.UserID)
		http.Error(w, "could not start a match", http.StatusInternalServerError)
		return
	}
	// Delegate to the normal round path for dealing + rendering.
	a.handleRound(w, r)
}

// renderCustomSetupError returns a friendly validation message in place of the
// question area — the CG9 "never a dead start" feedback.
func (a *App) renderCustomSetupError(w http.ResponseWriter, r *http.Request, msg string) {
	a.renderFragment(w, "custom-error.html", map[string]any{
		"Message": msg,
	})
}

// roundView is the client-safe projection of a question. It deliberately has
// NO answer field (D13): the correct option is indistinguishable from the
// decoys until the guess is submitted.
type roundView struct {
	RoundID   int
	Type      string
	TypeLabel string // player-facing question-type name for the chip
	Mode      string // "classic" | "custom" — the CG10 mode chip
	Kind      string // "players" | "titles"
	Prompt    string
	// Negative marks the inverted question ("who DIDN'T watch…") so the
	// UI can cue it in red — it reads differently from every other
	// question and players should notice the switch instantly (playtest).
	Negative        bool
	HasMedia        bool
	Title           string
	Year            int
	MediaType       string
	PosterPath      string
	FeaturedName    string
	FeaturedAvatar  string
	Options         []game.Option
	ShowFifty       bool
	ShowFingerprint bool
}

func (a *App) buildRoundView(r *http.Request, q game.Question) roundView {
	v := roundView{RoundID: q.ID, Type: q.Type, TypeLabel: content.TypeName(q.Type), Mode: a.Game.RoundMode(r.Context(), q.ID), Options: q.Options}
	switch q.Type {
	case game.QWhoWatched:
		v.Kind, v.Prompt = "players", "Who watched this?"
	case game.QWhoDidntWatch:
		v.Kind, v.Prompt = "players", "Who DIDN'T watch this?"
		v.Negative = true
	case game.QWhoRequested:
		v.Kind, v.Prompt = "players", "Who requested this?"
	case game.QHeadToHead:
		v.Kind = "matchup" // side-by-side poster cards (round-matchup.html)
		// Direction is derived at render time from the counts: if the
		// correct option is the higher one, the question asked "more".
		v.Prompt = "Which did MORE people watch?"
		counts := map[int]int{}
		for _, o := range q.Options {
			var n int
			_ = a.DB.QueryRowContext(r.Context(), `
				SELECT COUNT(DISTINCT uw.user_id) FROM user_watched uw
				JOIN users u ON u.id = uw.user_id
				WHERE uw.media_id = ? AND uw.watched = 1
				  AND u.deleted = 0 AND u.opted_out = 0`, o.ID).Scan(&n)
			counts[o.ID] = n
		}
		if len(q.AnswerIDs) > 0 {
			correct := counts[q.AnswerIDs[0]]
			other := -1
			for _, o := range q.Options {
				if o.ID != q.AnswerIDs[0] {
					other = o.ID
				}
			}
			if other != -1 && correct < counts[other] {
				v.Prompt = "Which did FEWER people watch?"
			}
		}
	case game.QWhatRequested:
		v.Kind = "titles"
		var name string
		_ = a.DB.QueryRowContext(r.Context(), `
			SELECT COALESCE(NULLIF(display_name_override,''), display_name)
			FROM users WHERE id = ?`, q.UserID).Scan(&name)
		v.Prompt = "What else has " + name + " requested?"
	case game.QWatchCount:
		v.Kind = "titles"
		// The question is about a title: name it (playtest 20261214:
		// "How many people watched this?" had no referent).
		var title string
		_ = a.DB.QueryRowContext(r.Context(),
			`SELECT COALESCE(title,'') FROM media WHERE id = ?`, q.MediaID).Scan(&title)
		if title == "" {
			title = "this"
		}
		v.Prompt = "How many people watched " + title + "?"
	case game.QWhichWatched:
		v.Kind = "titles"
		var name string
		_ = a.DB.QueryRowContext(r.Context(), `
			SELECT COALESCE(NULLIF(display_name_override,''), display_name)
			FROM users WHERE id = ?`, q.UserID).Scan(&name)
		v.FeaturedName = name
		v.Prompt = "Which of these did " + name + " watch?"
	}
	if q.MediaID != 0 {
		var title, poster, mediaType string
		var year int
		err := a.DB.QueryRowContext(r.Context(), `
			SELECT COALESCE(title,''), COALESCE(year,0), COALESCE(poster_path,''), media_type
			FROM media WHERE id = ?`, q.MediaID).Scan(&title, &year, &poster, &mediaType)
		if err == nil {
			v.HasMedia, v.Title, v.Year, v.PosterPath, v.MediaType = true, title, year, poster, mediaType
		}
	}
	if v.Kind == "titles" {
		_ = a.DB.QueryRowContext(r.Context(), `
			SELECT COALESCE(avatar_url,'') FROM users WHERE id = ?`, q.UserID).Scan(&v.FeaturedAvatar)
	}
	return v
}

// hintView drives the hint/retry fragments.
type hintView struct {
	RoundID   int
	Type      string
	TypeLabel string
	Mode      string // "classic" | "custom" — the CG10 mode chip
	Options   []game.Option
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
	// The fingerprint hint needs a "this person" anchor; who_didnt_watch
	// has none, so never offer it there on any render path (playtest).
	qt, _ := a.Game.QuestionType(r.Context(), roundID)
	a.renderFragment(w, "options.html", hintView{
		RoundID: roundID, Options: options,
		Type: qt, TypeLabel: content.TypeName(qt),
		ShowFifty:       false,
		ShowFingerprint: !fp && game.FingerprintHintOK(qt),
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
	qt, _ := a.Game.QuestionType(r.Context(), roundID)
	view := hintView{RoundID: roundID, Type: qt, TypeLabel: content.TypeName(qt)}
	fp, options, err := a.Game.UseFingerprint(r.Context(), roundID, sess.UserID)
	switch {
	case errors.Is(err, game.ErrNoFingerprint):
		// Hint not consumed; offer the other hint if available.
		fifty, _ := a.hintState(r, roundID, sess.UserID)
		view.Options = a.currentOptions(r, roundID)
		view.Note = "They haven't watched another title yet — hint not used."
		view.ShowFifty = !fifty && len(view.Options) > 2
		// The fingerprint hint cannot succeed here; offering it again
		// would be a lie (playtest: failure loop).
		view.ShowFingerprint = false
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
	view.ShowFifty = !fifty && len(options) > 2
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
	guessID, err := strconv.Atoi(r.PostFormValue("guess_id"))
	if err != nil {
		http.Error(w, "missing guess_id", http.StatusBadRequest)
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
		qt, _ := a.Game.QuestionType(r.Context(), roundID)
		view := hintView{
			RoundID: roundID, Options: reveal.Remaining,
			Type: qt, TypeLabel: content.TypeName(qt),
			Mode:            a.Game.RoundMode(r.Context(), roundID),
			AttemptsLeft:    reveal.AttemptsLeft,
			ShowFifty:       !fifty && len(reveal.Remaining) > 2 && game.FiftyHintOK(qt),
			ShowFingerprint: !fp && game.FingerprintHintOK(qt),
		}
		a.fillHintMedia(r, roundID, &view)
		a.renderFragment(w, "wrongguess.html", view)
		return
	}
	a.Log.Debug("guess scored",
		"user", sess.UserID, "round", roundID, "guess", guessID,
		"correct", reveal.Reveal.Correct, "points", reveal.Reveal.Points, "streak", reveal.Reveal.Streak)
	qt, _ := a.Game.QuestionType(r.Context(), roundID)
	a.renderFragment(w, "reveal.html", revealView{Reveal: reveal.Reveal, RoundID: roundID,
		Type: qt, TypeLabel: content.TypeName(qt), Mode: a.Game.RoundMode(r.Context(), roundID)})
}

// revealView is the client-safe projection of a reveal.
type revealView struct {
	game.Reveal
	RoundID   int
	Type      string
	TypeLabel string
	Mode      string // "classic" | "custom" — the CG10 mode chip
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
	var qMedia sql.NullInt64
	err = a.DB.QueryRowContext(r.Context(),
		`SELECT media_id FROM questions WHERE id = ? AND player_id = ?`, roundID, sess.UserID).Scan(&qMedia)
	if err != nil {
		http.Error(w, "round not found", http.StatusNotFound)
		return
	}
	mediaID := int(qMedia.Int64)
	// Matchup questions carry no single media_id: each card's about button
	// names the title it was asked about. The override must be one of the
	// question's own options — no arbitrary lookups through this endpoint.
	if override, oerr := strconv.Atoi(r.FormValue("media_id")); oerr == nil && override != 0 && mediaID == 0 {
		var optsJSON string
		_ = a.DB.QueryRowContext(r.Context(),
			`SELECT options FROM questions WHERE id = ?`, roundID).Scan(&optsJSON)
		var ids []int
		_ = json.Unmarshal([]byte(optsJSON), &ids)
		for _, id := range ids {
			if id == override {
				mediaID = override
			}
		}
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
		`SELECT media_id FROM questions WHERE id = ?`, roundID).Scan(&mediaID); err != nil {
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

// noMaterialHint explains, in source-aware terms, why the question pool is
// empty: a deal runs dry until a source has synced material (spec 20261214
// WS2 — Seerr-only, Tautulli-only, or both).
func noMaterialHint(a *App) string {
	switch {
	case !a.SeerrConfigured && !a.WatchConfigured:
		return "No media source is configured, so there is nothing to ask about yet."
	case !a.SeerrConfigured:
		return "This install asks about watches only (no Seerr configured): " +
			"new rounds appear as Tautulli syncs watch history."
	case !a.WatchConfigured:
		return "This install asks about requests only (no Tautulli configured): " +
			"new rounds appear as Seerr syncs requests."
	default:
		return "You have seen every eligible title for now. New watches or " +
			"requests will bring more rounds."
	}
}
