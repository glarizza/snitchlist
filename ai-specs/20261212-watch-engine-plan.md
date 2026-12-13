# Plan 2 of 2 — The watch question engine (gameplay)

**Status:** DRAFT, for owner review. No code yet.
**Spec:** `20261212-snitchlist-watch-game.md` §4–§6 (approved). Builds on
Plan 1 (`20261212-watch-facts-foundation-plan.md`, implemented as v0.2.0).
Ships as **v0.3.0**.

## What ships

The classic "who requested it" round is replaced by the watch question
engine: one mode, four question structures chosen per round by what the
watch data makes interesting, two guesses, watch-native hints, and a bonus
question after every round. The classic game's *data* (requests) survives —
the bonus question lives on it — but its *round flow* is gone.

## Migration `0014_watch_engine.sql` (persistence contract — exact)

`rounds` rebuilt (SQLite can't alter CHECKs; 0011/0013 precedent). Old
rounds are **dropped, not migrated** (approved Q3 — scores restart at 0.3.0):

| Column | Contract |
|---|---|
| `id`, `player_id`, `created_at`, `answered_at` | as today |
| `question_type` | TEXT NOT NULL, CHECK IN `('who_watched','who_didnt_watch','which_watched','bonus_requested','bonus_other_watcher','bonus_other_title')` |
| `media_id` | INTEGER, NULL for `which_watched` (the question is user-centric) |
| `user_id` | INTEGER, NULL except `which_watched` (the featured player) |
| `options` | TEXT NOT NULL — JSON array of ids: **player** ids (who_watched / who_didnt_watch / bonuses) or **media** ids (which_watched) |
| `answer_ids` | TEXT NOT NULL — JSON array; **any listed id scores** |
| `bonus_of` | INTEGER, NULL; FK rounds(id) — set on bonus rows, links to the main round |
| `hint_used`, `hint_fifty`, `hint_fingerprint` | INTEGER NOT NULL DEFAULT 0 |
| `attempts` | INTEGER NOT NULL DEFAULT 0 |
| `wrong_guesses` | TEXT — JSON array of ruled-out ids |
| `guessed_id` | INTEGER NULL — the scoring guess (first correct, or final wrong marker) |
| `correct`, `points` | as today |

Dropped with the old schema: `mode`, `daily_date`, `answer_user_id`,
`guessed_user_id`, `hint_used`-legacy semantics. Indexes rebuilt on
`(player_id, created_at)` and `answer`-side lookup for privacy deletion
(see below). `user_watched`, `watch_stats`, requests, privacy tables
untouched.

**Privacy deletion with answer sets:** opt-out and hide must still delete
affected rounds. The plan's requirement (mechanism is the implementer's):
after opt-out, **no round row whose `answer_ids` or `options` contains the
user's id survives**; the no-leak suite pins it. (SQLite JSON1 is available
in the driver; a denormalized answer column is also acceptable if the
implementer prefers plain SQL.)

## Question structures (the contract)

Pool: all `user_watched` facts of attributable, non-opted-out users joined
to media (themes = future WHERE clauses; v1 passes "all time"). Option
counts: **6** for main questions (`ROUND_OPTIONS`, min 4 — existing env),
**4 fixed** for bonuses.

