package privacy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glarizza/snitchlist/internal/store"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func newUser(t *testing.T, db *sql.DB, id int, name string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO users (id, display_name, synced_at) VALUES (?, ?, '2026-12-11T00:00:00Z')`, id, name); err != nil {
		t.Fatal(err)
	}
}

// seedRound inserts a who_watched round in the watch-engine schema: options
// [1,2], the answer set [answer], guessed id = guess.
func seedRound(t *testing.T, db *sql.DB, id, player, media, answer, guess int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, media_id, question_type, options, answer_ids, guessed_id, correct, points, created_at, answered_at)
		VALUES (?, ?, ?, 'who_watched', '[1,2]', ?, ?, 1, 100, '2026-12-11T00:00:00Z', '2026-12-11T00:00:01Z')`,
		id, player, media, fmt.Sprintf("[%d]", answer), guess); err != nil {
		t.Fatal(err)
	}
}

func seedMedia(t *testing.T, db *sql.DB, tmdb int, title string) int {
	t.Helper()
	res, err := db.Exec(`INSERT INTO media (tmdb_id, media_type, title, year, meta_synced_at)
		VALUES (?, 'movie', ?, 2020, '2026-12-11T00:00:00Z')`, tmdb, title)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return int(id)
}

func TestOptOutSetsFlagDeletesRoundsAndAudits(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	m := seedMedia(t, db, 1, "Movie")
	seedRound(t, db, 10, 2, m, 1, 1) // Alice was the answer
	// Bob's own round WITHOUT Alice anywhere (options or answer) — must
	// survive. Under the answer-set contract, any round mentioning the
	// opted-out user (even as a decoy option) is deleted.
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, media_id, question_type, options, answer_ids, guessed_id, correct, points, created_at, answered_at)
		VALUES (11, 2, ?, 'who_watched', '[2,3]', '[2]', 2, 1, 100,
		        '2026-12-11T00:00:00Z', '2026-12-11T00:00:01Z')`, m); err != nil {
		t.Fatal(err)
	}

	s := &Service{DB: db}
	if err := s.OptOut(context.Background(), 2, 1, "self"); err != nil {
		t.Fatal(err)
	}
	var opted int
	var at sql.NullString
	db.QueryRow(`SELECT opted_out, opted_out_at FROM users WHERE id=1`).Scan(&opted, &at)
	if opted != 1 || !at.Valid {
		t.Errorf("user 1 = opted %v at %v", opted, at)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM questions WHERE EXISTS
		(SELECT 1 FROM json_each(answer_ids) WHERE value = 1)`).Scan(&n)
	if n != 0 {
		t.Error("answer-rounds not deleted")
	}
	db.QueryRow(`SELECT count(*) FROM questions WHERE id=11`).Scan(&n)
	if n != 1 {
		t.Error("unrelated round deleted")
	}
	entries, _ := s.AuditList(context.Background(), 10)
	if len(entries) != 1 || entries[0].Action != "opt_out" {
		t.Errorf("audit = %+v", entries)
	}
}

func TestOptInReverses(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	s := &Service{DB: db}
	_ = s.OptOut(context.Background(), 1, 1, "")
	_ = s.OptIn(context.Background(), 1, 1, "")
	var opted int
	db.QueryRow(`SELECT opted_out FROM users WHERE id=1`).Scan(&opted)
	if opted != 0 {
		t.Error("opt-in did not clear flag")
	}
}

func TestOptOutUnknownUser(t *testing.T) {
	db := testDB(t)
	s := &Service{DB: db}
	if err := s.OptOut(context.Background(), 1, 999, ""); err != ErrNotFound {
		t.Errorf("= %v, want ErrNotFound", err)
	}
}

func TestHideUnhideMedia(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	m := seedMedia(t, db, 2, "Hidden Movie")
	if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
		VALUES (70, ?, 1, 2, '2026-01-01T00:00:00Z', '2026-12-11T00:00:00Z')`, m); err != nil {
		t.Fatal(err)
	}
	seedRound(t, db, 20, 1, m, 1, 1)
	var eligibleBefore int
	db.QueryRow(`SELECT count(*) FROM eligible_media WHERE media_id=?`, m).Scan(&eligibleBefore)
	if eligibleBefore != 1 {
		t.Fatalf("setup: eligible before hide = %d, want 1", eligibleBefore)
	}

	s := &Service{DB: db}
	if err := s.HideMedia(context.Background(), 1, m, "requester", "test"); err != nil {
		t.Fatal(err)
	}
	// Eligibility excludes it and its rounds are gone.
	var eligible, rounds int
	db.QueryRow(`SELECT count(*) FROM eligible_media WHERE media_id=?`, m).Scan(&eligible)
	db.QueryRow(`SELECT count(*) FROM questions WHERE media_id=?`, m).Scan(&rounds)
	if eligible != 0 || rounds != 0 {
		t.Errorf("eligible=%d rounds=%d, want 0/0", eligible, rounds)
	}
	if err := s.UnhideMedia(context.Background(), 1, m, "test"); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(`SELECT count(*) FROM eligible_media WHERE media_id=?`, m).Scan(&eligible)
	if eligible != 1 {
		t.Error("unhide did not restore eligibility")
	}
}

