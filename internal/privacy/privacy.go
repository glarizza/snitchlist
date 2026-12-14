// Package privacy implements the user-facing privacy controls
// (design doc §7): opt-out/opt-in, hidden titles, export, delete, the
// first-login notice, and the audit log. Every action is recorded.
//
// The eligibility view already excludes opted-out users (as requesters and
// as decoy candidates via pickDecoys); this package handles the state
// changes and the cleanup D9/D11 require.
package privacy

import (
	"strconv"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotFound means the target user or media doesn't exist.
var ErrNotFound = errors.New("not found")

// Service performs privacy actions against the store.
type Service struct {
	DB  *sql.DB
	Now func() time.Time
}

func (s *Service) now() string {
	t := time.Now().UTC()
	if s.Now != nil {
		t = s.Now()
	}
	return t.Format(time.RFC3339Nano)
}

func (s *Service) audit(ctx context.Context, tx *sql.Tx, actorID int, action, target, detail string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO audit_log (actor_id, action, target, detail, created_at)
		VALUES (?, ?, ?, ?, ?)`, actorID, action, target, detail, s.now())
	return err
}

// userExists verifies a user id.
func userExists(ctx context.Context, tx *sql.Tx, userID int) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE id = ?`, userID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// OptOut removes a user from the game everywhere (D9): flag set, their
// answer-rounds deleted, audited. (Daily-set removal arrives with M5.)
func (s *Service) OptOut(ctx context.Context, actorID, targetID int, detail string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := userExists(ctx, tx, targetID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET opted_out = 1, opted_out_at = ? WHERE id = ?`, s.now(), targetID); err != nil {
		return err
	}
	// Answer-set rounds (watch engine): delete every round whose answer set
	// or options contain the user (plan 2 privacy contract). Bonus rows are
	// deleted FIRST: bonus_of is a self-FK, and a bonus that never mentions
	// the user must not outlive its (deleted) main round.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM questions WHERE bonus_of IN (
			SELECT id FROM questions WHERE
			  EXISTS (SELECT 1 FROM json_each(answer_ids) WHERE value = ?)
			  OR EXISTS (SELECT 1 FROM json_each(options) WHERE value = ?))`,
		targetID, targetID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM questions WHERE
		  EXISTS (SELECT 1 FROM json_each(answer_ids) WHERE value = ?)
		  OR EXISTS (SELECT 1 FROM json_each(options) WHERE value = ?)`,
		targetID, targetID); err != nil {
		return err
	}
	// Watch facts go with the opt-out (privacy amendment §2): they are the
	// user's data, and sync never re-inserts while opted_out = 1.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM user_watched WHERE user_id = ?`, targetID); err != nil {
		return err
	}
	// Rounds are the opted-out user's gameplay record. Detach any surviving
	// questions (round_id FK) before removing the rounds themselves.
	if _, err := tx.ExecContext(ctx, `
		UPDATE questions SET round_id = NULL
		WHERE round_id IN (SELECT id FROM rounds WHERE player_id = ?)`, targetID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM rounds WHERE player_id = ?`, targetID); err != nil {
		return err
	}
	if err := s.audit(ctx, tx, actorID, "opt_out", fmt.Sprint(targetID), detail); err != nil {
		return err
	}
	return tx.Commit()
}

// OptIn reverses OptOut. Deleted rounds and watch facts do not come back
// (facts re-accumulate from future syncs, as with rounds).
func (s *Service) OptIn(ctx context.Context, actorID, targetID int, detail string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := userExists(ctx, tx, targetID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET opted_out = 0, opted_out_at = NULL WHERE id = ?`, targetID); err != nil {
		return err
	}
	if err := s.audit(ctx, tx, actorID, "opt_in", fmt.Sprint(targetID), detail); err != nil {
		return err
	}
	return tx.Commit()
}

// HideMedia removes a title from the pool and deletes its past rounds.
func (s *Service) HideMedia(ctx context.Context, actorID, mediaID int, scope, detail string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO hidden_media (media_id, hidden_by, scope, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(media_id, hidden_by) DO NOTHING`, mediaID, actorID, scope, s.now()); err != nil {
		return err
	}
	// Bonus rows first (bonus_of self-FK): a U1 bonus may not mention the
	// hidden title yet must not outlive the hidden title's main round.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM questions WHERE bonus_of IN (
			SELECT id FROM questions WHERE media_id = ?
			   OR EXISTS (SELECT 1 FROM json_each(options) WHERE value = ?))`,
		mediaID, mediaID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM questions WHERE media_id = ?
		   OR EXISTS (SELECT 1 FROM json_each(options) WHERE value = ?)`,
		mediaID, mediaID); err != nil {
		return err
	}
	// The actor's own watch facts for this title are theirs to hide
	// (privacy amendment §2); other users' facts are untouched.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM user_watched WHERE user_id = ? AND media_id = ?`, actorID, mediaID); err != nil {
		return err
	}
	if err := s.audit(ctx, tx, actorID, "hide_media", fmt.Sprint(mediaID), scope+" "+detail); err != nil {
		return err
	}
	return tx.Commit()
}

// UnhideMedia removes the caller's own hide of a title.
func (s *Service) UnhideMedia(ctx context.Context, actorID, mediaID int, detail string) error {
	return s.unhide(ctx, actorID, mediaID, false, detail)
}

// UnhideMediaAny removes any hide of a title (admin on-behalf action).
func (s *Service) UnhideMediaAny(ctx context.Context, actorID, mediaID int, detail string) error {
	return s.unhide(ctx, actorID, mediaID, true, detail)
}

func (s *Service) unhide(ctx context.Context, actorID, mediaID int, any_ bool, detail string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	q := `DELETE FROM hidden_media WHERE media_id = ?`
	args := []any{mediaID}
	if !any_ {
		q += ` AND hidden_by = ?`
		args = append(args, actorID)
	}
	if _, err := tx.ExecContext(ctx, q, args...); err != nil {
		return err
	}
	if err := s.audit(ctx, tx, actorID, "unhide_media", fmt.Sprint(mediaID), detail); err != nil {
		return err
	}
	return tx.Commit()
}

// ExportData builds the user's JSON export (design doc §7.2): profile,
// settings flags, their requests as the game sees them, and their rounds.
// Every export is audited.
func (s *Service) ExportData(ctx context.Context, userID int) (map[string]any, error) {
	var (
		id                            int
		name, avatar                  string
		optedOut, hideLB              int
		notice, firstLogin, lastLogin string
	)
	err := s.DB.QueryRowContext(ctx, `
		SELECT id, COALESCE(NULLIF(display_name_override,''), display_name), COALESCE(avatar_url,''), opted_out,
		       hide_from_leaderboards, COALESCE(notice_ack_at,''),
		       COALESCE(first_login_at,''), COALESCE(last_login_at,'')
		FROM users WHERE id = ?`, userID).
		Scan(&id, &name, &avatar, &optedOut, &hideLB, &notice, &firstLogin, &lastLogin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	type requestExport struct {
		Title     string `json:"title"`
		Year      int    `json:"year"`
		MediaType string `json:"media_type"`
		Status    int    `json:"status"`
		Is4K      bool   `json:"is_4k"`
		CreatedAt string `json:"created_at"`
	}
	rrows, err := s.DB.QueryContext(ctx, `
		SELECT m.title, COALESCE(m.year,0), m.media_type, r.status, r.is_4k, r.created_at
		FROM requests r JOIN media m ON m.id = r.media_id
		WHERE r.requested_by = ? AND r.deleted = 0
		ORDER BY r.created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	var requests []requestExport
	for rrows.Next() {
		var e requestExport
		var is4k int
		if err := rrows.Scan(&e.Title, &e.Year, &e.MediaType, &e.Status, &is4k, &e.CreatedAt); err != nil {
			rrows.Close()
			return nil, err
		}
		e.Is4K = is4k == 1
		requests = append(requests, e)
	}
	rrows.Close()
	if err := rrows.Err(); err != nil {
		return nil, err
	}

	type questionExport struct {
		Question  string `json:"question_type"`
		Title     string `json:"title"`
		MediaType string `json:"media_type"`
		Guessed   string `json:"guessed,omitempty"`
		Correct   *bool  `json:"correct"`
		Points    *int   `json:"points"`
		CreatedAt string `json:"created_at"`
	}
	qrows, err := s.DB.QueryContext(ctx, `
		SELECT r.question_type, COALESCE(m.title,''), COALESCE(m.media_type,''),
		       CASE WHEN r.question_type IN ('which_watched','bonus_other_title')
		            THEN COALESCE((SELECT title FROM media WHERE id = r.guessed_id), '')
		            ELSE COALESCE((SELECT COALESCE(NULLIF(display_name_override,''), display_name)
		                           FROM users WHERE id = r.guessed_id), '')
		       END,
		       r.correct, r.points, r.created_at
		FROM questions r LEFT JOIN media m ON m.id = r.media_id
		WHERE r.player_id = ?
		ORDER BY r.created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	var questions []questionExport
	for qrows.Next() {
		var e questionExport
		var correct, points sql.NullInt64
		if err := qrows.Scan(&e.Question, &e.Title, &e.MediaType,
			&e.Guessed, &correct, &points, &e.CreatedAt); err != nil {
			qrows.Close()
			return nil, err
		}
		if correct.Valid {
			v := correct.Int64 == 1
			e.Correct = &v
		}
		if points.Valid {
			v := int(points.Int64)
			e.Points = &v
		}
		questions = append(questions, e)
	}
	qrows.Close()
	if err := qrows.Err(); err != nil {
		return nil, err
	}

	// Questions (gameplay record; parity with questions).
	mrows, err := s.DB.QueryContext(ctx, `
		SELECT id, started_at, COALESCE(ended_at, '')
		FROM rounds
		WHERE player_id = ?
		ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	var rounds []roundExport
	for mrows.Next() {
		var e roundExport
		if err := mrows.Scan(&e.ID, &e.Started, &e.Ended); err != nil {
			mrows.Close()
			return nil, err
		}
		rounds = append(rounds, e)
	}
	mrows.Close()
	if err := mrows.Err(); err != nil {
		return nil, err
	}

	// Watch facts (privacy amendment §2): the user's own watched titles at
	// the game's grain — season 0 means movie.
	wrows, err := s.DB.QueryContext(ctx, `
		SELECT m.title, uw.season, uw.episodes,
		       COALESCE(uw.first_watched_at,''), COALESCE(uw.last_watched_at,'')
		FROM user_watched uw JOIN media m ON m.id = uw.media_id
		WHERE uw.user_id = ?
		ORDER BY m.title, uw.season`, userID)
	if err != nil {
		return nil, err
	}
	var watched []watchedExport
	for wrows.Next() {
		var e watchedExport
		var eps sql.NullInt64
		if err := wrows.Scan(&e.Title, &e.Season, &eps, &e.First, &e.Last); err != nil {
			wrows.Close()
			return nil, err
		}
		if eps.Valid {
			v := int(eps.Int64)
			e.Episodes = &v
		}
		watched = append(watched, e)
	}
	wrows.Close()
	if err := wrows.Err(); err != nil {
		return nil, err
	}

	// Audit the export (design doc §7.2: every privacy action is recorded).
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := s.audit(ctx, tx, userID, "export", fmt.Sprint(userID), "self"); err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return map[string]any{
		"profile": map[string]any{
			"id":                     id,
			"display_name":           name,
			"avatar_url":             avatar,
			"opted_out":              optedOut == 1,
			"hide_from_leaderboards": hideLB == 1,
			"notice_ack_at":          notice,
			"first_login_at":         firstLogin,
			"last_login_at":          lastLogin,
		},
		"requests": requests,
		"questions": questions,
		"rounds":    rounds,
		"watched":  watched,
	}, nil
}

// roundExport is one exported round: when it started and (if finished) ended.
type roundExport struct {
	ID     int    `json:"id"`
	Started string `json:"started_at"`
	Ended   string `json:"ended_at,omitempty"`
}

// watchedExport is one exported watch fact: the user's watched title at the
// game's grain (season 0 = movie).
type watchedExport struct {
	Title    string `json:"title"`
	Season   int    `json:"season"`
	Episodes *int   `json:"episodes,omitempty"`
	First    string `json:"first_watched_at"`
	Last     string `json:"last_watched_at"`
}

// DeleteMyData removes the user's game data: rounds, sessions, daily
// results, and the notice flag. The opt-out status is KEPT (design doc
// §7.2: deleting data must not quietly opt someone back in).
func (s *Service) DeleteMyData(ctx context.Context, userID int, detail string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := userExists(ctx, tx, userID); err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM questions WHERE player_id = ?`,
		`DELETE FROM rounds WHERE player_id = ?`,
		`DELETE FROM sessions WHERE user_id = ?`,
		`DELETE FROM user_watched WHERE user_id = ?`,
		`UPDATE users SET notice_ack_at = NULL WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, userID); err != nil {
			return err
		}
	}
	if err := s.audit(ctx, tx, userID, "delete_data", fmt.Sprint(userID), detail); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetGameHistory clears question history — questions and rounds — so the
// game forgets what it asked and what it has shown each player (fresh
// playtests stop being restricted by coverage). Everything else survives:
// users (with their display-name overrides), media, requests, and the watch
// facts, which are the WORLD the questions are drawn from, not play history.
// userID = 0 resets everyone. Audited like every other destructive action.
func (s *Service) ResetGameHistory(ctx context.Context, actorID int, userID int, detail string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if userID != 0 {
		if err := userExists(ctx, tx, userID); err != nil {
			return err
		}
	}
	// Questions first: they reference rounds (round_id FK).
	if userID != 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM questions WHERE player_id = ?`, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM rounds WHERE player_id = ?`, userID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `DELETE FROM questions`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM rounds`); err != nil {
			return err
		}
	}
	target := "all"
	if userID != 0 {
		target = fmt.Sprint(userID)
	}
	if err := s.audit(ctx, tx, actorID, "reset_history", target, detail); err != nil {
		return err
	}
	return tx.Commit()
}

// AckNotice records the first-login privacy notice being acknowledged.
func (s *Service) AckNotice(ctx context.Context, userID int) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET notice_ack_at = ? WHERE id = ? AND notice_ack_at IS NULL`, s.now(), userID); err != nil {
		return err
	}
	if err := s.audit(ctx, tx, userID, "notice_ack", fmt.Sprint(userID), ""); err != nil {
		return err
	}
	return tx.Commit()
}

// AuditEntry is one audit log row, with resolved display names (the admin
// page shows names, not ids — playtest feedback) and a human-friendly
// timestamp.
type AuditEntry struct {
	ID         int
	ActorID    sql.NullInt64
	Action     string
	Target     sql.NullString
	Detail     sql.NullString
	CreatedAt  string // formatted: 2006-01-02 15:04:05Z
	ActorName  string
	TargetName string // resolved when the target is a user or media id
}

// AuditList returns the most recent audit entries, with actor/target names
// resolved and timestamps formatted for humans.
func (s *Service) AuditList(ctx context.Context, limit int) ([]AuditEntry, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id, actor_id, action, COALESCE(target,''), COALESCE(detail,''), created_at
		FROM audit_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.ActorID, &e.Action, &e.Target, &e.Detail, &e.CreatedAt); err != nil {
			return nil, err
		}
		if t, err := time.Parse(time.RFC3339Nano, e.CreatedAt); err == nil {
			e.CreatedAt = t.UTC().Format("2006-01-02 15:04:05Z")
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	// Resolve ids → display names. Target ids live in TWO namespaces
	// (user ids for user actions, media ids for media actions), so the
	// resolution is action-aware — not guess-by-existence.
	userActions := map[string]bool{
		"opt_out": true, "opt_in": true, "rename_user": true,
		"approve_access": true, "set_game_admin": true, "delete_data": true,
		"export": true, "notice_ack": true,
	}
	userIDs := map[int]bool{}
	for _, e := range out {
		if e.ActorID.Valid {
			userIDs[int(e.ActorID.Int64)] = true
		}
		if e.Target.Valid && userActions[e.Action] {
			if id, err := strconv.Atoi(e.Target.String); err == nil {
				userIDs[id] = true
			}
		}
	}
	userNames := map[int]string{}
	for id := range userIDs {
		var name string
		_ = s.DB.QueryRowContext(ctx, `
			SELECT COALESCE(NULLIF(display_name_override,''), display_name)
			FROM users WHERE id = ?`, id).Scan(&name)
		userNames[id] = name
	}
	mediaTitles := map[int]string{}
	for _, e := range out {
		if !e.Target.Valid || userActions[e.Action] {
			continue
		}
		if id, err := strconv.Atoi(e.Target.String); err == nil {
			if _, done := mediaTitles[id]; !done {
				var title string
				_ = s.DB.QueryRowContext(ctx,
					`SELECT COALESCE(title,'') FROM media WHERE id = ?`, id).Scan(&title)
				mediaTitles[id] = title
			}
		}
	}
	for i := range out {
		e := &out[i]
		if e.ActorID.Valid {
			e.ActorName = userNames[int(e.ActorID.Int64)]
		}
		if e.Target.Valid {
			if id, err := strconv.Atoi(e.Target.String); err == nil {
				if userActions[e.Action] {
					e.TargetName = userNames[id]
				} else {
					e.TargetName = mediaTitles[id]
				}
			}
		}
	}
	return out, nil
}

// RenameUser sets (or clears, with empty name) a user's display-name
// override — the admin-curated real name (D19). Audited with old → new.
func (s *Service) RenameUser(ctx context.Context, actorID int, targetID int, newName string) error {
	newName = strings.TrimSpace(newName)
	if len(newName) > 80 {
		return errors.New("name too long")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	var oldOvr, baseName sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT display_name_override, display_name FROM users WHERE id = ?`, targetID).Scan(&oldOvr, &baseName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if newName == "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE users SET display_name_override = NULL WHERE id = ?`, targetID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx,
			`UPDATE users SET display_name_override = ? WHERE id = ?`, newName, targetID); err != nil {
			return err
		}
	}
	// Audit the previously DISPLAYED name: the override when set, else
	// the ingested name.
	oldName := baseName.String
	if oldOvr.Valid && oldOvr.String != "" {
		oldName = oldOvr.String
	}
	if err := s.audit(ctx, tx, actorID, "rename_user", fmt.Sprint(targetID),
		oldName+" → "+newName); err != nil {
		return err
	}
	return tx.Commit()
}

