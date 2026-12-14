# Request-question weighting & bonus-ladder repair

Status: **APPROVED by owner 2026-12-14** ("Yep, looks good at first glance,
let's give it a shot"). Implemented test-first, local-only, ahead of the
single v0.17.0 milestone release. Owner naming decisions folded in the same
approval: the request main chip is **Requested?** (Seerr's word is
"request", not "asked") and the who-didn't-watch chip is **Unseen** (owner:
"Missed" read as "you missed this question", not "you missed this show";
playtest will judge Unseen further).
Owner playtest report (verbatim, condensed): with both sources live the game
"mostly" deals `who_requested` mains, and a `who_requested` main is followed
by a bonus asking the *same* question about the *same* title — "a BIG no-no
because (a) it was literally the other question and (b) the game should know
to ask something else as the bonus." Policy stated: watchlist (Tautulli)
questions outweigh request (Seerr) questions when both are present; requested
questions are bonus-grade for watch mains; requested mains appear "every so
often … IF WE NEED THEM"; config toggles acceptable but the default must lean
into watch data.

## Problem statement

1. **Duplicate bonus on `who_requested` mains.** `offerBonus` switches on the
   main question type: `which_watched` → other-title bonus; `who_watched` →
   "what else has this person watched"; every other type (including
   `who_requested`) falls through to the final `return
   g.buildBonusRequested(ctx, mainRoundID, playerID, mid)` — the same media
   the main question just asked about. The bonus is therefore literally the
   main question again. (For watch mains the requested bonus is honest — the
   reveal names watchers, not the requester — which is why this never surfaced
   before v0.16.0 added request mains.)
2. **No mix weighting.** The rotation (`types` pool + least-used counts +
   shuffle) gives all four main types an equal share, so with both sources
   live `who_requested` takes ~25% of mains. Owner policy wants watch types
   to lead and requested mains to be rare spice.
3. **Dry-pool deals fail instead of falling back.** When the chosen type's
   builder returns `ErrNoRounds` for this player (freshness exhausted, no
   eligible material at this grain), `DealQuestion` errors out and the web
   layer shows the no-material fragment — even when another available type
   still has material. This is also the honest implementation of the
   owner's "if we need them" clause: requested mains should surface when the
   watch pool dries up for a player, not never.

## Approach

### Bonus ladder repair

- **New bonus grain `bonus_other_requested`** ("what else has this person
  requested?"): the request-grain analogue of `bonus_other_watcher` /
  `bonus_other_title`. Candidates: titles the anchor user requested,
  excluding the main's media and already-presented titles (freshness like
  every queue); answer set = the candidate shown among options (mirror of
  `buildBonusOtherTitleFor`). Migration 0020 widens the `question_type`
  CHECK (same `-- fk:off` 12-step rebuild and rehearsal as 0019).
- **Ladder, by main type:**
  - `which_watched`: other-title for the featured anchor (unchanged), then
    **other-requested** for the same anchor, then requested only under the
    existing honesty rule.
  - `who_watched`: other-title for the correct pick (unchanged), then
    **other-requested** for that user, then the existing single-watcher
    requester rule (requester ≠ the lone watcher), else no bonus.
  - `who_didnt_watch`: unchanged ladder, with **other-requested** inserted
    before the final requested rung (anchored on the revealed answer set's
    first user).
  - `who_requested`: **never** the same-title requested bonus. Bonus =
    other-requested anchored on the requester; if they requested nothing
    else, no bonus.
- **Structural duplicate guard**: before any ladder rung returns a bonus,
  reject it when its (question_type, media/anchor grain) would repeat the
  main question's fact. Expressed as: the requested bonus against the main's
  media is forbidden outright (the reveal or the question already showed
  that exact fact), which subsumes the current duplicate.

### Mix weighting

- When watch material exists (Tautulli configured *and* synced facts),
  `who_requested` mains carry a large selection penalty in the least-used
  rotation (constant, commented; ≈1-in-8 deals vs the uniform 1-in-4 today).
  When watch material is absent (Seerr-only install), requested mains are
  normal again — they are the only game in town.
- **Builder-failure fallback**: the deal loop walks the available types in
  rotation order and retries the next type when a builder returns
  `ErrNoRounds`/`ErrTooFewOptions`, instead of propagating the failure.
  This is the "throw in one or two requested if we need them" path: when a
  player's watch pool dries up, a requested main (if any remains available
  and not penalized out) deals instead of the no-material fragment.
- **No new env var** (owner: toggles acceptable, default must lean watch).
  A tuning env is deferred until playtest asks for it; the penalty is a
  commented constant.

## Files to touch

- `migrations/0020_bonus_other_requested.sql` — CHECK widening (rehearsed).
- `internal/game/game.go` — new type constant, `buildBonusOtherRequestedFor`,
  ladder rewrite in `offerBonus`, duplicate guard, weighted rotation +
  builder-failure fallback in `DealQuestion`/`NewQuestion`.
- `internal/game/engine_test.go` — ladder and weighting tests.
- `internal/web/game_test.go` — reveal/bonus flow adjustments if the ladder
  changes existing fixtures' expectations.
- `ai-specs/20261214-source-flexibility-plex-identity-and-backup.md` —
  cross-reference note (the weighting supersedes WS2's uniform pool).

## Risks

- Weighting changes feel: mains become watch-heavy; playtest will judge the
  ~1-in-8 requested share. Tuning knob is a commented constant, so a follow-up
  tweak is one line.
- The fallback loop must not spin: it retries each available type at most
  once per deal (bounded by pool size).
- `bonus_other_requested` adds a chip/display name — content registry gains
  "What else requested?" style display; owner-approved naming per house rule
  (this spec proposes it; owner sign-off with the approval below).
- Migration rehearsal required (CHECK rebuild) before the change ships.

## Testing plan

- Unit: `who_requested` main never receives a same-title requested bonus;
  instead other-requested (or none when the requester requested nothing
  else).
- Unit: watch mains offer other-requested when watcher/title rungs are
  exhausted and the anchor has other requests.
- Unit: with both materials present, over ≥40 deals the requested-main
  share stays well under the watch share; with watch material absent,
  requested mains deal normally.
- Unit: dry watch pool (player has seen all eligible watch titles) with
  request material present deals a requested main via fallback instead of
  ErrNoRounds.
- Migration rehearsal on a byte-copy of the live DB (counts + FK integrity).
- `make test` + `make vuln` green; local deploy and owner playtest before the
  milestone tag.