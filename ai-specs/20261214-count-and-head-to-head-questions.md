# Count & Head-to-Head Questions (v0.18.0 candidate)

Status: **PROPOSED — owner reviewed 2026-12-14 with amendments (weights
inverted toward 3+, matchup one-shot at 50-or-0); amendments folded in,
final go-ahead pending.** Not implemented.

Owner conversation 2026-12-14 (shower idea + follow-up): a "how many people
watched this?" bonus, a softened reveal that no longer gives the count away,
and a head-to-head "which did more people watch?" matchup. This spec records
the decisions, the mechanics, and the architecture change that makes the
main/bonus role of any question type a one-line swap.

---

## Problem statement

Three gaps, all surfaced by playtest and owner observation:

1. **The count fact is orphaned.** Main reveals already print "Watched by N
   person(s).", so the single most numerical fact in the world is given away
   for free and never asked. A "how many watched this?" question has nowhere
   to live without stealing a revealed fact.
2. **Answer distribution would be inherited, not designed.** 48% of synced
   titles have zero Plex watchers (recon, 2026-12-14: 341 of 716 titles at 0,
   231 at 1, 144 at 2+). A count bonus that samples titles uniformly would
   answer "0" roughly half the time — owner: "if that's the answer 80% of the
   time then it's just 'oh, here's another one'". Variety in the ANSWER is a
   design goal, not an emergent property.
3. **Every question type demands social knowledge.** "Who watched?" and "who
   didn't watch?" require knowing the housemates; some players on this server
   do not know each other and find the game harder because of it. A question
   answered purely from content familiarity (more vs. less watched) is more
   inclusive and adds structural variety to a round.

Constraints discovered during recon (2026-12-14), recorded here so they are
not re-litigated:

- **Maintainerr does not delete Seerr requests.** Verified against three
  never-watched seasons the cleanup bot removed from the Plex library: the Seerr
  request rows survive (per-id 200, status 5) with the media object attached;
  only the library files go. SnitchList keeps media rows, request rows and
  Tautulli-derived watch facts (history outlives library deletion). Deleted-
  but-requested content therefore remains fully askable — and is prime
  material for 0-count tricks.
- Seerr's request LIST endpoint returns `"Media": null` for deleted media
  (payload under lowercase `media`, title omitted). SnitchList's Go client
  decodes case-insensitively and is unaffected; naive consumers are not. Any
  future tooling must not conclude "Seerr forgot" from a null `Media`.
- Deleted media may lack a title in list payloads; a count question must only
  fire on titles whose local row has a title.

## Goals / non-goals

Goals:

- `bonus_count`: "How many people watched <title>?" with a **designed**
  answer distribution.
- Reveal no longer states the watcher count on main questions.
- `head_to_head`: "Which did MORE/FEWER people watch?" between two close
  counts — a one-shot main question worth 50 points or 0.
- A question-type registry so main/bonus roles and point bases are data, not
  code paths.

Non-goals (explicitly deferred to a future spec, per owner):

- Turning `who_watched` / `who_didnt_watch` into 4-option bonus questions.
  The registry makes this a role flip; this spec does not perform it.
- Point rebalancing beyond the matchup base.
- Count questions about seasons/episode grain (title/season grain only, as
  everywhere else).

## Decisions

- **C1 — The count bonus draws an answer bucket first, then a title.**
  Weights (tunable constants, owner-tuned after first playtest):
  `{0: 20%, 1: 25%, 2: 25%, 3+: 30%}`. Owner correction 2026-12-14: an
  earlier draft gave 0 the *highest* weight, which would have reproduced the
  fatigue in the opposite direction; zero-watch answers are the spice, so
  they get the lowest weight and 3+ the highest. The bucket target still
  beats the catalog's natural shape (48/32/20) by design; a bucket with no
  eligible title falls back to the nearest populated bucket in weight order,
  then to any title.
- **C2 — The count question never re-asks a revealed fact.** The chosen title
  must not be in the current round's seen-subject set (round dedup) and must
  not be the main question's subject. With C3 (reveal stops printing the
  count) this is belt-and-braces: the fact has exactly one home.
