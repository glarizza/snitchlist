package privacy

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
)

// seedWatchFact inserts a user_watched fact row.
func seedWatchFact(t *testing.T, db *sql.DB, userID, mediaID, season int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO user_watched
		(user_id, media_id, season, watched, episodes, first_watched_at, last_watched_at, synced_at)
		VALUES (?, ?, ?, 1, NULL, '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z', '2026-12-11T00:00:00Z')`,
		userID, mediaID, season); err != nil {
		t.Fatal(err)
	}
}

func factCount(t *testing.T, db *sql.DB, userID int) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM user_watched WHERE user_id = ?`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Opting out deletes the user's watch facts in the same transaction as the
// round deletion (privacy amendment §2).
func TestOptOutDeletesWatchFacts(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	m := seedMedia(t, db, 550, "Fight Club")
	seedWatchFact(t, db, 1, m, 0)
	seedWatchFact(t, db, 2, m, 0)
	seedWatchFact(t, db, 2, m, 3)

	svc := &Service{DB: db}
	if err := svc.OptOut(context.Background(), 1, 2, "test"); err != nil {
		t.Fatal(err)
	}
	if n := factCount(t, db, 2); n != 0 {
		t.Errorf("opted-out user still has %d watch facts", n)
	}
	if n := factCount(t, db, 1); n != 1 {
		t.Errorf("other user lost facts: %d, want 1", n)
	}
}

// Hiding a title removes the ACTING user's watch facts for it — the data is
// theirs to hide; other users' facts are untouched.
func TestHideMediaRemovesActorsWatchFacts(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	m := seedMedia(t, db, 550, "Fight Club")
	seedWatchFact(t, db, 1, m, 0)
	seedWatchFact(t, db, 2, m, 0)

	svc := &Service{DB: db}
	if err := svc.HideMedia(context.Background(), 1, m, "requester", "test"); err != nil {
		t.Fatal(err)
	}
	if n := factCount(t, db, 1); n != 0 {
		t.Errorf("actor's fact survived hide: %d", n)
	}
	if n := factCount(t, db, 2); n != 1 {
		t.Errorf("other user's fact was removed: %d, want 1", n)
	}
}

// Delete-my-data removes the user's watch facts.
func TestDeleteMyDataRemovesWatchFacts(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	m := seedMedia(t, db, 550, "Fight Club")
	seedWatchFact(t, db, 1, m, 0)

	svc := &Service{DB: db}
	if err := svc.DeleteMyData(context.Background(), 1, "test"); err != nil {
		t.Fatal(err)
	}
	if n := factCount(t, db, 1); n != 0 {
		t.Errorf("facts survived delete-my-data: %d", n)
	}
}

// The export includes the user's watch facts (they are their data).
func TestExportIncludesWatchFacts(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	m := seedMedia(t, db, 550, "Fight Club")
	if _, err := db.Exec(`INSERT INTO user_watched
		(user_id, media_id, season, watched, episodes, first_watched_at, last_watched_at, synced_at)
		VALUES (1, ?, 2, 1, 7, '2026-12-11T00:00:00Z', '2026-12-11T01:00:00Z', '2026-12-11T00:00:00Z')`, m); err != nil {
		t.Fatal(err)
	}
	svc := &Service{DB: db}
	exp, err := svc.ExportData(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	watched, ok := exp["watched"].([]watchedExport)
	if !ok || len(watched) != 1 {
		t.Fatalf("export watched = %#v", exp["watched"])
	}
	if watched[0].Title != "Fight Club" || watched[0].Season != 2 ||
		watched[0].Episodes == nil || *watched[0].Episodes != 7 {
		t.Errorf("watched fact = %+v", watched[0])
	}
}
// After opt-out, the user's own export contains zero watch facts (the
// deletion covers export, not just the game surfaces).
func TestOptedOutExportHasNoWatchFacts(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	m := seedMedia(t, db, 550, "Fight Club")
	seedWatchFact(t, db, 2, m, 0)
	seedWatchFact(t, db, 2, m, 4)

	svc := &Service{DB: db}
	if err := svc.OptOut(context.Background(), 1, 2, "test"); err != nil {
		t.Fatal(err)
	}
	exp, err := svc.ExportData(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if watched, ok := exp["watched"].([]watchedExport); ok && len(watched) != 0 {
		t.Errorf("opted-out export carries facts: %+v", watched)
	}
}

// Opt-out must delete bonus rows whose bonus_of points at a deleted main
// round (self-FK): the bonus itself may not mention the opted-out user, but
// it cannot survive its parent. (Playtest: "action failed" 500.)
func TestOptOutDeletesOrphanedBonusRows(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	newUser(t, db, 3, "Carol")
	m := seedMedia(t, db, 550, "Fight Club")
	// Main round: Bob plays, Alice is the answer.
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, media_id, question_type, options, answer_ids, guessed_id, correct, points, created_at, answered_at)
		VALUES (1, 2, ?, 'who_watched', '[1,2,3]', '[1]', 1, 1, 100,
		        '2026-12-11T00:00:00Z', '2026-12-11T00:00:01Z')`, m); err != nil {
		t.Fatal(err)
	}
	// Bonus row WITHOUT Alice anywhere — but its bonus_of points at round 1.
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, media_id, question_type, options, answer_ids, guessed_id, correct, points, bonus_of, created_at, answered_at)
		VALUES (2, 2, ?, 'bonus_requested', '[2,3,4]', '[2]', 2, 1, 25, 1,
		        '2026-12-11T00:00:02Z', '2026-12-11T00:00:03Z')`, m); err != nil {
		t.Fatal(err)
	}
	svc := &Service{DB: db}
	if err := svc.OptOut(context.Background(), 2, 1, "test"); err != nil {
		t.Fatalf("opt-out failed: %v", err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM questions`).Scan(&n)
	if n != 0 {
		t.Errorf("rounds left after opt-out: %d, want 0 (orphaned bonus included)", n)
	}
}

// Same hazard for hiding a title whose U1 main round (media_id NULL, title
// among options) is deleted while its bonus_other_title row survives.
func TestHideDeletesOrphanedBonusRows(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	m1 := seedMedia(t, db, 550, "Fight Club")
	// U1 main round: title m1 among options (media_id NULL).
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, question_type, options, answer_ids, guessed_id, correct, points, created_at, answered_at)
		VALUES (1, 1, 'which_watched', ?, '[?]', 1, 1, 100,
		        '2026-12-11T00:00:00Z', '2026-12-11T00:00:01Z')`,
		fmt.Sprintf("[%d,2]", m1), m1); err != nil {
		t.Fatal(err)
	}
	// Bonus WITHOUT m1 in options, bonus_of → 1.
	if _, err := db.Exec(`INSERT INTO questions
		(id, player_id, question_type, options, answer_ids, guessed_id, correct, points, bonus_of, created_at, answered_at)
		VALUES (2, 1, 'bonus_other_title', '[2,3,4]', '[2]', 2, 1, 25, 1,
		        '2026-12-11T00:00:02Z', '2026-12-11T00:00:03Z')`); err != nil {
		t.Fatal(err)
	}
	svc := &Service{DB: db}
	if err := svc.HideMedia(context.Background(), 1, m1, "requester", "test"); err != nil {
		t.Fatalf("hide failed: %v", err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM questions`).Scan(&n)
	if n != 0 {
		t.Errorf("rounds left after hide: %d, want 0", n)
	}
}

// The admin audit log shows NAMES, not ids or struct dumps: actor and
// target resolved, human-formatted timestamp, rename detail visible.
func TestAuditListResolvesNames(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	newUser(t, db, 2, "Bob")
	m := seedMedia(t, db, 550, "Fight Club")
	svc := &Service{DB: db}
	if err := svc.RenameUser(context.Background(), 1, 2, "Bobby"); err != nil {
		t.Fatal(err)
	}
	if err := svc.HideMedia(context.Background(), 1, m, "requester", "test"); err != nil {
		t.Fatal(err)
	}
	entries, err := svc.AuditList(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 2 {
		t.Fatalf("entries = %d", len(entries))
	}
	var rename, hide *AuditEntry
	for i := range entries {
		switch entries[i].Action {
		case "rename_user":
			rename = &entries[i]
		case "hide_media":
			hide = &entries[i]
		}
	}
	if rename == nil || hide == nil {
		t.Fatalf("missing actions: %+v", entries)
	}
	// Target resolves to the CURRENT name; the old name lives in the detail.
	if rename.ActorName != "Alice" || rename.TargetName != "Bobby" {
		t.Errorf("rename names = %q/%q, want Alice/Bobby", rename.ActorName, rename.TargetName)
	}
	if rename.Detail.String != "Bob → Bobby" {
		t.Errorf("rename detail = %q, want 'Bob → Bobby'", rename.Detail.String)
	}
	if hide.TargetName != "Fight Club" {
		t.Errorf("hide target = %q, want the media title", hide.TargetName)
	}
	// Timestamp is human-formatted (no nanoseconds).
	if len(rename.CreatedAt) != len("2026-12-12 00:00:00Z") {
		t.Errorf("CreatedAt = %q, want second precision", rename.CreatedAt)
	}
}
