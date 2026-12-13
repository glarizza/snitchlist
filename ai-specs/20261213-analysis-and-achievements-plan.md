# Analysis & Achievements — recap career, content registry, Hall of Fame

Status: **DRAFT — awaiting owner approval and sequencing before implementation.**
Builds on v0.6.0 (matches + recap). Playtest feedback from three recap
screenshots and the leaderboard, 2026-12-12/13.

## Problem statement

1. **Recap type labels don't read as categories.** "Who-Watched: 1/1 this
   match (100%)" is plain text; the question-type names don't stand out, and
   the hyphenated naming is awkward (owner: "do we want hyphens there? or
   what do you CALL these question types?").
2. **Recaps are independent islands.** Two consecutive recaps look identical;
   nothing shows match number or career context, so multi-match insight is
   lost ("we should be able to display some historical data here").
3. **Content is scattered.** Facts live as inline functions in the engine;
   there's no place to add facts/tips/achievements without touching code
   paths. Owner wants "a file full of these things" — a data structure that
   makes adding content trivial. A hint-usage onboarding fact is the first
   new piece ("directing people to how to use hints and what different hint
   types are out there").
4. **The leaderboard rewards hours, not skill, and has no personality.**
   Points grow with total playtime. Owner envisions a "Hall of achievements"
   with funny unlocked badges — e.g. "the person who always gets reality TV
   correct", "the person that misses all movie questions". (Note: the
   leaderboard already shows accuracy; the complaint is about points and the
   missing personality layer.)

## Approach

### Milestone 1 (v0.7.0): recap polish + content registry + career strip

**Naming & styling.** Display names lose the hyphens and read like the
questions themselves:

| internal slug (unchanged) | display name | chip color |
|---------------------------|--------------|------------|
| who_watched               | Seent        | green      |
| who_didnt_watch           | Missed       | red        |
| which_watched             | Which?       | amber      |

Owner decision 2026-12-13: "Seent" is slang for "I seent it with my own
eyes" (the phrase is self-explanatory; the film source is deliberately NOT
named in shipped content, per owner); "Missed" reads as the clean antonym
pair (saw it / missed it) with the "miss me with that" derivation as
optional flavor. An onboarding tip in the content registry decodes the chips
for new players.

Colors mirror the in-game cues (green ✅ / red 🚫 / amber bonus) so the recap
speaks the game's visual language. Rendered as badge chips (existing `.badge`
styling pattern), e.g. `[Who Watched] 2/2 this match · all-time 92%`.
Internal slugs, DB values, and API shapes never change — display only.

**Content registry (`internal/content`).** One package, two tables:

```go
type Fact struct {
    ID       string
    Category string // "data", "house", "game"
    Compute  func(ctx context.Context, db *sql.DB) (string, bool)
}
type Tip struct {
    ID         string
    MinMatches int // show only after this many matches (onboarding gate)
    Text       string
}
```

- `content.Facts()` returns the data facts (moved out of the engine into the
  registry; the engine calls it). `content.Tips()` returns onboarding tips:
  - hint explanation: "Two hints exist: 50/50 trims half the wrong answers,
    and the fingerprint shows one thing this person also watched — each one
    trims your round's points." (owner's idea; first tip)
  - guess/bonus rules, match length, etc. as written.
- Rotation: early matches (match # ≤ tips' gate) draw from tips; later from
  facts. Deterministic per match id, same as today.
- Adding content = adding one table entry. No new code paths.

**Career strip.** Every recap gains a header line and a career block:

- Header: "Match #N" (N = the player's match ordinal) so recaps stack.
- Career block: matches played, career points, career best streak, and
  career accuracy per type as the same colored chips (aggregated across ALL
  matches — the "at least add up those question type category scores" ask).
- This match's chips sit beside the career chips for comparison.

### Milestone 2 (v0.8.0): achievements — Hall of Fame v1

**Engine.** `internal/achievements`: a table of

```go
type Achievement struct {
    ID          string
    Name        string // display, e.g. "Perfect Match"
    Emoji       string
    Description string
    Check       func(ctx, db, playerID) (unlocked bool, progress string)
}
```

Predicates run over round history (rounds + matches tables; no new tables
needed for v1 — unlocked status is derived, not stored; if query cost ever
matters, add a cached `achievements(player, id)` table then).

**First batch (computable from existing data):**

- Perfect Match — 5/5 first-try in one match.
- Streak Legend — first-try streak of 10.
- TV Tenacious / Movie Maven — ≥90% accuracy on TV / movie questions with
  ≥10 rounds of that type (media_type exists today).
- Purist — 5 matches with zero hints.
- Bonus Bandit — 10 correct bonus rounds.
- Speed Reader — fastest average answer time (answered_at − created_at).
- Night Owl — 10 correct answers on titles first watched after midnight.

**Leaderboard UI.** Each row gains a badge chip column ("🏆×3") and the
accuracy column stays; a details view (or settings card) lists the player's
unlocked achievements with progress for near-misses ("4/5 first-try
matches — one more perfect match to go").

**Deferred (needs data plumbing):** genre-based achievements ("reality TV
expert") require TMDB genre sync — media rows have no genre column today.
Separate spec when genre data lands. Also deferred: storing unlock dates
("unlocked Dec 13") — derived-first keeps v1 simple.

## Files to touch

- M1: `internal/content/` (new), `internal/game/match.go` (facts move to
  registry, career strip data), `internal/web/templates/recap.html`,
  label/color map in web or game display layer, tests.
- M2: `internal/achievements/` (new), `internal/web/leaderboard.go`,
  leaderboard template, tests.
- VERSION: minor bump per milestone, same commit as code.

## Risks

- **Display-name change is user-visible**: old recaps in history? None —
  recaps are rendered fresh, nothing stored. Safe.
- **Achievement query cost**: predicates scan rounds per player per
  achievement on leaderboard render. Volume is small (hundreds of rounds);
  index `rounds_player` exists. Cache later only if it hurts.
- **Tip/fact rotation determinism** must survive the registry move (same
  match-id hashing), tested.
- **Privacy**: career strip and achievements name only the viewer and
  opt-in-active peers (leaderboard already applies hide-from-leaderboards;
  achievements on the leaderboard must respect it; achievements in a
  player's own recap/settings respect their own opt-out like everything
  else).

## Testing plan

- M1: registry rotation deterministic; tips gated by match count; career
  aggregation over seeded multi-match history; chip rendering in recap
  template test.
- M2: each achievement predicate against seeded worlds (unlocked + locked +
  progress strings); leaderboard respects hide-from-leaderboards; opt-out
  users excluded from achievement peers.
- `make test` + `make vuln` green per milestone; deploy + playtest.

## Open questions for the owner

1. ~~Display names~~ **RESOLVED 2026-12-13**: Seent / Missed / Which?
   (owner-approved; tip copy uses the self-explanatory phrase only).
2. Milestone order: v0.7.0 recap-polish then v0.8.0 achievements — or fold
   achievements into one release? **Default: keep the two-release split.**
3. First achievement batch: trim/add from the list above?
   **Default: the batch as listed.**