- **C3 — Main reveals drop the "Watched by N person(s)." line entirely.**
  The who-answer stays; the how-many leaves. The recap is unchanged.
- **C4 — Head-to-head is a MAIN question, one-shot, 50 points or 0.**
  Owner reasoning: 50/50 odds against 1-in-N mains, so paying 100 first-try
  would overpay a coin flip. Owner correction 2026-12-14: there is no second
  guess at all — with two options a wrong first guess *is* the answer, so a
  retry would pay for nothing. The type's attempt cap is **1**: correct pays
  **50**, wrong pays **0** and finalizes straight to the reveal. Hints are
  unavailable for the type as well: 50/50 on two options would delete the
  wrong option (the existing ">2 options" rule already hides it), and the
  fingerprint hint needs an anchor person a content-vs-content question
  does not have; both are gated in the registry. It earns the main slot
  because (a) it is inclusive (content familiarity, not social knowledge),
  (b) its 2-option grain is structurally unlike every other main, and (c) it
  gives rounds a non-people question.
- **C5 — Matchup fairness window.** Both titles' watcher counts must differ
  by **1 or 2** (`matchupWindowMin = 1, matchupWindowMax = 2`). Ties are
  excluded (unanswerable); 8-vs-0 style blowouts are excluded (obvious).
  Direction ("more" vs "fewer") is chosen at random per deal for variety;
  the guess space stays two options either way.
- **C6 — Numeric options get their own synthetic id space.** `bonus_count`
  options are integers; option ids are `1000000 + value`, disjoint from
  media/user rowids. Answer id = the correct value's synthetic id. Guess
  validation and scoring are unchanged (ids are ids).
- **C7 — Question roles live in a registry.** Each question type declares
  `{kind, role (main|bonus), prompt, availability, option builder, base
  points}` in one table; `buildMain`/`buildBonus` dispatch through it. Flipping
  a type's role (or its base points) is a data change, which is the clear
  path the owner asked for toward the future "who_watched as a bonus" spec.
- **C8 — Migration 0022 widens the question_type CHECK** for `bonus_count`
  and `head_to_head` in one go (both types ship in this spec's scope; the
  CHECK must list what the schema allows even if deal weighting changes
  later).

## Mechanics

### bonus_count ("How many people watched <title>?")

- Offered as the standard bonus after a correct main guess, when the ladder
  finds a candidate (same offer flow as existing bonus grains).
- Candidate titles: synced media with a non-empty title, not in the round's
  seen set, not the main's subject. Deleted-and-requested content is eligible
  (recon: Seerr requests survive Maintainerr deletion).
- Answer = distinct active users with a `watched = 1` fact for that title
  (the same predicate every watcher question uses).
- Options: four distinct non-negative integers (C6): the correct count plus
  three decoys drawn from `{c±1, c±2, c+3}` clamped at 0, deduped; when the
  correct count is 0, decoys come from `{1, 2, 3}` plus one larger value so
  the trick answer sits among plausible ones.
- Option kind: numeric. Labels render as bare numbers; no names leak, so the
  grain is spoiler-safe by construction.
- Points: standard bonus points.

### Reveal change (C3)

- `reveal.html` and any template path printing "Watched by N person(s)." on a
  main reveal loses that line. Bonus results are unchanged; the matchup
  reveal (below) prints both counts AFTER the question is over, which is
  fine — the fact is spent.

### head_to_head ("Which did MORE/FEWER people watch?")