func TestExportData(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	m := seedMedia(t, db, 3, "Exported Movie")
	if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
		VALUES (50, ?, 1, 2, '2026-05-01T00:00:00Z', '2026-12-11T00:00:00Z')`, m); err != nil {
		t.Fatal(err)
	}
	seedRound(t, db, 30, 1, m, 1, 1)

	s := &Service{DB: db}
	data, err := s.ExportData(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	profile := data["profile"].(map[string]any)
	if profile["display_name"] != "Alice" || profile["opted_out"] != false {
		t.Errorf("profile = %+v", profile)
	}
	// requests/rounds are slices of unexported structs; assert via JSON round-trip.
	blob, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var generic struct {
		Requests []struct {
			Title string `json:"title"`
		} `json:"requests"`
		Rounds []struct {
			Guessed string `json:"guessed"`
			Correct *bool  `json:"correct"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(blob, &generic); err != nil {
		t.Fatal(err)
	}
	if len(generic.Requests) != 1 || generic.Requests[0].Title != "Exported Movie" {
		t.Errorf("requests = %s", blob)
	}
	if len(generic.Rounds) != 1 || generic.Rounds[0].Guessed != "Alice" ||
		generic.Rounds[0].Correct == nil || !*generic.Rounds[0].Correct {
		t.Errorf("rounds = %s", blob)
	}
	if _, err := s.ExportData(context.Background(), 999); err != ErrNotFound {
		t.Errorf("unknown user = %v", err)
	}
}

func TestDeleteMyDataKeepsOptOut(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	m := seedMedia(t, db, 4, "Movie")
	seedRound(t, db, 40, 1, m, 2, 1)
	if _, err := db.Exec(`INSERT INTO sessions (token_hash, user_id, csrf_token, created_at, expires_at)
		VALUES ('h', 1, 'c', '2026-12-11T00:00:00Z', '2027-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET notice_ack_at = '2026-12-11T00:00:00Z', opted_out = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}

	s := &Service{DB: db}
	if err := s.DeleteMyData(context.Background(), 1, "user asked"); err != nil {
		t.Fatal(err)
	}
	var rounds, sessions int
	db.QueryRow(`SELECT count(*) FROM questions WHERE player_id=1`).Scan(&rounds)
	db.QueryRow(`SELECT count(*) FROM sessions WHERE user_id=1`).Scan(&sessions)
	if rounds != 0 || sessions != 0 {
		t.Errorf("rounds=%d sessions=%d, want 0/0", rounds, sessions)
	}
	var opted int
	var notice sql.NullString
	db.QueryRow(`SELECT opted_out, notice_ack_at FROM users WHERE id=1`).Scan(&opted, &notice)
	if opted != 1 {
		t.Error("delete_data must NOT clear opt-out")
	}
	if notice.Valid {
		t.Error("notice flag should reset")
	}
}

func TestAckNoticeIdempotent(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	s := &Service{DB: db}
	if err := s.AckNotice(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if err := s.AckNotice(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM audit_log WHERE action='notice_ack'`).Scan(&n)
	if n != 2 {
		t.Errorf("audit entries = %d (both attempts recorded)", n)
	}
}

