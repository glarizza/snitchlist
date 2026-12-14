# Source flexibility, Plex-identity-first users, and preference backup/restore

Status: **APPROVED by owner 2026-12-14; shipped as v0.17.0 (2026-12-14).**
The three-minor release plan below was superseded by the owner's single-
milestone rule: everything lands in v0.17.0 at once.
Owner instruction (paraphrased from the conversation, 2026-12-14): the game
should run on Seerr alone (request questions), Tautulli alone (watch
questions), or both; identity should be anchored on Plex ("that's kind of
our primary key"), with admins declared by Plex username instead of Seerr
ID; and preferred display names should survive a database wipe via
backup/restore.

## Problem statement

1. **Seerr is a hard dependency.** `internal/config/config.go` rejects a
   boot without `SEERR_URL`/`SEERR_API_KEY`. Tautulli is optional (watch
   sync disables when half-configured or absent), but the question engine's
   main types — `who_watched`, `who_didnt_watch`, `which_watched` — are all
   watch-based: request-based main questions were dropped when the watch
   engine replaced the original game mode (v0.3.0, "complete replacement"
   decision). So a Tautulli-only install has no way to build users (user
   rows come from Seerr sync) and a Seerr-only install has no main question
   material at all. Neither single-source case works today.
2. **Identity is Seerr-shaped.** `users.id` IS the Seerr user id (sync
   inserts Seerr ids as primary keys; `requests.requested_by` references
   them). Admin declaration uses `ADMIN_SEERR_IDS` (a Seerr-side id) or the
   Seerr admin bit re-synced each pass. The Plex identity — the one thing
   guaranteed present because login runs through Plex — is stored as a
   secondary column (`users.plex_id`) and the Plex *username* is fetched by
   the Seerr client (`PlexUsername` field) but never stored. The owner
   administers by Seerr id today purely because it was the first
   integration; nothing in the game requires it.
3. **Preferred names die with the database.** `display_name_override`
   (what the house calls each player) survives a history reset but not a
   volume wipe / fresh DB / corruption restore. Re-entering every housemate
  's preferred name is manual labor the owner wants a one-click undo for.

## Current state (verified by code reading, 2026-12-14)

- `config`: Seerr pair required (boot error otherwise); Tautulli pair
  optional with half-config warning.
- `internal/seerr/client.go` already decodes `plexId` and `plexUsername`;
  `internal/sync/sync.go` stores `plex_id` only.
- `users` columns today: id, plex_id, display_name, avatar_url, email,
  is_admin, request_count, deleted, access_approved, display_name_override,
  is_game_admin, access_approved_at, hide_from_leaderboards, notice_ack_at,
  opted_out, first/last_login_at. No plex_username, no seerr_id.
- `isAdmin` (web/privacy.go): `ADMIN_SEERR_IDS` env list, else
  `users.is_admin = 1 OR users.is_game_admin = 1`.
- Question types: three watch-based mains plus bonuses
  (`bonus_requested`, `bonus_other_watcher`, `bonus_other_title`);
  `requests` is consulted only for bonuses and "my requests" pages.
- Tautulli client exposes History / MetadataGUIDs / SeasonInfo — **no user
  list endpoint**, so Tautulli-side usernames cannot be backfilled from it;
  Plex login and (optionally) Seerr sync are the only username sources.
- `content.Facts()` (recap tiles) computes over requests AND watch facts;
  achievements derive over rounds + watch/request data.

## Approach — three workstreams, three minors

### WS1 — Plex-identity-first users (v0.16.0)

- **Migration 0018** rebuilds `users`: local `id INTEGER PRIMARY KEY
  AUTOINCREMENT`; new columns `plex_username TEXT`, `seerr_id INTEGER`;
  `UNIQUE INDEX users_plex_id (plex_id)`; existing rows (all Seerr-synced)
  get `seerr_id = old id`; `requests.requested_by` rewritten to the new
  users.id via that map; indexes re-created. Shipped-migration rule holds:
  0018 is new, nothing earlier is edited. Rehearsed on a copy of a live DB
  before shipping (see testing plan).
- **Login-anchored creation**: `/auth/callback` upserts a user row by
  `plex_id` when sync has not seen the account yet (display_name = Plex
  username; override later in Settings). This is what makes Tautulli-only
  installs possible: Plex login alone creates the identity.
- **Sync upserts by plex_id** (not primary key): Seerr users map onto
  existing rows; `seerr_id` filled when absent. Requests insert maps
  Seerr user → users.id through `seerr_id`/`plex_id`.
- **Admin declaration by Plex**: new env `ADMIN_PLEX_USERNAMES` (comma
  list, case-insensitive, matched against stored `plex_username`) and
  `ADMIN_PLEX_IDS` (exact, stable fallback). `isAdmin` checks those first,
  then `is_game_admin`, then the legacy Seerr bit (`is_admin`, only
  meaningful while Seerr is configured). **`ADMIN_SEERR_IDS` is cut** —
  the owner is its only consumer and the house stack's env is updated in
  the same rollout (ops-repo commit alongside the image bump).
- Admin UI and audit rows display/record the Plex username where they
  previously showed a Seerr id.
- `plex_username` is backfilled by Seerr sync (field already fetched), by
  every login (authoritative), and by admin import (WS3).

### WS2 — Source flexibility (v0.17.0)

- **Config**: a boot requires at least one complete source pair (Seerr or
  Tautulli); zero sources is a clear boot error; half-configured pairs keep
  the existing warn-and-disable behavior. Capability flags
  (`hasRequests`, `hasWatch`) flow from config into the engine.
- **Request main question type returns**: `who_requested` ("who asked for
  this title?") gated on request material existing for the candidate title.
  Bonus gating follows sources: `bonus_requested` needs requests; the other
  bonuses need watch facts. (Stretch, deliberately out: a
  which-of-these-did-X-requested type; add after playtest if wanted.)
- **Type pool = material-aware**: at deal time the pool is the intersection
  of registered types and types with non-empty material for this player's
  world; a deal with an empty pool renders a guidance page naming the
  missing source instead of erroring cryptically.
- **Facts, tips, achievements degrade by availability**: `content.Pick`
  skips facts whose compute yields nothing for the configured sources
  (top_watcher without Tautulli, most_requested without Seerr); achievements
  over absent data stay locked rather than mis-reporting.
- Recap, leaderboard, and export are unchanged in shape; they simply see
  empty request or watch slices when a source is absent.

### WS3 — Preference backup & restore (v0.18.0)

- **Export** (`GET /admin/export-preferences`, admin-gated): JSON document
  with per-user `plex_id`, `plex_username`, `display_name_override`,
  `opted_out`, `hide_from_leaderboards`, `is_game_admin`,
  `access_approved`, plus `hidden_media` rows. Deliberately excludes
  gameplay history, watch facts, requests, sessions, and settings
  (`plex_client_id` must stay local to an installation).
- **Import** (`POST /admin/import-preferences`, admin-gated + CSRF):
  upload a JSON document; merge by `plex_id` when present, else by exact
  case-insensitive `plex_username`, else by exact `display_name` base name;
  ambiguous or unknown rows are skipped and reported in the response;
  existing gameplay data is never touched — only preference columns.
- Admin page gains "Download preferences" and "Restore preferences"
  controls; every import writes an audit row (`import_preferences`, target
  = actor, detail = counts applied/skipped).
- README privacy note: the export contains player identifiers and is
  house-internal data; treat the file like a password.

## Files to touch

- WS1: `migrations/0018_plex_identity.sql`; `internal/store` (nothing —
  migrations are embedded); `internal/sync/sync.go`; `internal/web/auth.go`
  (login-anchored upsert); `internal/web/privacy.go` (`isAdmin`);
  `internal/config/config.go` (new env); `internal/web/admin.go` +
  templates (display/audit wording); `.env.example`; house ops env.
- WS2: `internal/config/config.go` (source requirement); `internal/game/
  game.go` (type pool, `who_requested`, bonus gating); `internal/content/
  content.go` (availability-filtered picks); `internal/web/game.go`
  (guidance page); templates.
- WS3: `internal/web/admin.go` (export/import handlers); `internal/privacy/
  privacy.go` (export/import service functions + audit); templates; README.
- Tests alongside each; `VERSION` minor bump in each workstream's commit.

## Risks

- **The users-table rebuild is the sharpest edge**: a bad 0018 loses or
  mis-links identities. Mitigation: rehearsal on a byte-copy of a live DB
  (row counts, FK integrity check, requested_by spot checks) before the
  migration ships, plus a restore-from-export test after it.
- **Admin lockout mid-cutover** if the env change and binary deploy land in
  the wrong order: deploy order is binary-first, then env; documented
  escape hatch is a direct `UPDATE users SET is_game_admin=1` inside the
  container's volume (documented in the spec, not the UI).
- Question mix changes when both sources are present (request questions
  enter the pool): playtest tuning risk, mitigated by the material-aware
  pool keeping bonus/main ratios sane; freshness rules apply to the new
  type like any other.
- The preference export is personal data: admin-gated, download-only, and
  called out in the README; it never leaves the operator's machine unless
  they move the file.
- Tautulli-only installs have no request data: any surface that assumes
  requests (my-requests page, request bonuses, most_requested fact) must
  render empty-state rather than crash — covered by the pool/availability
  filtering and pinned by tests.

## Testing plan

- Migration rehearsal script (documented in this spec): copy a live
  `snitchlist.db`, run 0018, assert row counts, FK integrity, and that
  `requests.requested_by` still resolves for every row.
- WS1 tests: login creates a user when unknown; sync upserts by plex_id
  without duplicating; admin env matches case-insensitively by username and
  by id; `ADMIN_SEERR_IDS` no longer grants; audit/admin UI show plex
  username.
- WS2 tests: boot error with zero sources; Seerr-only boot deals
  request-type questions only; Tautulli-only boot deals watch-type only and
  creates users at login; empty-pool guidance page; facts skip unavailable
  computes.
- WS3 tests: export shape excludes gameplay; import merges by plex_id /
  username / name with ambiguity skip; non-admin and CSRF-failing imports
  rejected; audit row written; restored overrides survive a subsequent
  history reset.
- `make test` + `make vuln` green per workstream; local instance verified
  first (both source configurations booted with fixture stacks, then the
  real local stack), then release + house flip per minor.

## Open decisions (recommendations included)

- **D-a**: cut `ADMIN_SEERR_IDS` outright (recommended, per the
  "don't be tied to Seerr" instruction and the owner being its only
  consumer) vs. keep one release as a warned alias.
- **D-b**: revive only `who_requested` as the request main type
  (recommended) vs. also add a which-requested variant now.
- **D-c**: rebuild `users` with a local primary key (recommended) vs. keep
  Seerr ids as primary keys and bolt plex columns on (rejected: leaves the
  Seerr coupling the owner asked to remove).
- **D-d**: import fallback matching: plex_id → username → display name,
  skipping ambiguous (recommended) vs. plex_id-only strictness.

## Release plan

Three commits, three minors, in order: v0.16.0 (WS1), v0.17.0 (WS2),
v0.18.0 (WS3). Each passes the full gate and deploys local-first; the house
instance flips once per minor with the ops-repo env change bundled into
WS1's rollout.
## Approved decisions (owner, 2026-12-14)

- **D-a**: `ADMIN_SEERR_IDS` cut outright. Admin declaration moves to
  `ADMIN_PLEX_USERNAMES` / `ADMIN_PLEX_IDS`.
- **D-b**: Seerr-only operation keeps request-based main questions
  (`who_requested`) with a deliberately simple fallback for facts/tips
  (unavailable computes are skipped, not synthesized). Watch questions
  remain the favored mix when both sources exist; the Seerr-only path
  exists so the game functions without Tautulli, not to compete with it.
- **D-c**: `users` rebuilt with a local primary key. Implementer's choice
  as DBA: `INTEGER PRIMARY KEY AUTOINCREMENT` (SQLite rowid alias;
  AUTOINCREMENT because identity ids must never be recycled even after
  deletes). Legacy Seerr ids are preserved as the new local ids AND copied
  into `seerr_id`, so `requests.requested_by` needs no rewrite — the
  rebuild is copy-and-rename, the lowest-risk shape for this migration.
- **D-d**: import matching falls back plex_id → plex_username → display
  name, skipping ambiguous rows (implementer's judgment, accepted).
- **Release rhythm (owner override)**: no pushes to GitHub per
  workstream; individual parts are committed and tested locally only. A
  single minor bump to **v0.16.0** covers everything once the owner is
  happy with local dev and testing. The three-minor release plan above is
  superseded; house deployment waits for the owner's milestone call.

## Addendum — request terminology (owner, 2026-12-14, during local playtest)

First playtest of v0.16.0 surfaced the display wording for the new request
question: the owner wants Seerr's own vocabulary — a title was *requested*.
The chip and prompt therefore read **"Who requested?"** / **"Who requested
this?"**, never "asked". Landing-page copy and the chips tip text follow.
Internal slug stays `who_requested`; bonus copy already said "requested".
