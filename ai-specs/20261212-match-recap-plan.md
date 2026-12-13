# Match & Recap — turns, milestones, and fun analytics

Status: **APPROVED by owner 2026-12-12** (feedback: match length 5 — each
question is effectively two with its bonus; recap is the "relief" that keeps
questions from feeling like a slog; no fact-list additions yet — start and
iterate; Postgres offered but declined — SQLite comfortably covers this
volume, revisit only at hundreds of regular players with years of history).
Scope: v0.6.0. Builds on the v0.5.0 question engine.

## Problem statement

Gameplay today is an infinite scroll. A "round" is a single question (plus an
optional bonus); `NewQuestion()` deals forever and there is no session
boundary, no halfway marker, no end state, and no recap. The only progress
artifact is the all-time leaderboard, which says nothing about the current
sitting. Playtest feedback: "I don't feel like I'm reaching the end of a
round where I get a review of my progress."

The owner wants milestones and a sense of completion, plus fun analytics at
the end: what do I always get wrong? who am I most like? what do I get
right? and a rotating "Did you know?" fact computed from the live watch data.

## Approach

### 1. Matches (the turn structure)

- A **match** is a fixed number of main questions per player — default **5**
  (owner decision: a question plus its bonus is effectively two questions, so
  5 rounds ≈ 10 answers; longer feels like slogging). Env `MATCH_QUESTIONS`
  (clamped 3..30). Bonus questions never count toward the limit; they ride
  along with their main round.
- `StartMatch` is called when a player enters Play with no open match.
  `NewQuestion` deals into the open match. When the last main question is
  finalized, the match is marked ended and the next Play visit shows the
  **recap screen** instead of a question. "Play again" starts a fresh match.
- In-match halfway interstitial: **deferred** (owner: with 5 questions the
  recap IS the relief; a halfway marker would add friction). The schema does
  not preclude adding it later.

### 2. Schema (migration `0016_match_recap.sql`)

```sql
CREATE TABLE matches (
  id         INTEGER PRIMARY KEY,
  player_id  INTEGER NOT NULL REFERENCES users(id),
  started_at TEXT NOT NULL,
  ended_at   TEXT
);
CREATE INDEX matches_player ON matches(player_id, started_at);

ALTER TABLE rounds ADD COLUMN match_id INTEGER REFERENCES matches(id);
CREATE INDEX rounds_match ON rounds(match_id);
```

- Pre-existing rounds keep `match_id = NULL` and are excluded from match
  stats; they remain in all-time stats (which filter on `match_id IS NOT NULL`
  only where a match is required — see analytics below).
- Shipped migrations are never edited; this is a new file.

### 3. Recap screen contents

Rendered at `/play` when the player's latest match is ended (new template
`recap.html`; play flow branches to it).

1. **Scorecard** — total points, `X/N` correct, first-try count, best
   first-try streak this match, hints used.
2. **Strength & weakness** — accuracy by question type for this match
   (who_watched / who_didnt_watch / which_watched), with the all-time figure
   beside it when the player has ≥10 all-time main rounds.
3. **"What you always get wrong"** — the question type with the lowest
   all-time accuracy (minimum 10 rounds of that type), stated plainly.
4. **"Who are you most like?"** — compare the player's all-time accuracy
   *vector* (one accuracy value per question type) against every other
   active, opted-in player with ≥10 all-time main rounds; pick the closest
   vector (smallest L1 distance). Output: name + one shared-strength line
   ("You're most like Sam — you both score ~72% on Who-Didn't-Watch").
   Skips the card when no peer qualifies ("No peers yet — play more!").
   Compares accuracy profiles only; never compares watch diaries.
5. **"Did you know?"** — one fact per match, chosen deterministically from
   the match id (so a recap reload shows the same fact). Candidate facts,
   all computed from existing tables:
   - Most-watched title in the house (most distinct viewers):
     "X has 5 viewers — the most anyone has."
   - #1 watcher by distinct titles watched: "Robin has watched 142 titles."
   - Night-owl share: "% of all viewing sessions that started after
     midnight" (from `user_watched.first_watched_at` hour component).
   - Average viewers per watched title ("the average title has 1.8 viewers").
   - Most-requested title (most non-declined requests).
   (Revised from the draft: per-day binge runs and median request→watch gaps
   are not computable at the stored grain — `user_watched` keeps first/last
   watch per (user, title), not per-day events. Swapped for facts the data
   supports honestly; owner approved starting with the available list.)
   Privacy rules for any fact that names a user: the user must be active,
   not opted out, not deleted (same filter as the leaderboard). Facts are
   celebratory or collective; nothing negatively singles out a player.

### 4. Analytics definitions (shared helpers in `internal/game`)

- Accuracy(type) = correct / finalized-main-rounds of that type.
- "Finalized main round" = `match_id`-tagged (or all-time: any non-bonus)
  round with `answered_at IS NOT NULL`; bonuses excluded everywhere.
- First-try = `attempts = 1 AND correct = 1`.
- Best streak = longest run of consecutive first-try correct answers
  ordered by `created_at` within the match.

## Files to touch

- `migrations/0016_match_recap.sql` — new.
- `internal/game/game.go` — `StartMatch`, match-aware `NewQuestion`,
  `EndMatch`, recap aggregation queries, fact candidates.
- `internal/game/engine_test.go` — match lifecycle + analytics tests.
- `internal/web/` — play handler branch to recap, `recap.html` template,
  web flow test for the end-of-match path.
- `VERSION` — minor bump (0.6.0) in the same commit.

## Risks

- **Analytics queries on the single-connection SQLite store**: recap runs
  several GROUP BYs over `rounds`. Rounds volume is small (hundreds), but
  queries stay indexed (`rounds_match`, existing `rounds_player`).
- **Privacy regression**: any new surface that names users must go through
  the existing opt-out/visibility filters; the recap and facts are new
  surfaces, so they get the same privacy test coverage as the leaderboard.
- **Match state leakage across devices**: matches are per player_id, keyed
  off the logged-in user; no shared-state complexity.
- **Vestigial `mode`/`daily_date` columns** on `rounds` are left alone
  (shipped migrations are immutable; dropping them is a later cleanup, not
  part of this change).

## Testing plan

- Unit: match lifecycle (start → N questions → end → recap; Play again
  resets); bonus rounds don't consume a match slot; all-time analytics
  exclude NULL-match legacy rounds.
- Unit: each analytics helper against a seeded world with known answers
  (accuracy by type, closest-peer vector, first-try/streak, fact candidates
  incl. opt-out exclusion in facts).
- Web: end-of-match renders recap.html; recap respects privacy (opted-out
  peer never named in "most like" or facts).
- `make test` + `make vuln` green; deploy and playtest one full match.

## Open questions for the owner

1. Default match length 10 — right feel, or shorter/longer?
2. Ship the in-match halfway interstitial in v1 or defer to phase 2?
3. Fact list: any additions (e.g. "biggest year-gap between two watches of
   the same title") or trim candidates?