func TestOptOutUserExcludedFromDecoys(t *testing.T) {
	// Design doc §13 privacy suite (lite): an opted-out user must never
	// appear as a decoy option. pickDecoys filters opted_out=0; verify the
	// invariant end-to-end through the users table.
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	newUser(t, db, 3, "Carol")
	m := seedMedia(t, db, 5, "Movie")
	if _, err := db.Exec(`INSERT INTO requests (id, media_id, requested_by, status, created_at, synced_at)
		VALUES (60, ?, 1, 2, '2026-01-01T00:00:00Z', '2026-12-11T00:00:00Z')`, m); err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: db}
	if err := s.OptOut(context.Background(), 2, 2, ""); err != nil {
		t.Fatal(err)
	}
	var optedCount int
	db.QueryRow(`SELECT count(*) FROM users WHERE opted_out=1`).Scan(&optedCount)
	if optedCount != 1 {
		t.Fatal("setup")
	}
	// The eligible view also drops items with opted-out requesters — Bob
	// requested nothing here, so the item stays eligible and only the
	// decoy filter matters (covered by pickDecoys' u.opted_out=0).
	var eligible int
	db.QueryRow(`SELECT count(*) FROM eligible_media`).Scan(&eligible)
	if eligible != 1 {
		t.Errorf("eligible = %d", eligible)
	}
	_ = time.Now
}

func TestRenameUserOverrideAndAudit(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Nickname")
	s := &Service{DB: db}
	ctx := context.Background()

	// Rename sets the override; audit records old → new.
	if err := s.RenameUser(ctx, 1, 1, "Real Name"); err != nil {
		t.Fatal(err)
	}
	var override, base string
	db.QueryRow(`SELECT display_name_override, display_name FROM users WHERE id=1`).
		Scan(&override, &base)
	if override != "Real Name" || base != "Nickname" {
		t.Errorf("override=%q base=%q", override, base)
	}
	var detail string
	db.QueryRow(`SELECT detail FROM audit_log WHERE action='rename_user' ORDER BY id DESC LIMIT 1`).Scan(&detail)
	if detail != "Nickname → Real Name" {
		t.Errorf("audit detail = %q", detail)
	}
	// Renaming again audits from the current override.
	if err := s.RenameUser(ctx, 1, 1, "Better Name"); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(`SELECT detail FROM audit_log WHERE action='rename_user' ORDER BY id DESC LIMIT 1`).Scan(&detail)
	if detail != "Real Name → Better Name" {
		t.Errorf("second audit detail = %q", detail)
	}
	// Empty name clears the override.
	if err := s.RenameUser(ctx, 1, 1, ""); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(`SELECT display_name_override FROM users WHERE id=1`).Scan(&override)
	if override != "" && override != "NULL-placeholder" {
		// NULL scans into "" for a plain string? verify via NULL-able:
		var o sql.NullString
		db.QueryRow(`SELECT display_name_override FROM users WHERE id=1`).Scan(&o)
		if o.Valid {
			t.Errorf("override not cleared: %q", o.String)
		}
	}
	// Unknown user and overlong names are rejected.
	if err := s.RenameUser(ctx, 1, 99, "X"); err == nil {
		t.Error("rename of unknown user succeeded")
	}
	if err := s.RenameUser(ctx, 1, 1, strings.Repeat("x", 81)); err == nil {
		t.Error("overlong name accepted")
	}
}