| Type | Prompt | Options | Answer rule |
|---|---|---|---|
| `who_watched` | "Who watched this?" + title card | 6 players | any id in `answer_ids` (the title's watchers, intersected with options) |
| `who_didnt_watch` | "Who DIDN'T watch this?" | 6 players | any listed non-watcher |
| `which_watched` | "Which of these did [player] watch?" | 6 titles | any listed title the player watched |
| `bonus_requested` | "Bonus: who requested this?" | 4 players | the earliest requester |
| `bonus_other_watcher` | "Double or nothing: the OTHER watcher?" | 4 players | another watcher not already picked |
| `bonus_other_title` | "Double or nothing: another title they watched?" | 4 titles | another watched title |

**Selection:** the generator surveys which structures currently fire (pool
non-empty), prefers the structure the player has seen least recently
(per-player counters over round history), breaks ties randomly, and
degrades gracefully on sparse pools (fewer structures fire → fewer offered;
never an error round). Unseen-first ordering carries over for title-based
questions; a re-served unanswered round is idempotent (existing rule).

**Guesses: 2** per round (`GUESSES_PER_ROUND` default moves 3 → 2; env
still honored, min 1). Wrong guess rules that option out, returns the rest,
no reveal until correct or exhausted (existing mechanics). Guess validation
stays correct-by-construction against stored options.

**Scoring:** base **100 (1st) / 50 (2nd)**; hint discounts `2/N` (50/50)
and `1/N` (fingerprint), stacked, capped 75%; streak +10 per consecutive
first-try correct, capped +100, broken by retry/wrong (existing rules).
**Bonus: flat 25**, single shot, no streak interaction. Bonus rows count
as rounds for totals (points are computed from `rounds`).

**Hints (once each per main round; never on bonuses):**
- ✂️ 50/50 — keeps ~half the options, **at least one correct option always
  kept** (for answer-set questions: keep ≥1 answer id).
- 🎬 Fingerprint — **"this person also watched…"**: for player-answer
  questions, names another title an answer-id user watched (fact lookup,
  not necessarily among options); for `which_watched`, names another title
  the featured player watched. Not consumed if no such fact exists.
  (For `who_didnt_watch` the hint is unavailable — there is no "this
  person" — the button hides; discount rules untouched elsewhere.)

**Bonus flow:** after a main round is revealed (correct or exhausted), if
the data supports a bonus (another watcher exists / another watched title
exists / the title has a requester), the reveal offers it; answering it
posts a bonus round row (`bonus_of` set). One bonus per main round. Skip
silently when no bonus is supportable.

## Surfaces (where it lands)

- `internal/game/` — round creation per structure (replacing the
  requester-pool `NewRound`), answer-set guessing/scoring, hints, bonus
  creation; `sets`-era helpers stay deleted. Public behavior contract is
  the structures table above; internals are the implementer's.
- `internal/web/` — `/round` serves the selected structure; guess/hint
  handlers work over ids (players or titles) uniformly; new reveal/bonus
  fragments; `/round/{id}/about` and the synopsis button stay for
  title-bearing rounds; `who_didnt_watch` reveal keeps the existing
  "watched by N" garnish.
- `internal/web/templates/` — new round/reveal/bonus fragments; the
  classic round/options/reveal/wrongguess/fingerprint templates are
  replaced by structure-aware ones.
- `internal/privacy/` — round deletion via answer-set rule (above);
  export's rounds section updated to the new schema (question_type,
  guessed name, points) — still self-only, still audited.
- `internal/config/` — `GUESSES_PER_ROUND` default 2; `ROUND_OPTIONS`
  unchanged (main questions); no new env vars.
- Leaderboards: unchanged queries (points/correct/rounds), now fed by the
  new rounds. `/healthz`: unchanged.

## Scope fence

No themes UI or filters (pool scope is all-time; the structures read the
fact table so filters stay `WHERE`-clauses away). No episode grain. No
recap. No API versioning. No watch-facts schema changes (Plan 1's tables
are final). The versioning machinery is untouched.

## Done means

A player on localhost:8080 plays watch questions: gets "who watched /
who didn't / which of these", gets 2 chances with reduced second-guess
points, can burn a 50/50 or a "this person also watched…" hint, sees a
reveal, and (when supportable) answers a bonus question — with every
surface honoring opt-out immediately.

## Tests / verification

1. **Structures:** each type's eligibility trigger, option construction
   (6/4, min-4 floor), answer-set rule (any-listed-correct), and
   exhaustion-reveal flow; sparse-pool degradation (no error rounds).
2. **Scoring:** 100/50 base, hint discounts (2/N, 1/N, cap 75%), first-try
   streak +10/cap 100, bonus flat 25 single-shot, totals recompute from
   rounds.
3. **Selection:** least-recent structure preference; idempotent re-serve
   of an unanswered round.
4. **Anti-cheat (extended):** no `answer_ids`/`correct`/points marker in
   any round/guess/reveal/bonus fragment for all six types.
5. **Privacy (extended):** opt-out deletes every round whose answer set or
   options contain the user; opted-out users never appear as options or
   answers afterward; no-leak suite green against the new fragments;
   export reflects new schema.
6. **Guess validation:** crafted ids outside options → 400 (existing test
   pattern, new id space).
7. **Migration:** pre-0014 database migrates; old rounds gone; fresh
   installs unaffected.
8. `make test` (vet + race) and `make vuln` green; grep gate: no tracked
   references to the old round flow (`answer_user_id`, `mode = 'classic'`).
9. **Live:** redeploy via the approved routine; `/healthz` reports 0.3.0;
   a scripted-or-manual playthrough exercises W1 → bonus, 2-guess
   exhaustion, and both hints against the real fact data (828+ facts).
10. `VERSION` → `0.3.0` in the landing commit (semver: feature).

## Risks

- **Answer-set deletion** is the privacy spine — the JSON-containment rule
  must be right in every path (opt-out, hide, delete-my-data); tests pin
  each.
- **Sparse pools:** a young watch history may fire few structures; the
  generator must degrade, and playtesting on real data (Plan 1 facts) will
  show whether W2 (many-watchers inversion) fires at all yet.
- **Template churn:** five fragments replaced at once; the anti-cheat and
  no-leak suites are the safety net — they run per structure.
- **Big diff again:** lands test-first behind the existing suite, same as
  Plan 1.
## Verification log (2026-12-12, implemented — v0.3.0)

- Migration 0014: rounds rebuilt around the question engine; old rounds
  dropped (approved Q3). json_each (built into the driver) powers the
  answer-set privacy deletions.
- Engine: structures W1/W2/U1 + three bonus kinds; answer-set guessing
  ("any listed id scores"); 2 guesses (100/50); discounts 2/N + 1/N capped
  75%; first-try streak +10/cap 100 (bonuses transparent); bonus flat 25
  single-shot.
- **Design correction found during testing:** uncurated random decoys made
  dense pools degenerate (5 of 6 options correct on who_watched). Builders
  now curate: W1 = answer + at most ONE additional watcher + non-watcher
  fillers; W2 = exactly one curated non-watcher answer + viewer fillers.
  Pinned by engine tests.
- Hint semantics: 50/50 keeps ≥1 answer; fingerprint = "they also watched…"
  (answer user's other watched title; unavailable — button hidden — on
  who_didnt_watch); both once per main round, never on bonuses.
- Privacy: opt-out deletes rounds whose answer_ids OR options contain the
  user (test updated: decoy membership now deletes too — new contract);
  hide deletes title rounds incl. U1 option membership; export carries
  question_type + resolved guess names.
- Tests: engine suite (structures, scoring, hints, bonuses, streaks,
  invalid guesses, opted-out exclusion, sparse pools) + web suite
  (fragment contract, anti-cheat on answer markers, guess→reveal→bonus
  flow over HTTP, CSRF, no-leak suite re-green). `make test` (race) and
  `make vuln` green; grep gate clean (no answer_user_id/'classic' refs).
