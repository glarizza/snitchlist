// Package game implements eligibility, round generation, decoys and scoring
// (design doc §6.1–§6.5). The correct answer never leaves server-side state
// until a guess is submitted (D13).
package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"time"
)

// ErrNoRounds means the player has exhausted every eligible item.
var ErrNoRounds = errors.New("no eligible rounds")

// ErrAlreadyGuessed means the round was already answered.
var ErrAlreadyGuessed = errors.New("round already guessed")

// ErrRoundNotFound means the round doesn't exist or isn't the player's.
var ErrRoundNotFound = errors.New("round not found")

// ErrTooFewOptions means too few decoys were available to build a round.
var ErrTooFewOptions = errors.New("not enough decoys available")

// ErrInvalidGuess means the guessed user was not one of the round's options.
var ErrInvalidGuess = errors.New("invalid guess")

// ErrHintUsed means this round already had a hint applied (one per round).
var ErrHintUsed = errors.New("hint already used")

// ErrNoFingerprint means the answer user has no other eligible title to
// show as a fingerprint hint (the hint is not consumed).
var ErrNoFingerprint = errors.New("no fingerprint available")

// Option is one tappable choice shown to the player.
type Option struct {
	UserID      int    `json:"user_id"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url,omitempty"`
}

// Round is a generated classic round. AnswerUserID is server-side only —
// it must never be serialized to a client before the guess (D13).
type Round struct {
	ID           int
	MediaID      int
	Title        string
	Year         int
	MediaType    string
	PosterPath   string
	Options      []Option
	AnswerUserID int
}

// Reveal is shown after a guess. Media fields stay visible so players know
// what they were guessing about (post-guess, so no D13 concern).
type Reveal struct {
	Correct       bool
	Answer        Option
	RequestedAt   time.Time
	CoRequesters  []Option
	Points        int
	Streak        int
	TotalPoints   int
	OthersCorrect int
	// Watch data (aggregate-only; design doc §18.2/§18.4). WatchTracked is
	// true when watch_stats has a row for this item.
	WatchTracked bool
	WatchedBy    int
	// RequesterWatchedKnown is false when the item has no known earliest
	// requester to attribute watching to (rare).
	RequesterWatchedKnown bool
	RequesterWatched      bool
	WatchersBeyond        int
	Title                 string
	Year                  int
	MediaType             string
	PosterPath            string
}

// GuessResult is what one guess submission produces. A non-final result is
// a wrong guess with attempts remaining: the answer is NOT revealed.
type GuessResult struct {
	Final        bool
	Reveal       Reveal
	Remaining    []Option // options still available (wrong guesses ruled out)
	AttemptsLeft int
}

// Game runs rounds against the SQLite store.
type Game struct {
	DB   *sql.DB
	Rand *rand.Rand
	Now  func() time.Time
	// Options is the number of options per round (answer + decoys).
	// Zero means the default of 4.
	Options int
	// GuessesPerRound is how many attempts a player gets before the answer
	// is revealed. Zero means the default of 3 (playtest decision, 2026-12-11).
	GuessesPerRound int
	// WatchFilter restricts the round pool by Tautulli watch data
	// ("", "any": no filtering; "watched": at least one view;
	// "unwatched": never watched). Design doc §18.2.
	WatchFilter string
}

// maxGuesses returns the configured attempt count (default 3).
func (g *Game) maxGuesses() int {
	if g.GuessesPerRound >= 1 {
		return g.GuessesPerRound
	}
	return 3
}

func (g *Game) optionCount() int {
	if g.Options >= 2 {
		return g.Options
	}
	return 4
}

func (g *Game) rand() *rand.Rand {
	if g.Rand != nil {
		return g.Rand
	}
	return rand.New(rand.NewSource(time.Now().UnixNano()))
}

func (g *Game) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now().UTC()
}

type candidate struct {
	mediaID        int
	title          string
	year           int
	mediaType      string
	poster         string
	answerUserID   int
	firstRequested string
}

