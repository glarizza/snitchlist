# Uniform question types — retire the nested bonus

Date: 2026-12-14
Status: PROPOSED — awaiting approval
Supersedes: the bonus *delivery mechanism* of the v0.17.x bonus ladder
(`20261214-request-weighting-and-bonus-ladder.md`, decisions B-series) — the
bonus grains themselves survive as ordinary question types.

## Problem statement

Playtest 20261214 (follow-on to the reveal-cues session) kept colliding with
the same concept: **bonus questions are questions**, and treating them as an
inner, nested appendage to a main question buys nothing and costs everything
visible in the UI — a black bonus card inside a green reveal wash, an inner
guess flow with its own endpoint branch and its own result template, a
"Bonus —" prefix and 🎁 vocabulary that splits the player-facing model in two,
and chips that had to know about two worlds.

The owner has been thinking about this for a while and calls it now: every
question type is a question. Delivered as a normal slot in the question
sequence, wearing the same chip, answered through the same flow, revealed
with the same cues, recapped with the same row.

## Current mechanics, precisely

- A round is a bundle of `ROUND_QUESTIONS` questions (env, default 5;
  validation 3..30) followed by the recap. Questions live in `questions`;
  the code's "roundID" in URLs is a question id.
- After a main question resolves, `offerBonus` may attach a nested bonus
  question (`BonusOffer`) to the reveal; the bonus guess posts through the
  same `/guess` endpoint but swaps an inner card; `bonus-result.html` renders
  its verdict. Bonus points default to 25.
- The registry (`internal/game/registry.go`) already models kind, role,
  attempt cap, base points, and hint availability **as data per type**;
  `MaxAttemptsFor` lets the registry override the global guess env. Role is
  currently only consumed by the bonus machinery.
- Option counts: mains take `ROUND_OPTIONS` (env, >=4, default 6); bonus
  grains take the fixed `bonusOptions = 4`.

## Decisions

### U1 — One concept: questions

Every type is dealt as its own question slot in the round sequence. The
nested `BonusOffer` flow, the inner bonus card, `bonus-result.html`, the
"Bonus —" prompt prefix, and the 🎁 marker are removed. The bonus *grains*
(`bonus_other_title`, `bonus_other_requested`, `bonus_other_watcher`,
`bonus_count`) keep their slugs (internal identifiers) and their
player-facing chips ("Other titles?", "Other requests?", "Other watchers?",
"How many?"); nothing player-facing says "bonus" anymore.

### U2 — Dealing

Each question slot draws its type from the watch grains
(`who_watched`, `who_didnt_watch`, `which_watched`), with **rare question types**
(`who_requested` and the four bonus-origin grains) gated to roughly 1 slot in
8 by the existing `requestedMainEvery` probability gate, applied uniformly to
every rare question type instead of specially to requested mains. Round dedup,
freshness, and the pass ordering from v0.17.x carry over unchanged.

### U3 — Option counts: env everywhere except definitional exceptions

Owner ruling 20261214: keep it simple. One env knob for options, one for
guesses, and only two exceptions — types whose option set is definitional
rather than sampled:

- **head_to_head**: 2 options, always. The matchup *is* two titles.
- **bonus_count**: the four count buckets (0 / 1 / 2 / 3+), always. The
  buckets are the numeric design and the answer space, not choices from a
  pool; widening them with an env value would invent bucket boundaries with
  no design behind them.

Every other type — Seen, Unseen, Which?, Requested?, Other titles?, Other
requests?, Other watchers? — takes its option count from `ROUND_OPTIONS`
(env, default 6), degrading to pool size when the pool is thinner than the
knob. Per-type option counts (the earlier draft gave Unseen 8) are deferred:
owner 20261214 — "if we need to break this up in the future we can", with a
config file format named as the future home for such tuning.

### U4 — Guesses: env everywhere except the matchup

- **head_to_head**: 1 attempt, always — with two options a wrong first guess
  *is* the answer, so a retry would pay for nothing. This is the companion
  of its fixed 2 options, not a separate knob.
- Every other type, including the bonus-origin grains and Unseen, takes its
  attempt cap from `GUESSES_PER_ROUND` (env, default 2). The per-type 3-guess
  courtesy for Unseen is deferred with U3's per-type counts; the registry
  field already exists to receive it when a config format does.

### U5 — Scoring is registry data, as it already is

Bonus-origin grains keep their historical 25-point first-try value via
`BasePoints`; mains keep 100/50; matchup keeps 50. The special-case
"bonus default" constant disappears into the table.

