# Watch-Count Answer Mismatch — Bug Analysis & Fix Design

**Date:** 2026-12-21
**Status:** Diagnosis complete · fix designed · **awaiting owner approval before implementing**
**Branch:** `feat/custom-game`
**Related spec:** `ai-specs/20261218-custom-game.md` (Custom Game feature)
**Question type:** `watch_count` — "How many people watched *X*?"

---

## TL;DR

The `watch_count` question names one title in its prompt but computes its
answer from a **different** title. The owner saw "How many people watched
*Cutting Through Rocks*?" (a title with **1** watcher) answered **13**, and
"*The Celebrity Traitors*" (**2** watchers) answered **4**. The count is real —
it's just the watcher count of the *wrong* title.

The cause: the builder picks a title to **name** (`mid`, via `pickCountMedia`)
and, separately, draws a weighted "answer bucket" and picks a *second* title
(`titleID`) whose watcher count becomes the **answer**. The question's subject
is stored as `mid`, so the prompt names `mid` while the answer is `titleID`'s
count. The two titles are almost never the same.

The owner's instinct is exactly right: **a watch count cannot meaningfully be
decoupled from its content.** The fix re-couples them — make the question's
subject the very title whose count is the answer.

This is **not** a one-line ship, for reasons in §7: the correct fix invalidates
two existing tests that encode the old behavior, and one of those tests exposes
a real side-effect (marking a title "seen") that needs a "degrade to repeats"
fallback. None of this is a true dead-end, but it does mean the fix touches
tests and adds a behavior, so it was paused for approval rather than shipped
unilaterally.

---

## 1. The owner's report

> "Likewise 'The Celebrity Traitors' was answered 4, but only 2 accounts have
> watched it. I think we're having some counting problems."
>
> "I feel like this should be simple at its core — every piece of content
> should have an associated watch count tied to it, we should be pulling
> CONTENT in for these questions, and I don't see how a watch number could be
> decoupled with a piece of content."

Both statements are correct. §2 shows exactly how the decoupling happens, and
§3 confirms the owner's mental model is the right one.

---

## 2. How a `watch_count` question is built (code trace)

All paths below are in `internal/game/game.go` unless noted.

### 2.1 Dispatch — `buildQuestion` (game.go:740-764)

```go
case QWatchCount:
    mid, err := g.pickCountMedia(ctx, playerID)   // ← picks the title to NAME
    if err != nil || mid == 0 {
        return Question{}, ErrNoRounds
    }
    return g.buildWatchCountFor(ctx, playerID, roundID, mid)  // mid = mainMediaID
```

### 2.2 `pickCountMedia` (game.go:1933)

Chooses a **fresh titled media row with at least one watcher** (`n > 0`), not
already seen, with a non-empty title. Returns that id as `mid`. This is the
title the prompt will name.

### 2.3 `buildWatchCountFor` (game.go:1799)

The heart of the bug. Simplified:

```go
seen   := g.seenMediaThisRound(ctx, playerID, roundID)
delete(seen, mainMediaID)                 // mainMediaID == mid
counts := g.watcherCounts(ctx)            // mediaID -> # distinct active watchers

// Build candidate pool, EXCLUDING mid (mainMediaID):
for _, id := range g.titledMedia(ctx) {
    if seen[id] || id == mainMediaID { continue }
    b := countBucket(counts[id])
    byBucket[b] = append(byBucket[b], id)
    all = append(all, id)
}
if len(all) == 0 { return Question{}, ErrNoRounds }

// Draw an answer bucket from the weight table, then pick a title in it:
bucket  := weightedDraw(countBucketWeights)   // {0,20},{1,25},{2,25},{3,30}
pool    := byBucket[bucket]                   // with fallbacks to nearest populated / any
titleID := pool[rand]                         // ← SECOND title pick
count   := counts[titleID]                    // ← the ANSWER comes from titleID

// ... build 4 integer options around `count`, answer = the option == count ...

q, err := g.insertQuestion(ctx, playerID, QWatchCount,
    mainMediaID,   // ← the question's SUBJECT is mid, NOT titleID
    0, opts, answer, roundID)
```

