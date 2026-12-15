# Question-type consolidation — six types, no vestigial anchors

Date: 20261214
Status: approved in conversation 20261214 (owner: "let's make this refactor happen")
Supersedes: the type list in `20261214-uniform-question-types.md` (that spec's
retirement of nesting stands; its five-flavor rare pool does not).

## Problem statement

After the uniform pivot the game carried nine question types. Three of them
(`bonus_other_watcher`, `bonus_other_title`, `bonus_other_requested`) exist
only because their shapes once lived *inside* a nested bonus: their anchor
person and exclude-the-main-title filters were plumbing for the nesting, not
designed question features. With nesting retired they are indistinguishable in
shape from everyday twins (`who_watched`, `which_watched`, `who_requested`),
they confused the chip tray twice in one playtest conversation, and each one
carried its own builder, availability check, and starvation surface.

## Approach

Keep a type only where the question *shape* differs. Fold the three vestigial
types into their twins; rename the count type to its literal slug; adopt
plain-English player-facing labels. Nine types become six: four on the everyday
rotation, two on the ~1-in-8 rare gate.

| Slug | Chip | Shape | Options | Points | Dealt |
|---|---|---|---|---|---|
| `who_watched` | Watched | who watched this title | players | 100/50 | everyday |
| `who_didnt_watch` | Didn't Watch | who has not watched | players | 100/50 | everyday |
| `which_watched` | Which title? | which title this person watched | titles | 100/50 | everyday |
| `head_to_head` | Matchup | which of two watched more/fewer | 2 players, 1 guess | 50 | everyday |
| `who_requested` | Requested? | who requested this title (main title preferred, else any fresh requested title) | players | 100/50 | rare gate |
| `watch_count` | How many watched? | how many people watched this title | 4 fixed buckets | 25 | rare gate |

Absorbed: `bonus_other_watcher` → `who_watched`, `bonus_other_title` →
`which_watched`, `bonus_other_requested` → `who_requested`.
Renamed: `bonus_count` → `watch_count`.

Label decisions (owner 20261214): "Matchup" takes no question mark — it is a
statement of format, not a question. "Seen"/"Unseen" become "Watched"/
"Didn't Watch". "Which?" becomes "Which title?".

## Files to touch

- `migrations/0024_consolidate_question_types.sql` — UPDATE existing
  `questions.question_type` rows onto the surviving slugs. Recorded points
  stay as recorded; history stays honest. Shipped migrations 0019/0020/0022
  are never edited.
- `internal/game/registry.go` — delete the three absorbed defs and constants;
  `QBonusCount` → `QWatchCount` (`"watch_count"`); `RareTypes()` becomes
  `{who_requested, watch_count}`.
- `internal/game/game.go` — delete `buildBonusOtherWatch`,
  `buildBonusOtherTitleFor`, `buildBonusOtherRequestedFor`, `randomAnchor`,
  `buildRare` (one-case dispatch inlines into `buildQuestion`);
  `buildBonusCountFor` → `buildWatchCount`; `structureAvailable` loses the
  three grain cases and keeps a `watch_count` case; `buildWhoRequested` gains
  the main-title-preferred fallback chain; the correct-artwork reveal rule
  keys on `which_watched` only.
- `internal/content/content.go` — the six labels above; the decoded tip
  rewritten to match.
- `internal/web/static/app.css` — chip classes follow the six slugs.
- `internal/web/game.go` — prompts/switches lose the absorbed cases.
- `internal/privacy/privacy.go`, `internal/achievements/achievements.go` —
  slug lists follow; the "Bonus Bandit" achievement (bonus vocabulary) becomes
  a rare-type-set achievement with plain-English naming.
- Tests across game/web/content/achievements repointed; the rare-gate test
  now pins the two-flavor pool.

## Future point tuning (owner ask 20261214)

Points stay registry data — `questionDefs[slug].BasePoints` is the single
edit point, and `BasePointsFor` is the single read point. This refactor adds a
completeness test: every dealt slug must have a registry entry, so a future
tuning pass (or the future config-file format the uniform spec names) cannot
miss a type. No env knobs for points yet; the registry is the knob until the
config file lands.

## Risks

- History rows changing type label: intended and honest (same question
  shape); recorded points are untouched.
- Rare-pool variety drops from five flavors to two: mitigated by hook-title
  variety deal to deal; accepted by owner.
- `who_requested` fallback chain could re-present a main title: guarded by the
  existing presented-media freshness filter.

## Testing plan

- `make test` (vet + race) and `make vuln` green.
- Rare-gate test: every rare type dealt within 20 rounds.
- Migration rehearsal: copy db + wal + shm, run binary, assert row counts,
  `pragma_foreign_key_check`, and that zero rows carry absorbed slugs.
- Local playtest: six chips visible, no "bonus" or "other" vocabulary
  anywhere in the UI.