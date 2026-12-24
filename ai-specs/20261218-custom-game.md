# Custom Game — Versus Mode

Date: 2026-12-18
Status: APPROVED by owner 20261218; freshness approach revised to the pragmatic option B
during implementation planning (see the CG5/CG6 revisions) — existing presented-set plus
two targeted gap closures, repeats preferred over exhaustion.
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

### CG5 — Custom Game freshness: existing presented-set + two targeted gap closures

The owner's #1 aversion is **the exact same question recurring in recent play** — but
"exact same" differs by type, and restricting to one type *should* permit some overlap.

**Revision 20261218 (owner: "start small and iterate").** Tracing the engine surfaced a
material fact: the existing freshness (`presentedMedia` / `presentedSubquery`, derived
from ALL of a player's questions) already marks every question's subject — and
`which_watched` options/answers — as "presented," and every builder prefers unseen titles.
So a Custom-Game `who_watched` / `which_watched` / `watch_count` / `who_requested` /
`who_didnt_watch` **already avoids re-dealing a title it just showed**, for free. The
original design — a rolling K=30 exact-identity lookback threaded through all seven
builders — would buy little over that and cost a large, risky refactor of the most-tested
core code, i.e. the "ton of complexity that limits us later on" the owner wants to avoid.

**The chosen approach (B):** keep the existing presented-set freshness for Custom Game and
close only the two gaps where it does not already prevent the literal repeat:

- **`head_to_head`** — its two titles live only in `options` and are never marked
  all-time-presented, so an exact pair (A-vs-B) can recur across matches. Fix: track the
title pairs already dealt in this player's `head_to_head` questions and skip an exact pair
when picking a new one. A-vs-B is blocked; A-vs-C and B-vs-C stay allowed — the owner's
intended leniency (A-vs-B and B-vs-A are the same matchup; the direction is a per-deal
coin flip). Within-match dedup (`roundSeenUnion`) is unchanged.
- **`what_requested`** — its answer titles are absent from the presented-marking type
  list, so an answer can recur. Fix: add `what_requested` to that type list so its answers
  are tracked and preferred-away-from exactly like `which_watched`'s.

**Repeats over running out (owner bias, 20261218).** When fresh material is exhausted both
fixes **degrade to repeats, never to a dead end** — the existing builders already top up
with presented titles, and the matchup pair-picker falls back to an already-dealt pair
rather than yielding the round. Systemic question *exhaustion* is explicitly **deferred**:
"spec out and fix on its own IF/WHEN WE HIT THE PROBLEM."

**Deferred, not rejected:** the tunable rolling K=30 lookback and Classic/Custom
presented-set separation (CG6). Neither blocks the above; both layer on later if playtest
shows the need.

### CG6 — Classic freshness unchanged; Custom shares the presented set (for now)

Classic keeps its all-time presented-set freshness exactly as it is (the curated path:
unseen-first, top up with presented only when the world is exhausted).

**Revision 20261218.** The original design separated the two modes' seen-records ("two
freshness models, one per mode"). Decision B keeps Custom on the **same** presented-set as
Classic, so a title seen in one mode is de-prioritized in the other. The owner was only
half-sold on separation to begin with ("maybe NOT the custom game?"), the practical effect
is mild, and separating now would mean scoping the shared freshness SQL to Classic rounds —
more core-code churn for little gain. **Separation is deferred**, not rejected.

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
not from global env. Achievements reach the mode through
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
  (no rare gate), honor the per-match round length. Classic path untouched. Plus the two
  CG5 gap closures: `head_to_head` exact-pair tracking and `what_requested` added to the
  presented-marking type list.
- `internal/game/registry.go` — expose the chosen-pool dealing helper if the engine needs
  it; the registry itself is unchanged (types remain data).
- `internal/game/match.go` — recap/achievement-facing queries gain the CG7 seam where
  required (career/leaderboard count both; achievements filter to classic).
- `internal/achievements/achievements.go` — every check filters to `rounds.mode = 'classic'` (CG7).
- `internal/config/config.go` + `cmd/snitchlist/main.go` — wire the Custom-Game setup
  (chosen types, round length) through to the engine.
- `internal/web/game.go`, `internal/web/auth.go` — setup endpoint (validate via CG9, start
  a tagged match), top-of-screen mode chip (CG10), title-screen entries.
- `internal/web/templates/` — title-screen mode entries + taglines; custom setup card;
  top-of-screen mode chip. `internal/web/static/app.css` — mode-chip styling (a small new
  class; the setup card's type selectors may reuse the existing `chip-<slug>` classes).
- Tests across `game`, `web`, `achievements` (below).

## Risks

- **Thin pools under a narrow selection.** A matchup-only or single-rare-type Custom Game
  can run out of fresh material fast. Mitigations: freshness tops up with already-presented
  titles rather than dead-ending (owner bias 20261218: **repeats over running out**), and
  CG9 prevents a dead *start*. The owner has explicitly accepted overlap/repeats as the
  cost of restricting types, and deferred systemic exhaustion handling ("IF/WHEN WE HIT
  THE PROBLEM").
- **Pair/identity derivation from JSON columns.** `head_to_head` pairs live in `options`
  (JSON); skipping an exact pair means parsing past `head_to_head` options at deal time.
  Contained (a small query + parse). The `what_requested` fix is a type-list addition to
  the existing presented-marking SQL.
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
- **Repeat guardrails (CG5 option B):** the existing presented-set already prevents a
  subject-title repeat for the everyday types (pinned by a test); a dealt `head_to_head`
  exact pair is not re-dealt while A-C / B-C still are, and B-vs-A counts as the same pair
  as A-B; `what_requested` answers are marked presented and preferred-away-from; and when
  fresh material is exhausted both degrade to repeats rather than dead-ending.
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
## Session status & operational notes (appended 2026-12-19, pre-compaction)

_Recorded so a compacted or fresh session can resume without re-deriving state. The CG1–CG10
decisions above remain the plan of record; this is implementation status + environment facts._

### Custom Game — implemented, committed, verified, NOT pushed
- Branch `feat/custom-game` (from `main`, VERSION 0.19.2). Commits: `dbc815e` spec ·
  `b3722cf` migration 0027 · `78e74c7` custom dealing · `c5f7c73` spec rev B ·
  `dae9a8c` repeat-gap closures · `22330ad` achievements Classic-only ·
  `61dc8ce` web/UI surface (mode entries, setup card, mode chip, CG9 guard, web tests).
- Engine + web/UI complete. `make test` (go vet + full `-race`) green; `make vuln` clean.
- **No push, no PR** — awaiting the owner's local playtest. VERSION → **0.21.0** only at
  the owner's release call.

### Dev-db corruption + recovery (2026-12-18/19)
- Local `data/snitchlist.db` was **corrupt** (`integrity_check`: `btreeInitPage … error 11`)
  and stale at migration **0014**; `SELECT` on `users` failed. Moved aside →
  `data/snitchlist.db.corrupt-20261218` (kept, untouched).
- Fresh `data/snitchlist.db` created + migrated through **0027** (verified: the three new
  `rounds` columns present, `integrity_check: ok`, 0 users).
- `sqlite3 .recover` pulled **13 of 26** users from the corrupt image into `lost_and_found`;
  fields decoded + consistency-checked. Full table + a re-application SQL script saved to
  **`~/ai-markdown/20261218-snitchlist-recovered-user-config.md`** — 11 name overrides,
  **1 opt-out (Mo / `homoagenda`)**, nobody had `hide_from_leaderboards`.
- The Plex sync **never overwrites** `display_name_override`/`opted_out` (the UPDATE path in
  `internal/sync/sync.go` leaves them alone), so once set they persist across every sync.
  Re-apply the recovered overrides **after the first sync** (script lives in the doc above).

### Deployment reality (2026-12-19) — read before rebuilding anything
- **localhost:8080 is a Docker container** (`snitchlist-app-1`, image `snitchlist:local`),
  built **Dec 16** from **`feat/log-persistence` @ 21d965c** (v0.19.2). It is an **old build**
  and still shows the pre-Custom-Game single-"▶ Play" screen.
- That container mounts its **own Docker volume** (`snitchlist_snitchlist-data`) for `/data` —
  **not** the local `data/snitchlist.db`. The corrupt/freshened local db is a *separate* copy
  from what the Docker app reads/writes.
- **Open question for the owner:** which db do their name overrides live in — the Docker volume
  (the likely-active one; healthy for 3 days, so probably safe) or a local run? If Docker, the
  recovery above was against a stale local copy.
- **To playtest Custom Game:** rebuild the Docker image from `feat/custom-game` (replaces the
  log-persistence build; keeps the volume db) **or** run locally from `feat/custom-game`
  (uses the fresh local db; needs a port other than 8080). Owner to choose.

### Harness note
- The owner hit pi **`Error: Provider finish_reason: cancelled`** when messaging — most likely
  the very large session context (~68% of the 400k window) causing a provider cancel/timeout.
  Remedy: a **fresh session**; all work is committed, so nothing is lost.

### Resume checklist
1. Owner confirms which db holds their overrides + which playtest route (rebuild Docker vs run local).
2. After the first Plex sync, apply the recovered-override script (or the owner re-enters; only
   Mo's opt-out survived recovery).
3. Owner playtests; at their release call, bump VERSION → 0.21.0 and push/open the PR if desired.

### CG11 — "Play again" resumes the game type you were playing (added 2026-12-21)

The recap's **Play again** continues the **same game type** as the match that
just finished, rather than always dropping the player back into Classic:
- A finished **Custom** match is followed by another Custom match carrying the
  **same chosen types and round length** (`StartAgainMatch` re-reads the last
  finished round's `mode` / `custom_types` / `round_length`).
- A finished **Classic** match — or a player with no history — starts Classic.

Rationale (owner, 2026-12-21): finishing a Custom matchup game and having
"Play again" open a Classic game broke the flow; the mode you were playing is
the mode you continue. Tracked here so the behaviour is intentional. Pinned by
`TestStartAgainMatchResumesGameType`.

Two dealing bugs surfaced in the first Custom playtest, fixed the same day
(both pinned in `internal/game/custom_game_test.go`):
- **Custom start resumed an open Classic match** — `StartRound`/`StartCustomRound`
  resumed *any* open match, so a stale open Classic round was handed back on a
  Custom start. Resume is now mode-aware (`beginMatch`); a different-mode open
  match is ended so one match stays active.
- **A pending question in an ended match shadowed every deal** — `NewQuestion`'s
  pending re-show was global, so an unanswered question in a superseded match was
  resurfaced instead of dealing into the new match. The re-show now skips
  questions whose match has ended.

### CG12 — The title screen's buttons each choose their mode (added 2026-12-23)
Playtest feedback 20261223: starting **Classic** from the title screen showed
the **Custom Game** chip. The Classic button posted to `/round`, the mid-match
"next question" endpoint, which resumes whatever match is open (an unfinished
Custom match) or, with none open, shows the last match's recap, whose "Play
again" continues Custom per CG11. Only the Custom button chose its mode
explicitly. This is the mirror image of the 2026-12-21 "Custom start resumed
an open Classic match" bug.

Intent: **a mode button on the title screen is an explicit choice.** Classic
now posts to `POST /round/classic`, which calls `StartRound`. That resumes an
open Classic match, ends any open Custom match, or starts a new Classic one,
then deals. `/round` stays the in-match "Next →". CG11 is unchanged: the
recap's "Play again" still continues the mode just played. Pinned by
`TestClassicStartSupersedesOpenCustomMatch`,
`TestClassicStartAfterFinishedCustomDealsClassic`, and
`TestPlayPageClassicButtonStartsClassic` (`internal/web/custom_game_test.go`).