The mismatch is the last line: **subject = `mainMediaID` (= `mid`)**, but
**`count` = `counts[titleID]`**, and `titleID` was drawn from a pool that
*excludes* `mid`. So the named title and the counted title are two different
titles, essentially always.

Supporting facts:
- `countBucket` (game.go:194) folds a count into a bucket; `3+ => 3`.
- `countBucketWeights` (game.go:191) = `{0,20, 1,25, 2,25, 3,30}` (bucket,weight pairs).
- `watcherCounts` (game.go:1589) = `COUNT(DISTINCT uw.user_id) WHERE watched=1
  AND u.deleted=0 AND u.opted_out=0` — the same predicate every other watcher
  question uses. **The arithmetic is correct; it matches Tautulli.** Only the
  title it's attached to is wrong.
- `titledMedia` (game.go:1613) = media with `meta_synced_at` set + non-empty title.
- `seenMediaThisRound` (game.go:1548) reads `questions.media_id` (the subject)
  **plus** the option sets of `which_watched`/`head_to_head`. This matters in §7.2.

### 2.4 Rendering — `internal/web/game.go:283-293`

```go
case game.QWatchCount:
    var title string
    _ = a.DB.QueryRowContext(r.Context(),
        `SELECT COALESCE(title,'') FROM media WHERE id = ?`, q.MediaID).Scan(&title)
    v.Prompt = "How many people watched " + title + "?"
```

The prompt looks up `q.MediaID` — which is `mid`. So the player reads
"*Cutting Through Rocks*" but the stored answer is some other title's watcher
count.

---

## 3. Why the owner's mental model is the right one

A watcher count is a property **of a piece of content**. A correct
`watch_count` question is: *pick a piece of content → name it → its watcher
count is the answer → ask.* One piece of content, one count, tightly coupled.

Today's builder instead makes **two independent content picks**:

| pick | function | used for |
|---|---|---|
| `mid` | `pickCountMedia` | the **subject** (what the prompt names) |
| `titleID` | bucket draw inside `buildWatchCountFor` | the **answer** (its count) |

Nothing forces `mid == titleID` — in fact `titleID` is drawn from a pool that
*excludes* `mid`. That is the decoupling the owner sensed. The fix collapses
the two picks into one.

---

## 4. Why it was built this way (design intent, and where it slipped)

The doc comment on `buildWatchCountFor` (game.go:1793) states the intent:

> "The answer bucket is drawn FIRST from countBucketWeights (playtest
> feedback: the answer's variety is designed, not inherited), then a title
> from that bucket."

So the *goal* was answer **variety**: the real catalog is ~48% zero-watchers,
so instead of inheriting that skew, the builder draws a target answer bucket
(0/1/2/3+) by weight, then chooses a title that lands in that bucket. That is
a reasonable design and should be preserved.

The slip: after choosing `titleID` (the title that fits the bucket), the code
still stored the question's subject as `mid` (the *other* title picked earlier
by `pickCountMedia`). The bucket-picked title should have *been* the subject.
Had it been, prompt and answer would name the same title and the variety design
would be untouched.

