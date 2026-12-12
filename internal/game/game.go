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
	Title         string
	Year          int
	MediaType     string
	PosterPath    string
}

// Game runs rounds against the SQLite store.
type Game struct {
	DB   *sql.DB
	Rand *rand.Rand
	Now  func() time.Time
	// Options is the number of options per round (answer + decoys).
	// Zero means the default of 4.
	Options int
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
func (g *Game) NewRound(ctx context.Context, playerID int) (Round, error) {
	// Candidates: not the player's own requests (D12); either unseen or
	// previously answered wrong. Unseen sort first; RANDOM() breaks ties.
	const candidates = `
		SELECT em.media_id, em.title, COALESCE(em.year,0), em.media_type,
		       COALESCE(em.poster_path,''), em.answer_user_id, em.first_requested_at
		FROM eligible_media em
		WHERE NOT EXISTS (
		        SELECT 1 FROM requests own
		        WHERE own.media_id = em.media_id AND own.deleted = 0
		          AND own.requested_by = ?
		      )
		  AND (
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
		ORDER BY
		  (EXISTS (
		    SELECT 1 FROM rounds r3
		    WHERE r3.player_id = ? AND r3.media_id = em.media_id AND r3.mode = 'classic'
		  )) ASC,
		  RANDOM()
		LIMIT 12`

	rows, err := g.DB.QueryContext(ctx, candidates, playerID, playerID, playerID, playerID)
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

	for _, c := range list {
		round, err := g.buildRound(ctx, playerID, c)
		if err == nil {
			return round, nil
		}
		if !errors.Is(err, ErrTooFewOptions) {
			return Round{}, err
		}
	}
	return Round{}, ErrTooFewOptions
}

func (g *Game) buildRound(ctx context.Context, playerID int, c candidate) (Round, error) {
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
	res, err := g.DB.ExecContext(ctx, `
		INSERT INTO rounds (player_id, media_id, answer_user_id, options, mode, created_at)
		VALUES (?, ?, ?, ?, 'classic', ?)`,
		playerID, c.mediaID, c.answerUserID, string(optsJSON), ts)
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

// pickDecoys returns weighted-random decoys (design doc §6.4): eligible
// users who aren't the answer, aren't co-requesters of this item, and
// aren't the player. Weighted by Seerr request_count.
func (g *Game) pickDecoys(ctx context.Context, playerID, mediaID, answerUserID int) ([]Option, error) {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT u.id, u.display_name, COALESCE(u.avatar_url,''), u.request_count
		FROM users u
		WHERE u.deleted = 0 AND u.opted_out = 0
		  AND u.id <> ? AND u.id <> ?
		  AND u.request_count > 0
		  AND EXISTS (
		        SELECT 1 FROM eligible_media em2
		        WHERE em2.answer_user_id = u.id
		  )
		  AND NOT EXISTS (
		        SELECT 1 FROM requests co
		        WHERE co.media_id = ? AND co.deleted = 0 AND co.requested_by = u.id
		  )`,
		playerID, answerUserID, mediaID)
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

// UseHint applies the 50/50 hint: keeps the answer plus one decoy, marks
// the round, and returns the reduced option list.
func (g *Game) UseHint(ctx context.Context, roundID, playerID int) ([]Option, error) {
	var optsJSON string
	var answerUserID int
	err := g.DB.QueryRowContext(ctx,
		`SELECT options, answer_user_id FROM rounds WHERE id = ? AND player_id = ?`,
		roundID, playerID).Scan(&optsJSON, &answerUserID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRoundNotFound
	}
	if err != nil {
		return nil, err
	}
	var ids []int
	if err := json.Unmarshal([]byte(optsJSON), &ids); err != nil {
		return nil, err
	}
	if _, err := g.DB.ExecContext(ctx,
		`UPDATE rounds SET hint_used = 1 WHERE id = ? AND player_id = ?`, roundID, playerID); err != nil {
		return nil, err
	}
	other := make([]int, 0, len(ids)-1)
	for _, id := range ids {
		if id != answerUserID {
			other = append(other, id)
		}
	}
	g.rand().Shuffle(len(other), func(i, j int) { other[i], other[j] = other[j], other[i] })
	if len(other) > 1 {
		other = other[:1]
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
		`SELECT id, display_name, COALESCE(avatar_url,'') FROM users WHERE id IN (%s)`, placeholders), args...)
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

// SubmitGuess scores and persists a guess. A second guess for the same
// round is rejected (design doc §9).
func (g *Game) SubmitGuess(ctx context.Context, roundID, playerID, guessUserID int) (Reveal, error) {
	var (
		mediaID, answerUserID int
		guessed               sql.NullInt64
		hintUsed              int
	)
	err := g.DB.QueryRowContext(ctx,
		`SELECT media_id, answer_user_id, guessed_user_id, hint_used
		 FROM rounds WHERE id = ? AND player_id = ?`, roundID, playerID).
		Scan(&mediaID, &answerUserID, &guessed, &hintUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return Reveal{}, ErrRoundNotFound
	}
	if err != nil {
		return Reveal{}, err
	}
	if guessed.Valid {
		return Reveal{}, ErrAlreadyGuessed
	}

	correct := guessUserID == answerUserID
	base := 0
	if correct {
		base = 40
		if hintUsed == 0 {
			base = 100
		}
	}
	prevStreak := g.previousStreak(ctx, playerID, roundID)
	bonus := 0
	if correct {
		bonus = prevStreak * 10
		if bonus > 100 {
			bonus = 100
		}
	}
	points := base + bonus
	streak := 0
	if correct {
		streak = prevStreak + 1
	}

	now := g.now().Format(time.RFC3339Nano)
	if _, err := g.DB.ExecContext(ctx, `
		UPDATE rounds SET guessed_user_id = ?, correct = ?, points = ?, answered_at = ?
		WHERE id = ? AND player_id = ? AND guessed_user_id IS NULL`,
		guessUserID, boolToInt(correct), points, now, roundID, playerID); err != nil {
		return Reveal{}, err
	}

	reveal := Reveal{
		Correct:     correct,
		Points:      points,
		Streak:      streak,
		TotalPoints: g.totalPoints(ctx, playerID),
	}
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
	reveal.Answer, _ = g.userOption(ctx, answerUserID)
	reveal.CoRequesters = g.coRequesters(ctx, mediaID, answerUserID)
	var others int
	_ = g.DB.QueryRowContext(ctx, `
		SELECT count(DISTINCT player_id) FROM rounds
		WHERE media_id = ? AND correct = 1 AND player_id <> ?`, mediaID, playerID).Scan(&others)
	reveal.OthersCorrect = others
	return reveal, nil
}

// previousStreak counts consecutive correct answers immediately before this
// round (chronological by created_at, id).
func (g *Game) previousStreak(ctx context.Context, playerID, roundID int) int {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT correct FROM rounds
		WHERE player_id = ? AND guessed_user_id IS NOT NULL AND id < ?
		ORDER BY created_at DESC, id DESC`, playerID, roundID)
	if err != nil {
		return 0
	}
	defer rows.Close()
	streak := 0
	for rows.Next() {
		var correct int
		if err := rows.Scan(&correct); err != nil {
			return streak
		}
		if correct == 1 {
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
		`SELECT id, display_name, COALESCE(avatar_url,'') FROM users WHERE id = ?`, userID).
		Scan(&o.UserID, &o.DisplayName, &o.AvatarURL)
	return o, err
}

// coRequesters lists other requesters of the same item (design doc §6.3).
// D11 guarantees the item is only eligible when none of its requesters
// opted out.
func (g *Game) coRequesters(ctx context.Context, mediaID, answerUserID int) []Option {
	rows, err := g.DB.QueryContext(ctx, `
		SELECT DISTINCT u.id, u.display_name, COALESCE(u.avatar_url,'')
		FROM requests r
		JOIN users u ON u.id = r.requested_by
		WHERE r.media_id = ? AND r.deleted = 0 AND r.status <> 3 AND r.requested_by <> ?
		ORDER BY u.display_name`, mediaID, answerUserID)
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
