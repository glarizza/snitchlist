# Seen-Set Uniqueness (type + namevar) — with the Bundled Watch-Count Answer Fix

**Date:** 2026-12-21
**Status:** Decisions recorded (§9) · implementing in two commits · **watch-count fix in progress**
**Branch:** `feat/custom-game`
**Related specs:**
- `20261221-watch-count-answer-mismatch.md` — the watch-count deep-dive (full code trace, DB evidence, the two failing tests). This spec **bundles** that fix with the uniqueness refactor and supersedes its standalone implementation plan; the deep-dive remains the record of the diagnosis.
- `20261218-custom-game.md` — the Custom Game feature + the standing "repeats over running out, never a dead end" bias.

---

## TL;DR

Two changes to land **together**, because they touch the same "seen this round" machinery:

1. **Seen-set uniqueness: subject-only → (question_type, namevar).** Today, once a
   title is presented in *any* question type, it is blocked from *every other* type
   for the rest of the round. Design decision 20261221: a title should be reusable
   across question types — *"who requested The Batman"* must not block *"how many
   watched The Batman"* or *"was The Batman watched more than X"*. Uniqueness should
   be per **(type, namevar)**, the way Puppet keys catalog uniqueness on
   (resource type, namevar).

2. **Watch-count answer fix.** The `watch_count` prompt names one title but the
   answer is computed from a *different* title (playtest feedback 20261221). Full
   diagnosis in `20261221-watch-count-answer-mismatch.md`; summarized + integrated in §4.

**Why together:** the watch-count fix stores a real title as the question's subject,
which marks that title "seen" — precisely the machinery the uniqueness refactor
re-keys. Doing them separately means rewriting the seen-set logic twice.

**Estimated size:** moderate and contained. The seen-set lives in ~6 localized
places. The risk is in the **design decisions (§6)**, not code volume.

> **If you only read one section:** §6 lists every open question with a recommended
> resolution. Answer those, and the rest is context.

---

## §1 — Current model: the seen-set is subject-only, and cross-type

### 1.1 What "seen" means today

There are **two** distinct "have we already shown this?" mechanisms. They are easy to
confuse; they are NOT the same thing:

| Mechanism | Scope | Purpose | Code |
|---|---|---|---|
| **Per-round exhaustion** ("seen this round") | one round | don't re-show a title within the same round | `seenMediaThisRound` (Go), `roundSeenUnion` (SQL) |
| **All-time freshness** ("seen ever") | the player's whole history | prefer titles the player has never been shown | `presentedMedia` (Go), `presentedSubquery` (SQL) |

The design decision 20261221 is about the **per-round exhaustion** mechanism (the
first row). The all-time freshness mechanism is a separate concern (§6, Q4).

### 1.2 The per-round seen-set is a flat set of media ids — no type dimension

`seenMediaThisRound` (game.go:1548) returns a `map[int]bool` — a plain set of media
ids. It is built from two queries:

```go
-- (1) the SUBJECT of every question this round, ANY type:
SELECT media_id FROM questions
WHERE player_id = ? AND round_id = ? AND media_id IS NOT NULL

-- (2) the OPTIONS of only these two types:
SELECT options FROM questions
WHERE player_id = ? AND round_id = ?
  AND question_type IN ('which_watched','head_to_head')
```

The SQL twin, `roundSeenUnion` (game.go:207), is the same union, inlined into three
candidate-pool queries via `roundSubjectExclusionMedia` / `roundSubjectExclusionWatched`
(game.go:216-217).

**The key property:** neither query keys on `question_type` for the subject part. A
title that is the subject of *any* question, or an option of a `which_watched` /
`head_to_head` question, lands in one flat "seen" bag — and every later builder in
the round excludes anything in that bag, regardless of the type being built.

### 1.3 The consequence (the complaint that started this)

> Design decision 20261221: *"Just because I ask you who requested The Batman doesn't
> mean that I can't ask you how many people watched The Batman or whether The Batman
> was watched more than another movie. Those have the same piece of content, but are
> definitely different questions and should be all allowable."*