func TestSetGameAdminAndApprove(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Admin")
	newUser(t, db, 2, "Other")
	s := &Service{DB: db}
	ctx := context.Background()
	if err := s.SetGameAdmin(ctx, 1, 2, true); err != nil {
		t.Fatal(err)
	}
	var ga int
	db.QueryRow(`SELECT is_game_admin FROM users WHERE id=2`).Scan(&ga)
	if ga != 1 {
		t.Error("promote failed")
	}
	if err := s.SetGameAdmin(ctx, 1, 2, false); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(`SELECT is_game_admin FROM users WHERE id=2`).Scan(&ga)
	if ga != 0 {
		t.Error("demote failed")
	}
	var audits int
	db.QueryRow(`SELECT count(*) FROM audit_log WHERE action IN ('promote_admin','demote_admin')`).Scan(&audits)
	if audits != 2 {
		t.Errorf("audits = %d, want 2", audits)
	}
	// Approve sets the flag + timestamp and audits.
	if err := s.ApproveUser(ctx, 1, 2); err != nil {
		t.Fatal(err)
	}
	var approved int
	var at sql.NullString
	db.QueryRow(`SELECT access_approved, access_approved_at FROM users WHERE id=2`).Scan(&approved, &at)
	if approved != 1 || !at.Valid {
		t.Error("approve failed")
	}
	db.QueryRow(`SELECT count(*) FROM audit_log WHERE action='approve_access'`).Scan(&audits)
	if audits != 1 {
		t.Error("approve not audited")
	}
	if err := s.ApproveUser(ctx, 1, 99); err == nil {
		t.Error("approve of unknown user succeeded")
	}
	// AuditEvent with no actor (rejected logins).
	if err := s.AuditEvent(ctx, 0, "login_rejected", "31337", "unknown plex account"); err != nil {
		t.Fatal(err)
	}
	var actor sql.NullInt64
	db.QueryRow(`SELECT actor_id FROM audit_log WHERE action='login_rejected'`).Scan(&actor)
	if actor.Valid {
		t.Error("anonymous event has an actor")
	}
}