- Main question type; two media options (its own kind, "matchup").
- Deal: pick title A uniformly from eligible candidates (synced, titled, not
  in the round's seen set), then pick B among candidates whose count differs
  from A's by 1–2 (C5); if none, the type is unavailable for this deal and
  the existing pass-order machinery falls through to other mains.
- One-shot (C4): the attempt cap for this type is 1. A wrong first guess
  finalizes at 0 points and renders the reveal directly — no retry fragment,
  no second guess, no hint buttons (neither hint can work on a two-option
  content-vs-content question).
- Prompt: "Which did MORE people watch?" or "…FEWER…", random per deal.
- Both titles' posters/metadata render as option cards; the guess is one of
  the two.
- Reveal: names the correct title AND prints both counts ("7 vs. 5") so the
  player learns the fact the question was about.
- Availability gate: at least one eligible pair inside the window; computed
  in `structureAvailable` so thin worlds skip the type instead of starving.

### Registry (C7)

- `internal/game/registry.go` (new): `questionDef` table keyed by type name.
  Fields: kind (`players|titles|numeric|matchup`), role (`main|bonus`),
  prompt func, availability func, option-builder func, base points, min/max
  option counts, attempt cap (1 for the one-shot matchup), and hint
  availability (which hints may fire, if any).
- `buildMain`/`buildBonus` and the web view builder consult the registry
  instead of switch literals. Existing types keep their current roles and
  points; only the two new types are added by this spec.
- Deliberate non-change: option sets stay incidental (owner ruling 20261214);
  the registry governs roles and bases, never answer identity.

## Files to touch

- `migrations/0022_count_and_matchup.sql` — CHECK widening (C8); `-- fk:off`
  not needed (plain CHECK rewrite via table rebuild pattern already used by
  0019/0020 — reuse that exact shape).
- `internal/game/registry.go` (new) — the table above.
- `internal/game/game.go` — registry dispatch; `buildBonusCount`;
  `buildHeadToHead`; bucket-first weighted draw (C1); matchup pair picker
  (C5); numeric option id space (C6); constants `countBucketWeights`,
  `matchupWindowMin/Max`, matchup base points.
- `internal/web/game.go` — view kind `matchup`; numeric option labels.
- `internal/web/templates/reveal.html` — drop the count line (C3).
- `internal/web/templates/round-titles.html` or a small `round-matchup.html`
  — two-card matchup rendering (reuse the titles card markup if it suffices).
- `internal/game/engine_test.go`, `internal/web/game_test.go` — tests below.

## Risks

- **Thin pools.** Bucket-first draws and the matchup window both need
  candidates; every picker falls back (bucket → nearest populated; pair →
  skip type) so a thin world degrades to other mains instead of dead-ending
  (the starvation lesson of v0.17.1 pass ordering applies here too).
- **Reveal line removal** is a UX change players have seen; owner-directed
  (C3). Recap keeps all counts so nothing is lost overall.
- **Point perception.** Matchup pays less (C4). If playtest feels it pays too
  little/too much, the base is one constant in the registry — that is the
  point of C7.
- **Numeric id collisions.** `1000000 + value` must stay above every
  possible media/user rowid; the world is hundreds of rows, the offset is
  six digits — safe by construction, pinned by a test.
- **Migration rehearsal** on a copy of the live DB (WAL included) before
  deploy, as with 0018–0021.

## Testing plan

- Unit: bucket-first draw over a seeded world produces a designed
  distribution (N deals; each bucket within tolerance of its weight) and
  never repeats a seen subject.
- Unit: matchup picker never returns a pair outside the window, never ties;
  unavailable world (all counts far apart) skips the type cleanly.
- Unit: numeric option ids never collide with media/user ids; guess
  validation accepts numeric ids and rejects media ids.
- Unit: the one-shot matchup finalizes at 0 points on a wrong first guess
  with no retry fragment; a correct first guess pays 50.
- Unit: the 3+ bucket actually deals at its weight over a seeded world (the
  C1 correction is pinned, not assumed).
- Web: reveal fragment no longer contains "Watched by" on a main reveal;
  bonus_count fragment renders four numeric buttons; matchup fragment renders
  two cards and, after the guess, the "7 vs. 5" style reveal.
- Registry: a test-only role flip (who_watched → bonus with 4 options) deals
  through the normal paths — pins the C7 contract for the future spec.
- `make test` + `make vuln` green before commit; migration rehearsed on a
  live-DB copy.

## Rollout

- Local playtest first, owner-approved rhythm: commit per workstream, single
  version bump when the owner calls the milestone (this spec is a v0.18.0
  candidate; the registry refactor is contained, not a separate release).
- Deploy to the running instance only at the release call, as with v0.17.x.