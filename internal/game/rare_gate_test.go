package game

import (
	"context"
	"testing"
)

// The rare gate must actually deal every rare type. structureAvailable
// used to return false for all four grains, starving them from every
// deal (playtest 20261214: "I have YET to get a watch_count question").
// The world is wide because the anchored grains honor whole-history
// freshness: presented media never comes back.
func TestRareGateDealsEveryRareType(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 6, 120)
	for m := 1; m <= 20; m++ {
		seedRequestPair(t, db, 100+m, m, m%6+1, m)
	}
	g := newGame(t, db)
	ctx := context.Background()
	seenTypes := map[string]int{}
	for i := 0; i < 20; i++ {
		if _, err := g.StartRound(ctx, 1); err != nil {
			break
		}
		for j := 0; j < 5; j++ {
			q, err := g.NewQuestion(ctx, 1)
			if err != nil {
				break
			}
			seenTypes[q.Type]++
			if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, qt := range RareTypes() {
		if seenTypes[qt] == 0 {
			t.Errorf("rare type %q never dealt in 20 rounds: %v", qt, seenTypes)
		}
	}
}
