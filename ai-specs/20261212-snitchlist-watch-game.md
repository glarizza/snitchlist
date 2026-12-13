# SnitchList: the watch game — question engine replacing challenge modes

**Status:** APPROVED by the owner (2026-12-12) — all §15 defaults accepted.
Owner note for the future: point allocation will need tuning once players
learn how scoring works (gameable); values in §5 stand until then. No code yet.
**Date:** 2026-12-12.
**Supersedes (gameplay only):** design doc §6.6 challenge modes, the M5 mode
UI, and §18.4-B/C's planned surfaces. The design doc's architectural
decisions (D1–D18, privacy spine, sync model) all stand; this spec amends
the **watch-data privacy posture** (§2 below) and **replaces the game**.
**Companion:** `20261212-snitchlist-versioning.md` (this work lands as
v0.2.0).

---

## 1. Problem statement

The app is almost entirely focused on guessing who **requested** content.
The owner, after playtest and reflection: *"That's not nearly as fun as
guessing who WATCHED content."* Request history is a finite, one-dimensional
pool; watch data — which the app already syncs — is far richer, but today it
is used only as filters (`ROUND_FILTER`) and reveal garnish ("watched by
N people").

The pivot the owner asked for, in their words:

- Guess whether users **watched or didn't watch** content — and let the
  *watch data itself* decide which question is interesting for a given
  title/user. "Defining certain question structures and then using the watch
  data to decide exactly what we're asking… Asking the same question over
  and over gets boring, but asking variations seems interesting."
- **Completely replace** the existing game modes (classic sets, daily,
  popular, seasonal). One focused mode; if it's fun, variations aren't
  needed — "the questions themselves might provide the variety."
- **Themes** (Year-in-Review, Movies-only, Reality TV, …) are the *filters*
  on the watch pool — designed for, **not built yet**; they should arrive
  organically "if we correctly define the structure."
- Keep it multiple-choice and points-based: 4–6 options, **2 chances**
  (second at reduced points), hints preserved (the fingerprint hint becomes
  *"this person also watched…"*), and **bonus questions** after every round.
- Trim the code this replaces rather than leaving it vestigial.

## 2. Privacy posture amendment (the big hidden change)

The design doc drew a hard line: *"No per-user watch rows are ever stored"*
(§18.2) — aggregates only. **This spec amends that line, by owner
direction.** A game about who watched what fundamentally requires knowing,
per (user, title), whether they watched.

The owner's retention rule, which governs the new table:

> "Minimize retention of any user data in the event of attackers or a
> compromised container… I don't want attackers to be able to stumble into a
> local db with 'the keys to the kingdom' and have ALL the watch data. But I
> WOULD enjoy user's watch data being gamified."

So the stored fact is the **minimum that answers the game** — nothing more:

```sql
CREATE TABLE user_watched (
  user_id     INTEGER NOT NULL REFERENCES users(id),
  media_id    INTEGER NOT NULL REFERENCES media(id),   -- a movie, or a show
  season      INTEGER,                                  -- NULL = movie
  watched     INTEGER NOT NULL DEFAULT 1,               -- ≥1 episode (shows) / any (movies)
  episodes    INTEGER,                                  -- shows only: distinct episodes watched
  first_watched_at TEXT,
  last_watched_at  TEXT,
  synced_at   TEXT NOT NULL,
  PRIMARY KEY (user_id, media_id, season)
);
```

**What this is NOT:** no watch events, no per-episode rows, no view counts
per user, no history log, no device/timestamp detail beyond first/last.
A stolen DB yields "player42 watched Show X Season 2 (3 episodes)" — game
answers, not a diary. The no-leak test suite gains a case asserting exactly
this grain.

**Controls carry over at parity with requests (owner: "as long as we do the
same for watch data we should be fine"):**

- **Opt out** (D9-style): delete the user's `user_watched` rows **and**
  rounds where they were the answer; they leave decoy/answer pools
  immediately. Re-sync never re-inserts facts for an opted-out user.
- **Hide a title**: hides it for the actor like `hidden_media` does today;
  for watch facts, hiding removes the actor's fact for that title (theirs
  to hide — same ownership rule as request hiding).
- **Export / delete-my-data / audit log**: all extended to cover watch
  facts (export includes the user's `user_watched` rows; delete removes
  them; every action audited as today).
- Users removed from Seerr: their facts follow the existing `deleted`
  purge path (§7.4).

## 3. The game unit: season or movie

Follow the source apps (owner: "let the source apps be our guide… the model
users are already used to in Seerr"). Seerr requests are a **movie** or **a
season of a show** — so the game's atomic title is the same:

- **Movie:** watched / didn't. Atomic.
- **Show → season:** *watched* = **≥1 episode of that season** watched
  (owner's rule). `episodes` counts distinct episodes for reveal flavor
  ("watched 3 of 10 episodes"). The season set for a show comes from Seerr
  metadata (the request model) intersected with Tautulli's hierarchy; a
  season with no requests may still appear as a round title if watch data
  exists for it — the pool is watch-driven now, not request-driven.
- **Episode grain** ("harder difficulty descending into individual
  episodes") is the owner's noted future idea — **out of scope**.

**Early verification gate (first implementation step):** confirm against
the live Tracearr instance how episode→season→show rollup arrives in
`get_history` rows + `get_metadata` (rating-key hierarchy, season numbering).
This is the one place the data model could shift; verify before writing the
rollup code.

## 4. The question engine

One mode. Variety comes from **question structures** selected per round by
what the watch data makes interesting. Each structure = a template + an
eligibility rule over `user_watched` + an answer rule.

| # | Structure | Prompt shape | Triggered when | Answer rule |
|---|---|---|---|---|
| W1 | **Who watched this?** | title card + 4–6 player avatars | title has ≥1 watcher in pool scope | **any listed watcher** scores. 1-watcher = the sharp case; ≥2 listed watchers enables the bonus |
| W2 | **Who DIDN'T watch this?** | title card + 4–6 player avatars | title has many watchers (inversion keeps it fair) | **any listed non-watcher** scores |
| U1 | **Which of these did [player] actually watch?** | player card + 4–6 title posters | a pool user has ≥2 watched titles in scope | **any listed watched title** scores; multi-watchers enable the bonus |
| B1 | **Bonus: Who requested this?** | title card + 4 player avatars | always, after any W1/W2/U1 round | the (earliest) requester; 4 options — deliberately easier; **reduced points** |

**Bonus variants (the owner's "double or nothing"):**

- After W1 with ≥2 live correct answers: *"Double or nothing — who was the
  OTHER person who watched?"* (4 options; correct = another listed watcher
  not already picked).
- After U1 with ≥2 live correct answers: same shape over titles.
- Bonus answers never break or extend the main round's streak; they award
  flat bonus points (value TBD at review — proposed: 25, half the first-try
  base's quarter, see §5).

**Selection is data-driven, not round-robin:** the round generator surveys
the pool (weighted by recency + the player's unseen-first ordering, which
carries over) and picks a structure whose trigger fires, preferring
structures the player hasn't seen recently. Exact weights are tuning knobs
for playtest; the *mechanism* (eligibility rule per structure, least-recent
first) is the contract.

**Guesses:** 2 chances per round (owner; down from 3). Wrong guess rules
that option out and returns the rest — no reveal until correct or exhausted
(mechanics carry over from the multi-guess revision, 2026-12-11 round 3).

**Hints (preserved, owner: "I do like preserving the hints"):**

| Hint | New behavior | Discount |
|---|---|---|
| ✂️ 50/50 | unchanged — keeps ~half the options, answer always kept | `2/N` |
| 🎬 Fingerprint | **"this person also watched…"** — shows another title the answer-set user(s) watched (from `user_watched`); not consumed if none exists | `1/N` |

Stacked discounts still cap at 75%.

## 5. Scoring

Carries the existing machinery (attempt-based points, hint discounts,
first-try streaks) with the owner's edits:

- Base by attempt: **100 (1st) / 50 (2nd)** — owner: "two chances (at
  reduced points)". (Proposed halving; adjust at review.)
- Hint discounts: unchanged formulas, cap 75%.
- **Streak:** +10 per consecutive first-try correct, capped +100 (unchanged);
  retry-correct and wrong rounds break it.
- **Bonus questions:** flat **25** points, no streak interaction, guessable
  once (single shot — it's a bonus, not a second chance).
- Totals still computed from `rounds`, never stored separately (D9 privacy
  deletions keep fixing scores automatically).

## 6. Rounds schema (migration 0013)

The key generalization: the answer is a **set of option ids**, not one user.

```sql
-- rounds rebuilt (SQLite can't alter CHECKs; 0011 precedent):
CREATE TABLE rounds_new (
  id            INTEGER PRIMARY KEY,
  player_id     INTEGER NOT NULL REFERENCES users(id),
  question_type TEXT NOT NULL CHECK (question_type IN ('who_watched','who_didnt_watch','which_watched','bonus_requested')),
  media_id      INTEGER REFERENCES media(id),     -- U1 rounds: NULL (the question is user-centric)
  user_id       INTEGER REFERENCES users(id),     -- U1 rounds: the featured player; else NULL
  options       TEXT NOT NULL,                    -- JSON array of ids: player ids (W1/W2/B1) or media ids (U1)
  answer_ids    TEXT NOT NULL,                    -- JSON array: the ids that score
  bonus_of      INTEGER REFERENCES rounds(id),    -- set on bonus rows linking to the main round
  bonus_kind    TEXT,                             -- 'requested' | 'other_watcher' | 'other_title'
  hint_used     INTEGER NOT NULL DEFAULT 0,
  guesses_used  INTEGER NOT NULL DEFAULT 0,
  guessed_ids   TEXT,                             -- JSON array of ids guessed (rules options out)
  correct       INTEGER,
  points        INTEGER,
  created_at    TEXT NOT NULL,
  answered_at   TEXT
);
```

Old rounds are **dropped, not migrated** — scores recompute from history
nobody has yet under the new model, and the owner is the only player pre-
pivot. (Confirmed default; say the word if you want a scores-preservation
migration instead.)

Also in 0013: `DROP TABLE challenge_sets, challenge_set_items,
challenge_progress, user_watch_stats`. Shipped migrations are never edited;
0013 is additive-and-destructive by design, numbered like the rest.

## 7. Sync changes (`internal/watchsync`)

The history pass already iterates rows carrying the watcher's Plex id and
maps them to Seerr users (`loadPlexToUser`). The change is mostly
*stop discarding*:

1. Episode/season grain per §3 (pending the Tracearr verification gate).
2. Upsert `user_watched` facts (movie: season NULL; show: per season).
   First/last timestamps from the row's `started_at`; episodes = distinct
   episode rating keys per (user, season).
3. Skip opted-out / deleted users at write time (privacy, §2).
4. `watch_stats` aggregates (views, distinct viewers, windows) keep being
   computed — reveals and admin still use them.
5. **Stop writing `user_watch_stats`** (vestigial — written, never read;
   table dropped in 0013).

## 8. Trim list (the vestigial-code audit)

| Removed | What it was |
|---|---|
| `internal/game/sets.go` + `sets_test.go` (959 ln) | challenge-set engine (daily/popular/seasonal) |
| `internal/game/season.go` (101 ln) | seasonal-mode window logic |
| `internal/web/modes.go` (198 ln) + `/mode/{mode}`, `/set/{id}` routes + templates | mode picker + set UI |
| challenge wiring in `cmd/snitchlist/main.go`, `internal/web/auth.go` | `app.Sets`, set routes |
| `ROUND_FILTER` config + plumbing | filtered the *requester* pool; meaningless now |
| `user_watch_stats` writes + table | never read by anything |
| requester-pool eligibility (`eligible_media` as the round source) | replaced by watch-driven pool; the view may survive for admin/bonus display — audit during implementation |

**Kept (valuable core):** scoring/streaks, hint machinery, weighted decoy
selection (Efraimidis–Spirakis — now selecting players *or* titles),
guess-validation + anti-cheat (extended: no `answer_ids` in any fragment),
sessions/CSRF/privacy/audit, Seerr + Tautulli sync, leaderboards (points
stay the currency), request data + reveals (bonus B1 lives on it),
`watch_stats` aggregates.

## 9. Themes: designed for, not built

A theme is a filter on the pool: year window, media type, genre, etc. The
fact table makes these `WHERE` clauses on `user_watched` (`last_watched_at`
window; `media.media_type`; `media.genres`). The round generator takes a
**pool scope** parameter from day one — v1 always passes "all time" — so
Year-in-Review or Movies-only arrive as config/UI later without touching
the engine. The owner's Year-in-Review example (watches within
2026-01-01..2026-12-31) is exactly a scope.

## 10. Files to touch (rough)

| Path | Change |
|---|---|
| `migrations/0013_watch_game.sql` | `user_watched`; rounds rebuild (§6); drops |
| `internal/game/` | question structures, pool scope, answer-set guessing/scoring; sets/season deleted |
| `internal/watchsync/` | season rollup, `user_watched` upserts, opt-out skip, no more `user_watch_stats` |
| `internal/privacy/` | watch-fact coverage: opt-out, hide, export, delete, audit |
| `internal/web/` | round/guess/hint handlers over the new engine; bonus flow; modes routes/templates deleted; settings "my watch data" surface |
| `cmd/snitchlist/main.go` | wiring trim |
| `internal/config/` | `ROUND_FILTER` removed |
| templates | new round/reveal/bonus fragments; mode UI removed |
| tests | engine (structures, eligibility, answer-sets), scoring, privacy no-leak extension, anti-cheat extension |
| `VERSION` | `0.1.0 → 0.2.0` in the landing commit (semver: feature) |
| design doc | §17 progress entry; §18.2 privacy-line amendment cross-ref |

## 11. Decisions captured

- **Complete replacement** of game modes; one watch-driven mode; variety
  from question structures, not mode pickers. *(owner)*
- **Unit = season or movie** (Seerr's model); ≥1 episode = watched season.
  *(owner)*
- **Answer = a set of ids**, not a single user — "any listed watcher" is the
  core generalization.
- **Privacy posture amended**: per-(user, season/movie) facts stored at
  minimum grain; controls at parity with requests; no-leak suite extended.
  *(owner: "as long as we do the same for watch data")*
- **Themes designed-for, not built** — pool scope parameter from day one.
  *(owner)*
- **2 guesses**, hints preserved, fingerprint becomes watch-native, bonus
  questions after every round. *(owner)*
- **No API versioning** — single atomic artifact, no external consumers;
  `question_type` stamped per round row + migration history carry the
  identity that matters. *(owner agreed)*
- **Old rounds dropped, not migrated** (proposed default — flag at review).

## 12. Out of scope

- Episode-grain difficulty mode (owner's noted future idea).
- Themes UI/config (year, type, genre filters).
- Recap (M7 — still unbuilt; its content will need rethinking under the
  watch game, separately).
- API versioning of any kind.
- Leaderboard changes beyond what falls out (points/accuracy recompute
  from the new rounds automatically).

## 13. Risks

- **Tracearr hierarchy/season numbering** — the verification gate (§3)
  exists because this is where the model could shift; do it first, against
  the live instance, before writing rollup code.
- **Pool sparsity** — small community, small watch history: W2 triggers
  need titles with many watchers; if the pool can't feed a structure, the
  generator must degrade gracefully (fewer structures fire), not error.
- **Answer-set scoring drift** — the old scoring code assumes one answer
  user end-to-end (reveal, decoy exclusion, streaks); every touchpoint gets
  the set treatment + a test.
- **Anti-cheat regression** — `answer_ids` is more tempting to leak than a
  single id; the no-answer-in-fragment test must cover every new structure
  and the bonus rows.
- **Privacy deletion completeness** — opt-out/hide/delete must cover
  `user_watched` in every path or the no-leak suite catches it; this is
  the spine, not a detail.
- **Big diff** — this is the largest change since M0; it lands test-first
  behind the existing suite (`make test && make vuln` green at every
  commit), and the trim list is part of the change, not a follow-up.

## 14. Tests / acceptance

1. Tracearr verification: season rollup confirmed against the live
   instance; facts land with correct season grain (fixture-pinned).
2. Engine unit tests per structure: eligibility triggers, answer-set
   scoring (any-listed-correct), 2-guess flow, hint discounts (50/50 +
   watch-native fingerprint), streak rules, bonus flat points.
3. Generator: least-recent structure preference; graceful degradation on
   sparse pools; unseen-first ordering carries over.
4. Privacy: opt-out deletes facts + rounds and blocks re-sync re-insertion;
   hide removes the actor's fact; export includes facts; delete removes
   them; **no-leak suite extended to every new page/fragment**; stolen-DB
   grain test asserts `user_watched` holds no finer data than §2.
5. Anti-cheat: no `answer_ids`/`correct` marker in any round/guess/bonus
   fragment for all four structures.
6. Trim gate: `grep` shows no references to challenge sets, `Sets`,
   `ROUND_FILTER`, `user_watch_stats` in tracked sources; `make test` and
   `make vuln` green.
7. Live: rebuilt + redeployed to localhost:8080; a full playthrough of
   W1 → bonus, U1 → bonus, and the 2-guess exhaustion path, all sane.
8. `VERSION` reads `0.2.0` at the landing commit.

## 15. Open questions — RESOLVED (owner review, 2026-12-12)

All defaults accepted as proposed:

- **Q1 — second-guess points:** 50 (halving the 100 base). APPROVED.
- **Q2 — bonus points:** flat 25, single shot, no streak. APPROVED.
- **Q3 — old rounds:** drop-and-recompute; scores restart at 0.2.0. APPROVED.
- **Q4 — seasons with no requests** may appear as round titles. APPROVED.
- **Q5 — U1 features any pool user with ≥2 watched titles.** APPROVED.
- **Future (owner):** tune point allocation once the mechanics are known
  and gameable; not now.