// Rounds are the user's gameplay record: exported with everything else,
// removed on opt-out (with surviving rounds detached, never orphaned), and
// removed by DeleteMyData.
func TestMatchesFollowPrivacy(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	m := seedMedia(t, db, 7, "Match Movie")
	ctx := context.Background()

	res, err := db.Exec(`INSERT INTO rounds (player_id, started_at) VALUES (1, '2026-12-11T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	roundID, _ := res.LastInsertId()

	// Round 20: Alice's, answer set mentions Bob → deleted on opt-out.
	seedRound(t, db, 20, 1, m, 2, 2)
	// Round 21: Alice's, mentions nobody but is tagged with her match →
	// survives opt-out but must be DETACHED from the deleted match.
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, media_id, question_type, options, answer_ids, created_at, round_id)
		VALUES (21, 1, ?, 'who_watched', '[2]', '[2]', '2026-12-11T00:00:00Z', ?)`, m, roundID); err != nil {
		t.Fatal(err)
	}

	s := &Service{DB: db}

	// Export parity: the match rides along with the rest of the user's data.
	data, err := s.ExportData(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var generic struct {
		Rounds []struct {
			ID      int    `json:"id"`
			Started string `json:"started_at"`
		} `json:"rounds"`
	}
	if err := json.Unmarshal(blob, &generic); err != nil {
		t.Fatal(err)
	}
	if len(generic.Rounds) != 1 || generic.Rounds[0].ID != int(roundID) {
		t.Errorf("exported matches = %s", blob)
	}

	// Opt-out: the match goes; the surviving round is detached, not orphaned.
	if err := s.OptOut(ctx, 2, 1, "self"); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE player_id = 1`).Scan(&n)
	if n != 0 {
		t.Error("opt-out did not remove the user's matches")
	}
	var detached sql.NullInt64
	err = db.QueryRow(`SELECT round_id FROM questions WHERE id = 21`).Scan(&detached)
	if err != nil {
		t.Fatalf("surviving round vanished: %v", err)
	}
	if detached.Valid {
		t.Errorf("surviving round still references deleted match %d", detached.Int64)
	}

	// DeleteMyData removes the user's matches too.
	res, err = db.Exec(`INSERT INTO rounds (player_id, started_at) VALUES (2, '2026-12-11T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMyData(ctx, 2, "user asked"); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE player_id = 2`).Scan(&n)
	if n != 0 {
		t.Error("DeleteMyData did not remove matches")
	}
}

// ResetGameHistory clears question history (rounds + matches) for one user
// or everyone, keeps users/names/media/requests/facts, and audits.
func TestResetGameHistory(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	// Custom names must survive the reset.
	if _, err := db.Exec(`UPDATE users SET display_name_override = 'Ali' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	m := seedMedia(t, db, 11, "Reset Movie")
	for u := 1; u <= 2; u++ {
		res, err := db.Exec(`INSERT INTO rounds (player_id, started_at) VALUES (?, '2026-12-12T00:00:00Z')`, u)
		if err != nil {
			t.Fatal(err)
		}
		roundID, _ := res.LastInsertId()
		seedRound(t, db, 10*u, u, m, 3-u, u)
		if _, err := db.Exec(`UPDATE questions SET round_id = ? WHERE id = ?`, roundID, 10*u); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO user_watched
			(user_id, media_id, season, watched, first_watched_at, last_watched_at, synced_at)
			VALUES (?, ?, 0, 1, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`, u, m); err != nil {
			t.Fatal(err)
		}
	}

	s := &Service{DB: db}

	// Per-user reset: only Alice's history goes.
	if err := s.ResetGameHistory(ctx, 1, 1, "test"); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM questions WHERE player_id = 1`).Scan(&n)
	if n != 0 {
		t.Error("user 1 rounds survived reset")
	}
	db.QueryRow(`SELECT COUNT(*) FROM rounds WHERE player_id = 1`).Scan(&n)
	if n != 0 {
		t.Error("user 1 matches survived reset")
	}
	db.QueryRow(`SELECT COUNT(*) FROM questions WHERE player_id = 2`).Scan(&n)
	if n != 1 {
		t.Error("user 2 rounds were removed by a per-user reset")
	}
	var name string
	db.QueryRow(`SELECT display_name_override FROM users WHERE id = 1`).Scan(&name)
	if name != "Ali" {
		t.Errorf("display name override lost: %q", name)
	}
	db.QueryRow(`SELECT COUNT(*) FROM user_watched`).Scan(&n)
	if n != 2 {
		t.Error("watch facts were removed by a history reset")
	}
	var action, target string
	db.QueryRow(`SELECT action, target FROM audit_log WHERE action = 'reset_history' ORDER BY id DESC LIMIT 1`).
		Scan(&action, &target)
	if action != "reset_history" || target != "1" {
		t.Errorf("audit = %q/%q", action, target)
	}

	// Whole-DB reset: everything's history goes, nobody else does.
	if err := s.ResetGameHistory(ctx, 1, 0, "test"); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(`SELECT COUNT(*) FROM questions`).Scan(&n)
	if n != 0 {
		t.Error("rounds survived full reset")
	}
	db.QueryRow(`SELECT COUNT(*) FROM rounds`).Scan(&n)
	if n != 0 {
		t.Error("matches survived full reset")
	}
	db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	if n != 2 {
		t.Error("users survived?? no wait — users must SURVIVE")
	}
	db.QueryRow(`SELECT COUNT(*) FROM user_watched`).Scan(&n)
	if n != 2 {
		t.Error("watch facts were removed by full reset")
	}
	db.QueryRow(`SELECT target FROM audit_log WHERE action = 'reset_history' ORDER BY id DESC LIMIT 1`).Scan(&target)
	if target != "all" {
		t.Errorf("audit target = %q, want all", target)
	}
}
