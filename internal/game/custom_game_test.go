package game

// Tests for Custom Game (spec 20261218-custom-game): a second way into the
// same engine where the player chooses the question types and the round
// length. Classic Game is untouched; these pin the Custom-Game dealing path,
// the per-match round length, and the round tagging.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// TestStartCustomRoundTaggedAndIdempotent pins CG8: a custom match is tagged
// mode='custom' and carries its chosen types + round length, and starting
// again while a match is open returns that match (like StartRound).
func TestStartCustomRoundTaggedAndIdempotent(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 8, 8)
	ctx := context.Background()
	g := newGame(t, db)

	roundID, err := g.StartCustomRound(ctx, 1, []string{QWhoWatched, QHeadToHead}, 7)
	if err != nil {
		t.Fatal(err)
	}
	var mode, customTypes string
	var roundLength int
	if err := db.QueryRow(`SELECT mode, custom_types, round_length FROM rounds WHERE id = ?`,
		roundID).Scan(&mode, &customTypes, &roundLength); err != nil {
		t.Fatal(err)
	}
	if mode != "custom" {
		t.Errorf("mode = %q, want custom", mode)
	}
	if roundLength != 7 {
		t.Errorf("round_length = %d, want 7", roundLength)
	}
	var types []string
	if err := json.Unmarshal([]byte(customTypes), &types); err != nil {
		t.Fatalf("custom_types %q: %v", customTypes, err)
	}
	if len(types) != 2 || types[0] != QWhoWatched || types[1] != QHeadToHead {
		t.Errorf("custom_types = %v, want [who_watched head_to_head]", types)
	}

	// Idempotent: an open match is returned as-is, config ignored.
	again, err := g.StartCustomRound(ctx, 1, []string{QWhichWatched}, 3)
	if err != nil || again != roundID {
		t.Fatalf("StartCustomRound not idempotent: %d vs %d (err %v)", again, roundID, err)
	}
}

// TestCustomGameDealsOnlyChosenType pins CG2: a Custom Game deals ONLY from
// the chosen set. A who_watched-only game must never deal another type.
func TestCustomGameDealsOnlyChosenType(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	if _, err := g.StartCustomRound(ctx, 1, []string{QWhoWatched}, 8); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i+1, err)
		}
		if q.Type != QWhoWatched {
			t.Fatalf("custom game dealt %q, want only who_watched", q.Type)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCustomGameDealsOnlyFromChosenSet pins CG2 for a multi-type selection:
// every dealt type is a member of the chosen set.
func TestCustomGameDealsOnlyFromChosenSet(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	chosen := map[string]bool{QWhoWatched: true, QHeadToHead: true}
	if _, err := g.StartCustomRound(ctx, 1, []string{QWhoWatched, QHeadToHead}, 10); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i+1, err)
		}
		if !chosen[q.Type] {
			t.Fatalf("dealt unchosen type %q", q.Type)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCustomGameRoundLengthRespected pins CG3: the round ends at its custom
// length, not the env default, and the recap reports the custom target.
func TestCustomGameRoundLengthRespected(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db) // env default would be 5

	if _, err := g.StartCustomRound(ctx, 1, []string{QWhoWatched}, 3); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i+1, err)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.NewQuestion(ctx, 1); !errors.Is(err, ErrRoundComplete) {
		t.Errorf("after 3 finalized: err = %v, want ErrRoundComplete", err)
	}
	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Target != 3 {
		t.Errorf("recap Target = %d, want 3 (custom length)", r.Target)
	}
	if r.Total != 3 {
		t.Errorf("recap Total = %d, want 3", r.Total)
	}
}

// TestClassicRoundLengthUnaffected is the control: a classic match still ends
// at the env default (newGame leaves RoundQuestions unset => 5), proving the
// custom-length change did not leak into the classic path.
func TestClassicRoundLengthUnaffected(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	if _, err := g.StartRound(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			t.Fatalf("deal %d: %v", i+1, err)
		}
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.NewQuestion(ctx, 1); !errors.Is(err, ErrRoundComplete) {
		t.Errorf("after 5 finalized classic: err = %v, want ErrRoundComplete", err)
	}
	r, err := g.RoundRecap(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Target != 5 {
		t.Errorf("classic recap Target = %d, want 5", r.Target)
	}
}