Under the current model: dealing `who_requested` for The Batman puts The Batman in the
seen bag → a later `watch_count` or `head_to_head` in the same round cannot use The
Batman. That is the cross-type blocking to remove.

### 1.4 A misleading comment to fix along the way

The comment above `roundSeenUnion` (game.go:201) reads:

> "Content identity is (content, type); a title re-entering the same round through a
> different question type is a repeat …"

The first clause — *"(content, type)"* — describes the **target** model, not the
current code. The code is subject-only, and the second clause ("a title re-entering
through a different type is a repeat") is what it actually does. This refactor makes
the comment true; until then the comment contradicts the code. Worth correcting in the
same change.

---

## §2 — The namevar per question type (the Puppet analogy, mapped)

Design decision 20261221 frames each question type as a Puppet-style "resource": a
**type** plus a **namevar** (its subject), with uniqueness on (type, namevar). Mapping
snitchlist's seven types onto what they actually store (`insertQuestion`, game.go:1122,
writes `question_type`, `media_id`, `user_id`, `options`, `answer_ids`):

| Question type | Player-facing prompt | Its namevar / subject | Stored as |
|---|---|---|---|
| `who_watched` | *Who watched [title]?* | the **title** | `media_id` |
| `who_requested` | *Who requested [title]?* | the **title** | `media_id` |
| `who_didnt_watch` | *Who didn't watch [title]?* | the **title** | `media_id` |
| `watch_count` | *How many watched [title]?* | the **title** | `media_id` |
| `which_watched` | *Which of these did [user] watch?* | the **user** | `user_id` |
| `what_requested` | *What else has [user] requested?* | the **user** | `user_id` |
| `head_to_head` | *Which did MORE/FEWER watch, A or B?* | the **pair (A,B)** | options only — **no single subject** |

Registry cross-check (`internal/game/registry.go`): `who_watched`/`who_didnt_watch`/
`who_requested` are `KindUser` (answer is a person, subject is a title); `which_watched`
is `KindMedia` (subject is a person, options are titles); `head_to_head` is `KindMedia`
with `Options:2`; `watch_count` is `KindNumeric`.

### 2.1 The wrinkle the analogy exposes

Today's seen-set tracks **only content (`media_id`)** plus the **options of
`which_watched`/`head_to_head`**. It never tracks `user_id`. So:

- **Content-centric types** (`who_watched`, `who_requested`, `who_didnt_watch`,
  `watch_count`): their namevar (the title) *is* what the seen-set tracks. This is the
  cross-type blocking in §1.3.
- **User-centric types** (`which_watched`, `what_requested`): their namevar (the user)
  is **not** tracked at all. Only `which_watched`'s option-titles are.
- **`head_to_head`:** has **no single namevar** — its identity is the *pair*. This is
  the awkward one (§6, Q1).

So "type + namevar uniqueness" is not one clean key; it requires deciding the namevar
per type, and `head_to_head` needs a deliberate ruling.

---

## §3 — Where the seen-set lives (every touchpoint)

All in `internal/game/game.go` unless noted. These are the exact places a
(type, namevar) refactor must reach.

### 3.1 Per-round exhaustion (the mechanism being re-keyed)

**Go — `seenMediaThisRound` (1548)**, a flat `map[int]bool`. Three consumers:
- `buildHeadToHead` (1681-1682)
- `buildWatchCountFor` (1799-1800)
- `pickCountMedia` (1933-1934) — note: passes `roundID = 0`

**SQL — `roundSeenUnion` (207)** → `roundSubjectExclusionMedia` (216) /
`roundSubjectExclusionWatched` (217), inlined into three candidate-pool queries:
- `eligibleTitles` (409; the shared "title with ≥1 watcher" pool) — used at **417**,
  called by `buildWhoWatched` (790)