// SetGameAdmin toggles the game-level admin flag (D20). Audited.
func (s *Service) SetGameAdmin(ctx context.Context, actorID, targetID int, grant bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := userExists(ctx, tx, targetID); err != nil {
		return err
	}
	val := 0
	action := "demote_admin"
	if grant {
		val = 1
		action = "promote_admin"
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET is_game_admin = ? WHERE id = ?`, val, targetID); err != nil {
		return err
	}
	if err := s.audit(ctx, tx, actorID, action, fmt.Sprint(targetID), ""); err != nil {
		return err
	}
	return tx.Commit()
}

// ApproveUser grants access in REQUIRE_ADMIN_APPROVAL mode (D20). Audited.
func (s *Service) ApproveUser(ctx context.Context, actorID, targetID int) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := userExists(ctx, tx, targetID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE users SET access_approved = 1, access_approved_at = ? WHERE id = ?`,
		s.now(), targetID); err != nil {
		return err
	}
	if err := s.audit(ctx, tx, actorID, "approve_access", fmt.Sprint(targetID), ""); err != nil {
		return err
	}
	return tx.Commit()
}

// AuditEvent records a privacy/access event with no transaction wrapper
// (e.g. rejected logins from the web layer). actorID 0 = anonymous.
func (s *Service) AuditEvent(ctx context.Context, actorID int, action, target, detail string) error {
	var actor any
	if actorID != 0 {
		actor = actorID
	}
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO audit_log (actor_id, action, target, detail, created_at)
		VALUES (?, ?, ?, ?, ?)`, actor, action, target, detail, s.now())
	return err
}