// NewRound picks an eligible item the player hasn't seen yet; once every
// eligible item has been seen, the pool resets with wrong answers first
// (design doc §6.1).
//
// D12 (revised after the Dec 11 2026 playtest): the player's own requests
// are NOT excluded — doubting yourself on a popular show is part of the fun,
// and the player may also appear as a decoy (pickDecoys). Rounds where the
// player is the answer are "free points", accepted by the owner as the tradeoff.
func (g *Game) NewRound(ctx context.Context, playerID int) (Round, error) {
	// Candidates: either unseen or previously answered wrong. Unseen sort
	// first; RANDOM() breaks ties. Watch filter appended when configured.
	watchClause := ""
	switch g.WatchFilter {
	case "watched":
		watchClause = `AND EXISTS (
		        SELECT 1 FROM watch_stats ws
		        WHERE ws.media_id = em.media_id AND ws.views > 0)`
	case "unwatched":
		watchClause = `AND NOT EXISTS (
		        SELECT 1 FROM watch_stats ws
		        WHERE ws.media_id = em.media_id AND ws.views > 0)`
	}
	candidates := `
		SELECT em.media_id, em.title, COALESCE(em.year,0), em.media_type,
		       COALESCE(em.poster_path,''), em.answer_user_id, em.first_requested_at
		FROM eligible_media em
		WHERE
		  (
		        NOT EXISTS (
		          SELECT 1 FROM rounds r
		          WHERE r.player_id = ? AND r.media_id = em.media_id AND r.mode = 'classic'
		        )
		        OR EXISTS (
		          SELECT 1 FROM rounds r2
		          WHERE r2.player_id = ? AND r2.media_id = em.media_id
		            AND r2.guessed_user_id IS NOT NULL AND r2.correct = 0
		        )
		      )
		` + watchClause + `
		ORDER BY
		  (EXISTS (
		    SELECT 1 FROM rounds r3
		    WHERE r3.player_id = ? AND r3.media_id = em.media_id AND r3.mode = 'classic'
		  )) ASC,
		  RANDOM()
		LIMIT 12`

	rows, err := g.DB.QueryContext(ctx, candidates, playerID, playerID, playerID)
	if err != nil {
		return Round{}, err
	}
	defer rows.Close()

	var list []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.mediaID, &c.title, &c.year, &c.mediaType,
			&c.poster, &c.answerUserID, &c.firstRequested); err != nil {
			return Round{}, err
		}
		list = append(list, c)
	}
	if err := rows.Err(); err != nil {
		return Round{}, err
	}
	if len(list) == 0 {
		return Round{}, ErrNoRounds
	}
	g.rand().Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })

	// Own-answer rounds (the player requested the item) are rare by design:
	// D12 revision made them eligible, but the playtest showed players DO
	// remember their own requests. They surface at a 1/denom rate with
	// denom drawn from [10..19] each round — roughly once every 10–19
	// rounds, never a strict interval (owner decision, 2026-12-11).
	primary, secondary := g.orderOwnCandidates(list, playerID)
	for _, c := range primary {
		round, err := g.buildRound(ctx, playerID, c, roundMeta{mode: "classic"})
		if err == nil {
			return round, nil
		}
		if !errors.Is(err, ErrTooFewOptions) {
			return Round{}, err
		}
	}
	for _, c := range secondary {
		round, err := g.buildRound(ctx, playerID, c, roundMeta{mode: "classic"})
		if err == nil {
			return round, nil
		}
		if !errors.Is(err, ErrTooFewOptions) {
			return Round{}, err
		}
	}
	return Round{}, ErrTooFewOptions
}

// orderOwnCandidates splits candidates into the order to try them: when the
// player has own-request items in the pool, this round draws a random
// denominator in [10..19] and puts own items first with probability 1/denom.
func (g *Game) orderOwnCandidates(list []candidate, playerID int) (primary, secondary []candidate) {
	var own, others []candidate
	for _, c := range list {
		if c.answerUserID == playerID {
			own = append(own, c)
		} else {
			others = append(others, c)
		}
	}
	if len(own) == 0 {
		return others, nil
	}
	denom := 10 + g.rand().Intn(10) // 10..19
	if g.rand().Float64() < 1.0/float64(denom) {
		return own, others
	}
	return others, own
}