- `requestedTitles` (843; the request-grain analogue) — used at **851**
- `buildWhoDidntWatch` — used at **1042**

Plus two more inline per-round seen queries at **953-954** and **978-980** (same
`player_id + round_id` shape) — confirm their role during implementation.

### 3.2 All-time freshness (separate mechanism — scope decision in §6, Q4)

- `presentedSubquery` (251) — `ORDER BY` freshness at **418**, **852**, **1045**
- `presentedMedia` (223) — called at **969** (`buildWhichWatched`) and **1655**
  (`buildWhatRequestedFor`)

### 3.3 One soft cross-player coupling (NOT a disqualify — flagged for completeness)

`buildWhichWatched` (926) picks *which person* to feature with an `ORDER BY` counting
how many `which_watched` questions featured them — and that count has **no `player_id`
filter**, so it pools across players. It is a soft "spread the featuring around"
weighting (order → keep 5 → random), **not** a hard disqualify, and it concerns people,
not content. It does **not** cause cross-player content blocking. Out of scope unless
the owner wants it tightened (§6, Q5).

### 3.4 Player-scoping: already correct (verified 20261221)

Every seen/presented query filters on `player_id` (`seenMediaThisRound`,
`roundSeenUnion` both branches, `presentedMedia` all branches, `presentedSubquery`,
and the head-to-head pair tracking at 1773). The `questions` table carries `player_id`
on every row. **One player's questions never disqualify content for another player.**
No work is needed on the player-scoping axis; this refactor is purely *within* one
player's round.

---

## §4 — The bundled watch-count answer fix (companion)

Full diagnosis, DB evidence, and the two failing tests live in
`20261221-watch-count-answer-mismatch.md`. Summary of what matters here:

### 4.1 The bug

`buildWatchCountFor` (1799) makes **two independent title picks**:
1. `pickCountMedia` (1933) chooses `mid` — the title the prompt will **name**.
2. A weighted answer-bucket draw chooses `titleID` — a *different* title whose watcher
   count becomes the **answer**.

The question's subject is stored as `mid`, but the answer is `counts[titleID]`. So the
prompt names one title and the answer is another's count. Playtest feedback 20261221:
*"Cutting Through Rocks"* (1 watcher) answered **13**; *"The Celebrity Traitors"*
(2 watchers) answered **4**. The count arithmetic (`watcherCounts`, 1589) is correct and
matches Tautulli — only the title it's attached to is wrong.

### 4.2 The fix

Store `titleID` (the title actually counted) as the question's subject instead of
`mainMediaID`/`mid`, so prompt and answer name the same title:

```go
q, err := g.insertQuestion(ctx, playerID, QWatchCount,
    titleID,   // was: mainMediaID
    0, opts, answer, roundID)
```

### 4.3 Why it is not a one-liner (the two failing tests)

- **`TestWatchCountKeepsItsSubject`** (engine_test.go:2075) asserts
  `question.MediaID == mid` — the *old, buggy* premise. It must be rewritten to assert
  the recorded subject is a real titled media whose watcher count equals the answer.
- **`TestCountBonusBucketWeights`** (engine_test.go:1834) deals 300 `watch_count`
  questions into an 8-title world (`seedCountWorld`, 1803). With the subject now a real
  title, each deal marks it "seen," the pool exhausts after 8, and the builder returns
  `ErrNoRounds`. Cure: a **"degrade to repeats"** fallback — when the fresh pool is
  exhausted, re-draw from seen titles rather than dead-ending. This matches the
  standing bias in `20261218-custom-game.md` ("repeats over running out").

A ready regression test (`TestWatchCountAnswerMatchesItsTitle`) is preserved in
**Appendix A** of `20261221-watch-count-answer-mismatch.md`.

---

## §5 — How the two changes interact (why they ship together)

- The watch-count fix **stores a real title as subject**, which marks it "seen." Under
  the *current* cross-type seen-set, that title is then blocked from every other type —
  the exact behavior §1 is removing. Under the *new* (type, namevar) seen-set, it is
  blocked only from *other `watch_count` questions*, which is correct.
