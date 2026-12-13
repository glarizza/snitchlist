# Plan 1 of 2 — Watch-facts foundation (data layer + trim)

**Spec:** `~/src/snitchlist/ai-specs/20261212-snitchlist-watch-game.md` (owner-approved 2026-12-12; this plan implements §2 privacy amendment, §3 game unit, §7 sync changes, §8 trim list). Plan 2 (the question engine) builds on this.

## Problem

SnitchList syncs who-watched-what from Tautulli and then **throws the per-user information away**, keeping only aggregates. The owner-approved watch game needs one fact the database cannot answer today: *did user X watch season Y of show Z?* Alongside this gap sits ~1,200 lines of challenge-mode machinery (sets, seasons, mode picker) that the approved complete-replacement decision renders vestigial.

## Why now

This is the agreed first half of the two-plan split. The facts must exist **before** the engine can be built on them, and starting the accumulation now gives the engine real history to work with by the time Plan 2 lands. The season-rollup question — the one place the data model could shift — is already de-risked (evidence below), so nothing blocks this work.

## Who cares

The owner is the only user today; this changes what is stored about them and every player (new watch facts, with opt-out/hide/export/delete covering them at parity with requests), and removes the challenge modes from the UI. Players who opted out see their watch facts deleted, same as their request data today.

## Where this sits

Implements the approved watch-game spec; supersedes nothing. Design doc §18.2's "no per-user watch rows" line is amended by spec §2 (owner-approved). Versioning per `20261212-snitchlist-versioning.md`: this change lands as **v0.2.0** (minor bump, feature).

## Decisions already made (from the approved spec — do not re-litigate)