Latent inconsistency worth noting: `pickCountMedia` requires `n > 0` (a title
with ≥1 watcher), but the bucket pool includes zero-watcher titles (bucket 0
carries weight 20). So even today the *answer* can be 0 while the *named* title
has ≥1 watcher. The bucket design ("zero-watcher titles are the garnish, not
the meal") implies 0-count questions are intentional; the `n > 0` gate on the
named title does not. This becomes relevant to the fix (§8, open question 3).

---

## 5. The fix

**Make the question's subject the title whose count is the answer** — store
`titleID` (the bucket-picked title) as the question's `media_id` instead of
`mainMediaID`/`mid`:

```go
q, err := g.insertQuestion(ctx, playerID, QWatchCount,
    titleID,   // was: mainMediaID
    0, opts, answer, roundID)
```

Now:
- the prompt names `titleID`,
- the answer is `counts[titleID]`,
- the four options are decoys around that same count.

One piece of content, one count — exactly the owner's model. The
bucket-variety design is untouched.

### 5.1 What happens to `pickCountMedia` / `mid`

With the fix, `mid` is no longer the subject. It is still passed in and still
*excluded* from the candidate pool (`id == mainMediaID` skip), so it becomes
near-vestigial. Two implementation choices:

- **A1 (minimal):** keep calling `pickCountMedia`, keep the exclusion, just
  change the stored subject to `titleID`. Smallest diff; `mid` remains a
  harmless exclusion.
- **A2 (cleaner):** stop calling `pickCountMedia` for `watch_count`; let
  `buildWatchCountFor` pick `titleID` from the bucket pool and store it as the
  subject, with no `mainMediaID` exclusion. Removes the redundant pick.

**Recommendation: A1 first** (smallest, safest change that fixes the bug),
then consider A2 as a follow-up cleanup once the owner is happy.

---

## 6. DB evidence (verified against the Docker volume db, 2026-12-21)

The live playtest db is the named Docker volume `snitchlist_snitchlist-data`
(mounted at `/data`), **not** the local `data/snitchlist.db` file. Read-only
probe pattern:

```
docker run --rm -v snitchlist_snitchlist-data:/data:ro alpine sh -c \
  'apk add --no-cache sqlite; sqlite3 "file:/data/snitchlist.db?mode=ro" "<SQL>"'
```

Examples found (question id → named title → actual distinct watchers → stored
answer):

| q  | named title            | actual watchers | stored answer |
|----|------------------------|-----------------|---------------|
| 63 | Cutting Through Rocks  | 1               | **13**        |
| 68 | The Celebrity Traitors | 2               | **4**         |
| 67 | Five Nights at Freddy's| 1               | 2             |

Re-verify by joining `questions` → `media` on `media_id` for
`question_type='watch_count'`, decoding `answer_ids[0] - 1000000`
(`numericIDOffset`), against `watcherCounts` for that *named* title.

---

## 7. The "corner" — why this is not a trivial ship (honest account)

The one-line subject change in §5 is **correct**, but it cannot be committed
as-is because `make test` goes red in two places. Neither is a true dead-end,
but together they make the fix more than a one-liner, and they touch existing
tests — exactly the kind of change the repo's `AGENTS.md` says to confirm
first. That is the only reason it was paused; it is **not** that the root cause
is unclear or unfixable.

### 7.1 Test A — `TestWatchCountKeepsItsSubject` (engine_test.go:2075)

```go
mid, _ := g.pickCountMedia(ctx, 1)
q, _ := g.buildWatchCountFor(ctx, 1, 0, mid)
bq, _ := g.loadQuestion(ctx, q.ID, 1)
if bq.MediaID != mid { t.Errorf(...) }   // ← asserts subject == mid
```

This test encodes the **old, buggy premise**: that the subject is the title
`pickCountMedia` chose. Under the fix the subject is `titleID`, so
`bq.MediaID != mid` and the test fails. The test's *intent* ("the count question
records a subject so the prompt can name it") is still satisfied — it just
asserted the **wrong** title. It must be rewritten to assert the correct
invariant: *the recorded subject is a real titled media whose watcher count
equals the answer.* (That is essentially the regression test in Appendix A.)

### 7.2 Test B — `TestCountBonusBucketWeights` (engine_test.go:1834)

The subtle one. It deals **300** `watch_count` questions into a single round in
a world of only **8** titles (`seedCountWorld`, engine_test.go:1803; watcher
counts 0,0,1,1,2,2,3,4), checking the bucket distribution (3+ must out-deal 0).

- **Before the fix:** the stored subject is `mainMediaID`, which this test
  passes as `0`. A `media_id` of `0` is not a real title, so it never
  accumulates in the "seen this round" set → the pool never exhausts → 300
  deals succeed.
- **After the fix:** the stored subject is `titleID`, a **real** title. Each
  deal marks that title "seen this round" (`seenMediaThisRound`, game.go:1548,
  reads `questions.media_id`). After **8** deals all 8 titles are seen, the
  candidate pool is empty, `buildWatchCountFor` returns `ErrNoRounds`, and the
  test dies with `count question build failed: no eligible rounds`.

This is a **real side-effect**, not a bad test: tagging a question with a real
title makes that title unavailable for the rest of the round. In a normal round
that's fine (and desirable — you don't want the same title twice), but this
test deliberately hammers 300 deals into one tiny world.