- The watch-count fix's **degrade-to-repeats** fallback is still required even after the
  uniqueness change: `TestCountBonusBucketWeights`' 8-title world exhausts
  `watch_count`'s fresh pool after 8 deals regardless of type-keying. So both changes
  are needed and they compose cleanly.
- Net effect of doing them together: one pass over the seen-set logic, one consistent
  uniqueness model, and the watch-count subject/answer mismatch resolved.

---

## §6 — OPEN QUESTIONS (decisions needed)

Each has a recommended resolution. Answer these and implementation can proceed.

### Q1 — `head_to_head`'s namevar (the hard one)
`head_to_head` has no single subject; its identity is the *pair* of titles in its
options. How should it participate in (type, namevar) uniqueness?
- **(a) Recommended:** treat `head_to_head` as having **no single namevar**; it marks
  its two option-titles as seen **for `head_to_head` only**, never bleeding into other
  types. Simple, matches the "different questions" intent.
- (b) Track the unordered pair as the namevar. More faithful to Puppet, but pairs are
  awkward to key and the pair already can't repeat by construction.

### Q2 — The "options" part of the seen-set
Titles shown as *options* (`which_watched`, `head_to_head`) currently count as seen
globally. Under the new model, should an option-title be "seen" **only for its own
type**?
- **Recommended: yes** — for consistency with "different questions are allowable." A
  title shown as a `head_to_head` option should not be burned for `watch_count`.

### Q3 — User-centric types (`which_watched`, `what_requested`)
Their namevar is a **user**, which the seen-set does not track today.
- **Recommended: keep this change content-only.** The complaint is about content
  (The Batman). Extending "seen" to users is a separate, larger behavioral change; defer
  it unless the owner wants it now.