- **Fact grain:** one row per (user, movie-or-season). ≥1 episode watched = watched the season. No events, no per-episode rows, no view counts — the "stolen DB yields game answers, not a diary" rule.
- **Unit:** season or movie (Seerr's model).
- **Privacy parity:** opt-out deletes the user's facts and blocks re-sync re-insertion; hiding a title removes the actor's fact; export/delete/audit cover facts; the no-leak suite extends.
- **Challenge modes are fully replaced** — their code, routes, tables, and `ROUND_FILTER` config go away in this plan.
- **The classic request game keeps running** in this plan; Plan 2 replaces it.
- Point values, bonus mechanics, and engine structures are Plan 2's business.

## Risk gate — RESOLVED (evidence, 2026-12-12)

The spec's one model risk (Tautulli episode→season→show hierarchy) was probed against the live instance: history rows for episodes carry `parent_rating_key` = the season (titles read "Season 6", "Season 7") and `grandparent_rating_key` = the show. Season *numbering* needs a cached lookup (season key → show + season number), following the existing `plex_key_map` cache pattern. No data-model change is outstanding.

## What changes

### 1. Migration `0013_watch_facts.sql` (persistence contract — exact)

New table:

| Column | Type / contract |
|---|---|
| `user_id` | INTEGER NOT NULL, FK users |
| `media_id` | INTEGER NOT NULL, FK media |
| `season` | INTEGER NOT NULL, **0 = movie sentinel** (movies have no season; NULL is unusable in the primary key) |
| `watched` | INTEGER NOT NULL DEFAULT 1 |
| `episodes` | INTEGER, NULL for movies; distinct episodes watched (shows) |
| `first_watched_at` / `last_watched_at` | TEXT, RFC3339 |
| `synced_at` | TEXT NOT NULL |
| PK | `(user_id, media_id, season)` |

Dropped in the same migration: `challenge_sets`, `challenge_set_items`, `challenge_progress`, `user_watch_stats` (written by sync, read by nothing). Shipped migrations are never edited; 0013 is numbered like the rest.

### 2. Watch sync persists facts (`internal/watchsync`)

- Episode rows roll up to (show, season) using the hierarchy above; the season-key→(media, season-number) mapping is cached like `plex_key_map` and refreshed on demand.
- Movie facts keep the existing rollup path (season = 0).
- Facts are upserted idempotently; `first/last_watched_at` come from row timestamps; `episodes` = distinct episode count per (user, show, season).
- **Opted-out and deleted users are never inserted** — checked at write time each sync, not just once.
- Sync remains failure-tolerant: Tautulli unreachable never breaks the app (existing rule).
- Stop writing `user_watch_stats` (table dropped).

### 3. Privacy coverage (`internal/privacy`, `internal/web`)

- **Opt out** deletes the user's `user_watched` rows in the same transaction as today's round deletion, and sync never re-inserts while opted out. **Opt back in** does not restore deleted facts (they re-accumulate from future history, same as today's rounds).
- **Hide a title** removes the acting user's fact for that title (their data to hide), in addition to the existing hide behavior.
- **Export** includes the user's watch facts; **delete-my-data** removes them.
- Every action writes the existing audit log.

### 4. Trim (spec §8, all of it)

Delete: `internal/game/sets.go` + tests, `internal/game/season.go`, `internal/web/modes.go` + the `/mode/{mode}` and `/set/{id}` routes + their templates, `Sets` wiring in `main.go`/`auth.go`, `ROUND_FILTER` config + tests, `user_watch_stats` writes. Audit whether `eligible_media` survives (admin/bonus display may still want it); it stays only if something still reads it.

## Scope fence

No question engine, no rounds schema change, no new gameplay, no themes UI, no API versioning, no point-value work. The classic request game and its rounds table are untouched.

## Done means

The running deployment accumulates watch facts for every active, non-opted-out user while the classic game plays on unchanged — and the challenge modes are gone everywhere.

## Tests / verification

1. **Sync (fixtures):** episode history rolls up to correct (season, episode-count, first/last) facts; movies land season=0; re-sync is idempotent; opted-out/deleted users get zero rows even when their history contains watches.
2. **Privacy:** opt-out deletes facts and survives a re-sync; hide removes the actor's fact; export contains facts; delete removes them; audit rows written for each. No-leak suite extended: no page/fragment for any player contains an opted-out user's facts. **Grain test:** asserts `user_watched` holds no finer data than the contract table (no event/episode-level columns).
3. **Trim gate:** grep shows no tracked references to challenge sets, `Sets`, `ROUND_FILTER`, or `user_watch_stats`; `make test` (vet + race) and `make vuln` green.
4. **Migration:** store tests open a pre-0013 database and migrate cleanly (facts empty, challenge tables gone).
5. **Live:** rebuild + redeploy to localhost:8080 (the owner-approved `make docker-build && docker compose up -d --no-build` routine); `/healthz` reports `snitchlist 0.2.0`; after a sync completes, `user_watched` has rows covering recent viewers; a classic-game playthrough is unaffected.
6. `VERSION` reads `0.2.0` in the landing commit (same-commit rule).

## After it ships

- **Target:** the snitchlist container on localhost:8080 (Komodo-managed, 127.0.0.1-only bind).
- **Deployment evidence:** `/healthz` `"version"` field reports `snitchlist 0.2.0 (…)`; startup log line matches.
- **Outcome evidence:** `SELECT count(*), count(DISTINCT user_id) FROM user_watched` in `/data/snitchlist.db` is non-zero and covers the active users seen in the sync log; challenge-mode URLs (`/mode/*`, `/set/*`) return 404.
- **Conditions:** observed after the first post-deploy sync completes (≤15 min or admin "sync now").
- **Safety:** redeploy uses the approved make+compose routine; no other environment is touched.
## Verification log (2026-12-12, implemented)

- Migration 0013 landed with one correction mid-build: `season_key_map`
  dropped its unused `media_id` FK (the show resolves via the grandparent
  key + `plex_key_map`), and `rounds` had to be rebuilt to shed `set_id` /
  `set_idx` — their FKs to `challenge_sets` break every insert once the
  parent table is dropped.
- Sync tests: season rollup (distinct episode counts, re-watch safe),
  idempotent re-sync (first preserved, last advanced, episodes never
  shrink), opted-out users never written (first sync AND re-sync),
  unparsable season titles skipped (never invented), season metadata
  cached, stale facts pruned each pass, grain-contract test pins the exact
  column set.
- Privacy tests: opt-out deletes facts, hide removes the actor's fact only,
  delete-my-data removes facts, export includes them, opted-out export is
  empty of facts.
- Trim gate: no tracked references to challenge sets, `game.Sets`,
  `ROUND_FILTER`, or `user_watch_stats` (except the historical migration
  files and a test comment). Leaderboard kept — restored `handleLeaderboard`
  into its own file when `modes.go` was deleted.
- `go test -race ./...` and `make vuln` green; VERSION bumped to 0.2.0 in
  the landing commit.
- Live deployment: v0.2.0 running on localhost:8080; `/healthz` reports the
  stamp; **828 facts across 22 users** after the first healthy watch sync.
  Two operational notes from the rollout: (1) the first post-deploy sync ran
  while Tracearr was returning transient 400s for metadata (and a stale
  container instance masked the result); a forced recreate plus a healthy
  sync resolved it — the sync's failure-tolerance (skip, warn, retry next
  tick) behaved as designed. (2) ~475 season/movie metadata lookups
  permanently 400 on the live instance (orphaned/unresolvable rating keys);
  those facts are skipped by design (never invented) — known background
  noise, worth revisiting if fact coverage looks thin. The completion log
  now reports `facts` count for exactly this kind of visibility.
