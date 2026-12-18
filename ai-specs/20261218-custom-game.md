# Custom Game — Versus Mode

Date: 2026-12-18
Status: PROPOSED — awaiting owner review
Builds on: the question-type registry and dealing engine (`internal/game/registry.go`,
`game.go`); the uniform-type pivot (`20261214-uniform-question-types.md`) and the
consolidation to seven types (`20261214-question-type-consolidation.md`, extended to
seven by `what_requested`). The registry's "type is data" contract (count/matchup
spec C7) is a premise, not an option — this spec filters the pools it already exposes.

## Problem statement

The regular game deals from a fixed mix: four everyday types on a rotation, three rare
types behind a ~1-in-8 probability gate. That is the right shape for the *regular* game —
a curated path through the whole world, with freshness and achievements rewarding the
journey. But two needs fall outside it:

1. **Players who want a subset.** Someone who only wants matchup questions, or only a
   couple of types, has no way to get it. The mix is not theirs to choose.
2. **Playtest and bug isolation.** When a specific question type misbehaves, the owner
   wants to deal *only* that type to reproduce and verify the fix, instead of wading
   through a mixed round. Today that requires reading code or fiddling with the engine.

The owner's frame, which this spec adopts wholeheartedly: this is **"Story Mode" vs
"Versus Mode."** The regular game is Story — the game guides you down a path. The new
mode is Versus — an ad-hoc "lemme play now" where you pick the card. Both are ways into
the *same data*; the difference is the rules of dealing and what each mode remembers.

The name on the title screen is **Custom Game** (the mode), described to players as
picking your own questions. "Versus" is the design shorthand, not necessarily the UI label.

## Decisions

### CG1 — Two modes, one engine

Custom Game is a second entry point into the existing engine, not a parallel system.
Classic Game is **completely unchanged** — its dealing, its all-time freshness, its
achievements, its scoring. Custom Game filters the type pool and relaxes the freshness
rule; everything downstream (guess flow, reveal, hints, scoring, recap) is the same code
path. The owner's line, recorded as the governing principle: *"two different ways into
the same data."*

### CG2 — Type selection, and the rare gate goes out the window

At setup the player picks **one or more** of the seven question types. Custom Game deals
only from the chosen set.

- Dealing within the chosen set is **uniform**, keeping the existing least-used-first
  ordering and random tie-break for variety (the mix weighting survives; only the pool
  changes).
- The **rare gate (`requestedMainEvery`) does not apply in Custom Game.** The owner's
  ruling: if a player explicitly chose the rare types, they get them; the probability
  gate is a Story-Mode curation device and is meaningless under explicit selection. If a
  player picks only rare types, they receive only rare types.

### CG3 — Questions per round is a per-match knob

Custom Game sets its own round length at setup, within the existing bounds (the
`ROUND_QUESTIONS` validation, 3..30). Default is the env value (5). This is the same
`roundLen` machinery; Custom Game simply supplies the number per match instead of reading
it once from env.

### CG4 — Timeframe is deferred (recorded so it is not re-litigated blind)

The original ask included choosing a **timeframe** ("questions from this calendar year,"
with shortcuts for the current and previous year). The owner pulled it from v1 scope:
*"that introduces a whole other level of complexity for which I don't yet have all the
answers."* The concrete unresolved knot, recorded here so a future spec starts informed:

- A title requested in **December 2025** but watched in **2026** — does a "2026" window
  include it? "Requested OR watched in window" forces a decision on whether a title
  qualifies on *either* event, and whether watch-questions then filter on the *watch* date
  or the *request* date.