**Handling — "degrade to repeats":** when the fresh (unseen) pool is exhausted,
fall back to already-seen titles instead of returning `ErrNoRounds`. This
matches the owner's standing design bias recorded in `20261218-custom-game.md`:

> "I would prefer repeats instead of running out of questions" — every repeat
> guardrail must **degrade to repeats, never a dead end.**

Concretely, in `buildWatchCountFor`, if `len(all) == 0` after excluding seen
titles, rebuild the pool from **all** titled media (seen included) rather than
bailing. With that fallback, Test B's 300 deals keep working (8 fresh, then
repeats), the bucket distribution still holds, and real gameplay gains the
desired "never dead-end" behavior for `watch_count`.

### 7.3 So the complete fix is

1. Store `titleID` as the question's subject (§5).
2. Add the degrade-to-repeats fallback in `buildWatchCountFor` (§7.2).
3. Rewrite `TestWatchCountKeepsItsSubject` to assert the correct invariant (§7.1).
4. Keep `TestCountBonusBucketWeights` passing via the fallback (§7.2).
5. Add the regression test in Appendix A (answer == watcher count of the
   question's own named title).

---

## 8. Open questions for the owner / next agent

1. **Approve the approach?** (§5 subject=`titleID` + §7.2 degrade-to-repeats.)
2. **A1 vs A2** (§5.1): minimal patch now, or also remove the redundant
   `pickCountMedia` pick?
3. **Zero-watcher titles as the named subject:** with subject=`titleID`, a
   0-watcher title can be named ("How many watched *X*?" → 0). The bucket
   weights include bucket 0, so this appears intentional — but confirm, since
   the old `pickCountMedia` gated the *named* title to ≥1 watcher.
4. **Scope:** fix only `watch_count`, or audit the other "rare" types for a
   similar subject/answer decoupling? (None found yet, but unverified.)

---

## 9. Current repository state (as of this doc)

Branch `feat/custom-game`, not pushed. Commits oldest→newest:

- `dbc815e` spec · `b3722cf` migration 0027 · `78e74c7` custom dealing ·
  `c5f7c73` spec rev B · `dae9a8c` repeat-gap closures · `22330ad`
  achievements Classic-only · `61dc8ce` web/UI CG10 · `5b044b0` spec notes ·
  `83a181e` fix: Custom start no longer resumes an open Classic match ·
  `05f354b` fix: don't resurface a pending question from an ended match ·
  `159315e` feat: Play again resumes the game type just played (CG11) ·
  **`1bec124` fix: Custom Game deals uniformly among chosen types** (the
  type-skew fix, deployed).

- **Type-skew bug (dealing odds): FIXED & deployed** (`1bec124`). `dealCustom`
  no longer sorts by all-time least-used count; it deals uniform-random among
  the chosen types. Pinned by `TestCustomGameDealsUniformlyNotLeastUsed`.
- **Watch-count bug: diagnosed, fix designed, NOT implemented.** A fix was
  drafted (subject=`titleID` + the Appendix A regression test) but **reverted**
  because it broke the two tests in §7 and `make test` was left red. The
  working tree is clean; `make test` is green on `1bec124`.
- The draft regression test is preserved in **Appendix A** below so the next
  agent does not have to re-derive it.

Deployment: `make docker-build` then `docker compose up -d --force-recreate
app`; container `snitchlist-app-1`, healthy, running `1bec124`. VERSION stays
`0.19.2` during playtest; the bump to `0.21.0` happens only at the owner's
release call.

---

## 10. Verification commands

```bash
cd ~/src/snitchlist
make test          # go vet + race tests — must be green before any commit
make vuln          # must be clean
# read-only probe of the live playtest db (named volume, root-owned):
docker run --rm -v snitchlist_snitchlist-data:/data:ro alpine sh -c \
  'apk add --no-cache sqlite; sqlite3 "file:/data/snitchlist.db?mode=ro" "PRAGMA integrity_check;"'
```

Commit convention (repo `AGENTS.md`): sign with
`GIT_CONFIG_GLOBAL=/Users/glarizza/.gitconfig-harness`; **never push or open a
PR** without the owner's explicit release call; no direct commits to `main`.

---

## 11. Repo constraints that govern any fix (from `AGENTS.md`)

- Specs/design docs live in `ai-specs/` as `YYYYMMDD-<slug>.md`, append-only.
- **Non-gendered pronouns (they/them)** throughout.
- Migrations are additive + numbered; shipped migrations are never edited.
- `make test` **and** `make vuln` must pass before committing.
- Commit locally; do **not** push / open a PR until the owner says so.
- Don't act destructively on user data without explicit go-ahead.

---

## Appendix A — Regression test for the fix (passes only once §5 + §7.2 applied)

Add to `internal/game/custom_game_test.go`. It deals `watch_count` through the
real Custom-Game path and asserts each question's answer equals the watcher
count of the question's **own** named title (`q.MediaID`) — the invariant the
bug violated.

```go
// TestWatchCountAnswerMatchesItsTitle pins the watch-count counting fix: a
// watch_count question's answer must equal the watcher count of the question's
// OWN title — the one its prompt names. Before the fix the answer was drawn
// from a different title than the prompt named (e.g. "Cutting Through Rocks",
// 1 watcher, answered 13).
func TestWatchCountAnswerMatchesItsTitle(t *testing.T) {
	db := testDB(t)
	seedGameWorld(t, db, 16, 16)
	ctx := context.Background()
	g := newGame(t, db)

	if _, err := g.StartCustomRound(ctx, 1, []string{QWatchCount}, 8); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for i := 0; i < 8; i++ {
		q, err := g.NewQuestion(ctx, 1)
		if err != nil {
			break // round complete or material exhausted
		}
		if q.Type != QWatchCount {
			t.Fatalf("dealt %q, want watch_count", q.Type)
		}
		if len(q.AnswerIDs) != 1 {
			t.Fatalf("answer_ids = %v, want exactly one", q.AnswerIDs)
		}
		answerVal := q.AnswerIDs[0] - numericIDOffset
		var actual int
		if err := db.QueryRow(`
			SELECT COUNT(DISTINCT uw.user_id)
			FROM user_watched uw JOIN users u ON u.id = uw.user_id
			WHERE uw.watched = 1 AND u.deleted = 0 AND u.opted_out = 0 AND uw.media_id = ?`,
			q.MediaID).Scan(&actual); err != nil {
			t.Fatal(err)
		}
		if answerVal != actual {
			t.Errorf("question %d names media %d but answer %d != its %d watchers",
				q.ID, q.MediaID, answerVal, actual)
		}
		checked++
		if _, err := g.SubmitGuess(ctx, q.ID, 1, q.AnswerIDs[0]); err != nil {
			t.Fatalf("submit: %v", err)
		}
	}
	if checked == 0 {
		t.Fatal("no watch_count questions were dealt")
	}
}
```

Note: `seedGameWorld(t, db, 16, 16)` gives 16 users / 16 media, enough titled
material for 8 deals. This test **fails until §5 + §7.2 are applied** (before
the fix, the answer is another title's count), and passes after.

---

*Prepared 2026-12-21 for handoff after context compaction. A fresh agent
reading this doc should be able to implement §7.3 end-to-end (including
Appendix A) without re-deriving the diagnosis.*