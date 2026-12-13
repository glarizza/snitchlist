# Freshness & spoiler-free reveals (+ rename Seen/Missed/Which?)

Status: **APPROVED by owner 2026-12-13** (direct instruction after
playtesting: "I'm getting THE SAME QUESTIONS OVER AND OVER AGAIN" and
"let's not give away that other answer"). Shipped as v0.10.0.

## Problem statement

1. **Recycled questions.** After days of playtesting the owner sees the same
   questions repeatedly despite all-time history being available. Root
   causes in the v0.9.0 engine:
   - `eligibleTitles` preferred unseen titles but only tracked MAIN-round
     subjects (`rounds.media_id`) — titles shown as which-watched OPTIONS or
     as bonus answers counted as unseen.
   - `buildWhichWatched` picked answers from the featured user's watched
     titles with no seen-tracking at all: the same two answers recycled.
   - The other-title bonus drew candidates with no seen-tracking.
   - `who_didnt_watch` picked from a ~15-title pool with plain RANDOM.
   - Separately, the other-title bonus's correct answer was
     `candidates[0]` of a media_id-ordered list (fixed in v0.9.0 by
     shuffling) and `titlesWatchedBy` lacked DISTINCT (also fixed in v0.9.0).
2. **Reveals spoiled future rounds.** A correct which-watched guess with two
   correct options named BOTH on the reveal — handing the player the second
   answer for free, to be re-discovered (or spoiled) later.
3. **Naming.** Display names finalized as **Seen / Missed / Which?**
   (owner, 2026-12-13, after further playtest reflection); the analysis
   spec's naming table and this batch's code/tests/templates all carry the
   final names. Git history is left intact.

## Approach

### Freshness: one presented-set, every queue respects it

- `presentedMedia(playerID)` = media ids the player has seen in ANY question:
  subjects (`rounds.media_id`) plus option/answer ids of title questions
  (`which_watched`, `bonus_other_title`).
- Queues, in preference order (fresh first, presented only to top up):
  - `eligibleTitles` (who-watched / who-didn't pool): unseen-first.
  - `buildWhoDidntWatch`: unseen-first (its pool is tiny).
  - `buildWhichWatched` answers: unseen watched titles first; decoys:
    `unwatchedTitlesBy` prefers unseen.
  - Other-title bonus: candidates = the anchor's NEVER-shown watched titles;
    when none remain, **no bonus** rather than a recycled one.
- Cost: presented-set queries run per deal; round volume is small and the
  store is a single connection, so everything stays sequential.

### Spoiler-free reveals

- Correct guess: the reveal names ONLY the option the player picked
  (other correct options stay undiscovered for future rounds).
- Wrong guess: unchanged — the full answer set is revealed (you failed;
  here's the answer), and presented-tracking keeps those titles from being
  re-presented anyway.

### Rename

- `content.TypeName`: who_watched → "Seen", who_didnt_watch → "Missed",
  which_watched → "Which?". Chips tip text updated; the analysis spec's
  naming table and decision paragraph updated to match.

## Files to touch

- `internal/game/game.go` — presentedMedia, queue preferences, reveal rule.
- `internal/content/content.go` — display names + tip text.
- `ai-specs/20261213-analysis-and-achievements-plan.md` — rename sweep.
- Tests: freshness (presented set, pool head, bonus fresh/exhausted,
  which-watched unseen-pair over 10 draws), spoiler reveal (correct names
  only the pick; wrong names the full set), name assertions updated.

## Risks

- **Exhaustion feels empty?** When everything is shown, bonuses stop and
  pools fall back to presented titles — the game stays playable, just
  repeats only after full coverage. Owner asked for exactly this trade.
- **Presented-set growth**: grows with every round; queries stay indexed
  enough at current volume. If it ever hurts, snapshot per match.
- **Spoiler rule changes feedback**: players no longer learn the second
  correct answer on a correct guess. Owner explicitly chose this.

## Testing plan

- Unit: presented-set contents; pool head unseen; bonus answers never shown
  titles, nil after exhaustion; which-watched answers = unseen pair over 10
  deterministic draws; correct reveal single-name, wrong reveal full set.
- `make test` + `make vuln` green; deploy + playtest for freshness feel.