- `head_to_head` compares **watcher counts**, which are inherently all-time. Scoping a
  window would arguably create a *new* question ("which did more people watch *this
  year*?"), not filter the existing one.

The data model supports a future timeframe cleanly (`requests.created_at`,
`user_watched.first_watched_at`/`last_watched_at`), so deferring costs nothing and limits
nothing later. **Out of scope for v1.**

### CG5 — Custom Game freshness: a rolling "exact same question" lookback

The owner's #1 aversion is **the exact same question recurring in recent play** — but
"exact same" differs by type, and restricting to one type *should* permit some overlap.
The ruling: Custom Game gets **basic per-type guardrails against the literal repeat, and
nothing more.** It does not care if you have already seen one *factor* of a question.

**No new freshness table.** The `questions` table already records every question dealt, so
the guardrail is a query over recent history, not a new record-keeping system. Each
question's **identity** is derived per type:

| Type | Identity (what makes it "the same question") |
|---|---|
| `who_watched`, `who_didnt_watch`, `who_requested`, `watch_count` | the **title** (`questions.media_id`) |
| `which_watched`, `what_requested` | **(featured/anchor user, answer title)** — `questions.user_id` + the answer id |
| `head_to_head` | the **unordered pair** of the two titles (sorted `options`) |

The matchup row makes the owner's A/B argument precise: **A-vs-B and B-vs-A are the same
matchup** (direction is a per-deal coin flip), but A-B, then A-C, then B-C are three
*different* questions and the guardrail permits all three — it blocks only the literal
pair. That is the intended leniency.

**Window.** The guardrail excludes any identity already present in the player's **most
recent K Custom-Game questions**, where K is a tunable constant, **default 30** (owner:
"30 seems a good starting number, with the ability to tune it"). Scope: per player, across
Custom Games, ordered by deal time, filtered to Custom-Game rounds. K is internal for v1
(the owner floats a future player-facing toggle; not built now).

**Advisory, never a dead end.** If every identity a type could deal is inside the
lookback window, the type yields to the next chosen type via the existing pass-order
machinery; if nothing at all can be dealt, the engine returns its honest
`ErrNoRounds` → recap path. The lookback is a preference, not a hard blacklist.

**Two dedup layers, kept distinct.** The existing **within-match subject dedup**
(`roundSeenUnion`) still applies in Custom Game — a subject title is not re-used as a
*subject* later in the same match. The lookback is the **cross-match** exact-identity
guard. They stack; neither replaces the other.

### CG6 — Classic Game freshness is unchanged

Classic keeps its all-time presented-set freshness exactly as it is (the curated path:
unseen-first, top up with presented only when the world is exhausted). **Two freshness
models, one per mode — a feature, not a wart.** Story Mode guides; Versus Mode lets you
roam with a light touch against literal repeats.

### CG7 — The stats seam: one sentence

> **Achievements are earned in Story Mode; your career is everything you've ever played.**

- **Count both games:** leaderboard points, per-type counts and ratios, career
  asked/correct/missed/first-try, and **career best-streak** (owner confirmed the
  recommendation: a matchup streak is a self-limiting coin flip, and carving out one stat
  costs more than it is worth).
- **Classic only:** **every** achievement check. This is not only variety-purism — it
  closes a real farming hole. Matchup is one-shot and unhinted, so a matchup-only Custom
  Game would *trivially* farm the hint-free-rounds achievement. A single filter
  (`questions → rounds.mode = 'classic'`) across all achievement checks closes that whole
  class.

### CG8 — Schema: one additive migration tags the round and carries its config

The current `rounds` table is `(id, player_id, started_at, ended_at)` — the old `mode`
column died in the 0017 rename. Migration **`0027_custom_game.sql`** adds, in one additive
step:

- `mode TEXT NOT NULL DEFAULT 'classic'` — the **default keeps every existing round
  honest** (history was Classic); Custom Games write `'custom'`.
- `custom_types TEXT` — JSON array of the chosen question-type slugs; NULL for Classic.
- `round_length INTEGER` — the per-match question count (CG3); NULL for Classic (it then
  falls back to the env `ROUND_QUESTIONS`).

The config columns persist on the round so a Custom match **resumes with its own rules**
across sessions — `StartRound` is idempotent and reopens the latest match, which can
outlive a browser session, so the engine reads the chosen types and length from the round,
not from global env. Achievements and the CG5 lookback reach the mode through
`questions.round_id → rounds.mode`. **No new tables.** The migration is additive and
numbered per the repo's rules; shipped migrations are never edited.

### CG9 — Start guard: never a dead start

At setup submission, validate that **at least one chosen type has dealable material**
(reusing the existing `structureAvailable` checks, scoped to the player's world). If none
does, return a friendly message and do not start the match. A Custom Game must never begin
and immediately end with zero questions.

### CG10 — Player-facing surface

- **Title screen:** two labeled entries — **Classic Game** and **Custom Game** — each with
  a short tagline carrying the general idea. Working copy (owner to tune):
  - *Classic Game* — "The guided path. SnitchList picks the questions and walks you
    through your library."
  - *Custom Game* — "Your rules. Pick the question types and the length, and play only
    what you want."
- **Custom setup card:** question-type **selectors** (the seven player-facing labels,
  multi-select; may reuse the existing `chip-<slug>` styling) + a questions-per-round
  control (within CG3 bounds) + a Start button.
- **Mode chip (resolved at review):** just another **visual indicator of what game you're
  in** — a chip at the **top of the screen** reading **"Classic Game"** or **"Custom
  Game."** It appears in **both** modes as a lightweight, persistent reminder of the active
  mode. Nothing more: a simple indicator, not a control. Classic Game's existing
  per-question type chips stand as they are.

## Files to touch

- `migrations/0027_custom_game.sql` — additive `rounds.mode` + `custom_types` +
  `round_length` columns, default `'classic'`/NULL (CG8).
- `internal/game/game.go` — Custom-Game dealing path: deal from the chosen set uniformly
  (no rare gate), apply the CG5 lookback (derive per-type identity from recent Custom
  questions, exclude matches), honor the per-match round length. Classic path untouched.
- `internal/game/registry.go` — expose the chosen-pool dealing helper if the engine needs
  it; the registry itself is unchanged (types remain data).
- `internal/game/match.go` — recap/achievement-facing queries gain the CG7 seam where
  required (career/leaderboard count both; achievements filter to classic).
- `internal/achievements/achievements.go` — every check filters to `rounds.mode = 'classic'` (CG7).
- `internal/config/config.go` + `cmd/snitchlist/main.go` — wire the Custom-Game setup
  (chosen types, round length, lookback constant K) through to the engine.
- `internal/web/game.go`, `internal/web/auth.go` — setup endpoint (validate via CG9, start
  a tagged match), top-of-screen mode chip (CG10), title-screen entries.
- `internal/web/templates/` — title-screen mode entries + taglines; custom setup card;
  top-of-screen mode chip. `internal/web/static/app.css` — mode-chip styling (a small new
  class; the setup card's type selectors may reuse the existing `chip-<slug>` classes).
- Tests across `game`, `web`, `achievements` (below).

## Risks

- **Thin pools under a narrow selection.** A matchup-only or single-rare-type Custom Game
  can run out of fresh identities fast. Mitigations: the lookback is advisory (fall-through
  to pass order, then honest `ErrNoRounds` → recap), and CG9 prevents a dead *start*. The
  owner has explicitly accepted overlap/repeats as the cost of restricting types.
- **Identity derivation from JSON columns.** `options`/`answer_ids` are JSON; computing a
  question's identity means parsing them at deal time. This is contained (load recent
  Custom questions, derive, compare) and pins the *contract* (the identity table above),
  leaving the internal placement to the implementer.
- **Achievement-filter drift.** Every achievement check must carry the classic filter; a
  missed one re-opens a farming hole. Mitigated by a test that asserts no achievement query
  counts Custom-Game questions (below).
- **Stats-seam confusion.** "Career counts both, achievements don't" is one sentence but
  touches several queries. The recap's all-time percentages come from the career aggregate
  (counts both) — consistent, but worth a playtest look so a player is not surprised that
  Custom play moves their all-time ratios.

## Testing plan

- `make test` (vet + race) and `make vuln` green, per the repo's pre-commit rule.
- **Dealing:** Custom Game deals only from the chosen set; every chosen type is reachable;
  the rare gate is provably absent (a rare-only selection deals rare types every slot).
- **Lookback:** over seeded deals, an identity inside the last-K window is not re-dealt
  while one outside it is; the matchup unordered-pair rule holds (A-B blocked, A-C and B-C
  allowed, B-vs-A treated as the same pair as A-B); when all identities are inside the
  window the type falls through rather than dead-ending.
- **Stats seam:** leaderboard, per-type ratios, career totals, and career best-streak count
  Custom-Game questions; **no achievement** counts a Custom-Game question (assert across
  all achievement checks, including the hint-free one that matchup-only would farm).
- **Start guard:** a selection with no dealable material returns the friendly error and
  starts no match.
- **Migration rehearsal:** copy the live db (+ `-wal` + `-shm`), run the binary, assert the
  new columns exist with the right defaults on pre-existing rows (`mode='classic'`,
  `custom_types`/`round_length` NULL), and `pragma_foreign_key_check` is clean — per the
  0018–0026 rehearsal convention.
- **Local playtest** on phone and desktop before the PR opens, per the standing workflow:
  both title entries, the setup card, the chip reminder, and a Custom match played end to
  back into a recap.

## Version

One minor bump at the owner's release call: **v0.21.0** carries Custom Game. The
release-dispatch button and its plain-English release description are the next steps after
that, per the repo's release policy.