func (g *Game) buildRound(ctx context.Context, playerID int, c candidate, meta roundMeta) (Round, error) {
	decoys, err := g.pickDecoys(ctx, playerID, c.mediaID, c.answerUserID)
	if err != nil {
		return Round{}, err
	}
	options := append([]Option{{UserID: c.answerUserID, DisplayName: "", AvatarURL: ""}}, decoys...)
	// Fill in the answer option's display data.
	ans, err := g.userOption(ctx, c.answerUserID)
	if err != nil {
		return Round{}, err
	}
	options[0] = ans
	// Shuffle on the server (design doc §6.4).
	g.rand().Shuffle(len(options), func(i, j int) { options[i], options[j] = options[j], options[i] })

	ts := g.now().Format(time.RFC3339Nano)
	optionIDs := make([]int, 0, len(options))
	for _, o := range options {
		optionIDs = append(optionIDs, o.UserID)
	}
	optsJSON, err := json.Marshal(optionIDs)
	if err != nil {
		return Round{}, err
	}
	mode := meta.mode
	if mode == "" {
		mode = "classic"
	}
	var dailyDate, setID, setIdx any
	if meta.dailyDate != "" {
		dailyDate = meta.dailyDate
	}
	if meta.setID > 0 {
		setID = meta.setID
		setIdx = meta.setIdx
	}
	res, err := g.DB.ExecContext(ctx, `
		INSERT INTO rounds (player_id, media_id, answer_user_id, options, mode,
		                     daily_date, set_id, set_idx, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		playerID, c.mediaID, c.answerUserID, string(optsJSON), mode,
		dailyDate, setID, setIdx, ts)
	if err != nil {
		return Round{}, err
	}
	roundID, err := res.LastInsertId()
	if err != nil {
		return Round{}, err
	}
	at, _ := time.Parse(time.RFC3339, c.firstRequested)
	_ = at
	return Round{
		ID: int(roundID), MediaID: c.mediaID, Title: c.title, Year: c.year,
		MediaType: c.mediaType, PosterPath: c.poster, Options: options,
		AnswerUserID: c.answerUserID,
	}, nil
}

// roundMeta carries challenge-mode metadata into round creation.
type roundMeta struct {
	mode      string // "classic" or a challenge mode
	dailyDate string // set for daily mode rounds (unique-per-day index)
	setID     int    // 0 = not in a set
	setIdx    int
}

// RoundFromRow rebuilds a Round (without reveal state) from a stored round
// id — used to re-serve an in-progress set round.
func (g *Game) RoundFromRow(ctx context.Context, roundID int) (*Round, error) {
	var r Round
	var optionsJSON string
	err := g.DB.QueryRowContext(ctx, `
		SELECT r.media_id, r.answer_user_id, r.options,
		       m.title, COALESCE(m.year,0), m.media_type, COALESCE(m.poster_path,'')
		FROM rounds r JOIN media m ON m.id = r.media_id
		WHERE r.id = ?`, roundID).
		Scan(&r.MediaID, &r.AnswerUserID, &optionsJSON, &r.Title, &r.Year, &r.MediaType, &r.PosterPath)
	if err != nil {
		return nil, err
	}
	r.ID = roundID
	var ids []int
	if err := json.Unmarshal([]byte(optionsJSON), &ids); err != nil {
		return nil, err
	}
	opts, err := g.optionsByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	r.Options = opts
	return &r, nil
}

// pickDecoys returns weighted-random decoys (design doc §6.4): eligible
// users who aren't the answer and aren't co-requesters of this item. The
// player may appear (D12 revised, Dec 11 2026 playtest). Weighted by Seerr
// request_count.
func (g *Game) pickDecoys(ctx context.Context, playerID, mediaID, answerUserID int) ([]Option, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT u.id, COALESCE(NULLIF(u.display_name_override,''), u.display_name), COALESCE(u.avatar_url,''), u.request_count
		FROM users u
		WHERE u.deleted = 0 AND u.opted_out = 0
		  AND u.id <> ?
		  AND u.request_count > 0
		  AND EXISTS (
		        SELECT 1 FROM eligible_media em2
		        WHERE em2.answer_user_id = u.id
		  )
		  AND NOT EXISTS (
		        SELECT 1 FROM requests co
		        WHERE co.media_id = ? AND co.deleted = 0 AND co.requested_by = u.id
		  )`,
		answerUserID, mediaID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type candidateUser struct {
		id     int
		name   string
		avatar string
		weight int
	}
	var pool []candidateUser
	for rows.Next() {
		var c candidateUser
		if err := rows.Scan(&c.id, &c.name, &c.avatar, &c.weight); err != nil {
			return nil, err
		}
		if c.weight < 1 {
			c.weight = 1
		}
		pool = append(pool, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	maxDecoys := g.optionCount() - 1
	if len(pool) <= maxDecoys {
		out := make([]Option, 0, len(pool))
		for _, c := range pool {
			out = append(out, Option{UserID: c.id, DisplayName: c.name, AvatarURL: c.avatar})
		}
		if len(out) < 1 {
			return nil, ErrTooFewOptions
		}
		g.rand().Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
		return out, nil
	}

	// Weighted sampling without replacement (Efraimidis–Spirakis).
	type keyed struct {
		c   candidateUser
		key float64
	}
	keyedPool := make([]keyed, 0, len(pool))
	for _, c := range pool {
		u := g.rand().Float64()
		if u <= 0 {
			u = 1e-9
		}
		keyedPool = append(keyedPool, keyed{c: c, key: math.Pow(u, 1.0/float64(c.weight))})
	}
	for i := 1; i < len(keyedPool); i++ { // insertion sort by key desc
		for j := i; j > 0 && keyedPool[j].key > keyedPool[j-1].key; j-- {
			keyedPool[j], keyedPool[j-1] = keyedPool[j-1], keyedPool[j]
		}
	}
	out := make([]Option, 0, maxDecoys)
	for _, k := range keyedPool[:maxDecoys] {
		out = append(out, Option{UserID: k.c.id, DisplayName: k.c.name, AvatarURL: k.c.avatar})
	}
	g.rand().Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out, nil
}

// Fingerprint is the "another title by the same person" hint content.
type Fingerprint struct {
	Title      string
	Year       int
	MediaType  string
	PosterPath string
}

// UseHint applies the 50/50 hint: keeps roughly half the options and marks
// the round. High-value hint — big point discount. The fingerprint hint can
// still be used afterwards (both are allowed in one round); using fifty
// twice is rejected.
func (g *Game) UseHint(ctx context.Context, roundID, playerID int) ([]Option, error) {
	var optsJSON string
	var answerUserID, hintFifty int
	err := g.DB.QueryRowContext(ctx,
		`SELECT options, answer_user_id, hint_fifty FROM rounds WHERE id = ? AND player_id = ?`,
		roundID, playerID).Scan(&optsJSON, &answerUserID, &hintFifty)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRoundNotFound
	}
	if err != nil {
		return nil, err
	}
	if hintFifty == 1 {
		return nil, ErrHintUsed
	}
	var ids []int
	if err := json.Unmarshal([]byte(optsJSON), &ids); err != nil {
		return nil, err
	}
	if _, err := g.DB.ExecContext(ctx,
		`UPDATE rounds SET hint_used = 1, hint_fifty = 1 WHERE id = ? AND player_id = ?`,
		roundID, playerID); err != nil {
		return nil, err
	}
	// Leave roughly half the options (playtest fix, Dec 11 2026): 6 options →
	// 3 left, 8 → 4, 4 → 2. The answer is always kept.
	keepCount := (len(ids) + 1) / 2
	if keepCount < 2 {
		keepCount = 2
	}
	if keepCount > len(ids) {
		keepCount = len(ids)
	}
	other := make([]int, 0, len(ids)-1)
	for _, id := range ids {
		if id != answerUserID {
			other = append(other, id)
		}
	}
	g.rand().Shuffle(len(other), func(i, j int) { other[i], other[j] = other[j], other[i] })
	if len(other) > keepCount-1 {
		other = other[:keepCount-1]
	}
	keep := append([]int{answerUserID}, other...)
	g.rand().Shuffle(len(keep), func(i, j int) { keep[i], keep[j] = keep[j], keep[i] })

	placeholders := ""
	args := make([]any, 0, len(keep))
	for i, id := range keep {
		if i > 0 {
			placeholders += ","
		}
		placeholders += "?"
		args = append(args, id)
	}
	rows, err := g.DB.QueryContext(ctx, fmt.Sprintf(
		`SELECT id, COALESCE(NULLIF(display_name_override,''), display_name), COALESCE(avatar_url,'') FROM users WHERE id IN (%s)`, placeholders), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[int]Option{}
	for rows.Next() {
		var o Option
		if err := rows.Scan(&o.UserID, &o.DisplayName, &o.AvatarURL); err != nil {
			return nil, err
		}
		byID[o.UserID] = o
	}
	out := make([]Option, 0, len(keep))
	for _, id := range keep {
		if o, ok := byID[id]; ok {
			out = append(out, o)
		}
	}
	return out, nil
}

// UseFingerprintHint shows another eligible title requested by the answer
// user (playtest decision, 2026-12-11). Options are unchanged; low-value
// hint — small point discount. Can be combined with fifty in one round;
// using it twice is rejected.
func (g *Game) UseFingerprintHint(ctx context.Context, roundID, playerID int) (Fingerprint, []Option, error) {
	var answerUserID, mediaID, hintFP int
	var optsJSON string
	err := g.DB.QueryRowContext(ctx,
		`SELECT answer_user_id, media_id, options, hint_fingerprint FROM rounds WHERE id = ? AND player_id = ?`,
		roundID, playerID).Scan(&answerUserID, &mediaID, &optsJSON, &hintFP)
	if errors.Is(err, sql.ErrNoRows) {
		return Fingerprint{}, nil, ErrRoundNotFound
	}
	if err != nil {
		return Fingerprint{}, nil, err
	}
	if hintFP == 1 {
		return Fingerprint{}, nil, ErrHintUsed
	}

	var fp Fingerprint
	err = g.DB.QueryRowContext(ctx, `
		SELECT m.title, COALESCE(m.year,0), m.media_type, COALESCE(m.poster_path,'')
		FROM eligible_media em
		JOIN media m ON m.id = em.media_id
		WHERE em.answer_user_id = ? AND em.media_id <> ?
		ORDER BY RANDOM() LIMIT 1`, answerUserID, mediaID).
		Scan(&fp.Title, &fp.Year, &fp.MediaType, &fp.PosterPath)
	if errors.Is(err, sql.ErrNoRows) {
		return Fingerprint{}, nil, ErrNoFingerprint // hint not consumed
	}
	if err != nil {
		return Fingerprint{}, nil, err
	}
	if _, err := g.DB.ExecContext(ctx,
		`UPDATE rounds SET hint_used = 1, hint_fingerprint = 1 WHERE id = ? AND player_id = ?`,
		roundID, playerID); err != nil {
		return Fingerprint{}, nil, err
	}
	var ids []int
	_ = json.Unmarshal([]byte(optsJSON), &ids)
	options, err := g.optionsByID(ctx, ids)
	if err != nil {
		return Fingerprint{}, nil, err
	}
	return fp, options, nil
}

// SubmitGuess scores one guess. The answer is revealed only on a correct
// guess or when attempts are exhausted; wrong guesses with attempts left
// return Final=false with the remaining options (playtest decision,
// 2026-12-11: "3 total guesses"). A finalized round rejects further guesses.
//
// Scoring (design doc §6.5, revised 2026-12-11):
//   - base by attempt: 100 / 60 / 30
//   - hints stack: fifty discounts (1 − 2/N), fingerprint half that;
//     combined discount capped at 75% (both hints ≈ 25% of base points).
//     N = round option count; skipped when N ≤ 2 (already near coin flip).
//   - streak bonus (+10 per consecutive, capped 100) only for FIRST-TRY
//     correct answers.
func (g *Game) SubmitGuess(ctx context.Context, roundID, playerID, guessUserID int) (GuessResult, error) {
	var (
		mediaID, answerUserID, attempts int
		guessed                         sql.NullInt64
		hintFifty, hintFP               int
		optsJSON                        string
		wrongJSON                       sql.NullString
	)
	err := g.DB.QueryRowContext(ctx,
		`SELECT media_id, answer_user_id, guessed_user_id, hint_fifty, hint_fingerprint, attempts, options, wrong_guesses
		 FROM rounds WHERE id = ? AND player_id = ?`, roundID, playerID).
		Scan(&mediaID, &answerUserID, &guessed, &hintFifty, &hintFP, &attempts, &optsJSON, &wrongJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return GuessResult{}, ErrRoundNotFound
	}
	if err != nil {
		return GuessResult{}, err
	}
	if guessed.Valid {
		return GuessResult{}, ErrAlreadyGuessed
	}

	var optionIDs []int
	_ = json.Unmarshal([]byte(optsJSON), &optionIDs)
	var wrong []int
	if wrongJSON.Valid && wrongJSON.String != "" {
		_ = json.Unmarshal([]byte(wrongJSON.String), &wrong)
	}

	attemptsNew := attempts + 1
	correct := guessUserID == answerUserID

	// Validate the guess against the round's stored options: a guess must be
	// one of the displayed choices (defense in depth against crafted POSTs).
	optionSet := map[int]bool{}
	for _, id := range optionIDs {
		optionSet[id] = true
	}
	if !optionSet[guessUserID] {
		return GuessResult{}, ErrInvalidGuess
	}

	if correct {
		base := []int{100, 60, 30}
		idx := attemptsNew - 1
		if idx >= len(base) {
			idx = len(base) - 1
		}
		points := base[idx]
		if (hintFifty == 1 || hintFP == 1) && len(optionIDs) > 2 {
			n := float64(len(optionIDs))
			// Discount = the free-win probability the hint grants:
			// fifty doubles odds (1/N → 2/N): discount 2/N.
			// fingerprint half as helpful: discount 1/N.
			// Stacked and capped at 75%.
			discount := 0.0
			if hintFifty == 1 {
				discount += 2.0 / n
			}
			if hintFP == 1 {
				discount += 1.0 / n
			}
			if discount > 0.75 {
				discount = 0.75
			}
			points = int(float64(points) * (1 - discount))
		}
		streak := 0
		prevStreak := 0
		if attemptsNew == 1 {
			// First-try correct grows the streak; retries don't.
			prevStreak = g.previousStreak(ctx, playerID, roundID)
			bonus := prevStreak * 10
			if bonus > 100 {
				bonus = 100
			}
			points += bonus
			streak = prevStreak + 1
		}
		now := g.now().Format(time.RFC3339Nano)
		if _, err := g.DB.ExecContext(ctx, `
			UPDATE rounds SET guessed_user_id = ?, correct = 1, points = ?, answered_at = ?, attempts = ?
			WHERE id = ? AND player_id = ? AND guessed_user_id IS NULL`,
			guessUserID, points, now, attemptsNew, roundID, playerID); err != nil {
			return GuessResult{}, err
		}
		reveal := Reveal{
			Correct:     true,
			Points:      points,
			Streak:      streak,
			TotalPoints: g.totalPoints(ctx, playerID),
		}
		g.fillRevealMedia(ctx, &reveal, mediaID)
		reveal.Answer, _ = g.userOption(ctx, answerUserID)
		reveal.CoRequesters = g.coRequesters(ctx, mediaID, answerUserID)
		var others int
		_ = g.DB.QueryRowContext(ctx, `
			SELECT count(DISTINCT player_id) FROM rounds
			WHERE media_id = ? AND correct = 1 AND player_id <> ?`, mediaID, playerID).Scan(&others)
		reveal.OthersCorrect = others
		return GuessResult{Final: true, Reveal: reveal}, nil
	}

	// Wrong guess.
	wrong = append(wrong, guessUserID)
	wrongJSONBytes, _ := json.Marshal(wrong)
	if attemptsNew >= g.maxGuesses() {
		// Exhausted: finalize as wrong and reveal.
		now := g.now().Format(time.RFC3339Nano)
		if _, err := g.DB.ExecContext(ctx, `
			UPDATE rounds SET guessed_user_id = ?, correct = 0, points = 0, answered_at = ?,
			       attempts = ?, wrong_guesses = ?
			WHERE id = ? AND player_id = ? AND guessed_user_id IS NULL`,
			guessUserID, now, attemptsNew, string(wrongJSONBytes), roundID, playerID); err != nil {
			return GuessResult{}, err
		}
		reveal := Reveal{
			Correct:     false,
			Points:      0,
			TotalPoints: g.totalPoints(ctx, playerID),
		}
		g.fillRevealMedia(ctx, &reveal, mediaID)
		reveal.Answer, _ = g.userOption(ctx, answerUserID)
		reveal.CoRequesters = g.coRequesters(ctx, mediaID, answerUserID)
		var others int
		_ = g.DB.QueryRowContext(ctx, `
			SELECT count(DISTINCT player_id) FROM rounds
			WHERE media_id = ? AND correct = 1 AND player_id <> ?`, mediaID, playerID).Scan(&others)
		reveal.OthersCorrect = others
		return GuessResult{Final: true, Reveal: reveal}, nil
	}

	// Wrong with attempts left: no reveal; return remaining options.
	if _, err := g.DB.ExecContext(ctx,
		`UPDATE rounds SET attempts = ?, wrong_guesses = ? WHERE id = ? AND player_id = ?`,
		attemptsNew, string(wrongJSONBytes), roundID, playerID); err != nil {
		return GuessResult{}, err
	}
	ruledOut := map[int]bool{}
	for _, id := range wrong {
		ruledOut[id] = true
	}
	keep := make([]int, 0, len(optionIDs))
	for _, id := range optionIDs {
		if !ruledOut[id] {
			keep = append(keep, id)
		}
	}
	remaining, err := g.optionsByID(ctx, keep)
	if err != nil {
		return GuessResult{}, err
	}
	return GuessResult{
		Final:        false,
		Remaining:    remaining,
		AttemptsLeft: g.maxGuesses() - attemptsNew,
	}, nil
}

// fillRevealMedia loads the guessed-about item's display fields plus its
// watch aggregate (design doc §18.2: counts only, never who).
func (g *Game) fillRevealMedia(ctx context.Context, reveal *Reveal, mediaID int) {
	var firstRequested, title, mediaType, poster string
	var year sql.NullInt64
	_ = g.DB.QueryRowContext(ctx, `SELECT first_requested_at, title,
	       COALESCE(year,0), media_type, COALESCE(poster_path,'')
	       FROM eligible_media WHERE media_id = ?`, mediaID).
		Scan(&firstRequested, &title, &year, &mediaType, &poster)
	if at, err := time.Parse(time.RFC3339, firstRequested); err == nil {
		reveal.RequestedAt = at
	}
	reveal.Title, reveal.MediaType, reveal.PosterPath = title, mediaType, poster
	reveal.Year = int(year.Int64)
	var views, distinct int
	var requesterWat sql.NullInt64
	var beyond sql.NullInt64
	if err := g.DB.QueryRowContext(ctx,
		`SELECT views, distinct_viewers, requester_watched, watchers_beyond_requester
		 FROM watch_stats WHERE media_id = ?`, mediaID).
		Scan(&views, &distinct, &requesterWat, &beyond); err == nil {
		reveal.WatchTracked = true
		if distinct > 0 {
			reveal.WatchedBy = distinct
		} else {
			reveal.WatchedBy = views
		}
		if requesterWat.Valid {
			reveal.RequesterWatchedKnown = true
			reveal.RequesterWatched = requesterWat.Int64 == 1
		}
		if beyond.Valid {
			reveal.WatchersBeyond = int(beyond.Int64)
		}
	}
}

// optionsByID loads display data for user IDs, preserving order.
func (g *Game) optionsByID(ctx context.Context, ids []int) ([]Option, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := ""
	args := make([]any, 0, len(ids))
	for i, id := range ids {
		if i > 0 {
			placeholders += ","
		}
		placeholders += "?"
		args = append(args, id)
	}
	rows, err := g.DB.QueryContext(ctx, fmt.Sprintf(
		`SELECT id, COALESCE(NULLIF(display_name_override,''), display_name), COALESCE(avatar_url,'') FROM users WHERE id IN (%s)`, placeholders), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[int]Option{}
	for rows.Next() {
		var o Option
		if err := rows.Scan(&o.UserID, &o.DisplayName, &o.AvatarURL); err != nil {
			return nil, err
		}
		byID[o.UserID] = o
	}
	out := make([]Option, 0, len(ids))
	for _, id := range ids {
		if o, ok := byID[id]; ok {
			out = append(out, o)
		}
	}
	return out, nil
}

// previousStreak counts consecutive FIRST-TRY correct answers immediately
// before this round. Wrong rounds and retry-correct rounds (attempts > 1)
// both break the chain.
func (g *Game) previousStreak(ctx context.Context, playerID, roundID int) int {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT correct, attempts FROM rounds
		WHERE player_id = ? AND guessed_user_id IS NOT NULL AND id < ?
		ORDER BY created_at DESC, id DESC`, playerID, roundID)
	if err != nil {
		return 0
	}
	defer rows.Close()
	streak := 0
	for rows.Next() {
		var correct, attempts int
		if err := rows.Scan(&correct, &attempts); err != nil {
			return streak
		}
		if correct == 1 && attempts <= 1 {
			streak++
		} else {
			break
		}
	}
	return streak
}

func (g *Game) totalPoints(ctx context.Context, playerID int) int {
	var total sql.NullInt64
	_ = g.DB.QueryRowContext(ctx,
		`SELECT sum(points) FROM rounds WHERE player_id = ?`, playerID).Scan(&total)
	return int(total.Int64)
}

func (g *Game) userOption(ctx context.Context, userID int) (Option, error) {
	var o Option
	err := g.DB.QueryRowContext(ctx,
		`SELECT id, COALESCE(NULLIF(display_name_override,''), display_name), COALESCE(avatar_url,'') FROM users WHERE id = ?`, userID).
		Scan(&o.UserID, &o.DisplayName, &o.AvatarURL)
	return o, err
}

// coRequesters lists other requesters of the same item (design doc §6.3).
// D11 guarantees the item is only eligible when none of its requesters
// opted out.
func (g *Game) coRequesters(ctx context.Context, mediaID, answerUserID int) []Option {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT DISTINCT u.id, COALESCE(NULLIF(u.display_name_override,''), u.display_name), COALESCE(u.avatar_url,'')
		FROM requests r
		JOIN users u ON u.id = r.requested_by
		WHERE r.media_id = ? AND r.deleted = 0 AND r.status <> 3 AND r.requested_by <> ?
		ORDER BY 2`, mediaID, answerUserID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Option
	for rows.Next() {
		var o Option
		if err := rows.Scan(&o.UserID, &o.DisplayName, &o.AvatarURL); err == nil {
			out = append(out, o)
		}
	}
	return out
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// HintState reports which hints have been used on a round.
func (g *Game) HintState(ctx context.Context, roundID, playerID int) (fifty, fingerprint bool, err error) {
	var f, fp int
	err = g.DB.QueryRowContext(ctx,
		`SELECT hint_fifty, hint_fingerprint FROM rounds WHERE id = ? AND player_id = ?`,
		roundID, playerID).Scan(&f, &fp)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, ErrRoundNotFound
	}
	return f == 1, fp == 1, err
}

// RoundOptions loads the display options for a round (no answer marking).
func (g *Game) RoundOptions(ctx context.Context, roundID int) []Option {
	var optsJSON string
	err := g.DB.QueryRowContext(ctx, `SELECT options FROM rounds WHERE id = ?`, roundID).Scan(&optsJSON)
	if err != nil {
		return nil
	}
	var ids []int
	_ = json.Unmarshal([]byte(optsJSON), &ids)
	opts, err := g.optionsByID(ctx, ids)
	if err != nil {
		return nil
	}
	return opts
}