### Q4 — Scope: per-round only, or also all-time freshness?
- **Recommended: per-round exhaustion only.** The all-time freshness mechanism ("never
  show a title again, ever") is a different concern and a bigger behavioral change.
  Leave it subject-only for now; revisit if the owner wants type-awareness there too.

### Q5 — The soft cross-player weighting at game.go:926
In or out of scope?
- **Recommended: out of scope.** It is a soft user-selection weighting, not a
  disqualify, and not about content. Flagged only so it is a conscious exclusion.

### Q6 — Watch-count: minimal (A1) vs cleaner (A2)?
- **A1 (recommended for now):** keep `pickCountMedia`, keep the `mainMediaID` exclusion,
  just store `titleID` as subject. Smallest diff.
- **A2:** stop calling `pickCountMedia` for `watch_count`; let the bucket pick be the
  subject with no exclusion. Cleaner, but a larger change. Recommend A1 now, A2 later.

### Q7 — Watch-count: should a 0-watcher title be nameable?
With subject = `titleID`, a 0-watcher title can be named (*"How many watched X?"* → 0).
The bucket weights include bucket 0, so this appears intended — but the old
`pickCountMedia` gated the *named* title to ≥1 watcher.
- **Recommended: allow it** (the bucket design intends 0-count questions). Confirm.

### Q8 — Land both in one commit or two?
- **Recommended: two commits** on the same branch — (1) watch-count fix + its tests,
  (2) seen-set uniqueness + its tests — so each is independently revertable and
  reviewable, but they ship together in one PR. Confirm.

---

## §7 — Implementation plan (once §6 is answered)

### 7.1 Order of work
1. **Watch-count fix first** (smaller, self-contained, unblocks the failing tests):
   subject → `titleID`; add degrade-to-repeats; rewrite
   `TestWatchCountKeepsItsSubject`; add the Appendix A regression test. `make test` green.
2. **Seen-set uniqueness second** (the larger change):
   - Re-key `seenMediaThisRound` to (type, namevar) per the §6 rulings.
   - Restructure `roundSeenUnion` / the exclusion fragments to be type-aware
     (`NOT EXISTS (... question_type = ? AND media_id = m.id)`), threading the type
     being built into `eligibleTitles` / `requestedTitles` / `buildWhoDidntWatch`.
   - Update the three Go consumers (`buildHeadToHead`, `buildWatchCountFor`,
     `pickCountMedia`) to check the type-keyed set.
   - Apply the §6 rulings for `head_to_head` (Q1), options (Q2), users (Q3), scope (Q4).
   - Correct the misleading comment at game.go:201 (§1.4).
3. Tests for the new uniqueness semantics (cross-type allowance + same-type blocking).

### 7.2 Files to touch
- `internal/game/game.go` — `seenMediaThisRound`, `roundSeenUnion` + exclusion
  fragments, `eligibleTitles`, `requestedTitles`, `buildWhoDidntWatch`,
  `buildHeadToHead`, `buildWatchCountFor`, `pickCountMedia`, the comment at 201.
- `internal/game/engine_test.go` — rewrite `TestWatchCountKeepsItsSubject`; add
  uniqueness tests; keep `TestCountBonusBucketWeights` green via the fallback.
- `internal/game/custom_game_test.go` — add the Appendix A regression test.
- No migration required: the seen-set is computed from `questions` at runtime; there is
  no schema change. (Confirm no index is needed for the new `NOT EXISTS` shape.)

### 7.3 Testing plan
- **TDD per AGENTS.md §4:** write the failing test first for each behavior.
- Cross-type allowance: deal `who_requested` for title T, then assert T is still
  eligible for `watch_count` / `head_to_head` in the same round.
- Same-type blocking: deal two `who_requested` questions; assert the same title is not
  re-dealt as the subject of a second `who_requested` in the round.
- `head_to_head` per the Q1 ruling.
- Watch-count: the Appendix A regression test (answer == watcher count of the named
  title) + `TestCountBonusBucketWeights` staying green.
- Full `make test` (go vet + `go test -race ./...`) **and** `make vuln` before commit.

### 7.4 Risks
- **The seen-set is load-bearing for repeat-avoidance.** Over-loosening it could make a
  round feel repetitive (the same title recurring); under-loosening keeps the blocking.
  The §6 rulings set the balance; the tests pin it.
- **`head_to_head` pair handling** is the most likely source of subtle bugs — Q1 must be
  settled before coding it.
- **In-progress rounds** would be re-evaluated under the new rules (a round already half
  dealt could change behavior mid-play). Low impact at 2-5 player scale, but worth a
  note in the PR.
- **Performance:** the new `NOT EXISTS` shape should be checked against the existing
  indexes on `questions(player_id, round_id)`; likely fine at this scale, but verify.

---

## §8 — Everything an agent needs to pick this up

### 8.1 Key code locations (game.go)
| Symbol | Line | Role |
|---|---|---|
| `countBucketWeights` / `countBucket` | 191 / 194 | watch-count answer buckets |
| `roundSeenUnion` + misleading comment | 201-214 | per-round seen SQL |
| `roundSubjectExclusionMedia/Watched` | 216-217 | seen exclusion fragments |
| `presentedMedia` / `presentedSubquery` | 223 / 251 | all-time freshness |
| `eligibleTitles` | 409 | shared content candidate pool |
| `insertQuestion` | 1122 | writes `question_type, media_id, user_id, options, answer_ids` |
| `buildWhichWatched` | 918 | user-centric; soft cross-player weighting at 926 |
| `requestedTitles` | 843 | request-grain candidate pool |
| `buildHeadToHead` | 1681 | pair question; uses seen at 1682 |
| `buildWhatRequestedFor` | ~1655 | user-centric rare type |
| `buildWatchCountFor` | 1799 | **the watch-count bug** |
| `seenMediaThisRound` | 1548 | per-round seen (Go) |
| `watcherCounts` | 1589 | correct count arithmetic |
| `pickCountMedia` | 1933 | picks the watch-count subject |

### 8.2 Test harness
- Game side: `testDB(t)`, `seedGameWorld(t, db, users, media)`, `newGame(t, db)`,
  `seedCountWorld(t, db)` (8-title world), `StartCustomRound`, `NewQuestion`,
  `SubmitGuess`, `numericIDOffset` (= 1000000).
- The two failing watch-count tests: `TestCountBonusBucketWeights` (engine_test.go:1834),
  `TestWatchCountKeepsItsSubject` (engine_test.go:2075).
- Regression test to add: `TestWatchCountAnswerMatchesItsTitle` (Appendix A of
  `20261221-watch-count-answer-mismatch.md`).

### 8.3 Verification commands
```bash
cd ~/src/snitchlist
make test          # go vet + go test -race ./... — must be green before any commit
make vuln          # govulncheck — must be clean
```

### 8.4 Conventions (AGENTS.md — binding)
- This spec is append-only history; supersede, never rewrite, an old spec.
- **They/them** pronouns everywhere; made-up names in fixtures; no real names/ids/domains.
- TDD mandatory; `make test` + `make vuln` before every commit.
- Migrations additive + numbered (none needed here).
- Branch + PR; **no direct commits to main**; **merges are human-only**; playtest
  locally before pushing; do **not** push/open a PR without the owner's explicit go-ahead.
- Attribute feedback to its source ("playtest feedback 20261221", "design decision
  20261221"), never to a person.

### 8.5 Current repository state (2026-12-21)
- Branch `feat/custom-game`, not pushed. Latest commits: `1bec124` (Custom Game deals
  uniformly — the type-skew fix, deployed) and `984fc14` (the watch-count deep-dive
  spec). `make test` green on `1bec124`.
- The watch-count fix was **drafted then reverted** earlier (it broke the two tests in
  §4.3); the working tree is clean. This spec is the plan to land it correctly, together
  with the uniqueness change.
- VERSION stays `0.19.2` during playtest; the bump to `0.21.0` happens only at the
  owner's release call.

---

## §9 — Decisions recorded (2026-12-21)

The owner answered §6 the same day. Recorded here (append-only; the §6 text above is
preserved as written):

- **Q1 — `head_to_head` namevar:** a **composite namevar = the unordered pair of the two
  content ids.** Order must not matter (A-vs-B ≡ B-vs-A); a different second title is a
  different composite. *This matches machinery that already exists:* `matchupPairKey`
  (game.go:1757) builds the canonical unordered pair key, and `dealtMatchupPairs`
  (game.go:1769) already de-dupes presented pairs (all-time, per player). The per-round
  seen-set refactor should **reuse `matchupPairKey`** rather than invent a new key.
- **User-centric types (`which_watched`, `what_requested`) — composite namevar = the user
  plus the set of correct-answer ids.** A lone user would allow only one question per
  user, so the answer set joins it. Same user + same answer-set = the same question
  (blocked); if even one correct answer differs, it is a different question (allowed).
  Verified shape: `which_watched` deals **up to two** correct answers
  (`answerTitles := pickFrom(fresh, 2, …)`, game.go:1003) plus decoys; `what_requested`
  deals **one** (`[]int{answer}`). Implementation note: the answer is decided *during*
  building, so the seen-check is build-then-test-then-reroll, degrading to repeats if the
  (user, answer-set) space is exhausted — the same "never a dead end" bias.
- **Q4 — all-time freshness: scoped out.** Not touched by this change. If it ever becomes
  a problem, the agreed fallback is a "previous 30 questions" freshness window, not
  type-awareness of the all-time set.
- **Q7 — 0-watcher titles as the named subject: allowed.** The bucket design intends
  0-count questions; the old `pickCountMedia` ≥1-watcher gate does not apply to the
  named subject after the fix.
- **Q8 — commits: two separate commits** (watch-count fix first, then seen-set
  uniqueness), landing together on the branch.
- **Not explicitly answered — proceeding with the §6 recommendation; correct if wrong:**
  Q2 (option-titles are seen only for their own type, i.e. they do not cross-block),
  Q5 (the soft cross-player weighting at game.go:926 stays out of scope), Q6 (watch-count
  uses the minimal A1 patch).

---

## §10 — Implementation log

**Chunk 1 (watch-count fix) — landed as `a98792b`.** The question's subject is now
`titleID` (the title actually counted), so prompt and answer name the same title.
Two deliberate deviations from the §7.2 plan:

- **The "degrade to repeats" fallback was NOT added.** It was drafted to keep
  `TestCountBonusBucketWeights` green, but it broke `TestDedupAndConsecutiveGuard`
  ("content presented twice in one round"): a small world is *supposed* to run dry,
  not re-deal. The no-repeat-in-a-round rule is deliberate design; the "repeats over
  running out" bias applies to Custom Game *type* dealing, not this per-round content
  guard. The degrade was reverted.
- **`TestCountBonusBucketWeights` was isolated instead:** it now deletes each dealt
  question, so its 300 deals measure the bucket draw against a fresh pool rather than
  exhausting the 8-title world. This preserves the test's intent (answer-bucket
  distribution) without weakening the round's dedup.

`TestWatchCountKeepsItsSubject` rewritten to the corrected invariant; adding
`TestWatchCountAnswerMatchesItsTitle` through the Custom-Game deal path.
`make test` + `make vuln` green.

### Design reversal — repeat content rather than run dry (same session)

Playtest direction reversed the no-repeat decision: the engine should **repeat
content rather than run dry**, to keep the game moving. The degrade-to-repeats
fallback is therefore **restored** in `buildWatchCountFor` — when the unseen pool
exhausts, it re-deals seen titles instead of returning `ErrNoRounds`. This
supersedes the earlier "revert the degrade" note above.

`TestDedupAndConsecutiveGuard` (which asserted the round runs dry with no repeat
in a two-title world) was **reshaped** to assert the opposite: the round re-deals
content and never runs dry. `TestCountBonusBucketWeights` keeps its isolation
(each dealt question is deleted so its 300 deals hit a fresh pool) — that
isolation is still correct because it tests bucket *weights*, not the repeat
behaviour. `make test` + `make vuln` green.

**Chunk 2 (seen-set uniqueness, type + namevar) — not started.**
*(Superseded by the entry below, same session.)*

### Chunk 2 (seen-set uniqueness, type + namevar) — stages 1–3 landed (same session)

Landed on `feat/custom-game` as two commits: `3549355` (test robustness) and
`09d4ec1` (chunk 2 stages 1–3 + pinning tests).

**Landed (stages 1–3):**

- **Typed exclusion (stage 1).** The flat `roundSeenUnion` (subject, or an
  option of any title-namespace type, regardless of type) is replaced by
  `roundSubjectExclusionTyped`: a title is excluded only when the SAME
  question type already presented it as its subject in this round.
  `eligibleTitles`, `requestedTitles`, and `buildWhoDidntWatch` take a `qt`
  parameter and bind it as a query argument. A title asked about by one type
  stays eligible for the others (design decision 20261221, §9).
- **Type-scoped seen helpers (stage 2).** `roundSeenSubjectsOf` (per-round,
  per-type subject set) and `dealtMatchupPairsRound` (per-round head_to_head
  pair set) added; `buildWatchCountFor` draws its seen set from
  `roundSeenSubjectsOf(..., QWatchCount)`.
- **head_to_head namevar = unordered pair (stage 3, §9 Q1).** `buildHeadToHead`
  no longer filters candidate titles by the round seen-set; pair identity
  carries the namevar. The per-round pair block first landed as a HARD block,
  then was **refined in the same session** to a preference ladder — fresh
  pair → pair dealt in an earlier match → pair dealt this round — because a
  hard block dead-ends a one-pair world (`ErrNoRounds`), violating the
  owner's final word (repeat rather than run dry). `ErrNoRounds` now only when
  no partner is inside the fairness window at all.

**Test regression diagnosed — not a dealing bug.**
`TestFingerprintShowsAnotherWatchedTitle` failed ~75% after the chunk-2
shift. Instrumented comparison (clean vs chunk 2, identical instrumentation,
fixed seed 42): deal 1 byte-identical in both; deal 2's count-0 tie-break
permutation flips (clean: `who_watched` first; chunk 2: `head_to_head`
first). Dealing is least-used-first with random tie-breaks among equal-count
types (20261214 policy); a 5-question round can legitimately finish without
any given type. `who_watched` itself is unaffected — its builder is untouched
and its pool got larger (type-aware exclusion). **Fix (`3549355`):**
`mustQuestion` restarts the round on `ErrRoundComplete` instead of failing;
least-used-first dealing makes the new round favor the missing type,
converging in a deal or two.

**Pinning tests added** (`custom_game_test.go`, in `09d4ec1`):
`TestTypedSeenExclusion` (same-type subject blocked, cross-type allowed),
`TestRoundSeenSubjectsOfIsTypeScoped`,
`TestHeadToHeadRepeatsRoundPairRatherThanExhaust` (the ladder refinement
above). `make test` + `make vuln` green.

**Chunk 2 remainder (stage 4, next session):** composite namevars for the
user-centric types (`which_watched`, `what_requested` = user + correct-answer
id set, build-then-test-then-reroll per §9); the two inline per-round seen
queries in `buildWhichWatched`; the stale "(content, type)" comment above
`seenMediaThisRound`; the fate of `seenMediaThisRound`/`pickCountMedia`
(`pickCountMedia` passes `roundID = 0`); the Appendix A regression test.
*(Superseded by the stage-4 entry below, same session.)*

### Chunk 2 stage 4 (user-centric namevar + dead-code cleanup) — landed (same session)

Landed on `feat/custom-game` as `df442da`. **Chunk 2 is now complete.**

**Landed:**

- **User-centric composite namevar (§9).** `which_watched` and
  `what_requested` namevar = (user, correct-answer set). New helpers:
  `namevarKey` (user + unordered answer-set) and `dealtNamevarsRound`
  (per-round, per-type namevar set). Both builders are build-then-test-
  then-reroll: reroll to a fresh namevar; when the (user, answer-set) space
  is exhausted, degrade to a repeat (never a dead end — the owner's final
  word, 20261221).
- **buildWhichWatched cleanup.** The flat round-seen filter and the N+1
  per-title options query (both retired flat-union semantics) are removed;
  titles presented by other types stay eligible (cross-type allowance). The
  all-time presented preference is unchanged (§9 Q4). The featured-user pick
  became shuffle-then-iterate, preserving the uniform distribution while
  supporting the reroll.
- **Dead-code cleanup.** `seenMediaThisRound` deleted — its only caller was
  `pickCountMedia`, whose `round_id = 0` seen filter was a provable no-op (no
  question has round_id 0). `pickCountMedia`'s dead filter removed; the stale
  `dealtMatchupPairs` doc reference updated to `dealtMatchupPairsRound`. The
  old "(content, type)" comment went with the deleted function.

**Pinning tests added** (`custom_game_test.go`, in `df442da`):
`TestWhichWatchedNamevarRerollWithinRound` (two single-namevar users → the
round's second deal features the other user),
`TestWhichWatchedNamevarDegradesToRepeat` (one-namevar world → second deal
repeats, not ErrNoRounds), `TestWhatRequestedNamevarRerollWithinRound`
(anchor rerolls to a different answer).

**Appendix A regression test:** already landed with chunk 1
(`TestWatchCountAnswerMatchesItsTitle`); the handoff's "remainder" mention
was stale. Verified green.

`make test` + `make vuln` green.

---

*Prepared 2026-12-21; decisions recorded the same day. Implementation proceeds in two
commits per §7 — watch-count fix first, then seen-set uniqueness.*