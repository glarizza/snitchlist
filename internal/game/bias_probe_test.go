package game

import (
	"context"
	"math/rand"
	"testing"
)

// Diagnostic: histogram the answer's position across many rounds of every
// structure. Not a contract test — a measurement tool for the "is the
// shuffle biased?" question. Run with -v.
func TestAnswerPositionHistogram(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 20, 24)
	g := &Game{DB: db, Rand: rand.New(rand.NewSource(7)), Options: 6}
	ctx := context.Background()
	hist := map[int]int{}
	byType := map[string]map[int]int{}
	n := 0
	for i := 0; i < 900; i++ {
		q, err := g.NewQuestion(ctx, 1+i%3)
		if err != nil {
			break
		}
		ansSet := map[int]bool{}
		for _, a := range q.AnswerIDs {
			ansSet[a] = true
		}
		// Metric: does THIS position hold an answer? (Counting the "first
		// answer from the top" would bias multi-answer structures toward
		// early positions — a measurement artifact, not a shuffle bias.)
		seen := map[int]bool{}
		for idx, o := range q.Options {
			if ansSet[o.ID] && !seen[idx] {
				hist[idx]++
				seen[idx] = true
				if byType[q.Type] == nil {
					byType[q.Type] = map[int]int{}
				}
				byType[q.Type][idx]++
			}
		}
		n++
		if _, err := g.SubmitGuess(ctx, q.ID, 1+i%3, q.AnswerIDs[0]); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("n=%d", n)
	for idx := 0; idx < 6; idx++ {
		pct := 100 * float64(hist[idx]) / float64(n)
		t.Logf("position %d: %4d (%5.1f%%)", idx, hist[idx], pct)
	}
	for qt, h := range byType {
		t.Logf("%s:", qt)
		for idx := 0; idx < 6; idx++ {
			t.Logf("  pos %d: %d", idx, h[idx])
		}
	}
	// Sanity bound: with 1-answer structures the uniform share is 1/6;
	// multi-answer structures scale it (2 answers → ~1/3). Allow 3x the
	// single-answer uniform share as a generous bias alarm; who_didnt_watch
	// (single answer) must stay near 1/6 at every position.
	for idx, c := range hist {
		if float64(c) > 3*float64(n)/6 {
			t.Errorf("position %d holds %d/%d answers — biased beyond 3x uniform", idx, c, n)
		}
	}
	for idx, c := range byType[QWhoDidntWatch] {
		nDidnt := 0
		for _, cc := range byType[QWhoDidntWatch] {
			nDidnt += cc
		}
		if nDidnt > 30 && float64(c) > 2.5*float64(nDidnt)/6 {
			t.Errorf("who_didnt_watch position %d holds %d/%d — biased", idx, c, nDidnt)
		}
	}
}
