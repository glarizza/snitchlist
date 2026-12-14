package privacy

import (
	"context"
	"testing"
)

// --- preference backup/restore (spec 20261214 WS3) ---

func TestExportPreferencesCarriesOnlyPreferences(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	if _, err := db.Exec(`UPDATE users SET plex_id = 11, plex_username = 'alice',
		display_name_override = 'Ali', opted_out = 1, hide_from_leaderboards = 1,
		is_game_admin = 1, access_approved = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: db}
	doc, err := s.ExportPreferences(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if doc.Kind != PrefKind || doc.Version != PrefVersion || len(doc.Users) != 1 {
		t.Fatalf("doc = %+v", doc)
	}
	u := doc.Users[0]
	if u.PlexID == nil || *u.PlexID != 11 || u.PlexUsername != "alice" ||
		u.DisplayNameOverride != "Ali" || !u.OptedOut || !u.HideFromLeaderboards ||
		!u.IsGameAdmin || !u.AccessApproved {
		t.Errorf("user = %+v", u)
	}
	// Gameplay data must never ride along: no rounds/requests fields exist
	// on the document shape, which the JSON tags pin implicitly.
	if len(doc.Hidden) != 0 {
		t.Errorf("hidden = %+v", doc.Hidden)
	}
}

func TestImportPreferencesMergeRules(t *testing.T) {
	db := testDB(t)
	// Target: matched by plex id, by username, by display name; plus an
	// ambiguous name pair that must be skipped.
	newUser(t, db, 1, "Alice")
	if _, err := db.Exec(`UPDATE users SET plex_id = 11 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	newUser(t, db, 2, "Bob")
	if _, err := db.Exec(`UPDATE users SET plex_username = 'bob' WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	newUser(t, db, 3, "Carol")
	newUser(t, db, 4, "Carol")
	media := seedMedia(t, db, 900, "Movie")

	doc := &PreferenceDocument{
		Kind:    PrefKind,
		Version: PrefVersion,
		Users: []PrefUser{
			{PlexID: ptr(int64(11)), DisplayNameOverride: "Ali", OptedOut: true},
			{PlexUsername: "BOB", DisplayNameOverride: "Bobby", IsGameAdmin: true},
			{DisplayNameOverride: "Carol", OptedOut: true}, // ambiguous: 2 matches
			{PlexID: ptr(int64(999)), DisplayNameOverride: "Ghost"},
		},
		Hidden: []PrefHidden{
			{UserPlexID: ptr(int64(11)), MediaID: media, Scope: "requester"},
			{UserPlexID: ptr(int64(404)), MediaID: media},
		},
	}
	s := &Service{DB: db}
	applied, skipped, err := s.ImportPreferences(context.Background(), 1, doc)
	if err != nil {
		t.Fatal(err)
	}
	if applied != 2 || skipped != 3 {
		t.Errorf("applied/skipped = %d/%d, want 2/3", applied, skipped)
	}
	var override string
	var opted int
	db.QueryRow(`SELECT display_name_override, opted_out FROM users WHERE id = 1`).Scan(&override, &opted)
	if override != "Ali" || opted != 1 {
		t.Errorf("plex match: %q/%d", override, opted)
	}
	db.QueryRow(`SELECT display_name_override, is_game_admin FROM users WHERE id = 2`).Scan(&override, &opted)
	if override != "Bobby" || opted != 1 {
		t.Errorf("username match (case-insensitive): %q/%d", override, opted)
	}
	var carolOpted int
	db.QueryRow(`SELECT opted_out FROM users WHERE id = 3`).Scan(&carolOpted)
	if carolOpted != 0 {
		t.Error("ambiguous name match was applied")
	}
	var hidden int
	db.QueryRow(`SELECT count(*) FROM hidden_media WHERE media_id = ?`, media).Scan(&hidden)
	if hidden != 1 {
		t.Errorf("hidden rows = %d, want 1", hidden)
	}
	var audits int
	db.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'import_preferences'`).Scan(&audits)
	if audits != 1 {
		t.Error("import not audited")
	}
}

func TestImportPreferencesRejectsForeignDocument(t *testing.T) {
	db := testDB(t)
	s := &Service{DB: db}
	if _, _, err := s.ImportPreferences(context.Background(), 1,
		&PreferenceDocument{Kind: "something-else"}); err == nil {
		t.Error("foreign document accepted")
	}
	if _, _, err := s.ImportPreferences(context.Background(), 1,
		&PreferenceDocument{Kind: PrefKind, Version: 99}); err == nil {
		t.Error("wrong version accepted")
	}
}

// TestPreferencesSurviveHistoryReset is the owner's actual use case: wipe
// gameplay, restore preferences, names come back.
func TestPreferencesSurviveHistoryReset(t *testing.T) {
	db := testDB(t)
	newUser(t, db, 1, "Alice")
	if _, err := db.Exec(`UPDATE users SET plex_id = 11, display_name_override = 'Ali' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: db}
	doc, err := s.ExportPreferences(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ResetGameHistory(context.Background(), 0, 0, "test wipe"); err != nil {
		t.Fatal(err)
	}
	applied, _, err := s.ImportPreferences(context.Background(), 1, doc)
	if err != nil {
		t.Fatal(err)
	}
	if applied != 1 {
		t.Errorf("applied = %d, want 1", applied)
	}
	var override string
	db.QueryRow(`SELECT display_name_override FROM users WHERE id = 1`).Scan(&override)
	if override != "Ali" {
		t.Errorf("override after wipe+restore = %q", override)
	}
}

func ptr[T any](v T) *T { return &v }