### U6 — Hints are per-type data, unchanged

`FiftyHint` / `FPHint` stay in the registry; the hint box renders outside the
answer grid (fixed this round). Numeric and matchup types keep their
unhinted status.

### U7 — Correct-answer artwork, everywhere it is possible

A reveal shows the **correct answer's artwork** whenever the answer set is
exactly one title: `which_watched` (the correct option, which today shows no
art at all because the title is an option, not the question's media),
`bonus_other_title`. Subject grains (`who_watched`, `who_didnt_watch`,
`who_requested`, `bonus_count`) keep showing the subject's artwork as
context. `head_to_head` already shows the correct title. When an answer set
holds more than one title, no single artwork exists and the reveal stays
text-only — art is earned, never faked.

### U8 — Match pacing is the existing knob

"10-question rounds with the recap at that point" is `ROUND_QUESTIONS=10`, an
env value, not a code change; local `.env` gets it for playtest and the ops
stack gets it at the next release call. The recap trigger and its
"this round" wording are unchanged.

### U9 — Schema: one retirement migration

`questions.bonus_of` exists only to nest bonuses under mains. Migration
`0023_retire_bonus_link.sql` drops it (SQLite `ALTER TABLE ... DROP COLUMN`).
Shipped migrations are never edited; this one follows the `-- fk:off`
convention if the drop touches the rebuild path (it should not).

### U10 — Configuration surface, after

| knob | kind | default | meaning |
|---|---|---|---|
| ROUND_OPTIONS | env | 6 | option count for every non-definitional type |
| GUESSES_PER_ROUND | env | 2 | attempt cap for every type but the matchup |
| ROUND_QUESTIONS | env | 5 (set 10 locally) | questions per round before the recap |
| registry BasePoints | code data | per U5 | per-type first-try points |

No new env vars, no per-type option/guess table: two exceptions (matchup,
count buckets) are definitional and live in the registry; everything else
reads the same two knobs. Per-type tuning is named as future work for a
config file format, not built now.

## Files to touch

- `internal/game/registry.go`: `Options` field; role field removed; bonus
  grains move to role-less definitions with their option/attempt/point values.
- `internal/game/game.go`: slot-based dealing replaces `offerBonus` nesting;
  uniform gate forrare question types; `bonusOptions` constant removed; reveal
  artwork rule (U7) in `buildReveal`.
- `internal/game/match.go`: recap trigger unchanged; remove bonus-role
  handling if present.
- `internal/web/templates/reveal.html`: nested bonus card removed.
- `internal/web/templates/bonus-result.html`: deleted (uniform reveal covers
  it); its state-cue test folds into the reveal test.
- `internal/web/game.go`: bonus-guess branch collapses into the normal guess
  path (the endpoint was already generic).
- `migrations/0023_retire_bonus_link.sql`.
- Tests: bonus-flow tests rewritten as dealing/scoring tests; new tests pin
  U3/U4 (matchup 2 options and 1 attempt regardless of env; count buckets
  fixed; every other type follows the two env knobs),
  Rare-gate frequency over many dealt slots, reveal artwork rule, and the
  absence of any "bonus" player-facing string.

## Risks

- **Thin pools.** An 8-option `who_didnt_watch` in a small world degrades to
  pool size; the dealing pool check must treat degradation as normal, not
  starvation (the v0.17.x pass-ordering lesson).
- **Pacing feel.** 1-in-8 Rare gating plus 10-question rounds changes the
  mix players meet in a session; playtest is the judge, and the gate constant
  is one line to tune.
- **Test rewrite volume.** The bonus-flow tests encode the nested model;
  they are replaced, not patched, and that is the bulk of the diff.
- **Ops env drift.** `ROUND_QUESTIONS=10` lands in local `.env` now and in the
  ops stack at the next release call; forgetting it is cosmetic (5-question
  rounds still work).

## Testing plan

- `make test` and `make vuln` green; race detector included.
- Migration 0023 rehearsed on a copy of the live volume (db + `-wal` + `-shm`
  together): column gone, row counts and FK check clean.
- Dealing distribution test: over N dealt slots, Rare-grain share approx
  1-in-8 within tolerance; every type reachable.
- Local playtest on phone and desktop before the PR opens, per the standing
  workflow; the visual fixes from this round ride along in the same PR.

## Version

One minor bump at merge: **v0.19.0** carries the reveal cues, the responsive
layout, the chips, and this pivot together. The release-dispatch button and
its plain-English release description are the next steps after that.